package client

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/golang-gui/goui/gui"
	"github.com/golang-gui/goui/ui"
	"github.com/hazcod/blur/internal/ingest"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/platform"
)

// mountedButtonLabels returns the text of every button in the mounted view.
func mountedButtonLabels(t *testing.T, view ui.View) []string {
	t.Helper()
	var labels []string
	var walk func(gui.Widget)
	walk = func(widget gui.Widget) {
		if button, ok := widget.(*gui.Button); ok {
			if label, ok := button.Child().(*gui.Label); ok {
				labels = append(labels, label.Text())
			}
		}
		for _, child := range widget.Children() {
			walk(child)
		}
	}
	walk(mountVoicePopupView(t, view))
	return labels
}

func TestSetupCheckRowsNameTheStateAfterAColon(t *testing.T) {
	accessibility := map[string]string{
		"": "checked when capture starts", "permission_required": "permission needed", "available": "available",
		"capturing": "available", "paused": "capture paused", "unavailable": "unavailable",
	}
	voice := map[string]string{
		"": "not checked", "checking": "checking…", "ready": "downloaded and ready", "download_needed": "download needed",
		"downloading": "downloading…", "unavailable": "unavailable",
	}
	notification := map[string]string{
		"": "not checked", "checking": "checking…", "allowed": "allowed", "denied": "denied",
		"not_asked": "not asked yet", "unavailable": "unavailable",
	}
	check := func(d *desktop, want string) {
		t.Helper()
		text := mountedLibraryText(t, d.setupChecksView())
		if !strings.Contains(text, want) || strings.Contains(text, " · ") {
			t.Errorf("want %q without a joiner:\n%s", want, text)
		}
	}
	for state, want := range accessibility {
		check(&desktop{captureState: state}, "Accessibility: "+want)
	}
	locale := (&desktop{}).savedVoiceNotesSettings().Locale
	for state, want := range voice {
		check(&desktop{setupChecks: setupChecksState{voiceLocale: locale, voiceState: state}}, "Speech language ("+locale+"): "+want)
	}
	for state, want := range notification {
		check(&desktop{setupChecks: setupChecksState{notificationState: state}}, "Notifications: "+want)
	}
}

func TestLibraryCountAndPagesAppearOnlyWhenThereIsSomethingToCount(t *testing.T) {
	c, _, _ := todayTaskClient(t)
	view := func(total, number int, more bool) (string, []string) {
		t.Helper()
		page := knowledge.Page{HasMore: more}
		if total > 0 {
			page.Entities = []knowledge.Entity{{ID: "manual-atlas", Name: "Atlas", Kind: knowledge.Project, State: knowledge.Confirmed}}
		}
		d := &desktop{client: c, libraryLoaded: true, library: page, libraryBrowser: libraryBrowserState{active: true, total: total, page: number}}
		return mountedLibraryText(t, d.libraryView()), mountedButtonLabels(t, d.libraryView())
	}
	paged := func(buttons []string) bool {
		return strings.Contains(strings.Join(buttons, "\n"), "Previous page")
	}
	text, buttons := view(0, 0, false)
	if strings.Contains(text, "0 entries") || strings.Contains(text, "Page 1") || paged(buttons) {
		t.Errorf("empty Library shows a count or pages:\n%s\n%q", text, buttons)
	}
	for total, want := range map[int]string{1: "1 entry", 12: "12 entries"} {
		text, buttons = view(total, 0, false)
		if !strings.Contains("\n"+text+"\n", "\n"+want+"\n") || strings.Contains(text, "Page 1") || paged(buttons) {
			t.Errorf("one page of %d: want the line %q and no pages:\n%s\n%q", total, want, text, buttons)
		}
	}
	if text, buttons = view(100, 0, true); !paged(buttons) || !strings.Contains(text, "Page 1 of") {
		t.Errorf("first of several pages has no pagination:\n%s", text)
	}
	if text, buttons = view(100, 1, false); !paged(buttons) || !strings.Contains(text, "Page 2 of") {
		t.Errorf("last page has no way back:\n%s", text)
	}
}

func TestEmptyLibraryMessageFollowsAutomaticLibrary(t *testing.T) {
	const on = "Your library is empty. Blur adds people, projects and topics here as it reads what you save. You can also add something yourself."
	const off = "Your library is empty. Turn on automatic Library below, or add something you want to remember."
	for _, enabled := range []bool{true, false} {
		c, _, _ := todayTaskClient(t)
		c.localAI = &localAIController{settings: LocalAISettings{Enabled: true, Provider: ProviderApple, AutomaticLibrary: enabled}}
		d := &desktop{client: c, libraryLoaded: true, libraryBrowser: libraryBrowserState{active: true}}
		text := mountedLibraryText(t, d.libraryView())
		want := off
		if enabled {
			want = on
		}
		if !strings.Contains(text, want) {
			t.Errorf("automatic Library %t: want %q:\n%s", enabled, want, text)
		}
	}
}

func TestCaptureGroupStatesPausedOnce(t *testing.T) {
	controller := ingest.NewController(&startupCaptureSource{state: platform.Available}, func(context.Context) (func(context.Context) error, error) {
		return func(context.Context) error { return nil }, nil
	})
	client := NewClient(&testData{})
	t.Cleanup(client.Close)
	d := &desktop{client: client, capture: controller}
	text := mountedLibraryText(t, d.captureSettingsView())
	if got := strings.Count(text, "Capture is paused."); got != 1 {
		t.Errorf("paused status shown %d times:\n%s", got, text)
	}

	client.setCaptureHealth(ingest.Health{State: ingest.HealthSaved, AttemptedAt: time.Now(), LastReadableAt: time.Now(), LastReadablePartial: true})
	text = mountedLibraryText(t, d.captureSettingsView())
	if got := strings.Count(text, "Capture is paused."); got != 1 || !strings.Contains(text, "The last readable content was only partially captured.") {
		t.Errorf("partial capture: paused shown %d times:\n%s", got, text)
	}
}

func TestSettingsDisclosureToggleSaysShowDetails(t *testing.T) {
	d := &desktop{}
	if got := mountedButtonLabels(t, ui.VBox(d.groupCopy("Capture", "Body.", "More.")...)); len(got) != 1 || got[0] != "Show details" {
		t.Errorf("closed toggle = %q", got)
	}
	d.privacyDetails = map[string]bool{"Capture": true}
	if got := mountedButtonLabels(t, ui.VBox(d.groupCopy("Capture", "Body.", "More.")...)); len(got) != 1 || got[0] != "Hide details" {
		t.Errorf("open toggle = %q", got)
	}
}

func TestOpeningTimeLoadsTheHighlightedRange(t *testing.T) {
	const prompt = "Choose a range to see where your time went."
	c, _, _ := todayTaskClient(t)
	app := &meetingOperationTestApp{posted: make(chan func(), 4)}
	today := time.Now().Format("2006-01-02")
	d := &desktop{app: app, client: c, page: "Today", tokens: themePalette(false), reportStart: today, reportEnd: today, reportZone: "UTC"}
	d.navigatePage("Time")
	if !d.loading {
		t.Fatal("opening Time did not load the highlighted range")
	}
	if _, text := timeReportWidgetTree(t, d); strings.Contains(text, prompt) {
		t.Errorf("loading Time asks for a range:\n%s", text)
	}
	app.finish(t)
	if !d.reportReady || d.status != "" {
		t.Fatalf("report ready=%t status=%q", d.reportReady, d.status)
	}
	d.navigatePage("Time")
	if d.loading {
		t.Error("a loaded report was read again")
	}

	// A change to memory drops the report while the range stays highlighted.
	d.reportReady = false
	if _, text := timeReportWidgetTree(t, d); strings.Contains(text, prompt) {
		t.Errorf("highlighted range asks for a range:\n%s", text)
	}
	d.reportStart, d.reportEnd = "2020-01-01", "2020-01-02"
	if _, text := timeReportWidgetTree(t, d); !strings.Contains(text, prompt) {
		t.Errorf("no highlighted range and no prompt:\n%s", text)
	}
}
