package client

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/hazcod/blur/internal/model"

	"github.com/hazcod/blur/internal/notes"
)

const maxNoteProcessingJobs = 8 // Includes the one actual in-flight extractor.
const maxCompletedNoteJobs = 256
const maxFailedNoteJobs = 256 // Fallback if retry hints cannot be persisted.

type NoteProcessingStatus struct {
	State     string
	ErrorCode string
	Pending   int
}

type noteProcessingKey struct {
	sourceID, receiptID                  string
	day                                  string
	memoryEpoch, policyEpoch, generation uint64
}
type noteProcessingJob struct {
	key                noteProcessingKey
	service            *notes.Service
	at                 time.Time
	start              time.Time
	end                time.Time
	durable            bool
	failureRun         string
	capacityGeneration uint64
}

type durableNoteWorkRepository interface {
	PendingNoteWork(context.Context, string, int) (notes.PendingWorkPage, error)
	AcknowledgeNoteWork(context.Context, notes.PendingWork) error
}
type durableNoteFailureRepository interface {
	MarkNoteWorkFailed(context.Context, notes.PendingWork, string, uint64) (bool, error)
	PendingNoteWorkEligible(context.Context, string, int, string, uint64) (notes.PendingWorkPage, error)
	RetryNoteWork(context.Context, string, string) (notes.PendingWork, bool, error)
}
type noteProcessingWorker struct {
	client             *Client
	ctx                context.Context
	cancel             context.CancelFunc
	done, wake         chan struct{}
	mu                 sync.Mutex
	jobs               []noteProcessingJob
	active             *noteProcessingJob
	activeCancel       context.CancelFunc
	completed          map[noteProcessingKey]bool
	failed             map[noteProcessingKey]bool
	capacity           map[noteProcessingKey]bool
	failedLimit        bool
	failureRun         string
	capacityGeneration uint64
	capacityFailed     bool
	order              []noteProcessingKey
	scanAfter          string
	scanWrapped        bool
	status             NoteProcessingStatus
	work               noteWorkTelemetry
}

func (c *Client) NoteProcessingChanges() <-chan struct{} {
	if c == nil {
		return nil
	}
	return c.noteProcessingChanges
}
func (c *Client) NoteProcessingStatus() NoteProcessingStatus {
	if c == nil {
		return NoteProcessingStatus{State: "idle"}
	}
	c.noteProcessingMu.Lock()
	w := c.noteProcessing
	pending := c.noteWorkPending
	c.noteProcessingMu.Unlock()
	status := NoteProcessingStatus{State: "idle"}
	if w != nil {
		w.mu.Lock()
		status = w.status
		status.Pending = len(w.jobs)
		if w.active != nil {
			status.Pending++
		}
		w.mu.Unlock()
	}
	// Retained work is only being prepared if something can process it now.
	if pending && status.Pending == 0 && status.State != "unavailable" && c.noteProcessingPossible() {
		status.State, status.Pending = "queued", 1
	}
	c.suggestionRecoveryMu.Lock()
	if c.suggestionRecoveryRunning {
		status.Pending += len(c.suggestionRecoveryPending)
		if c.suggestionRecoveryActive {
			status.State = "processing"
			status.ErrorCode = ""
			status.Pending++
		} else if status.State != "processing" {
			status.State = "queued"
			status.ErrorCode = ""
		}
	} else if len(c.suggestionRecoveryErrors) > 0 && status.State != "processing" && status.State != "queued" {
		status.State, status.ErrorCode = "unavailable", "suggestions_unavailable"
	}
	c.suggestionRecoveryMu.Unlock()
	return status
}
func noteProcessingEnabled(settings LocalAISettings) bool {
	return settings.Enabled && (!isRemoteCompletionProvider(effectiveProvider(settings)) || settings.RemoteNotesEnabled)
}
func noteProcessingAvailable(settings LocalAISettings, repair bool, service *notes.Service) bool {
	return noteProcessingEnabled(settings) && !repair && service != nil && service.AIConfigured()
}
func (c *Client) noteProcessingPossible() bool {
	if c.localAI == nil {
		return false
	}
	c.localAI.mu.RLock()
	defer c.localAI.mu.RUnlock()
	return noteProcessingAvailable(c.localAI.settings, c.localAI.needsRepair, c.localAI.service)
}
func (c *Client) noteProcessingChanged() {
	select {
	case c.noteProcessingChanges <- struct{}{}:
	default:
	}
}

// Caller holds aiPolicyMu. Only the selected service's configured extractor is
// used, with the same independent consent required for any remote note payload.
func (c *Client) noteProcessingAllowed(service *notes.Service) bool {
	if c.localAI == nil || service == nil {
		return false
	}
	c.localAI.mu.RLock()
	settings, selected, repair := c.localAI.settings, c.localAI.service, c.localAI.needsRepair
	c.localAI.mu.RUnlock()
	if !settings.Enabled || repair || selected != service || !service.AIConfigured() {
		return false
	}
	return !isRemoteCompletionProvider(effectiveProvider(settings)) || settings.RemoteNotesEnabled
}

// Queue identifiers only, never raw note text. Deterministic suggestions are
// saved with the receipt; the rest of the note can still contain implicit work.
func (c *Client) queueNoteProcessing(ctx context.Context, result notes.Result, epoch uint64) notes.ProcessingState {
	if result.Processing != notes.ProcessingDeterministic {
		return result.Processing
	}
	if c.noteWorkStartupBlocked.Load() {
		if result.DurableWork {
			return notes.ProcessingQueued
		}
		return notes.ProcessingSuggestionsUnavailable
	}
	service, ok := c.notes.(*notes.Service)
	if !ok {
		return result.Processing
	}
	c.aiPolicyMu.RLock()
	defer c.aiPolicyMu.RUnlock()
	if !c.noteProcessingAllowed(service) {
		return result.Processing
	}
	if ctx.Err() != nil || !c.MemoryReadCurrent(epoch) {
		return notes.ProcessingSuggestionsUnavailable
	}
	c.lifeMu.Lock()
	if c.lifeClosed {
		c.lifeMu.Unlock()
		return notes.ProcessingSuggestionsUnavailable
	}
	c.noteProcessingMu.Lock()
	w := c.noteProcessing
	if w == nil {
		life, cancel := context.WithCancel(c.lifeCtx)
		w = &noteProcessingWorker{client: c, ctx: life, cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1), completed: make(map[noteProcessingKey]bool), failed: make(map[noteProcessingKey]bool), status: NoteProcessingStatus{State: "idle"}}
		c.noteProcessing = w
		go w.run()
	}
	c.noteProcessingMu.Unlock()
	c.lifeMu.Unlock()
	job := noteProcessingJob{key: noteProcessingKey{sourceID: result.SourceID, day: result.SaveDay, memoryEpoch: epoch, policyEpoch: c.aiPolicyEpoch}, service: service, at: result.CreatedAt, start: result.SaveStart, end: result.SaveEnd, durable: result.DurableWork}
	state := notes.ProcessingSuggestionsUnavailable
	changed := false
	if err := c.CommitDerivedMemory(epoch, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if job.durable {
			if repo, ok := c.data.(durableNoteFailureRepository); ok {
				item, found, err := repo.RetryNoteWork(ctx, job.key.sourceID, job.key.day)
				if err != nil {
					return err
				}
				if !found {
					state = result.Processing
					return nil
				}
				job.at, job.start, job.end, job.key.generation, job.key.receiptID = item.At, item.Start, item.End, item.Generation, item.ReceiptID
			}
		}
		state, changed = w.enqueue(job, result.Processing, false)
		return nil
	}); err != nil {
		return notes.ProcessingSuggestionsUnavailable
	}
	if job.durable && state == notes.ProcessingSuggestionsUnavailable {
		// The bounded hot queue is full; the encrypted receipt remains queued.
		state = notes.ProcessingQueued
		w.mu.Lock()
		w.status = NoteProcessingStatus{State: "queued"}
		if w.active != nil {
			w.status.State = "processing"
		}
		w.mu.Unlock()
		changed = true
	}
	if changed {
		c.noteProcessingChanged()
	}
	if state == notes.ProcessingQueued || job.durable {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	return state
}

func (w *noteProcessingWorker) enqueue(job noteProcessingJob, receiptState notes.ProcessingState, fromScan bool) (notes.ProcessingState, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ctx.Err() != nil {
		return notes.ProcessingSuggestionsUnavailable, false
	}
	w.retireNoteFailuresLocked(job.key)
	if len(w.failed) < maxFailedNoteJobs {
		w.failedLimit = false
	}
	if w.completed[job.key] {
		return receiptState, false
	}
	for key := range w.completed {
		if sameNoteWork(key, job.key) && key.receiptID == job.key.receiptID && key.generation > job.key.generation {
			return receiptState, false
		}
	}
	if w.active != nil && w.active.key == job.key {
		return notes.ProcessingQueued, false
	}
	if w.active != nil && sameNoteWork(w.active.key, job.key) && w.active.key.receiptID == job.key.receiptID && w.active.key.generation > job.key.generation {
		return notes.ProcessingQueued, false
	}
	for i, queued := range w.jobs {
		if queued.key == job.key {
			return notes.ProcessingQueued, false
		}
		if sameNoteWork(queued.key, job.key) && queued.key.receiptID == job.key.receiptID {
			if queued.key.generation < job.key.generation {
				w.jobs[i] = job
				return notes.ProcessingQueued, true
			}
			return notes.ProcessingQueued, false
		}
	}
	count := len(w.jobs)
	if w.active != nil {
		count++
	}
	// Keep the slot released between jobs available to older persisted work.
	if job.durable && !fromScan && w.active == nil && count >= maxNoteProcessingJobs-1 {
		return notes.ProcessingQueued, false
	}
	if count >= maxNoteProcessingJobs {
		if job.durable {
			// Accepted work stays encrypted until a hot slot is free.
			return notes.ProcessingQueued, false
		}
		w.status = NoteProcessingStatus{State: "unavailable", ErrorCode: "queue_full"}
		w.work.lastErrorCode, w.work.lastErrorAt = "queue_full", time.Now().UTC()
		return notes.ProcessingSuggestionsUnavailable, true
	}
	w.jobs = append(w.jobs, job)
	w.status = NoteProcessingStatus{State: "queued"}
	if w.active != nil {
		w.status.State = "processing"
	}
	return notes.ProcessingQueued, true
}

func sameNoteWork(a, b noteProcessingKey) bool {
	return a.sourceID == b.sourceID && a.day == b.day && a.memoryEpoch == b.memoryEpoch && a.policyEpoch == b.policyEpoch
}

func (w *noteProcessingWorker) retireNoteFailuresLocked(current noteProcessingKey) {
	for key := range w.failed {
		if sameNoteWork(key, current) && key.receiptID == current.receiptID && key.generation <= current.generation {
			delete(w.failed, key)
			delete(w.capacity, key)
		}
	}
	if len(w.failed) < maxFailedNoteJobs {
		w.failedLimit = false
	}
}

func (c *Client) invalidateNoteProcessing() {
	c.noteProcessingMu.Lock()
	w := c.noteProcessing
	c.noteWorkPresenceSeq++
	c.noteWorkPending = false
	c.noteProcessingMu.Unlock()
	if w == nil {
		c.noteProcessingChanged()
		return
	}
	w.mu.Lock()
	w.jobs = nil
	w.work.deferred = false
	clear(w.completed)
	clear(w.failed)
	clear(w.capacity)
	w.failedLimit = false
	w.failureRun = ""
	w.capacityGeneration = 0
	w.capacityFailed = false
	w.order = nil
	w.scanAfter = ""
	w.scanWrapped = false
	cancel := w.activeCancel
	w.status = NoteProcessingStatus{State: "idle"}
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.noteProcessingChanged()
}

// A task review can free projection capacity. Retry only work deferred for
// that reason; provider errors are not retried on unrelated user actions.
func (c *Client) retryCapacityNoteWork() {
	if c == nil {
		return
	}
	c.noteProcessingMu.Lock()
	w := c.noteProcessing
	c.noteProcessingMu.Unlock()
	if w == nil {
		return
	}
	w.mu.Lock()
	changed := len(w.capacity) > 0 || w.capacityFailed || w.active != nil && w.active.durable
	for key := range w.capacity {
		delete(w.failed, key)
	}
	clear(w.capacity)
	if w.failureRun != "" {
		w.capacityGeneration++
		if w.capacityGeneration == 0 {
			w.failureRun = ""
		}
	}
	w.capacityFailed = false
	if len(w.failed) < maxFailedNoteJobs {
		w.failedLimit = false
	}
	w.mu.Unlock()
	if changed {
		c.resumeNoteProcessing()
	}
}

// Caller holds w.mu. A fresh random identity makes prior runs' failure hints
// eligible again without a store-wide reset or an unbounded in-memory set.
func (w *noteProcessingWorker) failureScopeLocked() (string, uint64) {
	if w.failureRun == "" {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return "", 0
		}
		w.failureRun = hex.EncodeToString(id[:])
		w.capacityGeneration = 1
	}
	return w.failureRun, w.capacityGeneration
}

// refreshNoteWorkPresence keeps the UI's content-free pending indicator
// current even when model consent is off. It never starts model work.
func (c *Client) refreshNoteWorkPresence() {
	if c == nil || c.noteWorkStartupBlocked.Load() {
		return
	}
	repo, ok := c.data.(durableNoteWorkRepository)
	if !ok {
		return
	}
	c.noteProcessingMu.Lock()
	c.noteWorkPresenceSeq++
	seq := c.noteWorkPresenceSeq
	if c.noteWorkPresenceRunning {
		c.noteWorkPresenceDirty = true
		c.noteProcessingMu.Unlock()
		return
	}
	c.noteWorkPresenceRunning = true
	c.noteProcessingMu.Unlock()
	ctx, done, err := c.beginOperation(context.Background(), shortOperationTimeout)
	if err != nil {
		c.noteProcessingMu.Lock()
		c.noteWorkPresenceRunning, c.noteWorkPresenceDirty = false, false
		c.noteProcessingMu.Unlock()
		return
	}
	go func() {
		defer done()
		for {
			var err error
			pending, after := false, ""
			for pages := 0; pages < 64; pages++ {
				var page notes.PendingWorkPage
				page, err = repo.PendingNoteWork(ctx, after, 8)
				if err != nil {
					break
				}
				if len(page.Items) > 0 {
					pending = true
					break
				}
				if page.Next == "" {
					break
				}
				if page.Next == after {
					err = errors.New("note work cursor did not advance")
					break
				}
				after = page.Next
				// If more than the bounded scan remains, do not claim the queue
				// is empty until a later refresh can establish that.
				if pages == 63 {
					pending = true
				}
			}
			c.noteProcessingMu.Lock()
			changed := err == nil && c.noteWorkPresenceSeq == seq && c.noteWorkPending != pending
			if err == nil && c.noteWorkPresenceSeq == seq {
				c.noteWorkPending = pending
			}
			retry := c.noteWorkPresenceDirty && ctx.Err() == nil
			if retry {
				c.noteWorkPresenceDirty = false
				seq = c.noteWorkPresenceSeq
			} else {
				c.noteWorkPresenceRunning, c.noteWorkPresenceDirty = false, false
			}
			c.noteProcessingMu.Unlock()
			if changed {
				c.noteProcessingChanged()
			}
			if !retry {
				return
			}
		}
	}()
}
func (c *Client) closeNoteProcessing() {
	c.noteProcessingMu.Lock()
	w := c.noteProcessing
	c.noteProcessingMu.Unlock()
	if w == nil {
		return
	}
	w.cancel()
	c.invalidateNoteProcessing()
	<-w.done // Keep the actual extractor slot owned until its call has exited.
}

// resumeNoteProcessing wakes accepted encrypted work only when the current
// model configuration still permits note interpretation.
func (c *Client) resumeNoteProcessing() {
	if c == nil || c.noteWorkStartupBlocked.Load() {
		return
	}
	c.refreshNoteWorkPresence()
	if _, ok := c.data.(durableNoteWorkRepository); !ok {
		return
	}
	service, ok := c.notes.(*notes.Service)
	if !ok {
		return
	}
	c.aiPolicyMu.RLock()
	if !c.noteProcessingAllowed(service) {
		c.aiPolicyMu.RUnlock()
		return
	}
	c.lifeMu.Lock()
	if c.lifeClosed {
		c.lifeMu.Unlock()
		c.aiPolicyMu.RUnlock()
		return
	}
	c.noteProcessingMu.Lock()
	w := c.noteProcessing
	if w == nil {
		life, cancel := context.WithCancel(c.lifeCtx)
		w = &noteProcessingWorker{client: c, ctx: life, cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1), completed: make(map[noteProcessingKey]bool), failed: make(map[noteProcessingKey]bool), status: NoteProcessingStatus{State: "idle"}}
		c.noteProcessing = w
		go w.run()
	}
	c.noteProcessingMu.Unlock()
	c.lifeMu.Unlock()
	c.aiPolicyMu.RUnlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// fillDurable admits one pending receipt to the hot queue. Bounded scans skip
// jobs that already failed this session, so one failure cannot starve others.
func (w *noteProcessingWorker) fillDurable() bool {
	c := w.client
	if c.noteWorkStartupBlocked.Load() {
		return false
	}
	repo, ok := c.data.(durableNoteWorkRepository)
	if !ok || w.ctx.Err() != nil {
		return false
	}
	service, ok := c.notes.(*notes.Service)
	if !ok {
		return false
	}
	c.aiPolicyMu.RLock()
	allowed := c.noteProcessingAllowed(service)
	policy := c.aiPolicyEpoch
	epoch, stable := c.BeginMemoryRead()
	c.aiPolicyMu.RUnlock()
	if !allowed || !stable {
		return false
	}
	w.mu.Lock()
	if len(w.jobs) >= maxNoteProcessingJobs {
		w.mu.Unlock()
		return false
	}
	after := w.scanAfter
	wrapped := w.scanWrapped
	limited := w.failedLimit
	run, generation := w.failureScopeLocked()
	w.mu.Unlock()
	if limited {
		return false
	}
	for pages := 0; pages < 64; pages++ {
		ctx, cancel := context.WithTimeout(w.ctx, shortOperationTimeout)
		var page notes.PendingWorkPage
		var err error
		if failureRepo, ok := c.data.(durableNoteFailureRepository); ok && run != "" {
			page, err = failureRepo.PendingNoteWorkEligible(ctx, after, 1, run, generation)
		} else {
			page, err = repo.PendingNoteWork(ctx, after, 1)
		}
		cancel()
		if err != nil {
			if w.ctx.Err() == nil {
				w.mu.Lock()
				w.status = NoteProcessingStatus{State: "unavailable", ErrorCode: "suggestions_unavailable"}
				w.work.lastErrorCode, w.work.lastErrorAt = "suggestions_unavailable", time.Now().UTC()
				w.mu.Unlock()
				c.noteProcessingChanged()
			}
			return false
		}
		for _, item := range page.Items {
			key := noteProcessingKey{sourceID: item.SourceID, day: item.Date, memoryEpoch: epoch, policyEpoch: policy, generation: item.Generation, receiptID: item.ReceiptID}
			w.mu.Lock()
			failed, completed := w.failed[key], w.completed[key]
			w.mu.Unlock()
			if failed {
				continue
			}
			if completed {
				if err := w.ackDurable(repo, item, key); err != nil {
					if w.ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, ErrMemoryChanging) {
						w.mu.Lock()
						w.status = NoteProcessingStatus{State: "unavailable", ErrorCode: "suggestions_unavailable"}
						w.work.lastErrorCode, w.work.lastErrorAt = "suggestions_unavailable", time.Now().UTC()
						w.mu.Unlock()
						c.noteProcessingChanged()
					}
					return false
				}
				continue
			}
			job := noteProcessingJob{key: key, service: service, at: item.At, start: item.Start, end: item.End, durable: true}
			changed := false
			c.aiPolicyMu.RLock()
			if c.aiPolicyEpoch == policy && c.noteProcessingAllowed(service) {
				_ = c.CommitDerivedMemory(epoch, func() error { _, changed = w.enqueue(job, notes.ProcessingDeterministic, true); return nil })
			}
			c.aiPolicyMu.RUnlock()
			if changed {
				w.mu.Lock()
				w.scanAfter = page.Next
				w.scanWrapped = false
				w.mu.Unlock()
				c.noteProcessingChanged()
				return true
			}
		}
		if page.Next == "" {
			if after != "" && !wrapped {
				after, wrapped = "", true
				continue
			}
			w.mu.Lock()
			w.scanAfter = ""
			w.scanWrapped = false
			w.mu.Unlock()
			return false
		}
		after = page.Next
	}
	w.mu.Lock()
	w.scanAfter = after
	w.scanWrapped = wrapped
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
	return false
}

func (w *noteProcessingWorker) ackDurable(repo durableNoteWorkRepository, item notes.PendingWork, key noteProcessingKey) error {
	c := w.client
	ctx, cancel := context.WithTimeout(w.ctx, shortOperationTimeout)
	defer cancel()
	c.aiPolicyMu.RLock()
	defer c.aiPolicyMu.RUnlock()
	service, ok := c.notes.(*notes.Service)
	if !ok || c.aiPolicyEpoch != key.policyEpoch || !c.noteProcessingAllowed(service) {
		return context.Canceled
	}
	return c.CommitDerivedMemory(key.memoryEpoch, func() error { return repo.AcknowledgeNoteWork(ctx, item) })
}

func (w *noteProcessingWorker) run() {
	defer close(w.done)
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-w.wake:
		}
		for {
			w.mu.Lock()
			if w.ctx.Err() != nil {
				w.mu.Unlock()
				break
			}
			if len(w.jobs) == 0 {
				w.mu.Unlock()
				if w.fillDurable() {
					continue
				}
				break
			}
			job := w.jobs[0]
			w.jobs = w.jobs[1:]
			job.failureRun, job.capacityGeneration = w.failureScopeLocked()
			w.active = &job
			w.work.deferred = false
			w.status = NoteProcessingStatus{State: "processing"}
			w.mu.Unlock()
			w.client.noteProcessingChanged()
			w.process(job)
			w.fillDurable()
		}
	}
}

func (w *noteProcessingWorker) process(job noteProcessingJob) {
	c := w.client
	ctx, done, err := c.beginOperation(w.ctx, noteOperationTimeout)
	if err != nil {
		w.finish(job, "", false, false, false)
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	c.aiPolicyMu.RLock()
	valid := c.aiPolicyEpoch == job.key.policyEpoch && c.noteProcessingAllowed(job.service)
	var id uint64
	if valid {
		id, valid = c.registerAskEpoch(cancel, &job.key.memoryEpoch)
	}
	c.aiPolicyMu.RUnlock()
	if !valid {
		cancel()
		done()
		w.finish(job, "", false, false, false)
		return
	}
	w.mu.Lock()
	w.activeCancel = cancel
	w.mu.Unlock()
	ctx = model.WithBackgroundInferenceGroup(ctx, "notes")
	guard := func(write func() error) error {
		c.aiPolicyMu.RLock()
		defer c.aiPolicyMu.RUnlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if c.aiPolicyEpoch != job.key.policyEpoch || !c.noteProcessingAllowed(job.service) {
			return context.Canceled
		}
		return c.CommitDerivedMemory(job.key.memoryEpoch, write)
	}
	var result notes.Result
	if job.key.day == "" {
		result, err = job.service.ProcessSavedNote(ctx, job.key.sourceID, guard)
	} else {
		result, err = job.service.ProcessSavedNoteAt(ctx, job.key.sourceID, job.at, job.start, job.end, guard)
	}
	deferred := errors.Is(err, model.ErrBackgroundPreempted) && ctx.Err() == nil
	c.unregisterAsk(id)
	cancel()
	done()
	if deferred {
		c.aiPolicyMu.RLock()
		retained := false
		if w.ctx.Err() == nil && c.aiPolicyEpoch == job.key.policyEpoch && c.noteProcessingAllowed(job.service) {
			_ = c.CommitDerivedMemory(job.key.memoryEpoch, func() error { w.deferJob(job); retained = true; return nil })
		}
		c.aiPolicyMu.RUnlock()
		if retained {
			c.noteProcessingChanged()
			// Bounded backoff prevents a broken provider repeatedly reporting a
			// deferral from spinning. Actual Apple retries wait behind foreground.
			timer := time.NewTimer(250 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-w.ctx.Done():
			case <-timer.C:
			}
			return
		}
		w.finish(job, "", false, false, false)
		return
	}
	code := noteProcessingError(result, err)
	// Publication follows the same lock order as the guarded write, but a
	// current job timeout is still a visible suggestion error, never save loss.
	c.aiPolicyMu.RLock()
	published := false
	if w.ctx.Err() == nil && c.aiPolicyEpoch == job.key.policyEpoch && c.noteProcessingAllowed(job.service) {
		_ = c.CommitDerivedMemory(job.key.memoryEpoch, func() error {
			persistedFailure := false
			suppressFailure := false
			if code != "" && job.durable {
				if repo, ok := c.data.(durableNoteFailureRepository); ok {
					run, generation := job.failureRun, job.capacityGeneration
					if run != "" {
						if code != "capacity" {
							generation = 0
						}
						markCtx, cancelMark := context.WithTimeout(w.ctx, shortOperationTimeout)
						applied, err := repo.MarkNoteWorkFailed(markCtx, notes.PendingWork{SourceID: job.key.sourceID, Date: job.key.day, At: job.at, Start: job.start, End: job.end, Generation: job.key.generation, ReceiptID: job.key.receiptID}, run, generation)
						cancelMark()
						persistedFailure = err == nil && applied
						suppressFailure = err == nil && !applied
					}
				}
			}
			if code == "" && job.durable {
				if repo, ok := c.data.(durableNoteWorkRepository); ok {
					ackCtx, cancelAck := context.WithTimeout(w.ctx, shortOperationTimeout)
					err := repo.AcknowledgeNoteWork(ackCtx, notes.PendingWork{SourceID: job.key.sourceID, Date: job.key.day, At: job.at, Start: job.start, End: job.end, Generation: job.key.generation, ReceiptID: job.key.receiptID})
					cancelAck()
					if err != nil {
						code = "suggestions_unavailable"
					}
				} else {
					code = "suggestions_unavailable"
				}
			}
			w.finish(job, code, true, persistedFailure, suppressFailure)
			published = true
			return nil
		})
	}
	c.aiPolicyMu.RUnlock()
	if !published {
		w.finish(job, "", false, false, false)
	} else {
		c.noteProcessingChanged()
		if job.durable {
			c.refreshNoteWorkPresence()
		}
	}
}

func (w *noteProcessingWorker) finish(job noteProcessingJob, code string, publish, persistedFailure, suppressFailure bool) {
	w.mu.Lock()
	w.active, w.activeCancel = nil, nil
	w.work.deferred = false
	if !publish && w.status.State == "processing" {
		w.status = NoteProcessingStatus{State: "idle"}
		if len(w.jobs) > 0 {
			w.status.State = "queued"
		}
	}
	if publish {
		w.status = NoteProcessingStatus{State: "ready"}
		if code != "" {
			if job.durable {
				staleCapacity := code == "capacity" && job.failureRun != "" && (job.failureRun != w.failureRun || job.capacityGeneration != w.capacityGeneration)
				if w.failed == nil {
					w.failed = make(map[noteProcessingKey]bool)
				}
				if code == "capacity" && persistedFailure && !staleCapacity && !suppressFailure {
					w.capacityFailed = true
				}
				if staleCapacity || suppressFailure {
					delete(w.failed, job.key)
					delete(w.capacity, job.key)
				} else if !w.failed[job.key] && len(w.failed) >= maxFailedNoteJobs && !persistedFailure {
					w.failedLimit = true
				} else if len(w.failed) < maxFailedNoteJobs {
					w.failed[job.key] = true
				}
				if code == "capacity" && w.failed[job.key] {
					if w.capacity == nil {
						w.capacity = make(map[noteProcessingKey]bool)
					}
					w.capacity[job.key] = true
				}
			}
			w.work.lastErrorCode, w.work.lastErrorAt = code, time.Now().UTC()
			w.status = NoteProcessingStatus{State: "unavailable", ErrorCode: code}
		} else {
			w.retireNoteFailuresLocked(job.key)
			w.work.lastCompletedAt = time.Now().UTC()
			if !w.completed[job.key] {
				w.work.completed++
				w.completed[job.key] = true
				w.order = append(w.order, job.key)
			}
			if len(w.order) > maxCompletedNoteJobs {
				delete(w.completed, w.order[0])
				w.order = w.order[1:]
			}
			if len(w.jobs) > 0 {
				w.status.State = "queued"
			} else if len(w.failed) > 0 {
				w.status = NoteProcessingStatus{State: "unavailable", ErrorCode: w.work.lastErrorCode}
			}
		}
	}
	w.mu.Unlock()
}

func noteProcessingError(result notes.Result, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, notes.ErrSourceUnavailable):
		return "source_unavailable"
	case err != nil:
		return "suggestions_unavailable"
	case result.Processing == notes.ProcessingBudget:
		return "model_budget_exceeded"
	case result.Processing == notes.ProcessingSuggestionCapacity:
		return "capacity"
	case result.Processing == notes.ProcessingModelIncomplete:
		return "suggestions_incomplete"
	case result.Processing == notes.ProcessingInvalidOutput:
		return "invalid_output"
	case result.Processing != notes.ProcessingModel:
		return "model_unavailable"
	default:
		return ""
	}
}

// Caller holds current policy+memory publication fences. The active job keeps
// its one bounded membership slot; no source is resaved or marked completed.
func (w *noteProcessingWorker) deferJob(job noteProcessingJob) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.active, w.activeCancel = nil, nil
	for i, queued := range w.jobs {
		if sameNoteWork(queued.key, job.key) && queued.key.receiptID == job.key.receiptID {
			if queued.key.generation >= job.key.generation {
				w.work.deferred = true
				w.status = NoteProcessingStatus{State: "queued"}
				return
			}
			w.jobs = append(w.jobs[:i], w.jobs[i+1:]...)
			break
		}
	}
	w.jobs = append(w.jobs, noteProcessingJob{})
	copy(w.jobs[1:], w.jobs[:len(w.jobs)-1])
	w.jobs[0] = job
	w.work.deferred = true
	w.status = NoteProcessingStatus{State: "queued"}
}
