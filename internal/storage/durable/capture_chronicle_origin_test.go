package durable

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestCaptureChronicleOriginPersistsExactVisitAndReplaysWithoutRetagging(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	receipt, err := s.BeginChronicleAcquisition(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	h, parts, summary := makeStoredCapture(t, "A captured document with pre-read origin", start.Add(time.Second))
	stageStoredCapture(t, s, h, parts)
	published, err := s.PublishCaptureWithChronicleOrigin(ctx, summary, receipt)
	if err != nil || !published.Committed || !published.OriginEligible {
		t.Fatalf("publication: %+v %v", published, err)
	}
	check := func(want bool) {
		t.Helper()
		if err := s.view(ctx, func(r bolt.Reader) error {
			row, found, err := s.captureVisitReader(r, summary.ContentID(), 0)
			if err != nil || !found || len(row.Rows) != 1 {
				t.Fatalf("visit: %+v %v", row, err)
			}
			if (row.Rows[0].Origin != nil) != want {
				t.Fatalf("origin = %+v", row.Rows[0].Origin)
			}
			if want && (row.Rows[0].Origin.Global != receipt.ExplicitGlobal || row.Rows[0].Origin.Hour != receipt.ExplicitHour) {
				t.Fatalf("wrong epochs: %+v", row.Rows[0].Origin)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	check(true)
	replaySame, err := s.PublishCaptureWithChronicleOrigin(ctx, summary, receipt)
	if err != nil || !replaySame.Committed || replaySame.OriginEligible {
		t.Fatalf("replay was reauthorized: %+v %v", replaySame, err)
	}
	if err := s.DeleteChronicle(ctx, receipt.Generation.HourID); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.BeginChronicleAcquisition(ctx, start.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.PublishCaptureWithChronicleOrigin(ctx, summary, fresh)
	if err != nil || !replay.Committed || replay.OriginEligible {
		t.Fatalf("replay retagged old visit: %+v %v", replay, err)
	}
	check(true)
}

func TestCaptureChronicleOriginDeletionDuringReadStillSavesWithoutTag(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	origin, err := s.BeginChronicleAcquisition(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	h, parts, summary := makeStoredCapture(t, "A large source read during a recap deletion", start.Add(time.Second))
	stageStoredCapture(t, s, h, parts)
	if err := s.DeleteChronicle(ctx, origin.Generation.HourID); err != nil {
		t.Fatal(err)
	}
	publication, err := s.PublishCaptureWithChronicleOrigin(ctx, summary, origin)
	if err != nil || !publication.Committed || publication.OriginEligible {
		t.Fatalf("stale capture: %+v %v", publication, err)
	}
	if _, found, err := s.GetCapture(ctx, summary.ContentID()); err != nil || !found {
		t.Fatalf("source lost: %v %v", found, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		page, found, err := s.captureVisitReader(r, summary.ContentID(), 0)
		if err != nil || !found || page.Rows[0].Origin != nil {
			t.Fatalf("stale origin persisted: %+v %v", page, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureChronicleRecoveryFindsVerifiedRevisitBeforeRankingAndErasesOrigin(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	text := "Synthetic full document with retained evidence"
	oldHeader, oldParts, old := makeStoredCapture(t, text, start.Add(time.Second))
	stageStoredCapture(t, s, oldHeader, oldParts)
	if _, err := s.PublishCapture(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteChronicle(ctx, observationTimelineHourID(start)); err != nil {
		t.Fatal(err)
	}
	origin, err := s.BeginChronicleAcquisition(ctx, start.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	h, parts, fresh := makeStoredCapture(t, text, start.Add(time.Minute+time.Second))
	if fresh.ContentID() != old.ContentID() {
		t.Fatal("fixture changed edition")
	}
	stageStoredCapture(t, s, h, parts)
	result, err := s.PublishCaptureWithChronicleOrigin(ctx, fresh, origin)
	if err != nil || !result.OriginEligible {
		t.Fatalf("fresh revisit: %+v %v", result, err)
	}
	later, laterParts, laterSummary := makeStoredCapture(t, text, start.Add(30*time.Minute))
	stageStoredCapture(t, s, later, laterParts)
	if _, err := s.PublishCapture(ctx, laterSummary); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 66; i++ {
		h, p, x := makeStoredCapture(t, fmt.Sprintf("Unverified document decoy %d", i), start.Add(40*time.Minute+time.Duration(i)*time.Second))
		stageStoredCapture(t, s, h, p)
		if _, err := s.PublishCapture(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	drainCaptureIndex(t, s)
	hour, err := s.CaptureHourEvidence(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	if len(hour.Evidence) != 1 || hour.Evidence[0].SourceID() != result.SourceID || !hour.Evidence[0].At.Equal(h.CapturedAt()) || !hour.SourceLimitReached {
		t.Fatalf("wrong recovery: %+v", hour)
	}
	if err := s.DeleteObservationRecord(ctx, old.ContentID()); err != nil {
		t.Fatal(err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		value, found, err := s.readIndexValueReader(r, captureChronicleOriginNS, old.ContentID()+":"+observationTimelineHourID(start), 1024)
		clear(value)
		if err != nil || found {
			t.Fatalf("origin survived source deletion: %v %v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureSourcePagingRejectsReplacementPublication(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Now().UTC().Add(time.Hour)
	h, parts, first := makeStoredCapture(t, "A page that is deleted and captured again", start)
	stageStoredCapture(t, s, h, parts)
	old, err := s.PublishCaptureWithSourceReceipt(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if ids, _, err := s.ListCaptureSourceIDsForPublication(ctx, first.ContentID(), old.SourceID, -1, 1); err != nil || len(ids) != 1 || ids[0] != old.SourceID {
		t.Fatalf("initial publication: %v %v", ids, err)
	}
	if err := s.DeleteObservationRecord(ctx, first.ContentID()); err != nil {
		t.Fatal(err)
	}
	h, parts, second := makeStoredCapture(t, "A page that is deleted and captured again", start.Add(time.Minute))
	stageStoredCapture(t, s, h, parts)
	next, err := s.PublishCaptureWithSourceReceipt(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if next.SourceID == old.SourceID {
		t.Fatal("replacement reused old source identity")
	}
	if _, _, err := s.ListCaptureSourceIDsForPublication(ctx, first.ContentID(), old.SourceID, -1, 1); !errors.Is(err, ErrCaptureCursorChanged) {
		t.Fatalf("old job followed new publication: %v", err)
	}
}

func TestCaptureChronicleOriginDenseVisitPagesSurviveReopenAndErase(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x74)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	start := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour)
	if err := s.DeleteAllChronicles(ctx); err != nil {
		t.Fatal(err)
	}
	origin, err := s.BeginChronicleAcquisition(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	var id, firstSource string
	for i := 0; i < 65; i++ {
		h, parts, summary := makeStoredCapture(t, "A repeatedly visited large document fixture", start.Add(time.Duration(i+1)*time.Second))
		stageStoredCapture(t, s, h, parts)
		result, err := s.PublishCaptureWithChronicleOrigin(ctx, summary, origin)
		if err != nil || !result.OriginEligible {
			t.Fatalf("visit %d: %+v %v", i, result, err)
		}
		if i == 0 {
			id, firstSource = summary.ContentID(), result.SourceID
		} else if summary.ContentID() != id || result.SourceID != firstSource {
			t.Fatal("revisit changed publication")
		}
		if err := s.DiscardCaptureStage(ctx, h.CaptureID()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	drainCaptureIndex(t, s)
	hour, err := s.CaptureHourEvidence(ctx, start)
	if err != nil || len(hour.Evidence) != 1 || hour.Evidence[0].SourceID() != firstSource || !hour.Evidence[0].At.Equal(start.Add(65*time.Second)) {
		t.Fatalf("dense recovery: %+v %v", hour, err)
	}
	if err := s.DeleteObservationRecord(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		for _, page := range []int64{0, 1} {
			if _, found, err := s.captureVisitReader(r, id, page); err != nil || found {
				t.Fatalf("visit page survived: %v %v", found, err)
			}
		}
		value, found, err := s.readIndexValueReader(r, captureChronicleOriginNS, id+":"+observationTimelineHourID(start), 1024)
		clear(value)
		if err != nil || found {
			t.Fatalf("projection survived: %v %v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureChronicleOriginRejectsMismatchedAuthorityButRetainsSource(t *testing.T) {
	for _, mode := range []string{"store", "hour", "not-before"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := openReplicaTestStore(t)
			start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
			origin, err := s.BeginChronicleAcquisition(ctx, start)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "store":
				origin.Generation.Store[0] ^= 0xff
			case "hour":
				origin.Generation.HourID = observationTimelineHourID(start.Add(time.Hour))
			case "not-before":
				origin.NotBefore = start.Add(2 * time.Second)
			}
			h, p, summary := makeStoredCapture(t, "A synthetic document with mismatched authority", start.Add(time.Second))
			stageStoredCapture(t, s, h, p)
			result, err := s.PublishCaptureWithChronicleOrigin(ctx, summary, origin)
			if err != nil || !result.Committed || result.OriginEligible {
				t.Fatalf("invalid authority: %+v %v", result, err)
			}
			if _, found, err := s.GetCapture(ctx, summary.ContentID()); err != nil || !found {
				t.Fatalf("source lost: %v %v", found, err)
			}
		})
	}
}

func TestCaptureSourcePagingRejectsLogicallyDeletedPublication(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Now().UTC().Add(-time.Hour)
	h, parts, summary := makeStoredCapture(t, "A logically deleted retained capture", at)
	stageStoredCapture(t, s, h, parts)
	result, err := s.PublishCaptureWithSourceReceipt(ctx, summary)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTombstone(ctx, Tombstone{SourceID: summary.ContentID(), At: at.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		_, _, found, err := s.captureEditionReader(r, summary.ContentID())
		if err != nil || !found {
			t.Fatalf("fixture edition was physically removed: %v %v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ids, _, err := s.ListCaptureSourceIDsForPublication(ctx, summary.ContentID(), result.SourceID, -1, 1)
	if err != nil || len(ids) != 0 {
		t.Fatalf("suppressed publication yielded ids: %v %v", ids, err)
	}
}

func TestCaptureChronicleOriginBudgetFallbackPersistsWithoutFalseAuthority(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	origin, err := s.BeginChronicleAcquisition(ctx, start)
	if err != nil {
		t.Fatal(err)
	}
	h, parts, summary := makeStoredCapture(t, "A document that exceeds remaining provenance budget", start.Add(time.Second))
	stageStoredCapture(t, s, h, parts)
	calls := 0
	result, err := s.publishCaptureWithChronicleOriginHook(ctx, summary, origin, func() error { calls++; return ErrTransactionBudget })
	if err != nil || calls != 1 || !result.Committed || result.OriginEligible {
		t.Fatalf("fallback: calls=%d result=%+v err=%v", calls, result, err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		page, found, err := s.captureVisitReader(r, summary.ContentID(), 0)
		if err != nil || !found || len(page.Rows) != 1 || page.Rows[0].Origin != nil {
			t.Fatalf("rolled-back provenance survived: %+v %v", page, err)
		}
		_, found, err = s.captureChronicleOriginHourReader(r, summary.ContentID(), observationTimelineHourID(start))
		if err != nil || found {
			t.Fatalf("origin projection survived rollback: %v %v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
