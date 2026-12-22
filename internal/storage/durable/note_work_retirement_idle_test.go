package durable

import (
	"context"
	"testing"
	"time"
)

// An idle retirement queue is the common case at every open and after every
// note save. Establishing it must not open a write transaction: a write holds
// the publication lock exclusively, and an Ask or Search that begins while it
// is held is rejected as "memory is changing".
func TestIdleNoteWorkRetirementDoesNotOpenAWriteTransaction(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x8a), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	// Stop the maintenance worker so the drain below is the only caller.
	s.state.noteRetirementStop.Do(func() { close(s.state.noteRetirementDone) })
	<-s.state.noteRetirementStopped

	// A reader that is publishing holds the publication lock shared. A write
	// transaction needs it exclusively and would wait behind this reader.
	s.state.publicationMu.RLock()
	done := make(chan error, 1)
	go func() {
		found, err := s.drainNoteWorkRetirement(ctx)
		if err == nil && found {
			err = ErrCorrupt
		}
		done <- err
	}()
	select {
	case err := <-done:
		s.state.publicationMu.RUnlock()
		if err != nil {
			t.Fatalf("idle drain: %v", err)
		}
	case <-time.After(2 * time.Second):
		s.state.publicationMu.RUnlock()
		t.Fatalf("an idle retirement drain opened a write transaction (it ended with %v)", <-done)
	}
}
