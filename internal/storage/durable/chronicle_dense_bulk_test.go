package durable

import (
	"context"
	"errors"
	"time"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
	"testing"
)

func TestDenseBulkChronicleErasurePreservesEvidence(t *testing.T) {
	t.Setenv("TZ", "UTC")
	s := openReplicaTestStore(t)
	row, dates, other, answer := seedDenseChronicle(t, s)
	if err := s.DeleteAllChronicles(context.Background()); err != nil {
		t.Fatalf("dense bulk recap cleanup failed: %v", err)
	}
	if got := explicitErasureEpoch(t, s, "all"); got != 1 {
		t.Fatalf("dense bulk intent epoch = %d, want 1", got)
	}
	if got := explicitErasureEpoch(t, s, row.HourID); got != 0 {
		t.Fatalf("bulk handoff invented hour intent epoch %d", got)
	}
	checkDenseChronicleRemoved(t, s, row, dates, other, answer)
}

func TestBulkChronicleErasureHidesQuestionsAndRejectsStaleRestoration(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, _, _, other := followupDependencyFixture(t, s, true)
	date, _ := localDate(row.Start.Add(10 * time.Minute))
	initial, _, err := s.GetTodaySnapshot(ctx, date)
	if err != nil || len(initial.Questions) != 1 {
		t.Fatal(err)
	}
	if err := s.AnswerQuestion(ctx, date, initial.Questions[0].ID, "Keep this authored answer.", row.Start.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	stale, _, err := s.GetTodaySnapshot(ctx, date)
	if err != nil {
		t.Fatal(err)
	}
	answerID := stale.Questions[0].AnswerSourceID
	ordinary := stale.Questions[0]
	ordinary.ID = "ordinary-authored-question"
	ordinary.Resolved = false
	ordinary.AnswerSourceID = ""
	stale.Questions = append(stale.Questions, ordinary)
	if err := s.PutTodaySnapshot(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	visible, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil || !found || len(visible.Questions) != 1 || visible.Questions[0].ID != ordinary.ID {
		t.Fatalf("incorrect visibility: %+v %v", visible.Questions, err)
	}
	if err := s.PutTodaySnapshot(ctx, stale); err != nil {
		t.Fatal(err)
	}
	visible, _, err = s.GetTodaySnapshot(ctx, date)
	if err != nil || len(visible.Questions) != 1 || visible.Questions[0].ID != ordinary.ID {
		t.Fatal("stale write restored erased question", err)
	}
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
	visible, _, err = s.GetTodaySnapshot(ctx, date)
	if err != nil || len(visible.Questions) != 1 || visible.Questions[0].ID != ordinary.ID {
		t.Fatal("lost ordinary question", err)
	}
	for _, id := range []string{other.ContentID(), answerID} {
		if _, found, err := s.GetObservation(ctx, id); err != nil || !found {
			t.Fatal("lost unrelated or authored source", found, err)
		}
	}
}

func TestBulkChronicleErasureResumesInterruptedIntent(t *testing.T) {
	t.Setenv("TZ", "UTC")
	for _, mode := range []string{"delete", "maintenance", "worker"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := openReplicaTestStore(t)
			row, _, _, _ := followupDependencyFixture(t, s, true)
			if err := s.beginChronicleErasure(ctx, true); err != nil {
				t.Fatal(err)
			}
			if err := s.deleteChronicleStaged(ctx, row.HourID, func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			var err error
			switch mode {
			case "delete":
				err = s.DeleteAllChronicles(ctx)
			case "maintenance":
				_, _, err = s.ResumeChronicleErasure(ctx)
			case "worker":
				_, err = s.PrepareChronicleRollupWork(ctx, "UTC")
			}
			if err != nil {
				t.Fatal("live retry failed", err)
			}
			if err := s.DeleteAllChronicles(ctx); err != nil {
				t.Fatal(err)
			}
			if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || found {
				t.Fatal("recap remained", found, err)
			}
		})
	}
}

func TestStaleBulkHandoffCannotEraseNewRecap(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, _, _, _ := followupDependencyFixture(t, s, true)
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	var epoch uint64
	if err := s.view(ctx, func(r bolt.Reader) error { var err error; epoch, err = s.rollupEpochReader(r); return err }); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
	if err := publishChronicleAfterFreshVisits(ctx, s, row); err != nil {
		t.Fatal(err)
	}
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	if worked, err := s.resumeDenseChronicleTarget(ctx, denseChronicleTarget{hour: row.HourID, epoch: epoch}); err != nil || worked {
		t.Fatal("stale handoff reported work", worked, err)
	}
	if err := s.Update(ctx, func(tx *Tx) error {
		_, found, err := tx.readChronicleForErasure(row.HourID)
		if !found {
			t.Error("stale handoff erased regenerated recap")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBulkErasureRecoversBothJournalsOnReopen(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xd5)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	row, _, _, other := followupDependencyFixture(t, s, true)
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteChronicleStaged(ctx, row.HourID, func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	date, _ := localDate(row.Start.Add(10 * time.Minute))
	snapshot, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil || !found || len(snapshot.Questions) != 0 {
		t.Fatal("question exposed after reopen", found, err)
	}
	if _, found, err := s.GetObservation(ctx, other.ContentID()); err != nil || !found {
		t.Fatal("lost unrelated evidence", found, err)
	}
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestCompetingDenseBulkWorkers(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, dates, other, answer := seedDenseChronicle(t, s)
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			_, _, err := s.ResumeChronicleErasure(ctx)
			errs <- err
		}()
	}
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal("concurrent maintenance failed", err)
		}
	}
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
	checkDenseChronicleRemoved(t, s, row, dates, other, answer)
}

func TestBulkRecoveryDoesNotResumeSourceIntent(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	_, source, _, _ := followupDependencyFixture(t, s, true)
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteSourceStaged(ctx, source.ContentID(), func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, _, err := s.ResumeChronicleErasure(ctx); !errors.Is(err, ErrDeletionPending) {
		t.Fatal("resumed unrelated source erasure", err)
	}
	if _, err := s.PrepareChronicleRollupWork(ctx, "UTC"); !errors.Is(err, ErrDeletionPending) {
		t.Fatal("worker resumed unrelated source erasure", err)
	}
	if err := s.DeleteAllChronicles(ctx); !errors.Is(err, ErrDeletionPending) {
		t.Fatal("bulk deletion resumed unrelated source erasure", err)
	}
	if err := s.deleteSourceStaged(ctx, source.ContentID(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestBulkRecoveryClearsGateWhenIntentWasNotCommitted(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, _, _, _ := followupDependencyFixture(t, s, true)
	if err := s.beginChronicleErasure(ctx, true); err != nil {
		t.Fatal(err)
	}
	// An interrupted journal read can leave the in-memory gate set before the
	// source-erasure intent has committed anything.
	s.state.deletionPending.Store(true)
	if _, _, err := s.ResumeChronicleErasure(ctx); err != nil {
		t.Fatal("could not clear admission gate", err)
	}
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || found {
		t.Fatal(found, err)
	}
}

func TestDenseBulkMaintenancePathsUseStagedCleanup(t *testing.T) {
	t.Setenv("TZ", "UTC")
	for _, mode := range []string{"maintenance", "worker"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := openReplicaTestStore(t)
			row, dates, other, answer := seedDenseChronicle(t, s)
			if err := s.beginChronicleErasure(ctx, true); err != nil {
				t.Fatal(err)
			}
			if mode == "maintenance" {
				worked, more, err := s.ResumeChronicleErasure(ctx)
				if err != nil || !worked || !more {
					t.Fatal("dense maintenance did not progress", worked, more, err)
				}
			} else {
				status, err := s.PrepareChronicleRollupWork(ctx, "UTC")
				if err != nil || !status.ErasurePending {
					t.Fatal("dense worker did not progress", status, err)
				}
			}
			if err := s.DeleteAllChronicles(ctx); err != nil {
				t.Fatal(err)
			}
			checkDenseChronicleRemoved(t, s, row, dates, other, answer)
		})
	}
}

func TestRollupOnlyErasureDoesNotHideHourQuestions(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, _, _, _ := followupDependencyFixture(t, s, true)
	date, _ := localDate(row.Start.Add(10 * time.Minute))
	if err := s.beginChronicleErasure(ctx, false); err != nil {
		t.Fatal(err)
	}
	snapshot, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil || !found || len(snapshot.Questions) != 1 {
		t.Fatal("rollup-only erasure hid hour question", found, err)
	}
}
