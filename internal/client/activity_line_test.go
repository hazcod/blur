package client

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/ingest"
)

func TestActivityLineForSaysOnlyTheMostImportantThing(t *testing.T) {
	group := func(id, state, reason string) BackgroundWorkGroup {
		return BackgroundWorkGroup{ID: id, Enabled: true, State: state, Reason: reason}
	}
	work := func(groups ...BackgroundWorkGroup) BackgroundWorkSnapshot {
		return BackgroundWorkSnapshot{Groups: groups}
	}
	broken := ingest.Health{State: ingest.HealthStorageError}
	capture := activityLine{"Capture can’t save right now", settingsGroupCapture}
	search := activityLine{"Search can’t update right now", ""}
	attention := activityLine{"Background work needs attention", settingsGroupAI}
	summaries := group("library", "running", "")
	summaries.SummariesOnly = true
	running := work(group("library", "running", ""), group("recaps", "running", ""), group("notes", "running", ""))
	for _, test := range []struct {
		name string
		in   activityInputs
		want activityLine
	}{
		{"nothing", activityInputs{}, activityLine{}},
		{"storage error beats everything", activityInputs{CaptureRunning: true, Health: broken, IndexFailed: true, Indexing: true, Erasing: true, Work: work(group("notes", "unavailable", "timeout"))}, capture},
		{"capture off", activityInputs{Health: broken}, activityLine{}},
		{"index failed beats attention", activityInputs{IndexFailed: true, Work: work(group("notes", "unavailable", "timeout"))}, search},
		{"attention beats working", activityInputs{Erasing: true, Indexing: true, Work: work(group("library", "running", ""), group("notes", "unavailable", "model_unavailable"))}, attention},
		{"local model required is quiet", activityInputs{Work: work(group("library", "unavailable", "local_model_required"))}, activityLine{}},
		{"power policy is quiet", activityInputs{Work: work(group("recaps", "unavailable", "policy"))}, activityLine{}},
		{"disabled group is quiet", activityInputs{Work: work(BackgroundWorkGroup{ID: "notes", State: "unavailable", Reason: "timeout"})}, activityLine{}},
		{"deletion beats indexing", activityInputs{Erasing: true, Indexing: true, Work: running}, activityLine{"Finishing a deletion…", ""}},
		{"indexing beats models", activityInputs{Indexing: true, Work: running}, activityLine{"Preparing search…", ""}},
		{"notes first", activityInputs{Work: running}, activityLine{"Preparing note suggestions…", ""}},
		{"recaps before library", activityInputs{Work: work(group("library", "running", ""), group("recaps", "running", ""))}, activityLine{"Writing recaps…", ""}},
		{"library", activityInputs{Work: work(group("library", "running", ""))}, activityLine{"Updating Library…", ""}},
		{"summaries only", activityInputs{Work: work(summaries)}, activityLine{"Summarizing saved sources…", ""}},
		{"waiting states are quiet", activityInputs{Work: work(group("library", "queued", ""), group("recaps", "deferred", "foreground"), group("notes", "idle", ""))}, activityLine{}},
	} {
		if got := activityLineFor(test.in); got != test.want {
			t.Errorf("%s: got %+v want %+v", test.name, got, test.want)
		}
	}
}

func TestActivityLineWaitsForSustainedWorkAndHoldsIt(t *testing.T) {
	a, b, none := activityLine{Text: "A"}, activityLine{Text: "B"}, activityLine{}
	for _, test := range []struct {
		name       string
		wants      []activityLine
		wantShowns []activityLine
	}{
		{"one poll of work shows nothing", []activityLine{a, none, a, none}, []activityLine{none, none, none, none}},
		{"two polls show it, then it holds three", []activityLine{a, a, none, none, none}, []activityLine{none, a, a, a, none}},
		{"leaves after two absent polls", []activityLine{a, a, a, a, a, none, none}, []activityLine{none, a, a, a, a, a, none}},
		{"alternating does not flicker", []activityLine{a, a, b, a, b, a, b, a}, []activityLine{none, a, a, a, a, a, a, a}},
		{"replaced after the hold", []activityLine{a, a, b, b, b}, []activityLine{none, a, a, a, b}},
	} {
		var hold activityHold
		shown := none
		for i, want := range test.wants {
			shown = hold.step(shown, want)
			if shown != test.wantShowns[i] {
				t.Errorf("%s: poll %d shows %q, want %q", test.name, i+1, shown.Text, test.wantShowns[i].Text)
			}
		}
	}
}

func activityAttentionClient() *Client {
	return &Client{data: statusNoReadData{}, localAI: &localAIController{settings: LocalAISettings{Enabled: true, Provider: ProviderApple, AutomaticLibrary: true}}}
}

func TestActivityPollingRunsOnlyWithTheWindowAndUpdatesOnlyTheLine(t *testing.T) {
	client := &Client{data: statusNoReadData{}}
	app := &backgroundWorkApp{}
	d := &desktop{client: client, app: app, page: "Today"}
	d.activityLineView()
	if len(app.timers) != 0 {
		t.Fatal("hidden window started polling")
	}
	d.dashboardOpen = true
	d.activityLineView()
	d.activityLineView()
	if len(app.timers) != 1 {
		t.Fatal("duplicate polling timer", len(app.timers))
	}
	changes := 0
	handle := d.activityUI.shown.Connect(func() { changes++ })
	defer handle.Disconnect()
	client.localAI = activityAttentionClient().localAI
	app.timers[0]()
	// A rebuild between two polls must not count as a poll of its own.
	d.activityLineView()
	d.activityLineView()
	if changes != 0 {
		t.Fatal("one poll was enough to show the line")
	}
	app.timers[1]()
	if changes != 1 || app.updates != 0 || d.activityUI.shown.Peek().Text != "Background work needs attention" {
		t.Fatal("line change did not stay local", changes, app.updates, d.activityUI.shown.Peek())
	}
	app.timers[2]()
	if changes != 1 || len(app.timers) != 4 {
		t.Fatal("unchanged line was set again", changes, len(app.timers))
	}
	d.dashboardOpen = false
	app.timers[3]()
	if len(app.timers) != 4 || d.activityUI.polling || d.activityUI.shown.Peek() != (activityLine{}) || app.updates != 0 {
		t.Fatal("closed window kept polling or a stale line")
	}
	d.dashboardOpen = true
	d.activityLineView()
	if len(app.timers) != 5 {
		t.Fatal("polling did not restart")
	}
}

func TestRailShowsActivityOnlyWhenThereIsSomethingToSay(t *testing.T) {
	for _, client := range []*Client{activityAttentionClient(), {data: statusNoReadData{}}} {
		app := &backgroundWorkApp{}
		d := &desktop{client: client, app: app, dashboardOpen: true, page: "Today", tokens: themePalette(false)}
		idle := mountedLibraryText(t, d.sidebar())
		if strings.Contains(idle, "needs attention") || strings.Contains(idle, "Review") {
			t.Fatal("line appeared before it was sustained", idle)
		}
		app.timers[0]()
		text := mountedLibraryText(t, d.sidebar())
		want := client.localAI != nil
		if strings.Contains(text, "Background work needs attention") != want || strings.Contains(text, "Review") != want {
			t.Fatal("rail activity wrong", want, text)
		}
	}
}

type gatedIndexStore struct {
	entered chan struct{}
	release chan error
	batches int
}

func (s *gatedIndexStore) ExactIndexPending(context.Context) (bool, error) { return s.batches > 0, nil }
func (s *gatedIndexStore) IndexPendingExact(ctx context.Context, _ int) (bool, error) {
	select {
	case s.entered <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	select {
	case err := <-s.release:
		if err == nil {
			s.batches--
		}
		return s.batches > 0, err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

type gatedErasureStore struct {
	gatedIndexStore
	erasures int
}

func (s *gatedErasureStore) ResumeChronicleErasure(context.Context) (bool, bool, error) {
	if s.erasures == 0 {
		return false, false, nil
	}
	s.erasures--
	return true, s.erasures > 0, nil
}

func awaitIndexBatch(t *testing.T, s *gatedIndexStore) {
	t.Helper()
	select {
	case <-s.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("index batch never started")
	}
}

func awaitIndexActivity(t *testing.T, c *Client, indexing, erasing, failed bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		gotIndexing, gotErasing, gotFailed := c.indexActivity()
		if gotIndexing == indexing && gotErasing == erasing && gotFailed == failed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("index activity", gotIndexing, gotErasing, gotFailed)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestExactIndexActivityFollowsBatchesAndFailures(t *testing.T) {
	var none *Client
	awaitIndexActivity(t, none, false, false, false)
	awaitIndexActivity(t, &Client{}, false, false, false)
	s := &gatedIndexStore{entered: make(chan struct{}), release: make(chan error), batches: 3}
	controller := newExactIndexController(s, nil, nil)
	defer controller.Close()
	c := &Client{exactIndex: controller}
	awaitIndexBatch(t, s)
	s.release <- nil
	awaitIndexBatch(t, s) // the second batch starts only after the first pass was recorded
	if indexing, erasing, failed := c.indexActivity(); !indexing || erasing || failed {
		t.Fatal("remaining batches not reported", indexing, erasing, failed)
	}
	s.release <- errors.New("synthetic")
	awaitIndexActivity(t, c, false, false, true)
	controller.Wake()
	for i := 0; i < 2; i++ {
		awaitIndexBatch(t, s)
		s.release <- nil
	}
	awaitIndexActivity(t, c, false, false, false)
}

func TestExactIndexActivityReportsUnfinishedDeletion(t *testing.T) {
	s := &gatedErasureStore{gatedIndexStore: gatedIndexStore{entered: make(chan struct{}), release: make(chan error), batches: 1}, erasures: 2}
	controller := newExactIndexController(s, nil, nil)
	defer controller.Close()
	c := &Client{exactIndex: controller}
	// The first pass only erases; the second finishes erasing and starts indexing.
	awaitIndexBatch(t, &s.gatedIndexStore)
	if indexing, erasing, failed := c.indexActivity(); indexing || !erasing || failed {
		t.Fatal("unfinished deletion not reported", indexing, erasing, failed)
	}
	s.release <- nil
	awaitIndexActivity(t, c, false, false, false)
}

// The whole path from the index loop to the rail: while saved pages wait to be
// indexed the rail says search is being prepared, and it stops saying so once
// they are.
func TestRailSaysWhenSearchIsBeingPrepared(t *testing.T) {
	s := &gatedIndexStore{entered: make(chan struct{}), release: make(chan error), batches: 2}
	controller := newExactIndexController(s, nil, nil)
	defer controller.Close()
	client := &Client{data: statusNoReadData{}, exactIndex: controller}
	app := &backgroundWorkApp{}
	d := &desktop{client: client, app: app, dashboardOpen: true, page: "Today", tokens: themePalette(false)}
	poll := func() { app.timers[len(app.timers)-1]() }
	awaitIndexBatch(t, s)
	s.release <- nil
	awaitIndexBatch(t, s) // one batch is recorded and another remains
	if text := mountedLibraryText(t, d.sidebar()); strings.Contains(text, "Preparing search") {
		t.Fatalf("the line appeared on the first look:\n%s", text)
	}
	poll()
	if text := mountedLibraryText(t, d.sidebar()); !strings.Contains(text, "Preparing search…") || strings.Contains(text, "Review") {
		t.Fatalf("rail while pages wait to be indexed:\n%s", text)
	}
	s.release <- nil
	awaitIndexActivity(t, client, false, false, false)
	for range 6 {
		poll()
	}
	if text := mountedLibraryText(t, d.sidebar()); strings.Contains(text, "Preparing search") {
		t.Fatalf("the line stayed after indexing finished:\n%s", text)
	}
}
