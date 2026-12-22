package client

import (
	"strings"
	"testing"
	"time"

	"github.com/golang-gui/goui/gui"
	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/chronicle"
)

func timePageDesktop(apps ...activity.Bucket) *desktop {
	app := &meetingOperationTestApp{posted: make(chan func(), 16)}
	return &desktop{app: app, page: "Time", tokens: themePalette(false), reportReady: true, reportStart: "2026-12-22", reportEnd: "2026-12-22", reportZone: "UTC", report: activity.ReportResult{Apps: apps}}
}

// assertInOrder fails unless each name appears after the one before it.
func assertInOrder(t *testing.T, text string, names ...string) {
	t.Helper()
	rest := text
	for _, name := range names {
		_, after, found := strings.Cut(rest, name+"\n")
		if !found {
			t.Fatalf("%q is missing or out of order in:\n%s", name, text)
		}
		rest = after
	}
}

func TestTimePageNamesAppsAsPeopleKnowThem(t *testing.T) {
	d := timePageDesktop(
		activity.Bucket{Key: "", Duration: int64(5 * time.Minute)},
		activity.Bucket{Key: "com.apple.MobileSMS", Duration: int64(4 * time.Minute)},
		activity.Bucket{Key: "com.tinyspeck.slackmacgap", Duration: int64(3 * time.Minute)},
		activity.Bucket{Key: "org.example.reader", Duration: int64(2 * time.Minute)},
	)
	_, text := timeReportWidgetTree(t, d)
	assertInOrder(t, text, "Unclassified app", "Messages", "Slack", "Reader")
	if strings.Contains(text, "com.") || strings.Contains(text, "org.") {
		t.Fatalf("identifier on screen:\n%s", text)
	}
}

func TestTimePageListsLongestFirstThenByName(t *testing.T) {
	d := timePageDesktop(
		activity.Bucket{Key: "com.apple.MobileSMS", Duration: int64(40 * time.Minute)},
		activity.Bucket{Key: "com.apple.Safari", Duration: int64(80 * time.Minute)},
		activity.Bucket{Key: "com.apple.mail", Duration: int64(40 * time.Minute)},
		activity.Bucket{Key: "com.microsoft.VSCode", Duration: int64(40 * time.Minute)},
	)
	_, text := timeReportWidgetTree(t, d)
	assertInOrder(t, text, "Safari", "Mail", "Messages", "Visual Studio Code")
	if d.report.Apps[0].Key != "com.apple.MobileSMS" {
		t.Fatal("drawing the page reordered the stored report")
	}
}

func TestTimePageSortsBeforePaging(t *testing.T) {
	var apps []activity.Bucket
	for i := range 20 {
		apps = append(apps, activity.Bucket{Key: "org.example.reader" + string(rune('a'+i)), Duration: int64(time.Minute)})
	}
	apps = append(apps, activity.Bucket{Key: "org.example.zed", Duration: int64(time.Hour)})
	_, text := timeReportWidgetTree(t, timePageDesktop(apps...))
	assertInOrder(t, text, "Zed", "Readera")
}

func TestHourlyRecapsUseTheTwentyFourHourClock(t *testing.T) {
	d := timePageDesktop()
	start := time.Date(2026, 12, 22, 13, 0, 0, 0, time.Local)
	d.hourlySummaries = []chronicle.Summary{{HourID: "h", Start: start, End: start.Add(time.Hour), Text: "Wrote notes."}}
	var text strings.Builder
	var walk func(gui.Widget)
	walk = func(w gui.Widget) {
		if label, ok := w.(*gui.Label); ok {
			text.WriteString(label.Text() + "\n")
		}
		for _, child := range w.Children() {
			walk(child)
		}
	}
	walk(mountVoicePopupView(t, d.hourlyChroniclesView()))
	if !strings.Contains(text.String(), "13:00 – 14:00\n") {
		t.Fatalf("hour range: %s", text.String())
	}
}

func TestBackgroundWorkTimeWritesTheDayFirst(t *testing.T) {
	at := time.Date(2027, 1, 2, 15, 4, 5, 0, time.Local)
	if got, want := backgroundWorkTime(at), "2 Jan at 15:04:05"; got != want {
		t.Fatalf("backgroundWorkTime() = %q, want %q", got, want)
	}
}
