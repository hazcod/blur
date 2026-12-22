package durable

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
	"github.com/hazcod/blur/internal/today"
)

func seedDenseChronicle(t *testing.T, store *Store) (chronicle.Summary, []string, string, string) {
	t.Helper()
	ctx := context.Background()
	row, _, _, other := followupDependencyFixture(t, store, true)
	at := row.Start.Add(10 * time.Minute)
	first, _ := localDate(at)
	original, found, err := store.GetTodaySnapshot(ctx, first)
	if err != nil || !found || len(original.Questions) != 1 {
		t.Fatal("missing generated question", found, err)
	}
	if err := store.AnswerQuestion(ctx, first, original.Questions[0].ID, "An authored answer to retain.", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	original, found, err = store.GetTodaySnapshot(ctx, first)
	if err != nil || !found || len(original.Questions) != 1 {
		t.Fatal("missing answered question", found, err)
	}
	answerID := original.Questions[0].AnswerSourceID
	var dates []string
	for i := 0; i < 64; i++ {
		snapshot := original.Clone()
		snapshot.GeneratedAt = at.AddDate(0, 0, i)
		snapshot.Date, snapshot.Zone = localDate(snapshot.GeneratedAt)
		dates = append(dates, snapshot.Date)
		snapshot.RecentChanges = nil
		snapshot.TodoCandidates = nil
		snapshot.DismissedTodos = nil
		snapshot.OpenLoops = nil
		text := strings.Repeat("x", today.MaxTextBytes)
		source := []string{other.ContentID()}
		for j := 0; j < 64; j++ {
			snapshot.RecentChanges = append(snapshot.RecentChanges, today.Change{At: snapshot.GeneratedAt, Text: text, SourceIDs: source})
			snapshot.TodoCandidates = append(snapshot.TodoCandidates, today.Todo{ID: fmt.Sprintf("candidate-%d", j), Text: text, SourceIDs: source})
			snapshot.DismissedTodos = append(snapshot.DismissedTodos, today.Todo{ID: fmt.Sprintf("dismissed-%d", j), Text: text, SourceIDs: source})
			snapshot.OpenLoops = append(snapshot.OpenLoops, today.OpenLoop{Text: text, SourceIDs: source})
		}
		if err := store.PutTodaySnapshot(ctx, snapshot); err != nil {
			t.Fatalf("seed day %d: %v", i, err)
		}
	}
	return row, dates, other.ContentID(), answerID
}

func checkDenseChronicleRemoved(t *testing.T, store *Store, row chronicle.Summary, dates []string, other, answer string) {
	t.Helper()
	ctx := context.Background()
	if _, found, err := store.GetChronicle(ctx, row.HourID); err != nil || found {
		t.Fatal("recap survives", found, err)
	}
	for _, date := range dates {
		snapshot, found, err := store.GetTodaySnapshot(ctx, date)
		if err != nil || !found || len(snapshot.Questions) != 0 || len(snapshot.RecentChanges) != 64 || len(snapshot.TodoCandidates) != 64 || len(snapshot.DismissedTodos) != 64 || len(snapshot.OpenLoops) != 64 || !slices.Contains(snapshot.SourceIDs, other) {
			t.Fatalf("damaged Today evidence on %s: found=%v questions=%d changes=%d error=%v", date, found, len(snapshot.Questions), len(snapshot.RecentChanges), err)
		}
	}
	for _, id := range []string{other, answer} {
		if _, found, err := store.GetObservation(ctx, id); err != nil || !found {
			t.Fatal("lost unrelated or authored evidence", found, err)
		}
	}
}

func TestDenseChronicleDeletionPreservesUnrelatedEvidence(t *testing.T) {
	t.Setenv("TZ", "UTC")
	for _, mode := range []string{"normal", "retry", "reopen"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			path, key := durableTestPath(t), durableTestKey(t, 0xc2)
			store, err := OpenDurable(path, key, CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			row, dates, other, answer := seedDenseChronicle(t, store)
			if mode == "normal" {
				err = store.DeleteChronicle(ctx, row.HourID)
			} else {
				err = store.deleteChronicleStaged(ctx, row.HourID, func() error { return context.Canceled })
				if !errors.Is(err, context.Canceled) {
					t.Fatal("failed to interrupt", err)
				}
				if _, _, err := store.GetTodaySnapshot(ctx, dates[0]); !errors.Is(err, ErrDeletionPending) {
					t.Fatal("partially erased data visible", err)
				}
				if mode == "retry" {
					err = store.DeleteChronicle(ctx, row.HourID)
				} else {
					if err := store.Close(); err != nil {
						t.Fatal(err)
					}
					// A schema-15 reader must reject the store before interpreting its new intent.
					var state *storeState
					state, err = newStoreState(key, false)
					if err != nil {
						t.Fatal(err)
					}
					state.db, err = bolt.OpenExisting(path)
					if err != nil {
						t.Fatal(err)
					}
					old := &Store{state: state}
					if err := old.readIdentityWithSchemaLimit(ctx, 15); !errors.Is(err, ErrUnsupportedSchema) {
						t.Fatal("old reader accepted new intent", err)
					}
					if err := old.Close(); err != nil {
						t.Fatal(err)
					}
					store, err = OpenDurable(path, key, OpenExisting)
				}
			}
			if err != nil {
				t.Fatalf("dense recap cleanup failed: %v", err)
			}
			wantEpoch := uint64(1)
			if mode == "retry" {
				wantEpoch = 2
			}
			if got := explicitErasureEpoch(t, store, row.HourID); got != wantEpoch {
				t.Fatalf("dense explicit intent epoch = %d, want %d", got, wantEpoch)
			}
			checkDenseChronicleRemoved(t, store, row, dates, other, answer)
		})
	}
}

func TestChronicleErasureResumesAfterUnlink(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xc3)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	row, _, _, other := followupDependencyFixture(t, s, true)
	steps := 0
	err = s.deleteChronicleStaged(ctx, row.HourID, func() error {
		steps++
		if steps == 3 {
			return context.Canceled
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("failed to interrupt after unlink", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || found {
		t.Fatal("recap not removed", found, err)
	}
	if _, found, err := s.GetObservation(ctx, other.ContentID()); err != nil || !found {
		t.Fatal("lost unrelated source", found, err)
	}
}

func TestStaleChronicleRecoveryDoesNotEraseRegeneratedRecap(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, _, _, _ := followupDependencyFixture(t, s, true)
	if err := s.deleteChronicleStaged(ctx, row.HourID, func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var callbackErr error
	err := s.recoverSourceDeletion(ctx, func() {
		if callbackErr = s.DeleteChronicle(ctx, row.HourID); callbackErr != nil {
			return
		}
		callbackErr = publishChronicleAfterFreshVisits(ctx, s, row)
	})
	if callbackErr != nil || err != nil {
		t.Fatal("recovery failed", callbackErr, err)
	}
	if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || !found {
		t.Fatal("stale recovery erased new recap", found, err)
	}
	date, _ := localDate(row.Start.Add(10 * time.Minute))
	if snapshot, found, err := s.GetTodaySnapshot(ctx, date); err != nil || !found || len(snapshot.Questions) != 1 {
		t.Fatal("stale recovery erased new question", found, err)
	}
}

func TestRecapErasureDoesNotCancelSourceReminder(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, source, _, _ := followupDependencyFixture(t, s, true)
	// The internal helper must honor the journal type even if its synthetic
	// identifier collides with an actual source identifier.
	j := sourceErasure{Phase: 17, SourceID: source.ContentID(), RecapHour: row.HourID}
	err := s.view(ctx, func(r bolt.Reader) error {
		cancel, err := s.cleanupReminderSourceReader(r, "", source.ContentID(), j, true)
		if err != nil {
			return err
		}
		if cancel {
			t.Error("recap intent canceled unrelated source reminder")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestChronicleErasureRejectsOtherIntentTypes(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, _, _, _ := followupDependencyFixture(t, s, true)
	if err := s.deleteChronicleStaged(ctx, row.HourID, func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := s.deleteSourceStaged(ctx, chronicleErasureSourceID(row.HourID), nil); !errors.Is(err, ErrDeletionPending) {
		t.Fatal("source deletion accepted recap intent", err)
	}
	otherHour := "hour:" + row.Start.Add(time.Hour).Format("20060102T15Z")
	if err := s.DeleteChronicle(ctx, otherHour); !errors.Is(err, ErrDeletionPending) {
		t.Fatal("different recap accepted pending intent", err)
	}
	if err := s.DeleteChronicle(ctx, row.HourID); err != nil {
		t.Fatal(err)
	}
}

func TestChronicleErasureKeepsZoneAcrossRestart(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xc4)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	row, _, _, _ := followupDependencyFixture(t, s, true)
	s.SetChronicleZone(func() string { return "Pacific/Honolulu" })
	err = s.deleteChronicleStaged(ctx, row.HourID, func() error {
		s.SetChronicleZone(func() string { return "Asia/Tokyo" })
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TZ", "Asia/Tokyo")
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	rollup, found, err := s.GetChronicleRollup(ctx, "day:2026-11-05")
	if err != nil || !found || !rollup.Dirty || rollup.Zone != "Pacific/Honolulu" {
		t.Fatalf("original zone was not used after recovery: %+v found=%v err=%v", rollup, found, err)
	}
}

func TestChronicleErasurePreflightFailureLeavesNoIntent(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, source, _, _ := followupDependencyFixture(t, s, true)
	day := row.Start.UTC().Format("2006-01-02")
	// The final operation removes the recap and catalog entry before reading
	// its rollups. Corrupt a rollup so preflight fails after those writes.
	if err := s.Update(ctx, func(tx *Tx) error { return tx.putIndexRecord(chronicleRollupNS, "day:"+day, []byte("invalid rollup")) }); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteChronicleStaged(ctx, row.HourID, nil); !errors.Is(err, ErrCorrupt) {
		t.Fatal("preflight accepted corrupt catalog", err)
	}
	if _, found, err := s.GetObservation(ctx, source.ContentID()); err != nil || !found {
		t.Fatal("preflight left gate closed", found, err)
	}
	if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || !found {
		t.Fatal("preflight did not roll back recap removal", found, err)
	}
	err := s.view(ctx, func(r bolt.Reader) error {
		_, found, err := s.readIndexValueReader(r, erasureNamespace, erasureJournalID, 2048)
		if found {
			t.Error("failed preflight committed erasure intent")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Older valid summaries did not have the current generated-source count limit.
// Exercise hundreds of reverse links without requiring real user evidence.
func TestChronicleErasurePagesLegacySourceLinks(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, _, _, _ := followupDependencyFixture(t, s, false)
	var extra []string
	for i := 1; i <= 200; i++ {
		id := fmt.Sprintf("%064x", i)
		extra = append(extra, id)
		if err := s.Update(ctx, func(tx *Tx) error { return tx.addChronicleSource(id, row.HourID) }); err != nil {
			t.Fatal(err)
		}
	}
	row.SourceIDs = append(row.SourceIDs, extra...)
	sort.Strings(row.SourceIDs)
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(ctx, func(tx *Tx) error { return tx.putIndexRecord(chronicleNS, row.HourID, encoded) }); err != nil {
		t.Fatal(err)
	}
	steps := 0
	err = s.deleteChronicleStaged(ctx, row.HourID, func() error {
		steps++
		if steps == 4 {
			return context.Canceled
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("failed to interrupt after unlink", err)
	}
	if err := s.DeleteChronicle(ctx, row.HourID); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || found {
		t.Fatal("legacy recap remains", found, err)
	}
	for _, id := range extra {
		if err := s.Update(ctx, func(tx *Tx) error {
			_, found, err := tx.chronicleLinkRoot(id)
			if found {
				t.Error("legacy reverse link remains", id)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}
