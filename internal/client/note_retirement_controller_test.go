package client

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

type retirementOnlyStore struct {
	calls atomic.Int32
	done  chan struct{}
}

func (*retirementOnlyStore) ExactIndexPending(context.Context) (bool, error) { return false, nil }
func (*retirementOnlyStore) IndexPendingExact(context.Context, int) (bool, error) {
	panic("no exact work")
}
func (s *retirementOnlyStore) ResumeNoteClaimRetirement(ctx context.Context) (bool, bool, bool, error) {
	if err := ctx.Err(); err != nil {
		return true, false, false, err
	}
	switch s.calls.Add(1) {
	case 1:
		return true, false, false, nil
	case 2:
		close(s.done)
		return false, false, false, nil
	default:
		panic("completed sweep restarted immediately")
	}
}

func TestLocalStorageControllerResumesNoteRetirementWithoutModels(t *testing.T) {
	s := &retirementOnlyStore{done: make(chan struct{})}
	var canRead atomic.Bool
	c := newExactIndexController(s, canRead.Load, nil)
	defer c.Close()
	time.Sleep(20 * time.Millisecond)
	if s.calls.Load() != 0 {
		t.Fatal("note retirement ignored the memory-changing gate")
	}
	canRead.Store(true)
	c.Wake()
	select {
	case <-s.done:
	case <-time.After(3 * time.Second):
		t.Fatal("model-free local worker did not resume note retirement")
	}
	if c.Failed() {
		t.Fatal("successful note retirement marked storage unavailable")
	}
}
