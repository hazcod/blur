package client

import (
	"context"
	"errors"
	"sync"
	"time"
)

type exactIndexStore interface {
	IndexPendingExact(context.Context, int) (bool, error)
	ExactIndexPending(context.Context) (bool, error)
}

type captureExactIndexStore interface {
	IndexPendingCaptures(context.Context, int) (bool, error)
	CaptureIndexPending(context.Context) (bool, error)
}

type libraryNameIndexStore interface {
	IndexPendingLibraryNames(context.Context, int) (bool, error)
	LibraryNameIndexPending(context.Context) (bool, error)
}

type meetingTitleIndexStore interface {
	IndexPendingMeetingTitles(context.Context, int) (bool, error)
	MeetingTitleIndexPending(context.Context) (bool, error)
}

type meetingManualIndexStore interface {
	IndexPendingMeetingManualNotes(context.Context, int) (bool, error)
	MeetingManualIndexPending(context.Context) (bool, error)
}

type chronicleErasureMaintenanceStore interface {
	ResumeChronicleErasure(context.Context) (worked, more bool, err error)
}

type noteRetirementSweepStore interface {
	ResumeNoteClaimRetirement(context.Context) (more, changed, incomplete bool, err error)
}

type chronicleAcquisitionMaintenanceStore interface {
	WarmChronicleAcquisition(context.Context) bool
}

// Exact indexing is a local storage service. It runs even when all AI models
// and automatic Library enrichment are disabled.
type exactIndexController struct {
	cancel context.CancelFunc
	done   chan struct{}
	wake   chan struct{}
	once   sync.Once
	mu     sync.RWMutex
	failed bool
	// What the last pass left to do, for the rail's activity line.
	indexing, erasing bool
}

func newExactIndexController(store exactIndexStore, canRead func() bool, onChange func(), onCapturesReady ...func()) *exactIndexController {
	ctx, cancel := context.WithCancel(context.Background())
	c := &exactIndexController{cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1)}
	go func() {
		defer close(c.done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		var nextNoteSweep, nextChronicleWarm time.Time
		chronicleRetryDelay := time.Second
		var noteDirty, noteChanged bool
		var quickNotePasses int
		for {
			if canRead != nil && !canRead() {
				c.mu.Lock()
				c.indexing, c.erasing = false, false
				c.mu.Unlock()
			} else {
				pending, more := false, false
				var err error
				if recaps, ok := store.(chronicleErasureMaintenanceStore); ok {
					pending, more, err = recaps.ResumeChronicleErasure(ctx)
				}
				erasing := err == nil && more
				// Finish a pending privacy operation before ordinary index work.
				// This service exists even when every AI feature is disabled.
				if err == nil && !more {
					if warmer, ok := store.(chronicleAcquisitionMaintenanceStore); ok && !time.Now().Before(nextChronicleWarm) {
						delay := chronicleRetryDelay
						if warmer.WarmChronicleAcquisition(ctx) {
							delay = time.Minute
							chronicleRetryDelay = time.Second
						} else if chronicleRetryDelay < time.Minute {
							chronicleRetryDelay *= 2
							if chronicleRetryDelay > time.Minute {
								chronicleRetryDelay = time.Minute
							}
						}
						nextChronicleWarm = time.Now().Add(delay)
					}
					exactPending, exactErr := store.ExactIndexPending(ctx)
					pending, err = pending || exactPending, exactErr
					if err == nil && exactPending {
						more, err = store.IndexPendingExact(ctx, 32)
					}
					if captures, ok := store.(captureExactIndexStore); ok && ctx.Err() == nil {
						capturePending, captureErr := captures.CaptureIndexPending(ctx)
						captureMore := false
						if captureErr == nil && capturePending {
							captureMore, captureErr = captures.IndexPendingCaptures(ctx, 32)
						}
						pending, more = pending || capturePending, more || captureMore
						err = errors.Join(err, captureErr)
						if capturePending && captureErr == nil && !captureMore && ctx.Err() == nil {
							for _, ready := range onCapturesReady {
								if ready != nil {
									ready()
								}
							}
						}
					}
					if library, ok := store.(libraryNameIndexStore); ok && ctx.Err() == nil {
						libraryPending, libraryErr := library.LibraryNameIndexPending(ctx)
						libraryMore := false
						if libraryErr == nil && libraryPending {
							libraryMore, libraryErr = library.IndexPendingLibraryNames(ctx, 32)
						}
						pending, more = pending || libraryPending, more || libraryMore
						err = errors.Join(err, libraryErr)
					}
					if titles, ok := store.(meetingTitleIndexStore); ok && ctx.Err() == nil {
						titlesPending, titlesErr := titles.MeetingTitleIndexPending(ctx)
						titlesMore := false
						if titlesErr == nil && titlesPending {
							titlesMore, titlesErr = titles.IndexPendingMeetingTitles(ctx, 32)
						}
						pending, more = pending || titlesPending, more || titlesMore
						err = errors.Join(err, titlesErr)
					}
					if manuals, ok := store.(meetingManualIndexStore); ok && ctx.Err() == nil {
						manualPending, manualErr := manuals.MeetingManualIndexPending(ctx)
						manualMore := false
						if manualErr == nil && manualPending {
							manualMore, manualErr = manuals.IndexPendingMeetingManualNotes(ctx, 32)
						}
						pending, more = pending || manualPending, more || manualMore
						err = errors.Join(err, manualErr)
					}
					if notes, ok := store.(noteRetirementSweepStore); ok && ctx.Err() == nil && !time.Now().Before(nextNoteSweep) {
						hasMore, changed, incomplete, sweepErr := notes.ResumeNoteClaimRetirement(ctx)
						pending = pending || changed
						noteDirty = noteDirty || incomplete || sweepErr != nil
						noteChanged = noteChanged || changed
						nextNoteSweep = time.Now().Add(time.Second)
						if !hasMore {
							if noteChanged {
								quickNotePasses = 0
							}
							if !noteDirty || quickNotePasses >= 6 {
								nextNoteSweep = time.Now().Add(10 * time.Minute)
								quickNotePasses = 0
							} else {
								quickNotePasses++
							}
							noteDirty, noteChanged = false, false
						}
						err = errors.Join(err, sweepErr)
					}
				}
				if ctx.Err() != nil {
					return
				}
				c.mu.Lock()
				changed := c.failed != (err != nil)
				c.failed = err != nil
				c.erasing, c.indexing = erasing, err == nil && more && !erasing
				c.mu.Unlock()
				if onChange != nil && (changed || err == nil && pending) {
					onChange()
				}
				if err == nil && more {
					continue
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-c.wake:
			}
		}
	}()
	return c
}

func (c *exactIndexController) Wake() {
	if c == nil {
		return
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}
func (c *exactIndexController) Close() {
	if c == nil {
		return
	}
	c.once.Do(func() { c.cancel(); <-c.done })
}

// Activity reports what the last pass left to do. It reads no storage.
func (c *exactIndexController) Activity() (indexing, erasing, failed bool) {
	if c == nil {
		return false, false, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.indexing, c.erasing, c.failed
}

func (c *Client) indexActivity() (indexing, erasing, failed bool) {
	if c == nil {
		return false, false, false
	}
	return c.exactIndex.Activity()
}

type exactCoverageReader interface {
	ExactIndexPending(context.Context) (bool, error)
}

func (c *Client) ExactIndexPending(ctx context.Context) (bool, error) {
	if c == nil || c.data == nil || ctx == nil {
		return false, ErrNotConfigured
	}
	if reader, ok := c.data.(exactCoverageReader); ok {
		pending, err := reader.ExactIndexPending(ctx)
		if err != nil {
			return false, err
		}
		if captures, ok := c.data.(captureExactIndexStore); ok {
			capturePending, err := captures.CaptureIndexPending(ctx)
			if err != nil {
				return false, err
			}
			pending = pending || capturePending
		}
		if library, ok := c.data.(libraryNameIndexStore); ok {
			libraryPending, err := library.LibraryNameIndexPending(ctx)
			if err != nil {
				return false, err
			}
			pending = pending || libraryPending
		}
		if titles, ok := c.data.(meetingTitleIndexStore); ok {
			titlesPending, err := titles.MeetingTitleIndexPending(ctx)
			if err != nil {
				return false, err
			}
			pending = pending || titlesPending
		}
		if manuals, ok := c.data.(meetingManualIndexStore); ok {
			manualPending, err := manuals.MeetingManualIndexPending(ctx)
			return pending || manualPending, err
		}
		return pending, nil
	}
	return false, nil
}

const pendingExactIndexCopy = "Some saved content was still being indexed when this search ran. Search again shortly for full coverage."

func (c *exactIndexController) Failed() bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.failed
}
