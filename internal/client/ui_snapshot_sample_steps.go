package client

import (
	"context"
	"log/slog"
	"time"
)

// The questions the sample pass asks. Each is chosen for the state it reaches
// without a model.
const (
	uiSnapshotAnswerQuestion   = "What did Piet say about the boiler?"
	uiSnapshotOtherDayQuestion = "Anything about dinner yesterday?"
	uiSnapshotNotFoundQuestion = "Anything about zeppelins?"
	uiSnapshotSearchWord       = "lantern"
)

// uiSnapshotSampleSteps seeds the throwaway store and photographs the pages
// with content in them. When seeding fails, the pictures are left out.
func (d *desktop) uiSnapshotSampleSteps() []uiSnapshotStep {
	seeding, seeded := false, false
	seed := uiSnapshotStep{
		settle: uiSnapshotSettle, limit: uiSnapshotSeedLimit,
		busy: func() bool { return seeding },
		prepare: func() {
			d.resetQuickSnapshotState()
			if d.client == nil || d.client.uiSample == nil {
				return
			}
			seeding = true
			client := d.client
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), uiSnapshotSeedLimit)
				defer cancel()
				err := client.uiSample.seed(ctx)
				d.app.Post(func() {
					seeding, seeded = false, err == nil
					if err != nil {
						slog.Warn("ui snapshot sample unavailable", "result", "failed", "error", err)
					}
				})
			}()
		},
		// Pages opened on the empty store must load again.
		loaded: func() {
			if seeded {
				d.invalidateMemoryViews()
				d.localAIEnabled, d.backgroundSummaries = d.client.LocalAIEnabled(), false
			}
		},
	}
	skip := func() bool { return !seeded }
	page := func(name string, prepare func()) uiSnapshotStep {
		step := d.uiSnapshotPageStep(name, prepare)
		step.skip = skip
		return step
	}
	open := func(name string) uiSnapshotStep {
		return page("sample-"+name, func() { d.activateSidebarPage(name) })
	}
	// ask types into Ask and presses its button.
	ask := func(name, question string) uiSnapshotStep {
		return page(name, func() {
			d.invalidateAsk()
			d.askConversation, d.memoryUI.entry = nil, EntryState{}
			d.searchHits, d.searchSummaries, d.searchComplete = nil, nil, false
			d.activateSidebarPage("Ask")
			d.askQuestion = question
			d.submitMemoryQuery()
		})
	}
	today := func(name string, activity *activityInputs) uiSnapshotStep {
		step := page(name, func() {
			d.date = localToday()
			d.activateSidebarPage("Today")
		})
		step.loaded = func() {
			// Hourly recaps need a model, so this is the invented one the quick
			// panel preview shows, pointing at two of the sample captures.
			recaps := uiSnapshotQuickSummaries()
			now := time.Now()
			start := time.Date(now.Year(), now.Month(), now.Day(), max(0, now.Hour()-1), 0, 0, 0, now.Location())
			recaps[0].Start, recaps[0].End = start, start.Add(time.Hour)
			recaps[0].SourceIDs = d.client.uiSample.recapSources
			d.hourlySummaries, d.hourlyLoadedDate, d.hourlyError = recaps, d.date, false
			if activity != nil {
				d.stageActivityLine(*activity)
			}
		}
		return step
	}
	timeReport := page("sample-Time", func() {
		d.activateSidebarPage("Time")
		// What the Today range button does.
		d.reportStart, d.reportEnd, d.reportCustom, d.status = localToday(), localToday(), false, ""
		d.reportReady = false
		d.loadActivityReport()
	})
	return []uiSnapshotStep{
		seed,
		today("sample-Today", nil),
		open("Ask"),
		ask("sample-Ask-answer", uiSnapshotAnswerQuestion),
		ask("sample-Ask-other-day", uiSnapshotOtherDayQuestion),
		ask("sample-Ask-not-found", uiSnapshotNotFoundQuestion),
		ask("sample-Ask-search", uiSnapshotSearchWord),
		open("Library"),
		open("Tasks"),
		timeReport,
		open("Preferences"),
		today("sample-activity", &activityInputs{Indexing: true}),
		today("sample-activity-review", &activityInputs{Work: BackgroundWorkSnapshot{Groups: []BackgroundWorkGroup{
			{ID: "recaps", Enabled: true, State: "unavailable"},
		}}}),
	}
}

// stageActivityLine shows what the rail would say for a made-up status. The
// words come from activityLineFor, as they do for a real one.
func (d *desktop) stageActivityLine(in activityInputs) {
	d.activityUI.staged = &in
	d.activityUI.shown.Set(activityLineFor(in))
}
