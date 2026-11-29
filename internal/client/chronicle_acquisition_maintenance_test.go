package client

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/storage/durable"
)

var _ interface{ WarmChronicleAcquisition(context.Context) bool } = (*durable.Store)(nil)

type chronicleWarmMaintenanceFixture struct {
	calls     atomic.Int32
	completed chan struct{}
}

func (*chronicleWarmMaintenanceFixture) ExactIndexPending(context.Context) (bool, error) {
	return false, nil
}
func (*chronicleWarmMaintenanceFixture) IndexPendingExact(context.Context, int) (bool, error) {
	panic("unexpected index work")
}
func (s *chronicleWarmMaintenanceFixture) WarmChronicleAcquisition(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	if s.calls.Add(1) == 2 {
		close(s.completed)
		return true
	}
	return false
}
func TestLocalMaintenanceWarmsChronicleAuthorityAndRetriesWithoutModels(t *testing.T) {
	s := &chronicleWarmMaintenanceFixture{completed: make(chan struct{})}
	var allowed atomic.Bool
	controller := newExactIndexController(s, allowed.Load, nil)
	defer controller.Close()
	time.Sleep(20 * time.Millisecond)
	if s.calls.Load() != 0 {
		t.Fatal("warmup bypassed memory mutation gate")
	}
	allowed.Store(true)
	controller.Wake()
	select {
	case <-s.completed:
	case <-time.After(5 * time.Second):
		t.Fatal("local maintenance did not retry a busy warmup")
	}
	if controller.Failed() {
		t.Fatal("optional warmup failure incorrectly marked indexing failed")
	}
}
