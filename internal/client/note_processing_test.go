package client

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/deletion"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/tasks"
	"github.com/hazcod/blur/internal/testdir"
)

type noteProcessingExtractor struct {
	started   chan context.Context
	release   chan struct{}
	once      sync.Once
	calls     atomic.Int32
	proposals []notes.Proposal
	err       error
}

type selectiveNoteExtractor struct {
	fail      atomic.Bool
	badCalls  atomic.Int32
	goodCalls atomic.Int32
}

type trackingNoteExtractor struct{ started chan string }

type oneFailureNoteExtractor struct {
	bad  string
	good chan string
}

type repeatedFailureExtractor struct {
	retryCalls   atomic.Int32
	retryStarted chan struct{}
	retryRelease chan struct{}
	otherStarted chan struct{}
	otherRelease chan struct{}
	succeeded    chan struct{}
	blockFirst   bool
}

func (e *repeatedFailureExtractor) Extract(ctx context.Context, source capture.SanitizedObservation) ([]notes.Proposal, error) {
	if strings.Contains(source.Text(), "retry this saved note") {
		if e.retryCalls.Add(1) == 1 {
			if e.blockFirst {
				e.retryStarted <- struct{}{}
				select {
				case <-e.retryRelease:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return nil, errors.New("first attempt fails")
		}
		select {
		case e.succeeded <- struct{}{}:
		default:
		}
		return []notes.Proposal{{Kind: notes.Task, Text: "Review retried note"}}, nil
	}
	select {
	case e.otherStarted <- struct{}{}:
	default:
	}
	select {
	case <-e.otherRelease:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return []notes.Proposal{{Kind: notes.Task, Text: "Review other note"}}, nil
}

func (e *oneFailureNoteExtractor) Extract(_ context.Context, source capture.SanitizedObservation) ([]notes.Proposal, error) {
	if source.ContentID() == e.bad {
		return nil, errors.New("synthetic failure")
	}
	e.good <- source.ContentID()
	return []notes.Proposal{{Kind: notes.Task, Text: "Review successful note"}}, nil
}

type steppedNoteExtractor struct {
	started chan string
	release chan struct{}
}

func (e *steppedNoteExtractor) Extract(ctx context.Context, source capture.SanitizedObservation) ([]notes.Proposal, error) {
	e.started <- source.ContentID()
	select {
	case <-e.release:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type enableAfterSaveRepository struct {
	*durable.Store
	controller *localAIController
}

type blockedFailureRepository struct {
	*durable.Store
	started chan struct{}
	release chan struct{}
}

type afterMarkFailureRepository struct {
	*durable.Store
	marked  chan struct{}
	release chan struct{}
}

func (r *afterMarkFailureRepository) MarkNoteWorkFailed(ctx context.Context, item notes.PendingWork, run string, generation uint64) (bool, error) {
	applied, err := r.Store.MarkNoteWorkFailed(ctx, item, run, generation)
	select {
	case r.marked <- struct{}{}:
	default:
	}
	select {
	case <-r.release:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	return applied, err
}

func (r *blockedFailureRepository) MarkNoteWorkFailed(ctx context.Context, item notes.PendingWork, run string, generation uint64) (bool, error) {
	select {
	case r.started <- struct{}{}:
	default:
	}
	select {
	case <-r.release:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	return r.Store.MarkNoteWorkFailed(ctx, item, run, generation)
}

func (r *enableAfterSaveRepository) SaveNoteDocument(ctx context.Context, source capture.SanitizedObservation, at time.Time) (capture.SanitizedObservation, error) {
	saved, err := r.Store.SaveNoteDocument(ctx, source, at)
	r.controller.mu.Lock()
	r.controller.settings.Enabled = true
	r.controller.mu.Unlock()
	return saved, err
}

func (r *enableAfterSaveRepository) CreateNoteDocument(ctx context.Context, text string, at time.Time) (notes.Document, error) {
	doc, err := r.Store.CreateNoteDocument(ctx, text, at)
	r.controller.mu.Lock()
	r.controller.settings.Enabled = true
	r.controller.mu.Unlock()
	return doc, err
}

func (r *enableAfterSaveRepository) UpdateNoteDocument(ctx context.Context, id string, expected uint64, text string, at time.Time) (notes.Document, error) {
	doc, err := r.Store.UpdateNoteDocument(ctx, id, expected, text, at)
	r.controller.mu.Lock()
	r.controller.settings.Enabled = true
	r.controller.mu.Unlock()
	return doc, err
}

func (e *trackingNoteExtractor) Extract(_ context.Context, source capture.SanitizedObservation) ([]notes.Proposal, error) {
	e.started <- source.ContentID()
	return []notes.Proposal{{Kind: notes.Task, Text: "Review " + source.Text()}}, nil
}

func (e *selectiveNoteExtractor) Extract(_ context.Context, source capture.SanitizedObservation) ([]notes.Proposal, error) {
	if strings.Contains(source.Text(), "temporary failure marker") {
		e.badCalls.Add(1)
		if e.fail.Load() {
			return nil, errors.New("synthetic provider failure")
		}
	} else {
		e.goodCalls.Add(1)
	}
	return []notes.Proposal{{Kind: notes.Task, Text: "Review " + source.Text()}}, nil
}

func (e *noteProcessingExtractor) Extract(ctx context.Context, _ capture.SanitizedObservation) ([]notes.Proposal, error) {
	e.calls.Add(1)
	e.started <- ctx
	<-e.release // Deliberately ignores cancellation at the provider boundary.
	return append([]notes.Proposal(nil), e.proposals...), e.err
}
func (e *noteProcessingExtractor) unblock() { e.once.Do(func() { close(e.release) }) }

func noteProcessingFixture(t *testing.T) (*Client, *durable.Store, *noteProcessingExtractor, string) {
	t.Helper()
	dir := testdir.Private(t)
	path := filepath.Join(dir, "memory.db")
	store, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	extractor := &noteProcessingExtractor{started: make(chan context.Context, 4*maxNoteProcessingJobs), release: make(chan struct{}), proposals: []notes.Proposal{{Kind: notes.FollowUp, Text: "Send the revised draft"}}}
	service := notes.NewService(store, extractor, nil)
	controller := &localAIController{path: filepath.Join(dir, "ai.json"), service: service, settings: LocalAISettings{Enabled: true, Provider: ProviderApple, Model: AppleSystemModel}, secrets: &bootstrapSecrets{values: map[string][]byte{}}}
	deleter, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(store).WithNotes(service).WithLocalAI(controller).WithDeletion(deleter)
	t.Cleanup(func() { extractor.unblock(); c.Close(); controller.Close(); _ = store.Close() })
	return c, store, extractor, path
}

func TestBackgroundNoteProcessesRepeatedSaveOnAnotherDay(t *testing.T) {
	t.Setenv("TZ", "UTC")
	c, store, extractor, _ := noteProcessingFixture(t)
	firstAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(firstAt.UnixNano())
	service := notes.NewService(store, extractor, func() time.Time { return time.Unix(0, clock.Load()).UTC() })
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.mu.Unlock()
	first, err := c.AddNote("After the meeting, send the revised draft.")
	if err != nil || first.Processing != notes.ProcessingQueued {
		t.Fatal(first, err)
	}
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first extraction did not start")
	}
	extractor.unblock()
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	clock.Store(firstAt.Add(24 * time.Hour).UnixNano())
	second, err := c.AddNote("After the meeting, send the revised draft.")
	if err != nil || second.SourceID != first.SourceID || second.Processing != notes.ProcessingQueued {
		t.Fatalf("later save did not queue model processing: %+v %v", second, err)
	}
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("later save did not start extraction")
	}
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	for _, date := range []string{"2026-11-20", "2026-11-21"} {
		snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
		if err != nil || !found || len(snapshot.TodoCandidates) != 1 || snapshot.TodoCandidates[0].SourceIDs[0] != first.SourceID {
			t.Fatalf("saved-day model suggestion missing for %s: found=%t %+v %v", date, found, snapshot.TodoCandidates, err)
		}
	}
}

func TestBackgroundNoteQueuesLaterDayWhileEarlierSaveIsProcessing(t *testing.T) {
	t.Setenv("TZ", "UTC")
	c, store, extractor, _ := noteProcessingFixture(t)
	firstAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(firstAt.UnixNano())
	service := notes.NewService(store, extractor, func() time.Time { return time.Unix(0, clock.Load()).UTC() })
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.mu.Unlock()
	first, err := c.AddNote("After the meeting, send the revised draft.")
	if err != nil || first.Processing != notes.ProcessingQueued {
		t.Fatal(first, err)
	}
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first extraction did not start")
	}
	clock.Store(firstAt.Add(24 * time.Hour).UnixNano())
	second, err := c.AddNote("After the meeting, send the revised draft.")
	if err != nil || second.SourceID != first.SourceID || second.Processing != notes.ProcessingQueued {
		t.Fatalf("later save was not queued: %+v %v", second, err)
	}
	extractor.unblock()
	select {
	case <-extractor.started:
	case <-time.After(8 * time.Second):
		t.Fatal("later-day extraction did not start")
	}
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	if extractor.calls.Load() != 2 {
		t.Fatalf("got %d model calls, want two", extractor.calls.Load())
	}
	for _, date := range []string{"2026-11-20", "2026-11-21"} {
		snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
		if err != nil || !found || len(snapshot.TodoCandidates) != 1 || snapshot.TodoCandidates[0].SourceIDs[0] != first.SourceID {
			t.Fatalf("queued suggestion missing for %s: found=%t %+v %v", date, found, snapshot.TodoCandidates, err)
		}
	}
}

func TestBackgroundRepeatedSaveKeepsDayWhenProjectionZoneChangesInQueue(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	c, store, extractor, _ := noteProcessingFixture(t)
	var clock atomic.Int64
	clock.Store(time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC).UnixNano())
	service := notes.NewService(store, extractor, func() time.Time { return time.Unix(0, clock.Load()).UTC() })
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.mu.Unlock()
	first, err := c.AddNote("After the meeting, send the revised draft.")
	if err != nil || first.Processing != notes.ProcessingQueued {
		t.Fatal(first, err)
	}
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first extraction did not start")
	}
	clock.Store(time.Date(2026, 11, 22, 0, 30, 0, 0, time.UTC).UnixNano())
	second, err := c.AddNote("After the meeting, send the revised draft.")
	if err != nil || second.Processing != notes.ProcessingQueued {
		t.Fatal(second, err)
	}
	t.Setenv("TZ", "America/New_York")
	clock.Store(time.Date(2026, 11, 22, 6, 0, 0, 0, time.UTC).UnixNano())
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	_, err = c.AddNote("Another note changes the day view's zone.")
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = true
	c.localAI.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	extractor.unblock()
	select {
	case <-extractor.started:
	case <-time.After(8 * time.Second):
		t.Fatal("later save did not start")
	}
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	snapshot, found, err := store.GetTodaySnapshot(context.Background(), "2026-11-22")
	if err != nil || !found || snapshot.Zone != "America/New_York" || len(snapshot.TodoCandidates) != 1 || snapshot.TodoCandidates[0].SourceIDs[0] != second.SourceID {
		t.Fatalf("queued save lost its original day: found=%t candidates=%+v err=%v", found, snapshot.TodoCandidates, err)
	}
}
func waitNoteProcessing(t *testing.T, c *Client, match func(NoteProcessingStatus) bool) NoteProcessingStatus {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		status := c.NoteProcessingStatus()
		if match(status) {
			return status
		}
		select {
		case <-c.NoteProcessingChanges():
		case <-timer.C:
			t.Fatal("note processing did not reach expected bounded status", status)
		}
	}
}

func TestBackgroundNoteSuggestionsPersistAfterReceiptAndReopen(t *testing.T) {
	c, store, extractor, path := noteProcessingFixture(t)
	text := "After the meeting, send the revised draft."
	receipt, err := c.AddNote(text)
	if err != nil || receipt.Processing != notes.ProcessingQueued {
		t.Fatal(receipt, err)
	}
	select {
	case <-extractor.started:
	case <-time.After(time.Second):
		t.Fatal("background extraction did not start")
	}
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	before, _, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || len(before.TodoCandidates) != 0 {
		t.Fatal("receipt claimed optional suggestions before inference", err)
	}
	if _, err := c.AddNote(text); err != nil || extractor.calls.Load() != 1 {
		t.Fatal("pending source duplicated inference", err)
	}
	extractor.unblock()
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("new receipt saved during inference did not start")
	}
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	if _, err := c.AddNote(text); err != nil {
		t.Fatal("repeat save failed", err)
	}
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("new receipt saved after completion did not start")
	}
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	if calls := extractor.calls.Load(); calls != 3 {
		t.Fatalf("processed %d receipts, want 3", calls)
	}
	c.Close()
	c.localAI.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	after, found, err := reopened.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(after.TodoCandidates) != 1 || len(after.ConfirmedTodos) != 0 || after.TodoCandidates[0].SourceIDs[0] != receipt.SourceID {
		t.Fatal("background suggestions lost encrypted source link after reopen", err)
	}
}

func TestBackgroundNoteQueueBoundsIncludeActiveAndKeepSavedOverflowReceipt(t *testing.T) {
	c, store, extractor, _ := noteProcessingFixture(t)
	first, err := c.AddNote("Ordinary note zero")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-extractor.started:
	case <-time.After(time.Second):
		t.Fatal("extractor did not start")
	}
	for i := 1; i < maxNoteProcessingJobs; i++ {
		result, err := c.AddNote(fmt.Sprintf("Ordinary note %d", i))
		if err != nil || result.Processing != notes.ProcessingQueued {
			t.Fatal("queue filled before declared active+pending bound", result, err)
		}
	}
	overflow, err := c.AddNote("Ordinary overflow note")
	status := c.NoteProcessingStatus()
	if err != nil || overflow.SourceID == "" || overflow.Processing != notes.ProcessingQueued || status.Pending != maxNoteProcessingJobs || extractor.calls.Load() != 1 {
		t.Fatal("overflow lost durable receipt or exceeded actual work bound", status, err)
	}
	if _, found, err := store.GetObservation(context.Background(), overflow.SourceID); err != nil || !found {
		t.Fatal("queue saturation discarded saved note", err)
	}
	if again, err := c.AddNote("Ordinary note zero"); err != nil || again.SourceID != first.SourceID || again.Processing != notes.ProcessingQueued || extractor.calls.Load() != 1 {
		t.Fatal("duplicate active source used another queue slot", err)
	}
	page, err := store.PendingNoteWork(context.Background(), "", 8)
	if err != nil || len(page.Items) != 8 || page.Next == "" {
		t.Fatalf("overflow was not durably queued: %+v %v", page, err)
	}
	next, err := store.PendingNoteWork(context.Background(), page.Next, 8)
	if err != nil || len(next.Items) != 1 {
		t.Fatalf("durable work did not continue to another page: %+v %v", next, err)
	}
	extractor.unblock()
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	for {
		page, err = store.PendingNoteWork(context.Background(), "", 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) == 0 {
			break
		}
		select {
		case <-c.NoteProcessingChanges():
		case <-deadline.C:
			t.Fatalf("durable overflow did not drain: pending=%+v calls=%d", page, extractor.calls.Load())
		}
	}
	if extractor.calls.Load() != maxNoteProcessingJobs+2 {
		t.Fatalf("got %d model calls; want %d", extractor.calls.Load(), maxNoteProcessingJobs+2)
	}
}

func TestBackgroundNoteWorkAdmitsOverflowBeforeHotQueueDrains(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	extractor := &steppedNoteExtractor{started: make(chan string, maxNoteProcessingJobs+1), release: make(chan struct{})}
	defer close(extractor.release)
	service := notes.NewService(store, extractor, nil)
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.mu.Unlock()
	if _, err := c.AddNote("First queued note"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first extraction did not start")
	}
	for i := 1; i < maxNoteProcessingJobs; i++ {
		if _, err := c.AddNote(fmt.Sprintf("Queued note %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	overflow, err := c.AddNote("Persisted overflow note")
	if err != nil {
		t.Fatal(err)
	}
	extractor.release <- struct{}{}
	select {
	case <-extractor.started:
	case <-time.After(10 * time.Second):
		t.Fatal("second extraction did not start")
	}
	c.noteProcessingMu.Lock()
	w := c.noteProcessing
	c.noteProcessingMu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, job := range w.jobs {
		if job.key.sourceID == overflow.SourceID {
			return
		}
	}
	t.Fatal("persisted overflow was not admitted while hot jobs remained")
}

func TestBackgroundNoteWorkResumesAfterReopenOnlyWithConsent(t *testing.T) {
	c, store, extractor, path := noteProcessingFixture(t)
	receipt, err := c.AddNote("After the meeting, send the revised draft.")
	if err != nil || receipt.Processing != notes.ProcessingQueued {
		t.Fatal(receipt, err)
	}
	var active context.Context
	select {
	case active = <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("initial model work did not start")
	}
	closed := make(chan struct{})
	go func() { c.Close(); close(closed) }()
	select {
	case <-active.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("closing did not cancel active work")
	}
	extractor.unblock()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("client did not close")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(reopened.Close)
	againExtractor := &noteProcessingExtractor{started: make(chan context.Context, maxNoteProcessingJobs), release: make(chan struct{}), proposals: []notes.Proposal{{Kind: notes.FollowUp, Text: "Send the revised draft"}}}
	againService := notes.NewService(reopened, againExtractor, nil)
	controller := &localAIController{service: againService, settings: LocalAISettings{Enabled: false, Provider: ProviderApple, Model: AppleSystemModel}}
	again := NewClient(reopened).WithNotes(againService).WithLocalAI(controller)
	defer func() { againExtractor.unblock(); again.Close(); controller.Close() }()
	again.resumeNoteProcessing()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for !again.BackgroundWorkStatus().Groups[2].DurablePending {
		select {
		case <-again.NoteProcessingChanges():
		case <-deadline.C:
			t.Fatal("pending work was not visible while processing was disabled")
		}
	}
	if group := again.BackgroundWorkStatus().Groups[2]; group.Enabled || group.State != "disabled" || !strings.Contains(formatBackgroundWorkGroup(group).Detail, "waiting") {
		t.Fatalf("disabled pending work was not explained: %+v", group)
	}
	select {
	case <-againExtractor.started:
		t.Fatal("pending work ran with model processing disabled")
	case <-time.After(200 * time.Millisecond):
	}
	page, err := reopened.PendingNoteWork(context.Background(), "", 1)
	if err != nil || len(page.Items) != 1 || page.Items[0].SourceID != receipt.SourceID {
		t.Fatalf("pending work was not preserved: %+v %v", page, err)
	}
	controller.mu.Lock()
	controller.settings = LocalAISettings{Enabled: true, Provider: ProviderClaude, Model: "fixture", RemoteNotesEnabled: false}
	controller.mu.Unlock()
	again.resumeNoteProcessing()
	select {
	case <-againExtractor.started:
		t.Fatal("pending work ran without remote-note consent")
	case <-time.After(200 * time.Millisecond):
	}
	controller.mu.Lock()
	controller.settings.RemoteNotesEnabled = true
	controller.mu.Unlock()
	again.resumeNoteProcessing()
	select {
	case <-againExtractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("pending work did not resume after consent")
	}
	againExtractor.unblock()
	waitNoteProcessing(t, again, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	page, err = reopened.PendingNoteWork(context.Background(), "", 1)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("completed work was not acknowledged: %+v %v", page, err)
	}
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	snapshot, found, err := reopened.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 1 || snapshot.TodoCandidates[0].SourceIDs[0] != receipt.SourceID {
		t.Fatalf("resumed work did not publish source-linked suggestion: %+v %v", snapshot.TodoCandidates, err)
	}
}

func TestNoteSavedWithoutProcessingConsentDoesNotCreateBackgroundWork(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	receipt, err := c.AddNote("A note saved while automatic processing is off.")
	if err != nil || receipt.SourceID == "" {
		t.Fatal(receipt, err)
	}
	page, err := store.PendingNoteWork(context.Background(), "", 1)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("disabled processing created work: %+v %v", page, err)
	}
}

func TestNoteSaveDoesNotGainProcessingConsentAfterCommit(t *testing.T) {
	c, store, extractor, _ := noteProcessingFixture(t)
	repo := &enableAfterSaveRepository{Store: store, controller: c.localAI}
	service := notes.NewService(repo, extractor, nil)
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	receipt, err := c.AddNote("Saved before processing was enabled")
	if err != nil || receipt.Processing == notes.ProcessingQueued {
		t.Fatalf("unauthorized save queued: %+v %v", receipt, err)
	}
	select {
	case <-extractor.started:
		t.Fatal("unauthorized save reached model")
	case <-time.After(200 * time.Millisecond):
	}
}

func TestDocumentSaveDoesNotGainProcessingConsentAfterCommit(t *testing.T) {
	for _, update := range []bool{false, true} {
		t.Run(fmt.Sprintf("update=%t", update), func(t *testing.T) {
			c, store, extractor, _ := noteProcessingFixture(t)
			var doc notes.Document
			var err error
			if update {
				doc, err = store.CreateNoteDocument(context.Background(), "Initial document", time.Now())
				if err != nil {
					t.Fatal(err)
				}
			}
			c.data = &enableAfterSaveRepository{Store: store, controller: c.localAI}
			c.localAI.mu.Lock()
			c.localAI.settings.Enabled = false
			c.localAI.mu.Unlock()
			if update {
				_, err = c.UpdateNoteDocument(context.Background(), doc.ID, doc.Revision, "Changed before processing was enabled")
			} else {
				_, err = c.CreateNoteDocument(context.Background(), "Created before processing was enabled")
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-extractor.started:
				t.Fatal("unauthorized document reached model")
			case <-time.After(200 * time.Millisecond):
			}
		})
	}
}

func TestBackgroundNoteWorkResumesWithoutPostSaveWake(t *testing.T) {
	c, store, extractor, path := noteProcessingFixture(t)
	at := time.Now()
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "After the meeting, send the revised draft.", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate process loss immediately after the atomic save, before the
	// client can signal its process-local worker.
	saved, err := store.SaveNoteDocumentForProcessing(context.Background(), source, at)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	extractor.unblock()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(reopened.Close)
	againExtractor := &noteProcessingExtractor{started: make(chan context.Context, maxNoteProcessingJobs), release: make(chan struct{}), proposals: []notes.Proposal{{Kind: notes.Task, Text: "Send the revised draft"}}}
	service := notes.NewService(reopened, againExtractor, nil)
	controller := &localAIController{service: service, settings: LocalAISettings{Enabled: true, Provider: ProviderApple, Model: AppleSystemModel}}
	again := NewClient(reopened).WithNotes(service).WithLocalAI(controller)
	defer func() { againExtractor.unblock(); again.Close(); controller.Close() }()
	again.resumeNoteProcessing()
	select {
	case <-againExtractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("committed work did not resume without a wake")
	}
	againExtractor.unblock()
	waitNoteProcessing(t, again, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	date := at.In(time.Local).Format("2006-01-02")
	snapshot, found, err := reopened.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 1 || snapshot.TodoCandidates[0].SourceIDs[0] != saved.ContentID() {
		t.Fatalf("recovered work lost the original source: %+v %v", snapshot.TodoCandidates, err)
	}
}

func TestBackgroundNoteWorkRotatesBetweenSources(t *testing.T) {
	t.Setenv("TZ", "UTC")
	c, store, _, _ := noteProcessingFixture(t)
	at := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for _, text := range []string{"First source", "Second source"} {
		source, err := capture.SanitizeObservation("sh.blur.notes", "local", text, notes.MaxNoteBytes)
		if err != nil {
			t.Fatal(err)
		}
		for _, when := range []time.Time{at, at.Add(24 * time.Hour)} {
			if err := store.SaveNoteForProcessing(context.Background(), source, when); err != nil {
				t.Fatal(err)
			}
		}
	}
	extractor := &trackingNoteExtractor{started: make(chan string, 4)}
	service := notes.NewService(store, extractor, nil)
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.mu.Unlock()
	c.resumeNoteProcessing()
	var started []string
	for len(started) < 4 {
		select {
		case id := <-extractor.started:
			started = append(started, id)
		case <-time.After(10 * time.Second):
			t.Fatalf("queued work did not drain: %v", started)
		}
	}
	if started[0] == started[1] {
		t.Fatalf("one backlogged source displaced another: %v", started)
	}
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
}

func TestBackgroundNoteWorkWaitsForStartupRetention(t *testing.T) {
	c, store, extractor, _ := noteProcessingFixture(t)
	c.noteWorkStartupBlocked.Store(true)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "A pending note before retention.", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveNoteDocumentForProcessing(context.Background(), source, time.Now()); err != nil {
		t.Fatal(err)
	}
	c.resumeNoteProcessing()
	select {
	case <-extractor.started:
		t.Fatal("pending work ran before retention completed")
	case <-time.After(200 * time.Millisecond):
	}
	c.noteWorkStartupBlocked.Store(false)
	c.resumeNoteProcessing()
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("pending work did not resume after retention")
	}
	extractor.unblock()
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
}

func TestNonDurableNoteWorkWaitsForStartupRetention(t *testing.T) {
	c, _, extractor, _ := noteProcessingFixture(t)
	c.noteWorkStartupBlocked.Store(true)
	service := c.notes.(*notes.Service)
	result, err := service.AddReceipt(context.Background(), "Non-durable note before retention")
	if err != nil {
		t.Fatal(err)
	}
	epoch, _ := c.BeginMemoryRead()
	if state := c.queueNoteProcessing(context.Background(), result, epoch); state != notes.ProcessingSuggestionsUnavailable {
		t.Fatalf("non-durable work entered startup queue: %s", state)
	}
	select {
	case <-extractor.started:
		t.Fatal("model ran before retention")
	case <-time.After(200 * time.Millisecond):
	}
}

func TestBackgroundNoteWorkFailureDoesNotStarveOtherSources(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	extractor := &selectiveNoteExtractor{}
	extractor.fail.Store(true)
	service := notes.NewService(store, extractor, nil)
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.mu.Unlock()
	bad, err := c.AddNote("temporary failure marker")
	if err != nil || bad.Processing != notes.ProcessingQueued {
		t.Fatal(bad, err)
	}
	good, err := c.AddNote("independent later note")
	// The worker takes saved work from the store on its own. On a machine with
	// few cores it can finish the later note before the call that saved it
	// returns, and the receipt then has nothing left to queue.
	if err != nil || good.Processing != notes.ProcessingQueued && good.Processing != notes.ProcessingDeterministic {
		t.Fatal(good, err)
	}
	date := good.CreatedAt.In(time.Local).Format("2006-01-02")
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for {
		snapshot, _, err := store.GetTodaySnapshot(context.Background(), date)
		if err != nil {
			t.Fatal(err)
		}
		if len(snapshot.TodoCandidates) == 1 && extractor.goodCalls.Load() == 1 && c.NoteProcessingStatus().State == "unavailable" {
			break
		}
		select {
		case <-c.NoteProcessingChanges():
		case <-deadline.C:
			t.Fatalf("failed work starved a later note: good=%d bad=%d status=%+v", extractor.goodCalls.Load(), extractor.badCalls.Load(), c.NoteProcessingStatus())
		}
	}
	if page, err := store.PendingNoteWork(context.Background(), "", 1); err != nil || len(page.Items) != 1 || page.Items[0].SourceID != bad.SourceID {
		t.Fatalf("failed work was discarded: %+v %v", page, err)
	}
	time.Sleep(200 * time.Millisecond)
	if extractor.badCalls.Load() != 1 {
		t.Fatalf("failed work spun without a retry trigger: %d", extractor.badCalls.Load())
	}
	extractor.fail.Store(false)
	c.invalidateNoteProcessing()
	c.resumeNoteProcessing()
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	if page, err := store.PendingNoteWork(context.Background(), "", 1); err != nil || len(page.Items) != 0 {
		t.Fatalf("successful retry did not acknowledge work: %+v %v", page, err)
	}
}

func TestBackgroundNoteFailureTrackingStaysBounded(t *testing.T) {
	w := &noteProcessingWorker{completed: make(map[noteProcessingKey]bool), failed: make(map[noteProcessingKey]bool)}
	for i := 0; i <= maxFailedNoteJobs; i++ {
		job := noteProcessingJob{key: noteProcessingKey{sourceID: fmt.Sprintf("%064x", i), day: "2026-11-20", memoryEpoch: 1, policyEpoch: 1}, durable: true}
		w.finish(job, "model_unavailable", true, false, false)
	}
	if len(w.failed) != maxFailedNoteJobs || !w.failedLimit || w.status.State != "unavailable" {
		t.Fatalf("failure tracking did not pause safely: failures=%d limited=%t status=%+v", len(w.failed), w.failedLimit, w.status)
	}
}

func TestBackgroundNoteWorkContinuesAfterFailureTrackingFills(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	ctx := context.Background()
	for _, text := range []string{"First pending note", "Second pending note"} {
		source, err := capture.SanitizeObservation("sh.blur.notes", "local", text, notes.MaxNoteBytes)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveNoteForProcessing(ctx, source, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	page, err := store.PendingNoteWork(ctx, "", 8)
	if err != nil || len(page.Items) != 2 {
		t.Fatal(page, err)
	}
	extractor := &oneFailureNoteExtractor{bad: page.Items[0].SourceID, good: make(chan string, 1)}
	service := notes.NewService(store, extractor, nil)
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.mu.Unlock()
	life, cancel := context.WithCancel(c.lifeCtx)
	w := &noteProcessingWorker{client: c, ctx: life, cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1), completed: make(map[noteProcessingKey]bool), failed: make(map[noteProcessingKey]bool), status: NoteProcessingStatus{State: "idle"}}
	for i := 0; i < maxFailedNoteJobs; i++ {
		w.failed[noteProcessingKey{sourceID: fmt.Sprintf("%064x", i+1), day: "2026-11-20"}] = true
	}
	c.noteProcessingMu.Lock()
	c.noteProcessing = w
	c.noteProcessingMu.Unlock()
	go w.run()
	c.resumeNoteProcessing()
	select {
	case id := <-extractor.good:
		if id != page.Items[1].SourceID {
			t.Fatalf("processed unexpected source %s", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("healthy persisted work was blocked by unrelated failures")
	}
}

func TestRepeatedNoteRetriesWhenHotQueueIsFull(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	e := &repeatedFailureExtractor{otherStarted: make(chan struct{}, 1), otherRelease: make(chan struct{}), succeeded: make(chan struct{}, 1)}
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(e.otherRelease) })
	service := notes.NewService(store, e, nil)
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.mu.Unlock()
	if _, err := c.AddNote("Please retry this saved note"); err != nil {
		t.Fatal(err)
	}
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "unavailable" })
	if _, err := c.AddNote("Other note zero"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-e.otherStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("other job did not start")
	}
	for i := 1; i < maxNoteProcessingJobs; i++ {
		if _, err := c.AddNote(fmt.Sprintf("Other note %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.AddNote("Please retry this saved note"); err != nil {
		t.Fatal(err)
	}
	releaseOnce.Do(func() { close(e.otherRelease) })
	select {
	case <-e.succeeded:
	case <-time.After(10 * time.Second):
		t.Fatal("explicit repeat was hidden by the earlier failure")
	}
}

func TestRepeatedNoteDuringFailureRetriesAfterOldAttempt(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	e := &repeatedFailureExtractor{retryStarted: make(chan struct{}, 1), retryRelease: make(chan struct{}), succeeded: make(chan struct{}, 1), blockFirst: true}
	defer close(e.retryRelease)
	service := notes.NewService(store, e, nil)
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.mu.Unlock()
	if _, err := c.AddNote("Please retry this saved note"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-e.retryStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first attempt did not start")
	}
	if _, err := c.AddNote("Please retry this saved note"); err != nil {
		t.Fatal(err)
	}
	e.retryRelease <- struct{}{}
	select {
	case <-e.succeeded:
	case <-time.After(10 * time.Second):
		t.Fatal("older failure hid the later explicit repeat")
	}
}

func TestRepeatedNoteDuringSuccessProcessesNewReceipt(t *testing.T) {
	c, store, extractor, _ := noteProcessingFixture(t)
	if _, err := c.AddNote("Identical note saved twice while processing"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first attempt did not start")
	}
	if _, err := c.AddNote("Identical note saved twice while processing"); err != nil {
		t.Fatal(err)
	}
	extractor.unblock()
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("new receipt was acknowledged by an older attempt")
	}
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	page, err := store.PendingNoteWork(context.Background(), "", 1)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("completed repeated save remained pending: %+v %v", page, err)
	}
}

func TestRepeatedNoteAfterCompletionCreatesNewWork(t *testing.T) {
	c, _, extractor, _ := noteProcessingFixture(t)
	if _, err := c.AddNote("Save the same note again after completion"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first attempt did not start")
	}
	extractor.unblock()
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	if _, err := c.AddNote("Save the same note again after completion"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("newly saved receipt collided with an earlier completed one")
	}
}

func TestRepeatedNoteBurstCoalescesQueuedGenerations(t *testing.T) {
	c, _, extractor, _ := noteProcessingFixture(t)
	if _, err := c.AddNote("Save this repeated note many times"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first attempt did not start")
	}
	for i := 0; i < maxNoteProcessingJobs*2; i++ {
		if _, err := c.AddNote("Save this repeated note many times"); err != nil {
			t.Fatal(err)
		}
	}
	status := c.NoteProcessingStatus()
	if status.Pending != 2 {
		t.Fatalf("repeated saves occupied %d hot slots, want active plus one queued", status.Pending)
	}
	extractor.unblock()
}

func TestRepeatedNoteSuccessClearsEarlierFailureStatus(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	e := &repeatedFailureExtractor{succeeded: make(chan struct{}, 1)}
	service := notes.NewService(store, e, nil)
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.mu.Unlock()
	if _, err := c.AddNote("Please retry this saved note"); err != nil {
		t.Fatal(err)
	}
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "unavailable" })
	if _, err := c.AddNote("Please retry this saved note"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-e.succeeded:
	case <-time.After(5 * time.Second):
		t.Fatal("repeat did not run")
	}
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
}

func TestOlderNoteAdmissionDoesNotQueueBehindNewerActiveWork(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	newer := noteProcessingJob{key: noteProcessingKey{sourceID: "source", receiptID: "receipt", day: "2026-11-20", generation: 2}, durable: true}
	w := &noteProcessingWorker{ctx: ctx, active: &newer, failed: make(map[noteProcessingKey]bool)}
	older := newer
	older.key.generation = 1
	w.enqueue(older, notes.ProcessingDeterministic, false)
	if len(w.jobs) != 0 {
		t.Fatal("obsolete work queued behind a newer active receipt")
	}
}

func TestNewerNoteSuccessRetiresOlderFailureCache(t *testing.T) {
	key := noteProcessingKey{sourceID: "source", receiptID: "receipt", day: "2026-11-20", generation: 2}
	old := key
	old.generation = 1
	w := &noteProcessingWorker{completed: make(map[noteProcessingKey]bool), failed: map[noteProcessingKey]bool{old: true}, capacity: map[noteProcessingKey]bool{old: true}}
	w.finish(noteProcessingJob{key: key, durable: true}, "", true, false, false)
	if len(w.failed) != 0 || len(w.capacity) != 0 || w.status.State != "ready" {
		t.Fatalf("older failure survived a newer success: %+v", w.status)
	}
}

func TestOlderNoteAdmissionDoesNotRunAfterNewerCompletion(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	newer := noteProcessingKey{sourceID: "source", receiptID: "receipt", day: "2026-11-20", generation: 2}
	w := &noteProcessingWorker{ctx: ctx, completed: map[noteProcessingKey]bool{newer: true}, failed: make(map[noteProcessingKey]bool)}
	older := newer
	older.generation = 1
	w.enqueue(noteProcessingJob{key: older, durable: true}, notes.ProcessingDeterministic, false)
	if len(w.jobs) != 0 {
		t.Fatal("obsolete work queued after newer work completed")
	}
}

func TestPreemptedOlderNoteYieldsToQueuedNewerGeneration(t *testing.T) {
	older := noteProcessingJob{key: noteProcessingKey{sourceID: "source", receiptID: "receipt", day: "2026-11-20", generation: 1}, durable: true}
	newer := older
	newer.key.generation = 2
	w := &noteProcessingWorker{active: &older, jobs: []noteProcessingJob{newer}}
	w.deferJob(older)
	if w.active != nil || len(w.jobs) != 1 || w.jobs[0].key != newer.key {
		t.Fatalf("preemption queued stale work: %+v", w.jobs)
	}
}

func TestRepeatedSaveAfterFailureMarkerSurvivesLostWake(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	repo := &afterMarkFailureRepository{Store: store, marked: make(chan struct{}, 1), release: make(chan struct{})}
	c.data = repo
	defer close(repo.release)
	e := &repeatedFailureExtractor{succeeded: make(chan struct{}, 1)}
	service := notes.NewService(store, e, nil)
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.mu.Unlock()
	if _, err := c.AddNote("Please retry this saved note"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-repo.marked:
	case <-time.After(5 * time.Second):
		t.Fatal("first failure was not marked")
	}
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Please retry this saved note", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a saved repeat whose caller is canceled before its queue wake.
	if err := store.SaveNoteForProcessing(context.Background(), source, time.Now()); err != nil {
		t.Fatal(err)
	}
	repo.release <- struct{}{}
	select {
	case <-e.succeeded:
	case <-time.After(10 * time.Second):
		t.Fatal("old in-memory failure hid the newer saved receipt")
	}
}

func TestBackgroundNoteWorkScansPastManyPersistedFailures(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	ctx := context.Background()
	for i := 0; i < maxFailedNoteJobs+1; i++ {
		source, err := capture.SanitizeObservation("sh.blur.notes", "local", fmt.Sprintf("Failed saved note %d", i), notes.MaxNoteBytes)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveNoteForProcessing(ctx, source, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	run := strings.Repeat("a", 32)
	after := ""
	marked := 0
	for {
		page, err := store.PendingNoteWork(ctx, after, 8)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			if applied, err := store.MarkNoteWorkFailed(ctx, item, run, 0); err != nil || !applied {
				t.Fatal(applied, err)
			}
			marked++
		}
		if page.Next == "" {
			break
		}
		after = page.Next
	}
	if marked != maxFailedNoteJobs+1 {
		t.Fatalf("marked %d failures", marked)
	}
	healthy, err := capture.SanitizeObservation("sh.blur.notes", "local", "Healthy note behind saved failures", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveNoteForProcessing(ctx, healthy, time.Now()); err != nil {
		t.Fatal(err)
	}
	extractor := &trackingNoteExtractor{started: make(chan string, 1)}
	service := notes.NewService(store, extractor, nil)
	c.WithNotes(service)
	c.localAI.mu.Lock()
	c.localAI.service = service
	c.localAI.mu.Unlock()
	life, cancel := context.WithCancel(c.lifeCtx)
	w := &noteProcessingWorker{client: c, ctx: life, cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1), completed: make(map[noteProcessingKey]bool), failed: make(map[noteProcessingKey]bool), failureRun: run, capacityGeneration: 1, status: NoteProcessingStatus{State: "idle"}}
	c.noteProcessingMu.Lock()
	c.noteProcessing = w
	c.noteProcessingMu.Unlock()
	go w.run()
	c.resumeNoteProcessing()
	select {
	case id := <-extractor.started:
		if id != healthy.ContentID() {
			t.Fatalf("failed receipt was retried: %s", id)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("healthy work was not found beyond the paged failures")
	}
}

func TestBackgroundNoteWorkRetriesCapacityAfterReview(t *testing.T) {
	c, store, extractor, _ := noteProcessingFixture(t)
	var text strings.Builder
	for i := 0; i < 64; i++ {
		fmt.Fprintf(&text, "TODO: Existing item %02d\n", i)
	}
	receipt, err := c.AddNote(text.String())
	if err != nil || receipt.Processing != notes.ProcessingQueued {
		t.Fatal(receipt, err)
	}
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("model processing did not start")
	}
	extractor.unblock()
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "unavailable" && s.ErrorCode == "capacity" })
	page, err := store.PendingNoteWork(context.Background(), "", 1)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("capacity failure lost accepted work: %+v %v", page, err)
	}
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 64 {
		t.Fatal(found, len(snapshot.TodoCandidates), err)
	}
	epoch, stable := c.BeginMemoryRead()
	if !stable {
		t.Fatal("memory not stable")
	}
	if err := c.dismissTodayTaskAtEpoch(context.Background(), todayTaskCandidate(date, snapshot.TodoCandidates[0]), epoch); err != nil {
		t.Fatal(err)
	}
	waitForRecoveredSuggestion(t, c, store, date, receipt.SourceID, "Follow up: Send the revised draft")
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	page, err = store.PendingNoteWork(context.Background(), "", 1)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("successful retry left work pending: %+v %v", page, err)
	}
}

func TestBackgroundNoteCapacityReviewDuringFailurePublicationIsNotLost(t *testing.T) {
	c, store, extractor, _ := noteProcessingFixture(t)
	repo := &blockedFailureRepository{Store: store, started: make(chan struct{}, 1), release: make(chan struct{})}
	c.data = repo
	defer close(repo.release)
	var text strings.Builder
	for i := 0; i < 64; i++ {
		fmt.Fprintf(&text, "TODO: Existing item %02d\n", i)
	}
	if _, err := c.AddNote(text.String()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("extraction did not start")
	}
	extractor.unblock()
	select {
	case <-repo.started:
	case <-time.After(5 * time.Second):
		t.Fatal("capacity failure was not published")
	}
	// A task dismissal can commit just before failure publication acquires the
	// memory fence, but its retry notification runs after that fence is acquired.
	c.retryCapacityNoteWork()
	repo.release <- struct{}{}
	select {
	case <-extractor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("review retry was lost during failure publication")
	}
}

func TestBackgroundNoteProcessingRejectsLateResultsAfterPrivacyOrClose(t *testing.T) {
	for _, operation := range []string{"deletion", "provider disable", "credential replacement", "close"} {
		t.Run(operation, func(t *testing.T) {
			c, store, extractor, _ := noteProcessingFixture(t)
			if operation == "credential replacement" {
				c.localAI.settings = LocalAISettings{Enabled: true, Provider: ProviderClaude, Model: "synthetic-model", RemoteNotesEnabled: true, CredentialRef: strings.Repeat("a", 32)}
			}
			receipt, err := c.AddNote("After our meeting, send the revised draft.")
			if err != nil {
				t.Fatal(err)
			}
			var inference context.Context
			select {
			case inference = <-extractor.started:
			case <-time.After(time.Second):
				t.Fatal("extractor did not start")
			}
			if _, err := c.AddNote("Queued second note must not reach a retired provider."); err != nil {
				t.Fatal(err)
			}
			changed := make(chan error, 1)
			go func() {
				switch operation {
				case "deletion":
					_, err := c.DeleteSource(receipt.SourceID)
					changed <- err
				case "provider disable":
					changed <- c.ConfigureLocalAI(context.Background(), LocalAISettings{})
				case "credential replacement":
					changed <- c.ConfigureAI(context.Background(), c.localAI.Settings(), "replacement-synthetic-key")
				case "close":
					c.Close()
					changed <- nil
				}
			}()
			select {
			case <-inference.Done():
			case <-time.After(time.Second):
				t.Fatal("privacy/lifecycle change did not cancel active inference")
			}
			if operation == "close" {
				select {
				case err := <-changed:
					t.Fatal("Close released store ownership while actual extractor remained active", err)
				default:
				}
			}
			extractor.unblock()
			if err := <-changed; err != nil {
				t.Fatal(err)
			}
			c.Close() // Join the actual worker, including an uncooperative old provider.
			date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
			snapshot, _, err := store.GetTodaySnapshot(context.Background(), date)
			if err != nil || len(snapshot.TodoCandidates) != 0 || extractor.calls.Load() != 1 {
				t.Fatal("late provider restored suggestions or processed canceled queued source", err)
			}
			_, found, err := store.GetObservation(context.Background(), receipt.SourceID)
			if err != nil || found != (operation != "deletion") {
				t.Fatal("processing undid durable save/deletion", err)
			}
			if c.NoteProcessingStatus().State == "ready" {
				t.Fatal("retired output published ready status")
			}
		})
	}
}

func TestBackgroundNoteProcessingVisibleFailureAndIndependentRemoteConsent(t *testing.T) {
	for _, test := range []struct {
		name, code string
		err        error
		proposals  []notes.Proposal
	}{
		{"budget", "model_budget_exceeded", notes.ErrModelBudget, nil},
		{"backend", "model_unavailable", errors.New("private backend words"), nil},
		{"invalid", "invalid_output", nil, []notes.Proposal{{Kind: "execute", Text: "untrusted"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, store, extractor, _ := noteProcessingFixture(t)
			extractor.err, extractor.proposals = test.err, test.proposals
			extractor.unblock()
			result, err := c.AddNote("Ordinary source remains saved even when suggestions fail.")
			if err != nil || result.SourceID == "" {
				t.Fatal(err)
			}
			status := waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "unavailable" && s.Pending == 0 })
			if status.ErrorCode != test.code {
				t.Fatal("backend content escaped closed suggestion error", status)
			}
			if _, found, err := store.GetObservation(context.Background(), result.SourceID); err != nil || !found {
				t.Fatal("suggestion failure lost saved note", err)
			}
		})
	}
	for _, provider := range []string{ProviderClaude, ProviderChatGPT, ProviderOpenAICompatible} {
		t.Run(provider, func(t *testing.T) {
			c, _, extractor, _ := noteProcessingFixture(t)
			c.localAI.settings.Provider = provider
			if result, err := c.AddNote("No note consent for remote provider."); err != nil || result.Processing == notes.ProcessingQueued || extractor.calls.Load() != 0 {
				t.Fatal("remote note transmitted without independent consent", err)
			}
			c.localAI.settings.RemoteNotesEnabled = true
			if result, err := c.AddNote("Explicitly permitted remote note."); err != nil || result.Processing != notes.ProcessingQueued {
				t.Fatal("explicit note consent remained a no-op", err)
			}
			select {
			case <-extractor.started:
			case <-time.After(time.Second):
				t.Fatal("consented note did not reach selected extractor")
			}
		})
	}
}

func TestNoteProcessingCompletedCacheIsBounded(t *testing.T) {
	c := NewClient(nil)
	defer c.Close()
	w := &noteProcessingWorker{client: c, completed: make(map[noteProcessingKey]bool)}
	for i := 0; i < maxCompletedNoteJobs*3; i++ {
		w.finish(noteProcessingJob{key: noteProcessingKey{sourceID: fmt.Sprintf("%064x", i), memoryEpoch: 1, policyEpoch: 1}}, "", true, false, false)
	}
	if len(w.completed) != maxCompletedNoteJobs || len(w.order) != maxCompletedNoteJobs {
		t.Fatal("successful source dedup grew without bound")
	}
}

func TestSavedNoteReceiptPrecedesBackgroundTaskSuggestions(t *testing.T) {
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	extractor := &receiptDelayedExtractor{started: make(chan struct{}, 1), release: make(chan struct{})}
	service := notes.NewService(store, extractor, nil)
	controller := &localAIController{service: service, settings: LocalAISettings{Enabled: true, Provider: ProviderApple, Model: AppleSystemModel}}
	c := NewClient(store).WithNotes(service).WithLocalAI(controller)
	defer func() { close(extractor.release); c.Close(); controller.Close(); _ = store.Close() }()
	receipt, err := c.AddNote("After the meeting, send the revised draft.")
	if err != nil || receipt.SourceID == "" {
		t.Fatal("durable receipt failed", err)
	}
	select {
	case <-extractor.started:
	case <-time.After(time.Second):
		t.Fatal("saved receipt never reached optional background extraction")
	}
	if receipt.Processing != notes.ProcessingQueued {
		t.Fatal("receipt did not distinguish queued work from completed suggestions", receipt.Processing)
	}
}

func TestBackgroundNoteSuggestionsIncludeImplicitWorkAlongsideExplicitTodo(t *testing.T) {
	c, store, extractor, _ := noteProcessingFixture(t)
	receipt, err := c.AddNote("TODO: Review the draft\nAfter our meeting, send the revised draft.")
	if err != nil || receipt.Processing != notes.ProcessingQueued || len(receipt.Proposals) != 1 || receipt.Proposals[0].Text != "Review the draft" {
		t.Fatalf("receipt did not preserve the explicit todo and queue the remaining note: %+v %v", receipt, err)
	}
	select {
	case <-extractor.started:
	case <-time.After(time.Second):
		t.Fatal("explicit todo prevented background interpretation of the rest of the note")
	}
	extractor.unblock()
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 2 || len(snapshot.ConfirmedTodos) != 0 {
		t.Fatalf("saved note did not retain both unconfirmed suggestions: %+v %v", snapshot.TodoCandidates, err)
	}
	for _, item := range snapshot.TodoCandidates {
		if len(item.SourceIDs) != 1 || item.SourceIDs[0] != receipt.SourceID {
			t.Fatalf("suggestion lost original source: %+v", item)
		}
	}
}

func TestBackgroundNoteSuggestionsRespectExplicitTodoDecision(t *testing.T) {
	for _, decision := range []string{"confirm", "dismiss"} {
		t.Run(decision, func(t *testing.T) {
			c, store, extractor, _ := noteProcessingFixture(t)
			extractor.proposals = []notes.Proposal{{Kind: notes.Task, Text: "Review the draft"}, {Kind: notes.FollowUp, Text: "Send the revised draft"}}
			receipt, err := c.AddNote("TODO: Review the draft\nAfter the meeting, send the revised draft.")
			if err != nil || receipt.Processing != notes.ProcessingQueued || len(receipt.Proposals) != 1 {
				t.Fatal(receipt, err)
			}
			select {
			case <-extractor.started:
			case <-time.After(time.Second):
				t.Fatal("background extraction did not start")
			}
			date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
			if decision == "confirm" {
				err = c.ConfirmProposal(date, receipt.Proposals[0].ID)
			} else {
				err = store.DismissTodayTask(context.Background(), tasks.TodayCandidate{Date: date, ID: receipt.Proposals[0].ID, Text: receipt.Proposals[0].Text, SourceIDs: []string{receipt.SourceID}})
			}
			if err != nil {
				t.Fatal(err)
			}
			extractor.unblock()
			waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
			snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
			if err != nil || !found || len(snapshot.TodoCandidates) != 1 || snapshot.TodoCandidates[0].ID == receipt.Proposals[0].ID {
				t.Fatalf("late extraction revived or duplicated the decided todo: %+v %v", snapshot, err)
			}
			if decision == "confirm" && len(snapshot.ConfirmedTodos) != 1 || decision == "dismiss" && len(snapshot.DismissedTodos) != 1 {
				t.Fatalf("late extraction lost the user's decision: %+v", snapshot)
			}
		})
	}
}

func TestMixedNoteEditRetiresOldBackgroundExtraction(t *testing.T) {
	c, store, extractor, _ := noteProcessingFixture(t)
	ctx := context.Background()
	first, err := c.CreateNoteDocument(ctx, "TODO: Review the old draft\nAfter the meeting, send the revised draft.")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-extractor.started:
	case <-time.After(time.Second):
		t.Fatal("first revision did not start background extraction")
	}
	second, err := c.UpdateNoteDocument(ctx, first.ID, first.Revision, "TODO: Review the new draft\nAfter the meeting, send the revised draft.")
	if err != nil || second.SourceID == first.SourceID {
		t.Fatalf("note edit failed: %+v %v", second, err)
	}
	extractor.unblock()
	select {
	case <-extractor.started:
	case <-time.After(3 * time.Second):
		t.Fatal("new revision did not reach background extraction")
	}
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	date := second.UpdatedAt.In(time.Local).Format("2006-01-02")
	snapshot, found, err := store.GetTodaySnapshot(ctx, date)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	var inferred bool
	for _, candidate := range snapshot.TodoCandidates {
		if strings.Contains(candidate.Text, "revised draft") {
			if len(candidate.SourceIDs) != 1 || candidate.SourceIDs[0] != second.SourceID {
				t.Fatalf("old revision published a late suggestion: %+v", candidate)
			}
			inferred = true
		}
	}
	if !inferred {
		t.Fatalf("new revision lost its implicit suggestion: %+v", snapshot.TodoCandidates)
	}
}

func TestExplicitNoteSuggestionsContinuePastModelPageSize(t *testing.T) {
	c, store, _, path := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	var note strings.Builder
	for i := 0; i < 9; i++ {
		fmt.Fprintf(&note, "TODO: Complete synthetic item %d\n", i)
	}
	receipt, err := c.AddNote(note.String())
	if err != nil || !receipt.ProposalsPaged {
		t.Fatalf("receipt did not disclose its proposal page: %+v %v", receipt, err)
	}
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 9 {
		t.Fatalf("nine explicit tasks were not all saved: count=%d found=%t err=%v", len(snapshot.TodoCandidates), found, err)
	}
	c.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	snapshot, found, err = reopened.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 9 {
		t.Fatalf("reopen lost paged suggestions: count=%d found=%t err=%v", len(snapshot.TodoCandidates), found, err)
	}
	for _, candidate := range snapshot.TodoCandidates {
		if len(candidate.SourceIDs) != 1 || candidate.SourceIDs[0] != receipt.SourceID {
			t.Fatalf("paged suggestion lost source attribution: %+v", candidate)
		}
	}
	other, err := notes.NewService(reopened, nil, nil).AddReceipt(context.Background(), "TODO: Keep unrelated work")
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.DeleteObservationRecord(context.Background(), receipt.SourceID); err != nil {
		t.Fatal(err)
	}
	snapshot, found, err = reopened.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 1 || len(snapshot.TodoCandidates[0].SourceIDs) != 1 || snapshot.TodoCandidates[0].SourceIDs[0] != other.SourceID {
		t.Fatalf("source erasure retained a paged suggestion or removed unrelated work: %+v %v", snapshot.TodoCandidates, err)
	}
}

func TestExplicitNoteSuggestionCapacityIsReportedWithoutLosingSource(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	var note strings.Builder
	for i := 0; i < 65; i++ {
		fmt.Fprintf(&note, "TODO: Complete synthetic item %d\n", i)
	}
	receipt, err := c.AddNote(note.String())
	if err != nil || receipt.Processing != notes.ProcessingState("suggestion_capacity") {
		t.Fatalf("capacity was not reported in save receipt: %+v %v", receipt, err)
	}
	source, found, err := store.GetObservation(context.Background(), receipt.SourceID)
	if err != nil || !found || source.Text() != note.String() {
		t.Fatal("capacity discarded original note", found, err)
	}
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 64 {
		t.Fatalf("capacity discarded admitted candidates: count=%d found=%t err=%v", len(snapshot.TodoCandidates), found, err)
	}
}

func TestBackgroundModelSuggestionDoesNotDisappearBehindEightExplicitTodos(t *testing.T) {
	c, store, extractor, _ := noteProcessingFixture(t)
	var note strings.Builder
	for i := 0; i < 8; i++ {
		fmt.Fprintf(&note, "TODO: Complete synthetic item %d\n", i)
	}
	note.WriteString("After our meeting, send the revised draft.\n")
	receipt, err := c.AddNote(note.String())
	if err != nil || receipt.Processing != notes.ProcessingQueued {
		t.Fatal(receipt, err)
	}
	select {
	case <-extractor.started:
	case <-time.After(time.Second):
		t.Fatal("background inference did not start")
	}
	extractor.unblock()
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 9 {
		t.Fatalf("model suggestion was dropped behind explicit todos: count=%d found=%t err=%v", len(snapshot.TodoCandidates), found, err)
	}
}

func TestNoteDocumentReportsSuggestionCapacity(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	var note strings.Builder
	for i := 0; i < 65; i++ {
		fmt.Fprintf(&note, "TODO: Complete synthetic document item %d\n", i)
	}
	document, err := c.CreateNoteDocument(context.Background(), note.String())
	if err != nil || !document.SuggestionCapacity {
		t.Fatalf("document save hid suggestion capacity: %+v %v", document, err)
	}
	source, found, err := store.GetObservation(context.Background(), document.SourceID)
	if err != nil || !found || source.Text() != note.String() {
		t.Fatal("document save lost the full original", found, err)
	}
}

type multiChunkNoteExtractor struct{}

func (multiChunkNoteExtractor) Extract(_ context.Context, source capture.SanitizedObservation) ([]notes.Proposal, error) {
	lines := strings.Split(strings.TrimSpace(source.Text()), "\n")
	if len(lines) > 8 {
		return nil, notes.ErrModelBudget
	}
	var result []notes.Proposal
	for _, line := range lines {
		if line != "" {
			result = append(result, notes.Proposal{Kind: notes.Task, Text: line})
		}
	}
	return result, nil
}

func TestBackgroundNoteChunksPersistBeyondFirstModelPageAfterReopen(t *testing.T) {
	c, store, _, path := noteProcessingFixture(t)
	c.notes.(*notes.Service).SetExtractor(multiChunkNoteExtractor{})
	var text strings.Builder
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&text, "Action item %02d\n", i)
	}
	receipt, err := c.AddNote(text.String())
	if err != nil || receipt.Processing != notes.ProcessingQueued {
		t.Fatal(receipt, err)
	}
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	c.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	snapshot, found, err := reopened.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 16 {
		t.Fatalf("later model chunk did not survive reopen: count=%d found=%t err=%v", len(snapshot.TodoCandidates), found, err)
	}
	for _, candidate := range snapshot.TodoCandidates {
		if len(candidate.SourceIDs) != 1 || candidate.SourceIDs[0] != receipt.SourceID {
			t.Fatalf("chunked suggestion lost its original source: %+v", candidate)
		}
	}
}

type saturatedSingleLineNoteExtractor struct{}

func (saturatedSingleLineNoteExtractor) Extract(context.Context, capture.SanitizedObservation) ([]notes.Proposal, error) {
	var proposals []notes.Proposal
	for i := 0; i < notes.MaxProposals; i++ {
		proposals = append(proposals, notes.Proposal{Kind: notes.Task, Text: fmt.Sprintf("Synthetic action %d", i)})
	}
	return proposals, nil
}

func TestSaturatedUnsplittableNotePersistsSuggestionsAndReportsIncomplete(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	c.notes.(*notes.Service).SetExtractor(saturatedSingleLineNoteExtractor{})
	receipt, err := c.AddNote("A single synthetic sentence with many possible actions.")
	if err != nil || receipt.Processing != notes.ProcessingQueued {
		t.Fatal(receipt, err)
	}
	status := waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "unavailable" && s.Pending == 0 })
	if status.ErrorCode != "suggestions_incomplete" {
		t.Fatalf("incomplete model coverage was hidden: %+v", status)
	}
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 8 {
		t.Fatalf("valid partial model suggestions were lost: count=%d found=%t err=%v", len(snapshot.TodoCandidates), found, err)
	}
	if got := backgroundWorkProblem(status.ErrorCode); !strings.Contains(got, "may be missing") {
		t.Fatalf("missing-coverage status was not actionable: %q", got)
	}
}

type fittingSaturatedNoteExtractor struct{}

func (fittingSaturatedNoteExtractor) Extract(_ context.Context, source capture.SanitizedObservation) ([]notes.Proposal, error) {
	lines := strings.Split(strings.TrimSpace(source.Text()), "\n")
	var result []notes.Proposal
	for _, line := range lines {
		if line != "" && len(result) < notes.MaxProposals {
			result = append(result, notes.Proposal{Kind: notes.Task, Text: line})
		}
	}
	return result, nil
}

func TestBackgroundSaturatedFittingNoteFindsLaterSuggestions(t *testing.T) {
	c, store, _, path := noteProcessingFixture(t)
	c.notes.(*notes.Service).SetExtractor(fittingSaturatedNoteExtractor{})
	var text strings.Builder
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&text, "Action item %02d\n", i)
	}
	receipt, err := c.AddNote(text.String())
	if err != nil || receipt.Processing != notes.ProcessingQueued {
		t.Fatal(receipt, err)
	}
	waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "ready" && s.Pending == 0 })
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	c.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	snapshot, found, err := reopened.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 16 {
		t.Fatalf("later saturated-response suggestions did not survive reopen: count=%d found=%t err=%v", len(snapshot.TodoCandidates), found, err)
	}
	for _, candidate := range snapshot.TodoCandidates {
		if len(candidate.SourceIDs) != 1 || candidate.SourceIDs[0] != receipt.SourceID {
			t.Fatalf("suggestion lost source attribution: %+v", candidate)
		}
	}
}
