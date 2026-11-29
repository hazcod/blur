package durable

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/today"
)

func TestRetiredQuestionFilteringSharesSourceLookups(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 6, 10, 5, 0, 0, time.UTC)
	var ids []string
	for i := 0; i < 64; i++ {
		d, err := s.CreateNoteDocument(ctx, fmt.Sprintf("Meeting: source number %d", i), at)
		if err != nil {
			t.Fatal(i, err)
		}
		ids = append(ids, d.SourceID)
		if _, err = s.UpdateNoteDocument(ctx, d.ID, d.Revision, fmt.Sprintf("Updated meeting number %d", i), at.Add(time.Minute)); err != nil {
			t.Fatal(i, err)
		}
	}
	sort.Strings(ids)
	date, zone := localDate(at)
	snapshot := today.Snapshot{Date: date, Zone: zone, GeneratedAt: at, GenerationID: "review-test", SourceIDs: ids}
	for i := 0; i < 8; i++ {
		snapshot.Questions = append(snapshot.Questions, today.Question{ID: chronicleFollowUpID("hour:"+at.Add(time.Duration(i)*time.Hour).UTC().Format("20060102T15Z"), ids[0], "Question?"), Text: "Question?", CreatedAt: at.Add(time.Duration(i) * time.Hour), SourceIDs: ids})
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatal("fixture", err)
	}
	// Install a synthetic historical shape directly to exercise a dense shared
	// dependency set, independently of the current recap admission path.
	if err := s.Update(ctx, func(tx *Tx) error { return tx.PutIndexRecord(todayNamespace, date, mustJSON(snapshot)) }); err != nil {
		t.Fatal(err)
	}
	next := snapshot.Clone()
	next.Questions = nil
	if err := s.PutTodaySnapshot(ctx, next); err != nil {
		t.Fatal("failed to clear retired questions", err)
	}
	got, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil || !found || len(got.Questions) != 0 || len(got.SourceIDs) != len(ids) {
		t.Fatal("projection lost source coverage or retained retired questions", found, len(got.SourceIDs), len(got.Questions), err)
	}
}

func TestDistinctRetiredQuestionSourcesFitBoundedProjectionWrite(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xf2)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.Date(2026, 11, 6, 10, 5, 0, 0, time.UTC)
	var ids []string
	for i := 0; i < 512; i++ {
		day := at.AddDate(0, 0, i/64)
		d, err := s.CreateNoteDocument(ctx, fmt.Sprintf("Meeting: source number %d", i), day)
		if err != nil {
			t.Fatal(i, err)
		}
		ids = append(ids, d.SourceID)
		if _, err = s.UpdateNoteDocument(ctx, d.ID, d.Revision, fmt.Sprintf("Updated meeting number %d", i), day.Add(time.Minute)); err != nil {
			t.Fatal(i, err)
		}
	}
	sort.Strings(ids)
	date, zone := localDate(at)
	snapshot := today.Snapshot{Date: date, Zone: zone, GeneratedAt: at, GenerationID: "review-test", SourceIDs: ids}
	for i := 0; i < 8; i++ {
		snapshot.Questions = append(snapshot.Questions, today.Question{ID: chronicleFollowUpID("hour:"+at.Add(time.Duration(i)*time.Hour).UTC().Format("20060102T15Z"), ids[i*64], "Question?"), Text: "Question?", CreatedAt: at.Add(time.Duration(i) * time.Hour), SourceIDs: ids[i*64 : (i+1)*64]})
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatal("fixture", err)
	}
	if err := s.Update(ctx, func(tx *Tx) error { return tx.PutIndexRecord(todayNamespace, date, mustJSON(snapshot)) }); err != nil {
		t.Fatal(err)
	}
	next := snapshot.Clone()
	next.Questions = nil
	if err := s.PutTodaySnapshot(ctx, next); err != nil {
		t.Fatal("failed to clear retired questions", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal("dense projection failed to reopen", err)
	}
	got, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil || !found || len(got.Questions) != 0 || len(got.SourceIDs) != 512 {
		t.Fatal("dense projection lost source coverage", found, len(got.SourceIDs), len(got.Questions), err)
	}
}
