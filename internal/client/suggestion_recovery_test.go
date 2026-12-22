package client

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/today"
)

// waitForRecoveredSuggestion re-reads the day on either signal that makes the
// desktop reload it. The recovery pass announces a suggestion it put back as a
// task change; the note worker announces one it saved as a note-processing
// change, and nothing else is sent for it.
func waitForRecoveredSuggestion(t *testing.T, c *Client, store *durable.Store, date, sourceID, text string) today.Snapshot {
	t.Helper()
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	for {
		snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
		if err != nil || !found {
			t.Fatal(found, err)
		}
		for _, candidate := range snapshot.TodoCandidates {
			if candidate.Text == text && len(candidate.SourceIDs) == 1 && candidate.SourceIDs[0] == sourceID {
				return snapshot
			}
		}
		select {
		case <-c.TaskChanges():
		case <-c.NoteProcessingChanges():
		case <-deadline.C:
			t.Fatalf("saved overflow suggestion did not recover: candidate_count=%d", len(snapshot.TodoCandidates))
		}
	}
}

func TestConfirmedSuggestionRecoversOtherNoteOverflowAfterReopen(t *testing.T) {
	c, store, _, path := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	var text strings.Builder
	for i := 0; i < 64; i++ {
		fmt.Fprintf(&text, "TODO: Complete first-note item %02d\n", i)
	}
	first, err := c.AddNote(text.String())
	if err != nil {
		t.Fatal(err)
	}
	overflow, err := c.AddNote("TODO: Keep the second-note overflow task")
	if err != nil || overflow.Processing != notes.ProcessingSuggestionCapacity {
		t.Fatalf("fixture did not fill Today: %+v %v", overflow, err)
	}
	date := first.CreatedAt.In(time.Local).Format("2006-01-02")
	c.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	again := NewClient(reopened).WithNotes(notes.NewService(reopened, nil, nil))
	defer func() { again.Close(); _ = reopened.Close() }()
	snapshot, found, err := reopened.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 64 {
		t.Fatal(found, len(snapshot.TodoCandidates), err)
	}
	accepted := todayTaskCandidate(date, snapshot.TodoCandidates[0])
	epoch, stable := again.BeginMemoryRead()
	if !stable {
		t.Fatal("memory not stable")
	}
	if _, err := again.confirmTodayTaskAtEpoch(context.Background(), accepted, epoch); err != nil {
		t.Fatal(err)
	}
	snapshot = waitForRecoveredSuggestion(t, again, reopened, date, overflow.SourceID, "Keep the second-note overflow task")
	if len(snapshot.ConfirmedTodos) != 1 || snapshot.ConfirmedTodos[0].ID != accepted.ID || len(snapshot.TodoCandidates) != 64 {
		t.Fatalf("recovery changed the user's confirmation or lost rows: %+v", snapshot)
	}
	view, err := again.Today(date)
	if err != nil || len(view.Snapshot.TodoCandidates) != 64 {
		t.Fatalf("Today did not expose recovered suggestions: count=%d err=%v", len(view.Snapshot.TodoCandidates), err)
	}
	visible := false
	for _, candidate := range view.Snapshot.TodoCandidates {
		visible = visible || candidate.Text == "Keep the second-note overflow task" && len(candidate.SourceIDs) == 1 && candidate.SourceIDs[0] == overflow.SourceID
	}
	if !visible {
		t.Fatal("Today hid the recovered source-linked suggestion")
	}
	again.Close()
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	finalStore, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = finalStore.Close() }()
	final, found, err := finalStore.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(final.TodoCandidates) != 64 || len(final.ConfirmedTodos) != 1 {
		t.Fatalf("recovered suggestions or confirmation did not survive reopen: candidates=%d confirmed=%d err=%v", len(final.TodoCandidates), len(final.ConfirmedTodos), err)
	}
}

func TestDismissedSuggestionRecoversSameNoteOverflow(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	var text strings.Builder
	for i := 0; i < 65; i++ {
		fmt.Fprintf(&text, "TODO: Complete item %02d\n", i)
	}
	receipt, err := c.AddNote(text.String())
	if err != nil || receipt.Processing != notes.ProcessingSuggestionCapacity {
		t.Fatal(receipt, err)
	}
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	snapshot, _, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || len(snapshot.TodoCandidates) != 64 {
		t.Fatal(len(snapshot.TodoCandidates), err)
	}
	accepted := todayTaskCandidate(date, snapshot.TodoCandidates[0])
	epoch, stable := c.BeginMemoryRead()
	if !stable {
		t.Fatal("memory not stable")
	}
	if err := c.dismissTodayTaskAtEpoch(context.Background(), accepted, epoch); err != nil {
		t.Fatal(err)
	}
	snapshot = waitForRecoveredSuggestion(t, c, store, date, receipt.SourceID, "Complete item 64")
	if len(snapshot.DismissedTodos) != 1 || snapshot.DismissedTodos[0].ID != accepted.ID {
		t.Fatalf("recovery lost the user's dismissal: %+v", snapshot.DismissedTodos)
	}
	for _, candidate := range snapshot.TodoCandidates {
		if candidate.ID == accepted.ID {
			t.Fatal("dismissed candidate was restored")
		}
	}
}

func TestSuggestionRecoveryAfterTimeZoneChangeUsesSavedDay(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	c, store, _, _ := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	at := time.Date(2026, 11, 22, 0, 30, 0, 0, time.UTC)
	c.WithNotes(notes.NewService(store, nil, func() time.Time { return at }))
	var text strings.Builder
	for i := 0; i < 65; i++ {
		fmt.Fprintf(&text, "TODO: Travel item %02d\n", i)
	}
	receipt, err := c.AddNote(text.String())
	if err != nil || receipt.Processing != notes.ProcessingSuggestionCapacity {
		t.Fatal(receipt, err)
	}
	const date = "2026-11-22"
	snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 64 {
		t.Fatal(found, len(snapshot.TodoCandidates), err)
	}
	t.Setenv("TZ", "America/New_York")
	epoch, stable := c.BeginMemoryRead()
	if !stable {
		t.Fatal("memory not stable")
	}
	if err := c.dismissTodayTaskAtEpoch(context.Background(), todayTaskCandidate(date, snapshot.TodoCandidates[0]), epoch); err != nil {
		t.Fatal(err)
	}
	snapshot = waitForRecoveredSuggestion(t, c, store, date, receipt.SourceID, "Travel item 64")
	if len(snapshot.DismissedTodos) != 1 || snapshot.Zone != "Europe/Brussels" {
		t.Fatalf("recovery changed the saved day or dismissal: %+v", snapshot)
	}
	if _, found, err := store.GetTodaySnapshot(context.Background(), "2026-11-21"); err != nil || found {
		t.Fatalf("recovery created another day: found=%t err=%v", found, err)
	}
}

func TestSuggestionRecoveryAfterAnotherNoteChangesDayZone(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	c, store, _, _ := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	firstAt := time.Date(2026, 11, 22, 21, 30, 0, 0, time.UTC)
	c.WithNotes(notes.NewService(store, nil, func() time.Time { return firstAt }))
	var text strings.Builder
	for i := 0; i < 65; i++ {
		fmt.Fprintf(&text, "TODO: First city overflow %02d\n", i)
	}
	first, err := c.AddNote(text.String())
	if err != nil || first.Processing != notes.ProcessingSuggestionCapacity {
		t.Fatal(first, err)
	}
	t.Setenv("TZ", "America/New_York")
	secondAt := time.Date(2026, 11, 23, 1, 30, 0, 0, time.UTC)
	c.WithNotes(notes.NewService(store, nil, func() time.Time { return secondAt }))
	if _, err := c.AddNote("A second note saved in another time zone."); err != nil {
		t.Fatal(err)
	}
	const date = "2026-11-22"
	snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || snapshot.Zone != "America/New_York" || len(snapshot.TodoCandidates) != 64 {
		t.Fatal(found, snapshot.Zone, len(snapshot.TodoCandidates), err)
	}
	epoch, stable := c.BeginMemoryRead()
	if !stable {
		t.Fatal("memory not stable")
	}
	if err := c.dismissTodayTaskAtEpoch(context.Background(), todayTaskCandidate(date, snapshot.TodoCandidates[0]), epoch); err != nil {
		t.Fatal(err)
	}
	snapshot = waitForRecoveredSuggestion(t, c, store, date, first.SourceID, "First city overflow 64")
	if len(snapshot.DismissedTodos) != 1 || snapshot.Zone != "America/New_York" {
		t.Fatalf("review or later zone was lost: %+v", snapshot)
	}
}

func TestSuggestionRecoveryReportsUnknownLegacyZone(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	var text strings.Builder
	for i := 0; i < 65; i++ {
		fmt.Fprintf(&text, "TODO: Legacy zone item %02d\n", i)
	}
	receipt, err := c.AddNote(text.String())
	if err != nil || receipt.Processing != notes.ProcessingSuggestionCapacity {
		t.Fatal(receipt, err)
	}
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || !found || len(snapshot.TodoCandidates) != 64 {
		t.Fatal(found, len(snapshot.TodoCandidates), err)
	}
	snapshot.Zone = "Local"
	if err := store.PutTodaySnapshot(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	epoch, stable := c.BeginMemoryRead()
	if !stable {
		t.Fatal("memory not stable")
	}
	if err := c.dismissTodayTaskAtEpoch(context.Background(), todayTaskCandidate(date, snapshot.TodoCandidates[0]), epoch); err != nil {
		t.Fatal(err)
	}
	waitNoteProcessing(t, c, func(status NoteProcessingStatus) bool {
		return status.State == "unavailable" && status.ErrorCode == "suggestions_unavailable"
	})
	snapshot, _, err = store.GetTodaySnapshot(context.Background(), date)
	if err != nil || len(snapshot.TodoCandidates) != 63 || len(snapshot.DismissedTodos) != 1 {
		t.Fatalf("legacy zone was treated as known: candidates=%d dismissed=%d err=%v", len(snapshot.TodoCandidates), len(snapshot.DismissedTodos), err)
	}
}

type blockedRecoveryRepository struct {
	*durable.Store
	target      string
	started     chan struct{}
	release     chan struct{}
	once        sync.Once
	releaseOnce sync.Once
}

func (r *blockedRecoveryRepository) unblock() { r.releaseOnce.Do(func() { close(r.release) }) }

func (r *blockedRecoveryRepository) GetObservationWithCaptureTime(ctx context.Context, id string) (capture.SanitizedObservation, time.Time, bool, error) {
	if id == r.target {
		r.once.Do(func() { close(r.started) })
		<-r.release // Deliberately ignores cancellation before touching storage.
	}
	return r.Store.GetObservationWithCaptureTime(ctx, id)
}

func TestSuggestionRecoveryCannotRestoreDeletedNote(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	var text strings.Builder
	for i := 0; i < 65; i++ {
		fmt.Fprintf(&text, "TODO: Complete item %02d\n", i)
	}
	receipt, err := c.AddNote(text.String())
	if err != nil || receipt.Processing != notes.ProcessingSuggestionCapacity {
		t.Fatal(receipt, err)
	}
	blocked := &blockedRecoveryRepository{Store: store, target: receipt.SourceID, started: make(chan struct{}), release: make(chan struct{})}
	defer blocked.unblock()
	c.WithNotes(notes.NewService(blocked, nil, nil))
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	c.suggestionRecoveryMu.Lock()
	c.suggestionRecoveryErrors = map[string]bool{date: true}
	c.suggestionRecoveryMu.Unlock()
	snapshot, _, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || len(snapshot.TodoCandidates) != 64 {
		t.Fatal(len(snapshot.TodoCandidates), err)
	}
	accepted := todayTaskCandidate(date, snapshot.TodoCandidates[0])
	epoch, stable := c.BeginMemoryRead()
	if !stable {
		t.Fatal("memory not stable")
	}
	if err := c.dismissTodayTaskAtEpoch(context.Background(), accepted, epoch); err != nil {
		t.Fatal(err)
	}
	select {
	case <-blocked.started:
	case <-time.After(3 * time.Second):
		t.Fatal("recovery did not start")
	}
	if _, err := c.DeleteSource(receipt.SourceID); err != nil {
		t.Fatal(err)
	}
	blocked.unblock()
	status := waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.Pending == 0 })
	if status.State == "unavailable" {
		t.Fatalf("intentional erasure left a stale recovery error: %+v", status)
	}
	if _, found, err := store.GetObservation(context.Background(), receipt.SourceID); err != nil || found {
		t.Fatal("deleted note returned", found, err)
	}
	current, found, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil {
		t.Fatal(err)
	}
	if found {
		for _, candidate := range current.TodoCandidates {
			for _, id := range candidate.SourceIDs {
				if id == receipt.SourceID {
					t.Fatal("recovery restored a deleted source suggestion")
				}
			}
		}
	}
}

func TestSuggestionRecoveryStatusIsVisibleWithoutModel(t *testing.T) {
	c := NewClient(nil)
	defer c.Close()
	c.suggestionRecoveryMu.Lock()
	c.suggestionRecoveryRunning = true
	c.suggestionRecoveryActive = true
	c.suggestionRecoveryPending = map[string]uint64{"2026-11-20": 1}
	c.suggestionRecoveryMu.Unlock()
	status := c.NoteProcessingStatus()
	if status.State != "processing" || status.Pending != 2 {
		t.Fatalf("recovery work not visible in note status: %+v", status)
	}
	group := c.BackgroundWorkStatus().Groups[2]
	if !group.Enabled || group.State != "running" || group.Running != 1 || group.Queued != 1 {
		t.Fatalf("deterministic recovery hidden when model is disabled: %+v", group)
	}
	c.suggestionRecoveryMu.Lock()
	c.suggestionRecoveryRunning = false
	c.suggestionRecoveryActive = false
	c.suggestionRecoveryErrors = map[string]bool{"2026-11-20": true}
	clear(c.suggestionRecoveryPending)
	c.suggestionRecoveryMu.Unlock()
	status = c.NoteProcessingStatus()
	if status.State != "unavailable" || status.ErrorCode != "suggestions_unavailable" {
		t.Fatalf("recovery failure was hidden: %+v", status)
	}
}

func TestLegacyConfirmationRecoversSameNoteOverflow(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	var text strings.Builder
	for i := 0; i < 65; i++ {
		fmt.Fprintf(&text, "TODO: Complete legacy item %02d\n", i)
	}
	receipt, err := c.AddNote(text.String())
	if err != nil || receipt.Processing != notes.ProcessingSuggestionCapacity {
		t.Fatal(receipt, err)
	}
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	snapshot, _, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || len(snapshot.TodoCandidates) != 64 {
		t.Fatal(len(snapshot.TodoCandidates), err)
	}
	if err := c.ConfirmProposal(date, snapshot.TodoCandidates[0].ID); err != nil {
		t.Fatal(err)
	}
	waitForRecoveredSuggestion(t, c, store, date, receipt.SourceID, "Complete legacy item 64")
}

type failOnceRecoveryRepository struct {
	*durable.Store
	target string
	failed atomic.Bool
}

func (r *failOnceRecoveryRepository) GetObservationWithCaptureTime(ctx context.Context, id string) (capture.SanitizedObservation, time.Time, bool, error) {
	if id == r.target && r.failed.CompareAndSwap(false, true) {
		return capture.SanitizedObservation{}, time.Time{}, false, errors.New("synthetic read failure")
	}
	return r.Store.GetObservationWithCaptureTime(ctx, id)
}

func TestSuggestionRecoveryRetriesAfterTransientReadFailure(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	var text strings.Builder
	for i := 0; i < 65; i++ {
		fmt.Fprintf(&text, "TODO: Retry item %02d\n", i)
	}
	receipt, err := c.AddNote(text.String())
	if err != nil || receipt.Processing != notes.ProcessingSuggestionCapacity {
		t.Fatal(receipt, err)
	}
	repo := &failOnceRecoveryRepository{Store: store, target: receipt.SourceID}
	c.WithNotes(notes.NewService(repo, nil, nil))
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	snapshot, _, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || len(snapshot.TodoCandidates) != 64 {
		t.Fatal(len(snapshot.TodoCandidates), err)
	}
	epoch, stable := c.BeginMemoryRead()
	if !stable {
		t.Fatal("memory not stable")
	}
	if err := c.dismissTodayTaskAtEpoch(context.Background(), todayTaskCandidate(date, snapshot.TodoCandidates[0]), epoch); err != nil {
		t.Fatal(err)
	}
	status := waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "unavailable" && s.Pending == 0 })
	if status.ErrorCode != "suggestions_unavailable" {
		t.Fatal(status)
	}
	snapshot, _, err = store.GetTodaySnapshot(context.Background(), date)
	if err != nil || len(snapshot.TodoCandidates) != 63 {
		t.Fatal(len(snapshot.TodoCandidates), err)
	}
	if err := c.dismissTodayTaskAtEpoch(context.Background(), todayTaskCandidate(date, snapshot.TodoCandidates[0]), epoch); err != nil {
		t.Fatal(err)
	}
	waitForRecoveredSuggestion(t, c, store, date, receipt.SourceID, "Retry item 64")
}

func TestSuggestionRecoveryHandlesTwoReviewsDuringOneScan(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	var text strings.Builder
	for i := 0; i < 66; i++ {
		fmt.Fprintf(&text, "TODO: Concurrent item %02d\n", i)
	}
	receipt, err := c.AddNote(text.String())
	if err != nil || receipt.Processing != notes.ProcessingSuggestionCapacity {
		t.Fatal(receipt, err)
	}
	blocked := &blockedRecoveryRepository{Store: store, target: receipt.SourceID, started: make(chan struct{}), release: make(chan struct{})}
	defer blocked.unblock()
	c.WithNotes(notes.NewService(blocked, nil, nil))
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	snapshot, _, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || len(snapshot.TodoCandidates) != 64 {
		t.Fatal(len(snapshot.TodoCandidates), err)
	}
	epoch, stable := c.BeginMemoryRead()
	if !stable {
		t.Fatal("memory not stable")
	}
	first := todayTaskCandidate(date, snapshot.TodoCandidates[0])
	second := todayTaskCandidate(date, snapshot.TodoCandidates[1])
	if err := c.dismissTodayTaskAtEpoch(context.Background(), first, epoch); err != nil {
		t.Fatal(err)
	}
	select {
	case <-blocked.started:
	case <-time.After(3 * time.Second):
		t.Fatal("recovery did not start")
	}
	if err := c.dismissTodayTaskAtEpoch(context.Background(), second, epoch); err != nil {
		t.Fatal(err)
	}
	blocked.unblock()
	waitForRecoveredSuggestion(t, c, store, date, receipt.SourceID, "Concurrent item 64")
	current := waitForRecoveredSuggestion(t, c, store, date, receipt.SourceID, "Concurrent item 65")
	if len(current.TodoCandidates) != 64 || len(current.DismissedTodos) != 2 {
		t.Fatalf("overlapping reviews lost or resurrected suggestions: candidates=%d dismissed=%d", len(current.TodoCandidates), len(current.DismissedTodos))
	}
}

func TestSuggestionRecoveryContinuesAcrossMultipleReviews(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	var text strings.Builder
	for i := 0; i < 70; i++ {
		fmt.Fprintf(&text, "TODO: Continue item %02d\n", i)
	}
	receipt, err := c.AddNote(text.String())
	if err != nil || receipt.Processing != notes.ProcessingSuggestionCapacity {
		t.Fatal(receipt, err)
	}
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	epoch, stable := c.BeginMemoryRead()
	if !stable {
		t.Fatal("memory not stable")
	}
	for i := 0; i < 6; i++ {
		snapshot, found, err := store.GetTodaySnapshot(context.Background(), date)
		if err != nil || !found || len(snapshot.TodoCandidates) != 64 {
			t.Fatal(found, len(snapshot.TodoCandidates), err)
		}
		if err := c.dismissTodayTaskAtEpoch(context.Background(), todayTaskCandidate(date, snapshot.TodoCandidates[0]), epoch); err != nil {
			t.Fatal(err)
		}
		snapshot = waitForRecoveredSuggestion(t, c, store, date, receipt.SourceID, fmt.Sprintf("Continue item %02d", 64+i))
		if len(snapshot.DismissedTodos) != i+1 {
			t.Fatalf("dismissal receipt lost after review %d", i+1)
		}
	}
}

type unknownTimeRecoveryRepository struct{ *durable.Store }

func (*unknownTimeRecoveryRepository) IsObservationTimeKnown(time.Time) bool { return false }

func TestSuggestionRecoveryReportsUnknownSourceTime(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	var text strings.Builder
	for i := 0; i < 65; i++ {
		fmt.Fprintf(&text, "TODO: Unknown-time item %02d\n", i)
	}
	receipt, err := c.AddNote(text.String())
	if err != nil || receipt.Processing != notes.ProcessingSuggestionCapacity {
		t.Fatal(receipt, err)
	}
	c.WithNotes(notes.NewService(&unknownTimeRecoveryRepository{store}, nil, nil))
	date := receipt.CreatedAt.In(time.Local).Format("2006-01-02")
	snapshot, _, err := store.GetTodaySnapshot(context.Background(), date)
	if err != nil || len(snapshot.TodoCandidates) != 64 {
		t.Fatal(len(snapshot.TodoCandidates), err)
	}
	epoch, stable := c.BeginMemoryRead()
	if !stable {
		t.Fatal("memory not stable")
	}
	if err := c.dismissTodayTaskAtEpoch(context.Background(), todayTaskCandidate(date, snapshot.TodoCandidates[0]), epoch); err != nil {
		t.Fatal(err)
	}
	status := waitNoteProcessing(t, c, func(s NoteProcessingStatus) bool { return s.State == "unavailable" && s.Pending == 0 })
	if status.ErrorCode != "suggestions_unavailable" {
		t.Fatal(status)
	}
	snapshot, _, err = store.GetTodaySnapshot(context.Background(), date)
	if err != nil || len(snapshot.TodoCandidates) != 63 {
		t.Fatalf("unknown source time was assigned to a day: count=%d err=%v", len(snapshot.TodoCandidates), err)
	}
}

func TestSuggestionRecoveryAlternatesBetweenBackloggedNotes(t *testing.T) {
	c, store, _, _ := noteProcessingFixture(t)
	c.localAI.mu.Lock()
	c.localAI.settings.Enabled = false
	c.localAI.mu.Unlock()
	var firstText, secondText strings.Builder
	for i := 0; i < 70; i++ {
		fmt.Fprintf(&firstText, "TODO: Fair A item %02d\n", i)
	}
	for i := 0; i < 6; i++ {
		fmt.Fprintf(&secondText, "TODO: Fair B item %02d\n", i)
	}
	first, err := c.AddNote(firstText.String())
	if err != nil || first.Processing != notes.ProcessingSuggestionCapacity {
		t.Fatal(first, err)
	}
	second, err := c.AddNote(secondText.String())
	if err != nil || second.Processing != notes.ProcessingSuggestionCapacity {
		t.Fatal(second, err)
	}
	date := first.CreatedAt.In(time.Local).Format("2006-01-02")
	epoch, stable := c.BeginMemoryRead()
	if !stable {
		t.Fatal("memory not stable")
	}
	dismiss := func(text string) {
		t.Helper()
		snapshot, _, err := store.GetTodaySnapshot(context.Background(), date)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range snapshot.TodoCandidates {
			if item.Text == text {
				if err := c.dismissTodayTaskAtEpoch(context.Background(), todayTaskCandidate(date, item), epoch); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
		t.Fatalf("fixture candidate missing: %s", text)
	}
	waitEither := func() string {
		t.Helper()
		deadline := time.NewTimer(8 * time.Second)
		defer deadline.Stop()
		for {
			snapshot, _, err := store.GetTodaySnapshot(context.Background(), date)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range snapshot.TodoCandidates {
				if item.Text == "Fair A item 64" {
					return "A"
				}
				if item.Text == "Fair B item 00" {
					return "B"
				}
			}
			select {
			case <-c.TaskChanges():
			case <-deadline.C:
				t.Fatal("no overflow suggestion recovered")
			}
		}
	}
	dismiss("Fair A item 00")
	firstSource := waitEither()
	dismiss("Fair A item 01")
	if firstSource == "A" {
		waitForRecoveredSuggestion(t, c, store, date, second.SourceID, "Fair B item 00")
	} else {
		waitForRecoveredSuggestion(t, c, store, date, first.SourceID, "Fair A item 64")
	}
}
