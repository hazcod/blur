package client

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

type titleOnlyExactIndex struct {
	Data
	calls     atomic.Int32
	completed chan struct{}
}

func (*titleOnlyExactIndex) ExactIndexPending(context.Context) (bool, error) { return false, nil }
func (*titleOnlyExactIndex) IndexPendingExact(context.Context, int) (bool, error) {
	panic("no source index work")
}
func (s *titleOnlyExactIndex) MeetingTitleIndexPending(context.Context) (bool, error) {
	return s.calls.Load() < 2, nil
}
func (s *titleOnlyExactIndex) IndexPendingMeetingTitles(ctx context.Context, batches int) (bool, error) {
	if err := ctx.Err(); err != nil {
		return true, err
	}
	if batches != 32 {
		panic("unbounded title indexing quantum")
	}
	if s.calls.Add(1) == 2 {
		close(s.completed)
		return false, nil
	}
	return true, nil
}

func TestExactIndexControllerDrainsMeetingTitlesWithoutModels(t *testing.T) {
	s := &titleOnlyExactIndex{completed: make(chan struct{})}
	c := &Client{data: s}
	if pending, err := c.ExactIndexPending(context.Background()); err != nil || !pending {
		t.Fatal("title backfill was not visible", pending, err)
	}
	controller := newExactIndexController(s, nil, nil)
	defer controller.Close()
	select {
	case <-s.completed:
	case <-time.After(10 * time.Second):
		t.Fatal("local index worker ignored meeting title backfill")
	}
	if pending, err := c.ExactIndexPending(context.Background()); err != nil || pending || controller.Failed() {
		t.Fatal("completed title backfill remained pending", pending, err)
	}
}

type manualOnlyExactIndex struct {
	Data
	calls     atomic.Int32
	completed chan struct{}
}

func (*manualOnlyExactIndex) ExactIndexPending(context.Context) (bool, error) { return false, nil }
func (*manualOnlyExactIndex) IndexPendingExact(context.Context, int) (bool, error) {
	panic("no source index work")
}
func (s *manualOnlyExactIndex) MeetingManualIndexPending(context.Context) (bool, error) {
	return s.calls.Load() < 2, nil
}
func (s *manualOnlyExactIndex) IndexPendingMeetingManualNotes(ctx context.Context, batches int) (bool, error) {
	if err := ctx.Err(); err != nil {
		return true, err
	}
	if batches != 32 {
		panic("unbounded manual indexing quantum")
	}
	if s.calls.Add(1) == 2 {
		close(s.completed)
		return false, nil
	}
	return true, nil
}

func TestExactIndexControllerDrainsManualNotesWithoutModels(t *testing.T) {
	s := &manualOnlyExactIndex{completed: make(chan struct{})}
	c := &Client{data: s}
	if pending, err := c.ExactIndexPending(context.Background()); err != nil || !pending {
		t.Fatal("manual backfill was not visible", pending, err)
	}
	controller := newExactIndexController(s, nil, nil)
	defer controller.Close()
	select {
	case <-s.completed:
	case <-time.After(10 * time.Second):
		t.Fatal("local index worker ignored manual backfill")
	}
	if pending, err := c.ExactIndexPending(context.Background()); err != nil || pending || controller.Failed() {
		t.Fatal("completed manual backfill remained pending", pending, err)
	}
}
