package client

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/golang-gui/goui/ui"
	"github.com/hazcod/blur/internal/profile"
	"github.com/hazcod/blur/internal/reminders"
	"github.com/hazcod/blur/internal/tasks"
)

func seededSnapshotApp(t *testing.T) *LocalApp {
	t.Helper()
	t.Setenv(uiSnapshotEnv, "")
	app, err := openUISnapshotApp(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app
}

func TestUISnapshotSampleIsSearchableAndHasItsTasks(t *testing.T) {
	app := seededSnapshotApp(t)
	c, ctx := app.Client, t.Context()
	if err := c.uiSample.seed(ctx); err != nil {
		t.Fatal(err)
	}
	if c.LocalAIEnabled() || c.AskUsesModel() {
		t.Fatal("sample memory left the answer model on")
	}
	page, err := c.SearchMemoryPageContext(ctx, "dinner")
	if err != nil || len(page.Hits) == 0 || page.IndexingPending {
		t.Fatalf("dinner search: %d hits, pending %v, err %v", len(page.Hits), page.IndexingPending, err)
	}
	list, err := c.TaskPage(ctx, "", tasks.Open)
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, item := range list.Items {
		if item.Reminder != nil {
			t.Fatalf("sample task %q has a reminder", item.Title)
		}
		titles = append(titles, item.Title)
	}
	if len(titles) != 3 {
		t.Fatalf("open tasks = %q, want 3", titles)
	}
	records, err := c.BrowseProfile(ctx, profileBrowseAll())
	if err != nil {
		t.Fatal(err)
	}
	var kinds = map[profile.Kind]int{}
	for _, record := range records.Records {
		kinds[record.Kind]++
	}
	if kinds[profile.Fact] != 1 || kinds[profile.WritingRule] != 1 {
		t.Fatalf("preferences = %v", kinds)
	}
	library, err := c.Knowledge("")
	if err != nil || len(library.Entities) != 3 {
		t.Fatalf("library entries = %d, err %v", len(library.Entities), err)
	}
	report, err := c.ActivityReport(localToday(), localToday(), localZoneName())
	if err != nil || report.Eligible <= 0 {
		t.Fatalf("today's report: %d, err %v", report.Eligible, err)
	}
}

type snapshotStepApp struct {
	quickDashboardApp
	posted chan func()
}

func (a *snapshotStepApp) Post(fn func())                            { a.posted <- fn }
func (*snapshotStepApp) TimeoutFunc(time.Duration, func()) *ui.Timer { return nil }

func TestUISnapshotStepsNameEveryPictureOnce(t *testing.T) {
	var names []string
	for _, step := range (&desktop{}).uiSnapshotSteps() {
		if step.name != "" {
			names = append(names, step.name)
		}
	}
	want := []string{
		"Today", "Ask", "Library", "Tasks", "Preferences", "Time", "Settings", "quick-panel",
		"quick-panel-empty", "quick-panel-typing", "quick-panel-pending", "quick-panel-answer", "quick-panel-note-saved", "quick-panel-preview",
		"Settings-ai", "Settings-quick-ask", "Settings-connections", "Settings-memory", "Settings-privacy",
		"sample-Today", "sample-Ask", "sample-Ask-answer", "sample-Ask-other-day", "sample-Ask-not-found", "sample-Ask-search",
		"sample-Library", "sample-Tasks", "sample-Time", "sample-Preferences", "sample-activity", "sample-activity-review",
	}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("snapshot names = %q", names)
	}
}

// Runs the sample pass the way the runner does, without windows, and checks
// what each picture would be taken of.
func TestUISnapshotSampleStepsReachTheirStates(t *testing.T) {
	app := seededSnapshotApp(t)
	fake := &snapshotStepApp{posted: make(chan func(), 1024)}
	d := newDesktop(fake, app.Client, nil)
	d.quickUI.snapshotRun = true
	d.preferences.CaptureEnabled, d.dashboardOpen = false, true
	drain := func(busy func() bool) {
		t.Helper()
		deadline := time.After(20 * time.Second)
		for {
			select {
			case fn := <-fake.posted:
				fn()
				continue
			default:
			}
			if busy == nil || !busy() {
				return
			}
			select {
			case fn := <-fake.posted:
				fn()
			case <-time.After(5 * time.Millisecond):
			case <-deadline:
				t.Fatal("step did not finish loading")
			}
		}
	}
	reached := map[string]bool{}
	sample := false
	for _, step := range d.uiSnapshotSteps() {
		sample = sample || step.name == "" || strings.HasPrefix(step.name, "sample-")
		if !sample {
			continue
		}
		if step.skip != nil && step.skip() {
			t.Fatalf("step %q was skipped", step.name)
		}
		step.prepare()
		drain(step.busy)
		if step.loaded != nil {
			step.loaded()
		}
		drain(step.busy)
		reached[step.name] = true
		answer := ""
		if d.askResult != nil {
			answer = d.askResult.Answer.Text
		}
		ok := true
		switch step.name {
		case "sample-Today":
			ok = len(d.today.Tasks) == 3 && len(d.hourlySummaries) == 1 && len(d.hourlySummaries[0].SourceIDs) > 0
		case "sample-Ask":
			ok = d.page == "Ask" && d.askResult == nil && d.askQuestion == "" && len(d.memoryUI.page.items) > 5
		case "sample-Ask-answer":
			ok = d.askResult != nil && len(d.askResult.Sources) > 0 && strings.Contains(answer, "boiler")
		case "sample-Ask-other-day":
			ok = strings.HasPrefix(answer, "Nothing saved yesterday matches. Showing matches from any time instead") && strings.Contains(answer, "dinner")
		case "sample-Ask-not-found":
			ok = d.askResult != nil && len(d.askResult.Sources) == 0
		case "sample-Ask-search":
			ok = d.askResult == nil && d.searchComplete && len(d.searchHits) >= 3
		case "sample-Library":
			ok = d.libraryLoaded && len(d.library.Entities) == 3
		case "sample-Tasks":
			ok = d.tasksLoaded && len(d.taskPage.Items) == 3
		case "sample-Time":
			ok = d.reportReady && d.report.Eligible > 0
		case "sample-Preferences":
			ok = d.profileUI.loaded && len(d.profileUI.page.Records) == 2
		case "sample-activity":
			d.refreshActivityLine()
			d.refreshActivityLine()
			d.refreshActivityLine()
			line := d.activityUI.shown.Peek()
			ok = d.page == "Today" && line.Text != "" && line.Group == ""
		case "sample-activity-review":
			d.refreshActivityLine()
			d.refreshActivityLine()
			d.refreshActivityLine()
			ok = d.page == "Today" && d.activityUI.shown.Peek().Group != ""
		}
		if !ok {
			t.Fatalf("%s: page %q, status %q, answer %q, hits %d", step.name, d.page, d.status, answer, len(d.searchHits))
		}
	}
	if len(reached) != 13 {
		t.Fatalf("sample steps reached = %d %v", len(reached), reached)
	}
}

func TestUISnapshotWaitProceedsWhenLoadedAndAtTheLimit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		busyFor  int
		timedOut bool
		waited   time.Duration
	}{
		{"already loaded", 0, false, 0},
		{"loads after three polls", 3, false, 3 * uiSnapshotPoll},
		{"never loads", 1 << 30, true, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var waited time.Duration
			var queue []func()
			calls, done, timedOut := 0, 0, false
			uiSnapshotWait(func(delay time.Duration, fn func()) {
				waited += delay
				queue = append(queue, fn)
			}, func() bool { calls++; return calls <= tc.busyFor }, time.Second, func(late bool) { done, timedOut = done+1, late })
			for len(queue) > 0 && waited < time.Minute {
				next := queue[0]
				queue = queue[1:]
				next()
			}
			if done != 1 || timedOut != tc.timedOut || waited != tc.waited {
				t.Fatalf("done %d, timed out %v, waited %v", done, timedOut, waited)
			}
		})
	}
}

func TestUISnapshotRunRegistersNoShortcut(t *testing.T) {
	if !quickAskHotkeySupported {
		t.Skip("no global shortcut on this platform")
	}
	t.Setenv(uiSnapshotEnv, "")
	for _, snapshot := range []bool{false, true} {
		fake := &snapshotStepApp{posted: make(chan func(), 4)}
		calls := 0
		d := &desktop{app: fake, registerHotkey: func(string, func()) error { calls++; return nil }}
		d.quickUI.snapshotRun = snapshot
		d.applyQuickAskHotkey()
		for len(fake.posted) > 0 {
			(<-fake.posted)()
		}
		if want := map[bool]int{false: 1, true: 0}[snapshot]; calls != want {
			t.Fatalf("snapshot %v: registered %d times", snapshot, calls)
		}
	}
}

type recordingNoticePort struct {
	clientNoticePort
	changes, prompts int
}

func (p *recordingNoticePort) Queue(context.Context, reminders.Notice) error { p.changes++; return nil }
func (p *recordingNoticePort) Remove(context.Context, []string) error        { p.changes++; return nil }
func (p *recordingNoticePort) RemoveAll(context.Context) error               { p.changes++; return nil }
func (p *recordingNoticePort) RequestAuthorization(context.Context) (reminders.Authorization, error) {
	p.prompts++
	return reminders.Allowed, nil
}

// The throwaway store knows none of the person's reminders, so passing the
// system's list through would remove every one of them as stale.
func TestUISnapshotNotificationsNeverChangeTheSystem(t *testing.T) {
	real := &recordingNoticePort{}
	port, ctx := uiSnapshotNotifications(real), t.Context()
	snapshot, err := port.Snapshot(ctx)
	if err != nil || len(snapshot.Pending)+len(snapshot.Delivered) != 0 {
		t.Fatalf("snapshot = %+v, %v", snapshot, err)
	}
	_ = port.Queue(ctx, reminders.Notice{})
	_ = port.Remove(ctx, []string{"x"})
	_ = port.RemoveAll(ctx)
	if _, err := port.RequestAuthorization(ctx); err != nil {
		t.Fatal(err)
	}
	if real.changes != 0 || real.prompts != 0 {
		t.Fatalf("system notifications touched: %d changes, %d prompts", real.changes, real.prompts)
	}
}

func profileBrowseAll() profile.BrowseRequest {
	return profile.BrowseRequest{Limit: profileDisplayPageSize}
}

// Dates follow the moment of the run and are never ahead of it.
func TestUISnapshotSampleDatesFollowTheRun(t *testing.T) {
	captures := uiSnapshotCaptures()
	for _, clock := range []string{"00:10", "03:00", "23:50"} {
		now, err := time.ParseInLocation("2006-01-02 15:04", "2026-03-02 "+clock, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		midnight := now.Truncate(24 * time.Hour)
		var last time.Time
		for i, visit := range uiSnapshotVisits(captures, now) {
			day := midnight.AddDate(0, 0, -captures[i].daysAgo)
			if visit.from.Before(last) || !visit.to.After(visit.from) || visit.to.After(now) || visit.from.Before(day) || !visit.from.Before(day.AddDate(0, 0, 1)) {
				t.Fatalf("at %s capture %d (%s) is on screen %v to %v", clock, i, captures[i].title, visit.from, visit.to)
			}
			last = visit.to
		}
	}
}
