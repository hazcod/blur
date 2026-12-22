package durable

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestTodaySourceContinuesPastLegacyDatesAndResumesErasure(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x71)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			_ = s.Close()
		}
	}()
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic repeated source history", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	// Out-of-order insertions exercise keyed membership rather than append order.
	for _, parity := range []int{0, 1} {
		for i := parity; i < 130; i += 2 {
			if err := s.SaveNote(ctx, source, first.AddDate(0, 0, i)); err != nil {
				t.Fatalf("save day %d: %v", i, err)
			}
		}
	}
	if err := s.SaveNote(ctx, source, first.AddDate(0, 0, 91)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 130; i++ {
		date := first.AddDate(0, 0, i).Format("2006-01-02")
		snap, found, err := s.GetTodaySnapshot(ctx, date)
		if err != nil || !found || !hasSource(snap.SourceIDs, source.ContentID()) {
			t.Fatalf("day %s missing: %t %v", date, found, err)
		}
	}
	interrupted := errors.New("test interruption")
	steps := 0
	err = s.deleteSourceStaged(ctx, source.ContentID(), func() error {
		steps++
		if steps == 75 {
			return interrupted
		}
		return nil
	})
	if !errors.Is(err, interrupted) {
		t.Fatalf("expected interruption while draining links: %v", err)
	}
	if _, _, err := s.GetTodaySnapshot(ctx, first.Format("2006-01-02")); !errors.Is(err, ErrDeletionPending) {
		t.Fatalf("unfinished deletion did not fence reads: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 130; i++ {
		date := first.AddDate(0, 0, i).Format("2006-01-02")
		snap, found, err := s.GetTodaySnapshot(ctx, date)
		if err != nil || found && hasSource(snap.SourceIDs, source.ContentID()) {
			t.Fatalf("source remains on %s: %t %v", date, found, err)
		}
	}
}

func TestLegacyNoteDayResolvesOverflowMembership(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x72), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic old note history", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 65; i++ {
		if err := s.SaveNote(ctx, source, first.AddDate(0, 0, i)); err != nil {
			t.Fatalf("day %d: %v", i, err)
		}
	}
	at := first.AddDate(0, 0, 64)
	var window noteSourceDay
	err = s.view(ctx, func(r bolt.Reader) error {
		var e error
		window, e = s.legacyNoteSourceDayReader(r, source.ContentID(), at)
		return e
	})
	if err != nil || window.date != at.Format("2006-01-02") {
		t.Fatalf("overflow date was not resolved: %+v %v", window, err)
	}
}

func TestChronicleErasureCleansOverflowDatesAfterRestart(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x73)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			_ = s.Close()
		}
	}()
	row, _, _, _ := followupDependencyFixture(t, s, false)
	at := row.Start.Add(10 * time.Minute)
	date, _ := localDate(at)
	snapshot, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	for i := 0; i < 70; i++ {
		copy := snapshot.Clone()
		copy.GeneratedAt = at.AddDate(0, 0, i)
		copy.Date, copy.Zone = localDate(copy.GeneratedAt)
		if err := s.PutTodaySnapshot(ctx, copy); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	stop := errors.New("synthetic interruption")
	steps := 0
	err = s.deleteChronicleStaged(ctx, row.HourID, func() error {
		steps++
		if steps == 67 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatalf("expected interrupted recap deletion: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 70; i++ {
		date, _ := localDate(at.AddDate(0, 0, i))
		got, found, err := s.GetTodaySnapshot(ctx, date)
		if err != nil || !found || len(got.Questions) != 0 {
			t.Fatalf("recap question remains on %s: %+v %t %v", date, got.Questions, found, err)
		}
	}
}

func TestTodayOverflowRejectsMismatchedForwardMembership(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x74), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	a, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic source one", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	b, err := capture.SanitizeObservation("sh.blur.notes", "local", "Synthetic source two", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := s.SaveNote(ctx, a, at); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNote(ctx, b, at.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	date := at.AddDate(0, 0, 1).Format("2006-01-02")
	if err := s.Update(ctx, func(tx *Tx) error { return tx.setTodaySourceOverflow(a.ContentID(), date, true) }); err != nil {
		t.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := s.deleteSourceStaged(limited, a.ContentID(), nil); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("inconsistent membership not rejected as corruption: %v", err)
	}
}

func TestTodaySourceOverflowSchemaUpgradePreservesHistoryAndRejectsOldReaders(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x75)
	fixture := writeProcessingSchemaVersion(t, path, key, 21)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	payloads := processingSchemaPayloads(t, path)
	interrupted, err := openDurableWithHook(path, key, OpenExisting, func() error { return context.Canceled })
	if interrupted != nil || !errors.Is(err, ErrMigration) {
		t.Fatalf("interruption: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("interrupted migration modified store")
	}
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	assertProcessingSchemaHistory(t, s, fixture)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got := processingSchemaPayloads(t, path); !reflect.DeepEqual(got, payloads) {
		t.Fatal("migration rewrote retained encrypted payloads")
	}
	state, err := newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{state: state}
	defer func(close func() error) { _ = close() }(old.Close)
	if err := old.readIdentityWithSchemaLimit(ctx, 21); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatalf("schema-21 reader admitted new erasure responsibilities: %v", err)
	}
}

func TestChronicleOverflowReplacementRollsBackAndPublicDeleteCleansAllDates(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x76), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	row, _, _, _ := followupDependencyFixture(t, s, false)
	at := row.Start.Add(10 * time.Minute)
	date, _ := localDate(at)
	snap, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	for i := 0; i < 70; i++ {
		copy := snap.Clone()
		copy.GeneratedAt = at.AddDate(0, 0, i)
		copy.Date, copy.Zone = localDate(copy.GeneratedAt)
		if err := s.PutTodaySnapshot(ctx, copy); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	old := row.FollowUp.Text
	replacement := *row.FollowUp
	replacement.Text = "Who owns the revised synthetic release?"
	row.FollowUp = &replacement
	if err := s.PutChronicle(ctx, row); !errors.Is(err, ErrTransactionBudget) {
		t.Fatalf("large atomic replacement should reject safely: %v", err)
	}
	current, found, err := s.GetChronicle(ctx, row.HourID)
	if err != nil || !found || current.FollowUp == nil || current.FollowUp.Text != old {
		t.Fatalf("failed replacement changed recap: %+v %t %v", current, found, err)
	}
	for i := 0; i < 70; i++ {
		date, _ := localDate(at.AddDate(0, 0, i))
		got, found, err := s.GetTodaySnapshot(ctx, date)
		if err != nil || !found || len(got.Questions) != 1 || got.Questions[0].Text != old {
			t.Fatalf("failed replacement changed %s: %+v %t %v", date, got.Questions, found, err)
		}
	}
	if err := s.DeleteChronicle(ctx, row.HourID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 70; i++ {
		date, _ := localDate(at.AddDate(0, 0, i))
		got, found, err := s.GetTodaySnapshot(ctx, date)
		if err != nil || !found || len(got.Questions) != 0 {
			t.Fatalf("delete missed %s: %+v %t %v", date, got.Questions, found, err)
		}
	}
}
