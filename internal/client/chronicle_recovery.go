package client

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/hazcod/blur/internal/chronicle"
)

const maxChronicleRecoveryHours = 24

type closedHourReader interface {
	CaptureHourEvidence(context.Context, time.Time) (chronicle.Hour, error)
}
type closedHourScheduler interface {
	BackgroundSummariesEnabled() bool
	ScheduleClosedHour(context.Context, chronicle.Hour) error
}

// recoverClosedChronicles checks only the previous day of encrypted UTC-hour
// indexes, and only after explicit local-background consent. It never scans
// application history and does no work while consent is off.
func recoverClosedChronicles(ctx context.Context, now time.Time, reader closedHourReader, scheduler closedHourScheduler) error {
	if ctx == nil || reader == nil || scheduler == nil || !scheduler.BackgroundSummariesEnabled() {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	current := now.UTC().Truncate(time.Hour)
	for i := maxChronicleRecoveryHours; i > 0; i-- {
		if err := ctx.Err(); err != nil {
			return err
		}
		start := current.Add(-time.Duration(i) * time.Hour)
		hour, err := readClosedChronicleHour(ctx, reader, start)
		if err != nil {
			slog.Warn("chronicle recovery skipped", "result", "evidence_unavailable")
			continue
		}
		if len(hour.Evidence) == 0 {
			continue
		}
		if err := scheduler.ScheduleClosedHour(ctx, hour); errors.Is(err, chronicle.ErrWorkerBusy) {
			break
		} else if err != nil && !errors.Is(err, chronicle.ErrWorkerDuplicate) {
			slog.Debug("chronicle recovery hour skipped", "result", "not_scheduled")
		}
	}
	return nil
}

// Retry bounded snapshot churn without adopting a newer erasure fence.
func readClosedChronicleHour(ctx context.Context, reader closedHourReader, start time.Time) (chronicle.Hour, error) {
	var first *chronicle.GenerationReceipt
	for attempt := 0; attempt < 3; attempt++ {
		hour, err := reader.CaptureHourEvidence(ctx, start)
		if first != nil && (err == nil || errors.Is(err, chronicle.ErrEvidenceChanged)) && !sameChronicleGeneration(first, hour.Generation) {
			return chronicle.Hour{}, chronicle.ErrGenerationSuperseded
		}
		if !errors.Is(err, chronicle.ErrEvidenceChanged) {
			return hour, err
		}
		if hour.Generation == nil {
			return chronicle.Hour{}, chronicle.ErrGenerationSuperseded
		}
		if first == nil {
			receipt := *hour.Generation
			first = &receipt
		}
		if ctx.Err() != nil {
			return chronicle.Hour{}, ctx.Err()
		}
	}
	return chronicle.Hour{}, chronicle.ErrEvidenceChanged
}

// chronicleRecoveryCursor rotates over the previous day in small batches. Its
// position is deliberately process-local: after restart it safely starts again
// from authenticated evidence, without keeping private metadata in a journal.
type chronicleRecoveryCursor struct {
	next time.Time
}

const chronicleRecoveryBatch = 4
const chronicleRecoveryInterval = 5 * time.Minute

func (c *chronicleRecoveryCursor) recover(ctx context.Context, now time.Time, reader closedHourReader, scheduler closedHourScheduler) {
	if ctx == nil || reader == nil || scheduler == nil || !scheduler.BackgroundSummariesEnabled() {
		return
	}
	current := now.UTC().Truncate(time.Hour)
	oldest := current.Add(-maxChronicleRecoveryHours * time.Hour)
	if c.next.Before(oldest) || !c.next.Before(current) {
		c.next = oldest
	}
	for i := 0; i < chronicleRecoveryBatch && c.next.Before(current); i++ {
		if ctx.Err() != nil || !scheduler.BackgroundSummariesEnabled() {
			return
		}
		start := c.next
		hour, err := readClosedChronicleHour(ctx, reader, start)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("chronicle recovery skipped", "result", "evidence_unavailable")
			c.next = start.Add(time.Hour)
			continue
		}
		if len(hour.Evidence) > 0 {
			err = scheduler.ScheduleClosedHour(ctx, hour)
			if errors.Is(err, chronicle.ErrWorkerBusy) || errors.Is(err, chronicle.ErrWorkerDisabled) || ctx.Err() != nil {
				return
			}
			if err != nil && !errors.Is(err, chronicle.ErrWorkerDuplicate) {
				slog.Debug("chronicle recovery hour skipped", "result", "not_scheduled")
			}
		}
		c.next = start.Add(time.Hour)
	}
}

func runChronicleRecovery(ctx context.Context, reader closedHourReader, scheduler closedHourScheduler) {
	ticker := time.NewTicker(chronicleRecoveryInterval)
	defer ticker.Stop()
	var cursor chronicleRecoveryCursor
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			passCtx, cancel := context.WithTimeout(ctx, chronicleRecoveryTimeout)
			cursor.recover(passCtx, now, reader, scheduler)
			cancel()
		}
	}
}
