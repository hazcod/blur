package client

import (
	"context"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/notes"
)

type pagedPresenceFixture struct{ Data }

func (*pagedPresenceFixture) PendingNoteWork(_ context.Context, after string, _ int) (notes.PendingWorkPage, error) {
	if after == "" {
		return notes.PendingWorkPage{Next: "next"}, nil
	}
	return notes.PendingWorkPage{Items: []notes.PendingWork{{SourceID: "live"}}}, nil
}
func (*pagedPresenceFixture) AcknowledgeNoteWork(context.Context, notes.PendingWork) error {
	return nil
}
func TestNoteWorkPresenceSeesLiveWorkAfterRetiredPage(t *testing.T) {
	c := NewClient(&pagedPresenceFixture{})
	defer c.Close()
	c.refreshNoteWorkPresence()
	select {
	case <-c.NoteProcessingChanges():
	case <-time.After(time.Second):
		t.Fatal("live work after retired page not reported")
	}
	if !c.BackgroundWorkStatus().Groups[2].DurablePending {
		t.Fatal("live work omitted")
	}
}
