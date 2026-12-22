package client

import (
	"time"

	"github.com/golang-gui/goui/core/geometry"
	"github.com/golang-gui/goui/layout"
	"github.com/golang-gui/goui/ui"
	"github.com/hazcod/blur/internal/ingest"
)

// activityLine is the one thing the rail says about background work.
type activityLine struct{ Text, Group string } // Group: Settings group that explains it, or ""

type activityInputs struct {
	CaptureRunning                 bool
	Health                         ingest.Health
	Indexing, Erasing, IndexFailed bool
	Work                           BackgroundWorkSnapshot
}

// Problems come before work, and queued, deferred or idle work says nothing.
func activityLineFor(in activityInputs) activityLine {
	if in.CaptureRunning && in.Health.State == ingest.HealthStorageError {
		return activityLine{"Capture can’t save right now", settingsGroupCapture}
	}
	if in.IndexFailed {
		return activityLine{Text: "Search can’t update right now"}
	}
	running := map[string]BackgroundWorkGroup{}
	for _, group := range in.Work.Groups {
		// A missing local model and the power limit are choices, not faults.
		if group.Enabled && group.State == "unavailable" && group.Reason != "local_model_required" && group.Reason != "policy" {
			return activityLine{"Background work needs attention", settingsGroupAI}
		}
		if group.State == "running" {
			running[group.ID] = group
		}
	}
	if in.Erasing {
		return activityLine{Text: "Finishing a deletion…"}
	}
	if in.Indexing {
		return activityLine{Text: "Preparing search…"}
	}
	if _, ok := running["notes"]; ok {
		return activityLine{Text: "Preparing note suggestions…"}
	}
	if _, ok := running["recaps"]; ok {
		return activityLine{Text: "Writing recaps…"}
	}
	if library, ok := running["library"]; ok {
		if library.SummariesOnly {
			return activityLine{Text: "Summarizing saved sources…"}
		}
		return activityLine{Text: "Updating Library…"}
	}
	return activityLine{}
}

// activityHold keeps the line quiet: work shorter than two polls never
// appears, and a line that did appear stays for at least three.
type activityHold struct {
	candidate  activityLine
	seen, held int
}

func (h *activityHold) step(shown, want activityLine) activityLine {
	h.held++
	if want == shown {
		h.candidate, h.seen = activityLine{}, 0
		return shown
	}
	if want == h.candidate {
		h.seen++
	} else {
		h.candidate, h.seen = want, 1
	}
	if h.seen < 2 || shown != (activityLine{}) && h.held < 3 {
		return shown
	}
	h.held = 0
	return want
}

type activityLineState struct {
	activityHold
	shown   ui.State[activityLine]
	polling bool
	// staged replaces the live status during the UI snapshot run.
	staged *activityInputs
}

func (d *desktop) activityLineView() ui.View {
	// The rail is rebuilt on any app update. Only the start of the timer chain
	// counts as a poll, so that rebuilds cannot shorten the wait or the hold.
	if !d.activityUI.polling {
		d.refreshActivityLine()
	}
	d.ensureActivityPolling()
	return ui.Build(func() ui.View {
		line := d.activityUI.shown.Get()
		if line.Text == "" {
			return ui.VBox()
		}
		left := float32(navMarkerWidth + navTextInset)
		rows := []ui.View{ui.VBox(wrapLabel(line.Text).Style(styleMeta)).CrossAlign(layout.CrossStretch).Paddings(geometry.Insets{Left: left, Right: 16})}
		if line.Group != "" {
			rows = append(rows, ui.VBox(flatButton("Review").OnClick(func() { d.openSettings(line.Group) })).CrossAlign(layout.CrossStart).Paddings(geometry.Insets{Left: left - 12, Right: 16}))
		}
		return ui.VBox(rows...).Spacing(4).CrossAlign(layout.CrossStretch).Paddings(geometry.Insets{Bottom: 10})
	}).ID("activity-line")
}

// refreshActivityLine reads in-memory metadata only.
func (d *desktop) refreshActivityLine() {
	in := activityInputs{CaptureRunning: d.capture != nil && d.capture.Running(), Health: d.client.CaptureHealth(), Work: d.client.BackgroundWorkStatus()}
	in.Indexing, in.Erasing, in.IndexFailed = d.client.indexActivity()
	if d.activityUI.staged != nil {
		in = *d.activityUI.staged
	}
	shown := d.activityUI.shown.Peek()
	if next := d.activityUI.step(shown, activityLineFor(in)); next != shown {
		d.activityUI.shown.Set(next)
	}
}

func (d *desktop) ensureActivityPolling() {
	if d.app == nil || d.activityUI.polling || !d.dashboardOpen {
		return
	}
	d.activityUI.polling = true
	d.app.TimeoutFunc(time.Second, func() {
		d.activityUI.polling = false
		if !d.dashboardOpen {
			// Do not greet the next window with a line from before it closed.
			d.activityUI.activityHold = activityHold{}
			if d.activityUI.shown.Peek() != (activityLine{}) {
				d.activityUI.shown.Set(activityLine{})
			}
			return
		}
		d.refreshActivityLine()
		d.ensureActivityPolling()
	})
}
