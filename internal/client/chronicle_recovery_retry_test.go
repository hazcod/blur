package client

import (
	"context"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/chronicle"
)

type busyRecoveryScheduler struct {
	enabled   bool
	busy      bool
	scheduled []time.Time
}

func (s *busyRecoveryScheduler) BackgroundSummariesEnabled() bool { return s.enabled }
func (s *busyRecoveryScheduler) ScheduleClosedHour(_ context.Context, h chronicle.Hour) error {
	if s.busy {
		return chronicle.ErrWorkerBusy
	}
	s.scheduled = append(s.scheduled, h.Start)
	return nil
}

func TestChronicleRecoveryRetryContinuesAfterBusyAndConsent(t *testing.T) {
	now := time.Date(2026, 11, 6, 14, 34, 0, 0, time.UTC)
	r := &recoveryReader{withEvidence: true}
	s := &busyRecoveryScheduler{busy: true}
	var retry chronicleRecoveryCursor
	retry.recover(context.Background(), now, r, s)
	if len(r.calls) != 0 {
		t.Fatal("read while consent disabled")
	}
	s.enabled = true
	retry.recover(context.Background(), now, r, s)
	if len(r.calls) != 1 {
		t.Fatalf("busy should stop after first read, got %d", len(r.calls))
	}
	s.busy = false
	for i := 0; i < maxChronicleRecoveryHours; i++ {
		retry.recover(context.Background(), now, r, s)
	}
	seen := map[time.Time]bool{}
	for _, h := range s.scheduled {
		seen[h] = true
	}
	if len(seen) != maxChronicleRecoveryHours {
		t.Fatalf("only recovered %d hours", len(seen))
	}
}
func TestChronicleRecoveryRetryStopsWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &recoveryReader{withEvidence: true}
	s := &busyRecoveryScheduler{enabled: true}
	var retry chronicleRecoveryCursor
	retry.recover(ctx, time.Now(), r, s)
	if len(r.calls) != 0 || len(s.scheduled) != 0 {
		t.Fatal("recovery worked after cancellation")
	}
	done := make(chan struct{})
	go func() { defer close(done); runChronicleRecovery(ctx, r, s) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("recovery did not stop after cancellation")
	}
}
