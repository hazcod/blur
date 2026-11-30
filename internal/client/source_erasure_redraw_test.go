package client

import (
	"context"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
)

func TestDirectSourceErasureRequestsRedrawOfDisplayedDraft(t *testing.T) {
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
	evidence, err := chronicle.NewEvidence(o, at.Add(-time.Minute), 1)
	if err != nil {
		t.Fatal(err)
	}
	start := at.UTC().Truncate(time.Hour)
	feed.mu.Lock()
	feed.worker = worker
	feed.current = &chronicle.Hour{Start: start, End: start.Add(time.Hour), Evidence: []chronicle.Evidence{evidence}}
	feed.mu.Unlock()
	c.localAI = &localAIController{chronicleFeed: feed}
	app := &libraryRefreshApp{posted: make(chan func(), 8)}
	d := &desktop{app: app, client: c}
	state := hourSoFarStateFor(d)
	d.refreshHourSoFar(state, at)
	publishLibraryCallback(t, app)
	if !hourSoFarHasLines(d) {
		t.Fatal("draft missing before erasure")
	}
	done := make(chan struct{})
	defer close(done)
	d.watchCaptureChanges(done)
	if err = s.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	publishLibraryCallback(t, app)
	if app.updates == 0 {
		t.Fatal("direct erasure did not request a redraw")
	}
	if hourSoFarHasLines(d) {
		t.Fatal("erased source remained in rendered draft")
	}
}

type redrawSubscriptionFixture struct {
	*testData
	cancelled chan struct{}
}

func (s *redrawSubscriptionFixture) SubscribeSourceErasure() (<-chan struct{}, func()) {
	return make(chan struct{}), func() { close(s.cancelled) }
}
func TestDesktopCancelsSourceErasureSubscription(t *testing.T) {
	data := &redrawSubscriptionFixture{testData: &testData{}, cancelled: make(chan struct{})}
	c := NewClient(data)
	defer c.Close()
	d := &desktop{client: c, app: &libraryRefreshApp{posted: make(chan func(), 1)}}
	done := make(chan struct{})
	d.watchCaptureChanges(done)
	close(done)
	select {
	case <-data.cancelled:
	case <-time.After(time.Second):
		t.Fatal("desktop did not unsubscribe")
	}
}
