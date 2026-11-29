package client

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
)

type chronicleCaptureReader interface {
	CaptureIndexPending(context.Context) (bool, error)
	ListCaptureSourceIDs(context.Context, string, int64, int) ([]string, bool, error)
	GetSourceEvidenceWithCaptureTime(context.Context, string) (capture.Evidence, time.Time, bool, error)
}
type chronicleCaptureJob struct {
	edition   string
	captureID string
	at        time.Time
	after     int64
	reader    chronicleCaptureReader
	// Busy retries may refresh the evidence, but cannot adopt a new epoch.
	retrying        bool
	retryGeneration *chronicle.GenerationReceipt
	acquired        *chronicle.GenerationReceipt
	protected       bool
	firstSource     string
}

// AddCapture queues only bounded source-free publication metadata. Both new
// editions and unchanged-source revisits retain the supplied real capture clock.
// Index readiness wakes the existing joined feed worker; it creates no goroutine.
func (f *chronicleFeed) AddCapture(summary capture.CaptureSummary, _ bool, sources any) {
	f.addCapture(summary, sources, nil, "", false)
}

// AddCaptureAcquired retains the fence from before a native document read.
// Unverified documents stay searchable and mark recap coverage limited.
func (f *chronicleFeed) AddCaptureAcquired(summary capture.CaptureSummary, origin *chronicle.AcquisitionReceipt, firstSource string, sources any) {
	f.addCapture(summary, sources, origin, firstSource, true)
}

func (f *chronicleFeed) addCapture(summary capture.CaptureSummary, sources any, origin *chronicle.AcquisitionReceipt, firstSource string, requireOrigin bool) {
	if f == nil || summary.Validate() != nil {
		return
	}
	reader, ok := sources.(chronicleCaptureReader)
	if !ok {
		return
	}
	at := summary.Header().CapturedAt().UTC()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.worker == nil || f.ctx.Err() != nil {
		return
	}
	var acquired *chronicle.GenerationReceipt
	protected := false
	if requireOrigin {
		start := at.Truncate(time.Hour)
		_, publicationAware := sources.(interface {
			ListCaptureSourceIDsForPublication(context.Context, string, string, int64, int) ([]string, bool, error)
		})
		if !publicationAware || !validRecapSourceID(firstSource) || origin == nil || origin.Generation.HourID != "hour:"+start.Format("20060102T15Z") || origin.NotBefore.IsZero() || at.Before(origin.NotBefore) || !origin.NotBefore.UTC().Truncate(time.Hour).Equal(start) {
			f.markLimitedLocked(at)
			return
		}
		copy := origin.Generation
		acquired = &copy
		protected = origin.ExplicitGlobal != 0 || origin.ExplicitHour != 0
	}
	for _, job := range f.captures {
		if job.captureID == summary.Header().CaptureID() {
			return
		}
	}
	if len(f.captures) >= maxChronicleFeedQueue {
		f.markLimitedLocked(at)
		slog.Debug("chronicle capture skipped", "result", "bounded_queue_full")
		return
	}
	f.captures = append(f.captures, chronicleCaptureJob{edition: summary.ContentID(), captureID: summary.Header().CaptureID(), at: at, after: -1, reader: reader, acquired: acquired, protected: protected, firstSource: firstSource})
	f.wakeCapturesLocked()
}

func (f *chronicleFeed) WakeCaptures() {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ctx.Err() == nil {
		f.wakeCapturesLocked()
	}
}
func (f *chronicleFeed) wakeCapturesLocked() {
	select {
	case f.captureWake <- struct{}{}:
	default:
	}
}
func (f *chronicleFeed) cancelCapturesLocked() {
	f.generation++
	if f.captureReadCancel != nil {
		f.captureReadCancel()
		f.captureReadCancel = nil
	}
	clear(f.captures)
	f.captures = nil
}
func (f *chronicleFeed) markLimitedLocked(at time.Time) {
	start := at.UTC().Truncate(time.Hour)
	if f.limitedStart.IsZero() || start.Before(f.limitedStart) {
		f.limitedStart = start
	}
	if end := start.Add(time.Hour); end.After(f.limitedEnd) {
		f.limitedEnd = end
	}
	if f.current != nil && !at.Before(f.current.Start) && at.Before(f.current.End) {
		f.current.SourceLimitReached = true
	}
}

func (f *chronicleFeed) capturePendingForHourLocked(start, end time.Time) bool {
	for _, job := range f.captures {
		if !job.at.Before(start) && job.at.Before(end) {
			return true
		}
	}
	return false
}

// AddSourceEvidence projects a real immutable source before retaining it. A
// large part contributes labelled head/tail context, never an invented sourceID.
func (f *chronicleFeed) AddSourceEvidence(source capture.Evidence, at time.Time) {
	if f == nil || at.IsZero() {
		return
	}
	e, err := chronicle.NewSourceEvidence(source, at.UTC(), uint8(min(9, 1+len(source.Text())/128)))
	if err != nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.worker == nil || f.ctx.Err() != nil {
		return
	}
	select {
	case f.queue <- capturedEvidence{evidence: e, at: at.UTC(), generation: f.generation}:
	default:
		f.markLimitedLocked(at)
	}
}

func (f *chronicleFeed) processCapture() {
	f.mu.Lock()
	if len(f.captures) == 0 || f.worker == nil || f.ctx.Err() != nil {
		f.mu.Unlock()
		return
	}
	job, generation := f.captures[0], f.generation
	ctx, cancel := context.WithTimeout(f.ctx, 8*time.Second)
	f.captureReadCancel = cancel
	f.mu.Unlock()
	defer cancel()
	pending, err := job.reader.CaptureIndexPending(ctx)
	if err == nil && !pending && (job.retrying || !time.Now().UTC().Before(job.at.Truncate(time.Hour).Add(time.Hour))) {
		f.recoverCaptureHour(ctx, job, generation)
		return
	}
	var ids []string
	var more, found bool
	var source capture.Evidence
	if err == nil && !pending {
		if job.acquired != nil {
			if bound, ok := job.reader.(interface {
				ListCaptureSourceIDsForPublication(context.Context, string, string, int64, int) ([]string, bool, error)
			}); ok {
				ids, more, err = bound.ListCaptureSourceIDsForPublication(ctx, job.edition, job.firstSource, job.after, 1)
			} else {
				err = chronicle.ErrGenerationSuperseded
			}
		} else {
			ids, more, err = job.reader.ListCaptureSourceIDs(ctx, job.edition, job.after, 1)
		}
		if err == nil && len(ids) == 1 {
			source, _, found, err = job.reader.GetSourceEvidenceWithCaptureTime(ctx, ids[0])
		}
	}
	var projected chronicle.Evidence
	if err == nil && found {
		projected, err = chronicle.NewSourceEvidence(source, job.at, uint8(min(9, 1+len(source.Text())/128)))
		if err == nil && (len(ids) != 1 || source.SourceID() != ids[0]) {
			err = chronicle.ErrInvalid
		}
	}
	f.mu.Lock()
	if f.generation != generation || f.ctx.Err() != nil {
		f.mu.Unlock()
		return
	}
	f.captureReadCancel = nil
	if pending && err == nil {
		f.mu.Unlock()
		return
	} // durable index callback will wake us
	if err != nil || !found || len(ids) != 1 {
		f.markLimitedLocked(job.at)
		f.captures[0] = chronicleCaptureJob{}
		f.captures = f.captures[1:]
		f.wakeCapturesLocked()
		f.mu.Unlock()
		slog.Debug("chronicle capture skipped", "result", "source_unavailable")
		return
	}
	if more && job.after+2 < chronicle.MaxEvidence {
		f.captures[0].after++
	} else {
		if more {
			f.markLimitedLocked(job.at)
		}
		f.captures[0] = chronicleCaptureJob{}
		f.captures = f.captures[1:]
	}
	f.wakeCapturesLocked()
	f.mu.Unlock()
	f.accept(capturedEvidence{evidence: projected, at: job.at, generation: generation, acquired: job.acquired, protected: job.protected})
}

func (f *chronicleFeed) recoverCaptureHour(ctx context.Context, job chronicleCaptureJob, generation uint64) {
	// Only jobs already queued before this read began can inherit its fence.
	// The feed worker is the sole consumer; cancellation or replacement bumps
	// generation before changing the queue.
	f.mu.Lock()
	if f.generation != generation || f.ctx.Err() != nil || len(f.captures) == 0 || !sameCaptureJob(f.captures[0], job) {
		f.mu.Unlock()
		return
	}
	queuedBeforeRead := len(f.captures)
	f.mu.Unlock()
	reader, ok := job.reader.(interface {
		CaptureHourEvidence(context.Context, time.Time) (chronicle.Hour, error)
	})
	var hour chronicle.Hour
	var err error
	if ok {
		hour, err = reader.CaptureHourEvidence(ctx, job.at.Truncate(time.Hour))
	}
	if err == nil && job.acquired != nil {
		if bound, ok := job.reader.(interface {
			ListCaptureSourceIDsForPublication(context.Context, string, string, int64, int) ([]string, bool, error)
		}); ok {
			ids, _, checkErr := bound.ListCaptureSourceIDsForPublication(ctx, job.edition, job.firstSource, -1, 1)
			if checkErr != nil {
				err = checkErr
			} else if len(ids) != 1 || ids[0] != job.firstSource {
				err = chronicle.ErrGenerationSuperseded
			}
		} else {
			err = chronicle.ErrGenerationSuperseded
		}
	}
	if (err == nil || errors.Is(err, chronicle.ErrEvidenceChanged)) && ((job.retrying && !sameChronicleGeneration(job.retryGeneration, hour.Generation)) || (job.acquired != nil && !sameChronicleGeneration(job.acquired, hour.Generation))) {
		err = chronicle.ErrGenerationSuperseded
	}
	f.mu.Lock()
	if f.generation != generation || f.ctx.Err() != nil || len(f.captures) == 0 || !sameCaptureJob(f.captures[0], job) {
		f.mu.Unlock()
		return
	}
	start := job.at.UTC().Truncate(time.Hour)
	if (err == nil || errors.Is(err, chronicle.ErrEvidenceChanged)) && ok && !job.retrying && hour.Generation != nil &&
		hour.Start.Equal(start) && hour.End.Equal(start.Add(time.Hour)) && hour.Generation.HourID == "hour:"+start.Format("20060102T15Z") {
		for i := 1; i < min(queuedBeforeRead, len(f.captures)); i++ {
			sibling := &f.captures[i]
			if !sibling.retrying && sibling.at.UTC().Truncate(time.Hour).Equal(start) {
				receipt := *hour.Generation
				sibling.retrying = true
				sibling.retryGeneration = &receipt
			}
		}
	}
	worker := f.worker
	f.mu.Unlock()
	if err == nil && ok && worker != nil && len(hour.Evidence) > 0 {
		err = worker.Schedule(ctx, hour)
	}
	if (errors.Is(err, chronicle.ErrWorkerDuplicate) || errors.Is(err, chronicle.ErrWorkerBusy) || errors.Is(err, chronicle.ErrEvidenceChanged)) && hour.Generation == nil {
		// Schedule can obtain a receipt itself, but that receipt is not
		// available to bind a later retry to the evidence acquisition.
		err = chronicle.ErrGenerationSuperseded
	}
	f.mu.Lock()
	if f.generation != generation || f.ctx.Err() != nil || len(f.captures) == 0 || !sameCaptureJob(f.captures[0], job) {
		f.mu.Unlock()
		return
	}
	if errors.Is(err, chronicle.ErrWorkerDuplicate) || errors.Is(err, chronicle.ErrWorkerBusy) || errors.Is(err, chronicle.ErrEvidenceChanged) {
		// Keep the original fence even if a later retry sees more indexed
		// sources. A changed fence cannot authorize this old capture job.
		if !job.retrying {
			f.captures[0].retrying = true
			if hour.Generation != nil {
				receipt := *hour.Generation
				f.captures[0].retryGeneration = &receipt
			}
		}
		// Let other queued captures make progress under sustained scan churn.
		if errors.Is(err, chronicle.ErrEvidenceChanged) && len(f.captures) > 1 {
			retrying := f.captures[0]
			copy(f.captures, f.captures[1:])
			f.captures[len(f.captures)-1] = retrying
		}
		f.mu.Unlock()
		timer := time.NewTimer(250 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
			f.WakeCaptures()
		}
		return
	}
	f.captureReadCancel = nil
	f.captures[0] = chronicleCaptureJob{}
	f.captures = f.captures[1:]
	if err != nil || !ok {
		f.markLimitedLocked(job.at)
	}
	f.wakeCapturesLocked()
	f.mu.Unlock()
	if err != nil || !ok {
		slog.Debug("closed chronicle capture skipped", "result", "source_unavailable")
	}
}

func sameCaptureJob(a, b chronicleCaptureJob) bool {
	return a.edition == b.edition && a.captureID == b.captureID && a.at.Equal(b.at) && a.after == b.after
}

func sameChronicleGeneration(a, b *chronicle.GenerationReceipt) bool {
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}
