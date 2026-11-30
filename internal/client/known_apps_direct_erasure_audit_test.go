package client

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
)

func TestKnownAppsDropsCachedIdentityAfterDirectStoreDeletion(t *testing.T) {
	ctx := context.Background()
	c, s, at := todayTaskClient(t)
	o, err := capture.SanitizeObservation("org.example.private-reader", "private.example", "synthetic captured page", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, o, at.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	apps, err := c.KnownApps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	has := func() bool {
		for _, a := range apps {
			if strings.EqualFold(a.ID, o.AppID()) || a.ID == o.Domain() {
				return true
			}
		}
		return false
	}
	if !has() {
		t.Fatalf("source missing from warm cache: %+v", apps)
	}
	if err = s.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	apps, err = c.KnownApps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if has() {
		t.Fatalf("cached identity survived direct deletion: %+v", apps)
	}
}

func TestDelayedCaptureCallbackDoesNotRestoreDirectlyDeletedIdentity(t *testing.T) {
	ctx := context.Background()
	c, s, at := todayTaskClient(t)
	o, err := capture.SanitizeObservation("org.example.late-reader", "late.example", "synthetic captured page", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, o, at.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.KnownApps(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.KnownApps(ctx); err != nil {
		t.Fatal(err)
	}
	c.RememberCapturedApp(o)
	apps, err := c.KnownApps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range apps {
		if a.ID == o.AppID() || a.ID == o.Domain() {
			t.Fatalf("stale callback restored erased identity: %+v", apps)
		}
	}
}

func TestHourSoFarDoesNotDisplayDirectlyDeletedSource(t *testing.T) {
	ctx := context.Background()
	c, s, at := todayTaskClient(t)
	at = at.Add(10 * time.Minute)
	o, err := capture.SanitizeObservation("org.example.reader", "", "Synthetic secret title must disappear", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PutObservationAt(ctx, o, at.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	feed := newChronicleFeed()
	defer feed.Close()
	worker := newTestWorker()
	defer worker.Close()
	e, err := chronicle.NewEvidence(o, at.Add(-time.Minute), 1)
	if err != nil {
		t.Fatal(err)
	}
	start := at.UTC().Truncate(time.Hour)
	feed.mu.Lock()
	feed.worker = worker
	feed.current = &chronicle.Hour{Start: start, End: start.Add(time.Hour), Evidence: []chronicle.Evidence{e}}
	feed.mu.Unlock()
	c.localAI = &localAIController{chronicleFeed: feed}
	draft, err := c.HourSoFar(ctx, at)
	if err != nil || !strings.Contains(strings.Join(draft.Lines, " "), "Synthetic secret") {
		t.Fatalf("missing pre-deletion title: %+v err=%v", draft, err)
	}
	if err = s.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	draft, err = c.HourSoFar(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(draft.Lines, " "), "Synthetic secret") {
		t.Fatalf("deleted title survived: %+v", draft)
	}
}

func TestHourSoFarPendingUIResultCannotRestoreDeletedTitle(t *testing.T) {
	ctx := context.Background()
	c, s, at := todayTaskClient(t)
	at = at.Add(10 * time.Minute)
	o, err := capture.SanitizeObservation("org.example.reader", "", "Synthetic pending secret title", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PutObservationAt(ctx, o, at.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	feed := newChronicleFeed()
	defer feed.Close()
	worker := newTestWorker()
	defer worker.Close()
	e, err := chronicle.NewEvidence(o, at.Add(-time.Minute), 1)
	if err != nil {
		t.Fatal(err)
	}
	start := at.UTC().Truncate(time.Hour)
	feed.mu.Lock()
	feed.worker = worker
	feed.current = &chronicle.Hour{Start: start, End: start.Add(time.Hour), Evidence: []chronicle.Evidence{e}}
	feed.mu.Unlock()
	c.localAI = &localAIController{chronicleFeed: feed}
	app := &pausedAskApp{posted: make(chan func(), 1)}
	d := &desktop{app: app, client: c}
	state := hourSoFarStateFor(d)
	d.refreshHourSoFar(state, at)
	var install func()
	select {
	case install = <-app.posted:
	case <-time.After(5 * time.Second):
		t.Fatal("draft did not finish")
	}
	if err = s.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	install()
	state.mu.Lock()
	defer state.mu.Unlock()
	if strings.Contains(strings.Join(state.draft.Lines, " "), "Synthetic pending") {
		t.Fatalf("post-deletion stale draft installed: %+v", state.draft)
	}
}

func TestHourSoFarDisplayedDraftIsInvalidatedAfterDirectErasure(t *testing.T) {
	ctx := context.Background()
	c, s, at := todayTaskClient(t)
	at = at.Add(10 * time.Minute)
	o, err := capture.SanitizeObservation("org.example.reader", "", "Synthetic displayed secret", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PutObservationAt(ctx, o, at.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	feed := newChronicleFeed()
	defer feed.Close()
	worker := newTestWorker()
	defer worker.Close()
	e, err := chronicle.NewEvidence(o, at.Add(-time.Minute), 1)
	if err != nil {
		t.Fatal(err)
	}
	start := at.UTC().Truncate(time.Hour)
	feed.mu.Lock()
	feed.worker = worker
	feed.current = &chronicle.Hour{Start: start, End: start.Add(time.Hour), Evidence: []chronicle.Evidence{e}}
	feed.mu.Unlock()
	c.localAI = &localAIController{chronicleFeed: feed}
	app := &pausedAskApp{posted: make(chan func(), 1)}
	d := &desktop{app: app, client: c}
	state := hourSoFarStateFor(d)
	d.refreshHourSoFar(state, at)
	select {
	case install := <-app.posted:
		install()
	case <-time.After(5 * time.Second):
		t.Fatal("draft did not finish")
	}
	if !hourSoFarHasLines(d) {
		t.Fatal("draft missing before erasure")
	}
	if err = s.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	if hourSoFarHasLines(d) {
		t.Fatal("already displayed draft survived direct source deletion")
	}
}
