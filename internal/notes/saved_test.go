package notes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/model"
)

type savedRepository struct {
	mu                         sync.Mutex
	source                     capture.SanitizedObservation
	at                         time.Time
	present                    bool
	noteWrites, proposalWrites int
	proposals                  []Proposal
}

func (r *savedRepository) SaveNote(_ context.Context, source capture.SanitizedObservation, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.source, r.at, r.present = source, at, true
	r.noteWrites++
	return nil
}
func (r *savedRepository) GetObservationWithCaptureTime(_ context.Context, id string) (capture.SanitizedObservation, time.Time, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.source, r.at, r.present && r.source.ContentID() == id, nil
}
func (r *savedRepository) SaveProposals(ctx context.Context, id string, proposals []Proposal) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !r.present || r.source.ContentID() != id {
		return ErrSourceUnavailable
	}
	r.proposalWrites++
	r.proposals = append([]Proposal(nil), proposals...)
	return nil
}

func (r *savedRepository) SaveProposalsInWindow(ctx context.Context, id string, proposals []Proposal, start, end time.Time) error {
	return r.SaveProposals(ctx, id, proposals)
}

type unscopedSavedRepository struct{ repo *savedRepository }

func (r unscopedSavedRepository) SaveNote(ctx context.Context, source capture.SanitizedObservation, at time.Time) error {
	return r.repo.SaveNote(ctx, source, at)
}
func (r unscopedSavedRepository) SaveProposals(ctx context.Context, id string, proposals []Proposal) error {
	return r.repo.SaveProposals(ctx, id, proposals)
}
func (r unscopedSavedRepository) GetObservationWithCaptureTime(ctx context.Context, id string) (capture.SanitizedObservation, time.Time, bool, error) {
	return r.repo.GetObservationWithCaptureTime(ctx, id)
}

type unavailableSaveDayRepository struct{ *savedRepository }

func (*unavailableSaveDayRepository) NoteSaveWindow(context.Context, string, time.Time) (time.Time, time.Time, bool, error) {
	return time.Time{}, time.Time{}, false, ErrWindowedSuggestionsUnavailable
}
func (*unavailableSaveDayRepository) SaveProposalsForSighting(context.Context, string, []Proposal, time.Time, time.Time, time.Time) error {
	return nil
}

func TestNoteReceiptDoesNotGuessWhenSaveDayUnavailable(t *testing.T) {
	for _, text := range []string{"TODO: Save the report", "A note that may need model interpretation."} {
		repo := &unavailableSaveDayRepository{savedRepository: &savedRepository{}}
		service := NewService(repo, nil, nil)
		result, err := service.AddReceipt(context.Background(), text)
		if err != nil || result.SourceID == "" || result.Processing != ProcessingSuggestionsUnavailable || repo.noteWrites != 1 || repo.proposalWrites != 0 {
			t.Fatalf("unavailable save day was ignored: %+v notes=%d proposals=%d err=%v", result, repo.noteWrites, repo.proposalWrites, err)
		}
	}
}

type ignoringSavedExtractor struct{ started, release chan struct{} }

func (e ignoringSavedExtractor) Extract(context.Context, capture.SanitizedObservation) ([]Proposal, error) {
	close(e.started)
	<-e.release
	return []Proposal{{Kind: Task, Text: "Send the revised draft"}}, nil
}

func TestProcessSavedNoteUsesOriginalEvidenceAndTimestampWithoutSavingAgain(t *testing.T) {
	repo := &savedRepository{}
	at := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	service := NewService(repo, testExtractor{proposals: []Proposal{{Kind: Task, Text: "Send the revised draft"}}}, func() time.Time { return at })
	receipt, err := service.AddReceipt(context.Background(), "After the meeting, send the revised draft.")
	if err != nil {
		t.Fatal(err)
	}
	processed, err := service.ProcessSavedNote(context.Background(), receipt.SourceID)
	if err != nil || processed.Processing != ProcessingModel || repo.noteWrites != 1 || repo.proposalWrites != 1 || len(processed.Proposals) != 1 || !processed.Proposals[0].CreatedAt.Equal(at) || processed.Proposals[0].SourceID != receipt.SourceID || processed.Proposals[0].Confirmed {
		t.Fatal("saved-source processing changed evidence or lost provenance", processed, err)
	}
}

func TestProcessSavedNoteRejectsIgnoredCancellationDeletionOrRetiredModel(t *testing.T) {
	for _, change := range []string{"cancellation", "deletion", "model retirement", "guard"} {
		t.Run(change, func(t *testing.T) {
			repo := &savedRepository{}
			extractor := ignoringSavedExtractor{started: make(chan struct{}), release: make(chan struct{})}
			service := NewService(repo, extractor, nil)
			receipt, err := service.AddReceipt(context.Background(), "After the meeting, send the revised draft.")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				var guards []CommitGuard
				if change == "guard" {
					guards = []CommitGuard{func(func() error) error { return context.Canceled }}
				}
				_, err := service.ProcessSavedNote(ctx, receipt.SourceID, guards...)
				done <- err
			}()
			select {
			case <-extractor.started:
			case <-time.After(time.Second):
				t.Fatal("synthetic processing did not enter extractor")
			}
			switch change {
			case "cancellation":
				cancel()
			case "deletion":
				repo.mu.Lock()
				repo.present = false
				repo.mu.Unlock()
			case "model retirement":
				service.SetExtractor(testExtractor{})
			}
			close(extractor.release)
			err = <-done
			if err == nil || repo.noteWrites != 1 || repo.proposalWrites != 0 {
				t.Fatal("late extraction wrote after invalidation", err)
			}
			if change == "deletion" && !errors.Is(err, ErrSourceUnavailable) {
				t.Fatal("deleted source not distinguished", err)
			}
		})
	}
}

// cancelledSavedExtractor answers only once its request has been cancelled,
// the way a provider does that notices the cancellation in time.
type cancelledSavedExtractor struct{ started chan struct{} }

func (e cancelledSavedExtractor) Extract(ctx context.Context, _ capture.SanitizedObservation) ([]Proposal, error) {
	close(e.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

// Replacing the model withdraws the work it was doing. The caller hears the
// same thing whether the provider noticed the cancellation in time (here) or
// ignored it and answered anyway (the test above).
func TestProcessSavedNoteReportsWorkWithdrawnWhenItsModelIsReplacedInTime(t *testing.T) {
	repo := &savedRepository{}
	extractor := cancelledSavedExtractor{started: make(chan struct{})}
	service := NewService(repo, extractor, nil)
	receipt, err := service.AddReceipt(context.Background(), "After the meeting, send the revised draft.")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := service.ProcessSavedNote(context.Background(), receipt.SourceID)
		done <- err
	}()
	select {
	case <-extractor.started:
	case <-time.After(time.Second):
		t.Fatal("synthetic processing did not enter extractor")
	}
	service.SetExtractor(testExtractor{})
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("replacing the model did not end its request")
	}
	if !errors.Is(err, context.Canceled) || repo.proposalWrites != 0 {
		t.Fatalf("a replaced model's work was not reported as withdrawn: err=%v proposal writes=%d", err, repo.proposalWrites)
	}
}

func TestSynchronousAddRejectsRetiredExtractorEvenIfProviderIgnoresCancellation(t *testing.T) {
	repo := &savedRepository{}
	extractor := ignoringSavedExtractor{started: make(chan struct{}), release: make(chan struct{})}
	service := NewService(repo, extractor, nil)
	done := make(chan Result, 1)
	errCh := make(chan error, 1)
	go func() {
		result, err := service.Add(context.Background(), "After the meeting, send the revised draft.")
		done <- result
		errCh <- err
	}()
	select {
	case <-extractor.started:
	case <-time.After(time.Second):
		t.Fatal("synthetic extraction did not start")
	}
	service.SetExtractor(nil)
	close(extractor.release)
	result := <-done
	if err := <-errCh; err != nil || result.SourceID == "" || result.Processing != ProcessingUnavailable || len(result.Proposals) != 0 || repo.proposalWrites != 0 || repo.noteWrites != 1 {
		t.Fatal("synchronous Add saved/returned retired model suggestions", result, err)
	}
}

func TestProcessSavedNotePreservesAppleDeferralWithoutRewritingSource(t *testing.T) {
	repo := &savedRepository{}
	service := NewService(repo, preemptedSavedExtractor{}, nil)
	receipt, err := service.AddReceipt(context.Background(), "After the meeting, send the revised draft.")
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.ProcessSavedNote(context.Background(), receipt.SourceID)
	if !errors.Is(err, model.ErrBackgroundPreempted) || repo.noteWrites != 1 || repo.proposalWrites != 0 {
		t.Fatal("saved-note deferral was swallowed or published", err)
	}
}

type preemptedSavedExtractor struct{}

func (preemptedSavedExtractor) Extract(context.Context, capture.SanitizedObservation) ([]Proposal, error) {
	return nil, model.ErrBackgroundPreempted
}

func TestSavedNoteReceiptGuardsEachSuggestionPage(t *testing.T) {
	repo := &savedRepository{}
	at := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	var text strings.Builder
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&text, "TODO: Complete item %02d\n", i)
	}
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", text.String(), MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveNote(context.Background(), source, at); err != nil {
		t.Fatal(err)
	}
	service := NewService(repo, nil, nil)
	invalidated := errors.New("memory changed")
	guards := 0
	result, err := service.ProcessSavedNoteReceipt(context.Background(), source.ContentID(), func(write func() error) error {
		guards++
		if guards == 2 {
			return invalidated
		}
		return write()
	})
	if !errors.Is(err, invalidated) || result.Processing != ProcessingSuggestionsUnavailable || guards != 2 || repo.proposalWrites != 1 || len(repo.proposals) != 8 {
		t.Fatalf("a later page crossed its publication guard: result=%+v guards=%d writes=%d err=%v", result, guards, repo.proposalWrites, err)
	}
}

func TestSavedNoteReceiptWindowUsesOriginalCaptureTime(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Brussels")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 3, 29, 0, 0, 0, 0, zone)
	end := start.AddDate(0, 0, 1)
	if end.Sub(start) != 23*time.Hour {
		t.Fatal("fixture does not cross the daylight-saving boundary")
	}
	repo := &savedRepository{}
	source, _ := capture.SanitizeObservation("sh.blur.notes", "local", "TODO: Review the release", MaxNoteBytes)
	if err := repo.SaveNote(context.Background(), source, start.Add(90*time.Minute)); err != nil {
		t.Fatal(err)
	}
	service := NewService(repo, nil, nil)
	if _, err := service.ProcessSavedNoteReceiptInWindow(context.Background(), source.ContentID(), end, end.AddDate(0, 0, 1)); !errors.Is(err, ErrSourceUnavailable) || repo.proposalWrites != 0 {
		t.Fatalf("out-of-day source was processed: writes=%d err=%v", repo.proposalWrites, err)
	}
	result, err := service.ProcessSavedNoteReceiptInWindow(context.Background(), source.ContentID(), start, end)
	if err != nil || len(result.Proposals) != 1 || result.Proposals[0].SourceID != source.ContentID() || repo.proposalWrites != 1 {
		t.Fatalf("in-day source was not processed: %+v writes=%d err=%v", result, repo.proposalWrites, err)
	}
}

type unknownTimeSavedRepository struct{ *savedRepository }

func (*unknownTimeSavedRepository) IsObservationTimeKnown(time.Time) bool { return false }

func TestSavedNoteReceiptWindowRejectsUnknownMigratedTime(t *testing.T) {
	at := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	repo := &unknownTimeSavedRepository{savedRepository: &savedRepository{}}
	source, _ := capture.SanitizeObservation("sh.blur.notes", "local", "TODO: Review the release", MaxNoteBytes)
	if err := repo.SaveNote(context.Background(), source, at); err != nil {
		t.Fatal(err)
	}
	service := NewService(repo, nil, nil)
	if _, err := service.ProcessSavedNoteReceiptInWindow(context.Background(), source.ContentID(), at.Add(-time.Hour), at.Add(time.Hour)); err == nil || repo.proposalWrites != 0 {
		t.Fatalf("unknown capture time was treated as observed: writes=%d err=%v", repo.proposalWrites, err)
	}
}

func TestSavedNoteReceiptWindowRequiresScopedWriter(t *testing.T) {
	at := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	repo := &savedRepository{}
	source, _ := capture.SanitizeObservation("sh.blur.notes", "local", "TODO: Review the release", MaxNoteBytes)
	if err := repo.SaveNote(context.Background(), source, at); err != nil {
		t.Fatal(err)
	}
	service := NewService(unscopedSavedRepository{repo: repo}, nil, nil)
	result, err := service.ProcessSavedNoteReceiptInWindow(context.Background(), source.ContentID(), at.Add(-time.Hour), at.Add(time.Hour))
	if !errors.Is(err, ErrWindowedSuggestionsUnavailable) || result.Processing != ProcessingSuggestionsUnavailable || repo.proposalWrites != 0 {
		t.Fatalf("unscoped writer was used: result=%+v writes=%d err=%v", result, repo.proposalWrites, err)
	}
}
