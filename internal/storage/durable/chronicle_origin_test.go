package durable

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

type chronicleOriginStore interface {
	PutObservationAtWithChronicleOrigin(context.Context, capture.SanitizedObservation, time.Time, chronicle.AcquisitionReceipt) (bool, error)
	RecordObservationSightingWithChronicleOrigin(context.Context, capture.SanitizedObservation, time.Time, chronicle.AcquisitionReceipt) (bool, error)
	ChronicleObservationOrigin(context.Context, string, time.Time) (time.Time, bool, error)
}

func originStore(t *testing.T, s *Store) chronicleOriginStore {
	t.Helper()
	store, ok := any(s).(chronicleOriginStore)
	if !ok {
		t.Fatal("store cannot bind acquisition authority to actual visits")
	}
	return store
}

func TestChronicleOriginBindsVisitsAndRespectsDeletion(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	store := originStore(t, s)
	at := time.Date(2026, 11, 29, 12, 10, 0, 0, time.UTC)
	o, err := capture.SanitizeObservation("reader.app", "example.com", "A source with real visits", 512)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.PutObservationAtWithChronicleOrigin(ctx, o, at.Add(time.Second), receipt); err != nil || !ok {
		t.Fatalf("first visit: %v %v", ok, err)
	}
	if count, _, found, err := s.ObservationSightingStats(ctx, o.ContentID()); err != nil || !found || count != 1 {
		t.Fatalf("first visit count %d %v %v", count, found, err)
	}
	if got, found, err := store.ChronicleObservationOrigin(ctx, o.ContentID(), at); err != nil || !found || !got.Equal(at.Add(time.Second)) {
		t.Fatalf("first proof %v %v %v", got, found, err)
	}
	if err := s.DeleteChronicle(ctx, observationTimelineHourID(at)); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.ChronicleObservationOrigin(ctx, o.ContentID(), at); err != nil || found {
		t.Fatalf("deleted proof still eligible %v %v", found, err)
	}
	fresh, err := s.BeginChronicleAcquisition(ctx, at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	visit := at.Add(time.Minute + time.Second)
	if ok, err := store.RecordObservationSightingWithChronicleOrigin(ctx, o, visit, fresh); err != nil || !ok {
		t.Fatalf("new visit: %v %v", ok, err)
	}
	if ok, err := store.RecordObservationSightingWithChronicleOrigin(ctx, o, visit.Add(time.Second), receipt); err != nil || ok {
		t.Fatalf("stale visit: %v %v", ok, err)
	}
	if got, found, err := store.ChronicleObservationOrigin(ctx, o.ContentID(), at); err != nil || !found || !got.Equal(visit) {
		t.Fatalf("stale visit overwrote proof %v %v %v", got, found, err)
	}
	if err := s.RecordObservationSighting(ctx, o, visit.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got, found, err := store.ChronicleObservationOrigin(ctx, o.ContentID(), at); err != nil || !found || !got.Equal(visit) {
		t.Fatalf("untagged visit changed proof %v %v %v", got, found, err)
	}
	if err := s.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.ChronicleObservationOrigin(ctx, o.ContentID(), at); err != nil || found {
		t.Fatalf("erased source retains proof %v %v", found, err)
	}
}

func TestChronicleOriginRejectsMismatchedReceiptsButSavesVisits(t *testing.T) {
	ctx := context.Background()
	s, other := openReplicaTestStore(t), openReplicaTestStore(t)
	store := originStore(t, s)
	at := time.Date(2026, 11, 29, 12, 10, 0, 0, time.UTC)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "Other source for visit", 512)
	receipt, err := other.BeginChronicleAcquisition(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.PutObservationAtWithChronicleOrigin(ctx, o, at.Add(time.Second), receipt); err != nil || ok {
		t.Fatalf("foreign receipt: %v %v", ok, err)
	}
	if _, found, err := s.GetObservation(ctx, o.ContentID()); err != nil || !found {
		t.Fatalf("foreign receipt lost source %v %v", found, err)
	}
	receipt, err = s.BeginChronicleAcquisition(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.RecordObservationSightingWithChronicleOrigin(ctx, o, at.Add(time.Hour), receipt); err != nil || ok {
		t.Fatalf("cross-hour receipt: %v %v", ok, err)
	}
	if _, found, err := store.ChronicleObservationOrigin(ctx, o.ContentID(), at.Add(time.Hour)); err != nil || found {
		t.Fatalf("cross-hour proof %v %v", found, err)
	}
}

func TestChronicleOriginDoesNotTagImportedObservations(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 29, 12, 10, 0, 0, time.UTC)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "Observation imported from another device", 512)
	receipt, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	imported := context.WithValue(ctx, importedObservationKey{}, true)
	if ok, err := originStore(t, s).PutObservationAtWithChronicleOrigin(imported, o, at, receipt); err != nil || ok {
		t.Fatalf("import gained local origin: %v %v", ok, err)
	}
	if _, found, err := s.GetObservation(ctx, o.ContentID()); err != nil || !found {
		t.Fatalf("import was not saved: %v %v", found, err)
	}
	if _, found, err := originStore(t, s).ChronicleObservationOrigin(ctx, o.ContentID(), at); err != nil || found {
		t.Fatalf("import gained eligible visit: %v %v", found, err)
	}
	local := at.Add(time.Minute)
	newReceipt, err := s.BeginChronicleAcquisition(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := originStore(t, s).RecordObservationSightingWithChronicleOrigin(ctx, o, local, newReceipt); err != nil || !ok {
		t.Fatalf("real local revisit of imported source: %v %v", ok, err)
	}
	if got, found, err := originStore(t, s).ChronicleObservationOrigin(ctx, o.ContentID(), at); err != nil || !found || !got.Equal(local) {
		t.Fatalf("local revisit not recorded: %v %v %v", got, found, err)
	}
}

func TestChronicleOriginFirstCaptureKeepsTopicEpochAndErasesAfterReopen(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xd4)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 29, 12, 10, 0, 0, time.UTC)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "A source retained across reopening", 512)
	receipt, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	before := s.state.topicPublicationEpoch
	if ok, err := originStore(t, s).PutObservationAtWithChronicleOrigin(ctx, o, at, receipt); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if s.state.topicPublicationEpoch != before {
		t.Fatal("first capture invalidated unrelated topic authority")
	}
	if ok, err := originStore(t, s).RecordObservationSightingWithChronicleOrigin(ctx, o, at, receipt); err != nil || !ok {
		t.Fatalf("duplicate first visit lost its origin: %v %v", ok, err)
	}
	if err := s.RecordObservationSighting(ctx, o, at.Add(time.Minute)); err != nil {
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
	if got, found, err := originStore(t, s).ChronicleObservationOrigin(ctx, o.ContentID(), at); err != nil || !found || !got.Equal(at) {
		t.Fatalf("reopened proof %v %v %v", got, found, err)
	}
	if count, _, found, err := s.ObservationSightingStats(ctx, o.ContentID()); err != nil || !found || count != 2 {
		t.Fatalf("duplicate changed reopened visit count: %d %v %v", count, found, err)
	}
	if err := s.DeleteObservationRecord(ctx, o.ContentID()); err != nil {
		t.Fatalf("first-only source erasure: %v", err)
	}
	if _, found, err := s.GetObservation(ctx, o.ContentID()); err != nil || found {
		t.Fatalf("source remains %v %v", found, err)
	}
}

func TestChronicleOriginMalformedTagsAreCorrupt(t *testing.T) {
	at := time.Date(2026, 11, 29, 12, 10, 0, 0, time.UTC)
	hour := observationTimelineHourID(at)
	for _, raw := range []string{"null", "{}", `{"at":0,"global":0}`, `{"at":0,"global":0,"hour":0}`, `{"at":"bad","global":0,"hour":0}`} {
		encoded, err := json.Marshal(map[string]any{"page": observationTimelinePageID(hour, 0), "times": []int64{at.UnixNano()}, "origin": json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decodeSightingHour(encoded, hour); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("malformed origin %s accepted: %v", raw, err)
		}
	}
	for _, origin := range []string{
		fmt.Sprintf(`{"at":%d,"at":%d,"global":0,"hour":0}`, at.UnixNano(), at.UnixNano()),
		fmt.Sprintf(`{"at":%d,"global":0,"hour":0,"extra":1}`, at.UnixNano()),
	} {
		encoded := fmt.Sprintf(`{"page":%q,"times":[%d],"origin":%s}`, observationTimelinePageID(hour, 0), at.UnixNano(), origin)
		if _, err := decodeSightingHour([]byte(encoded), hour); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("noncanonical origin accepted: %s", encoded)
		}
	}
}

func TestChronicleOriginAddsFirstVisitToExistingHourChain(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 29, 12, 10, 0, 0, time.UTC)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "Earlier source with a later revisit", 512)
	receipt, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(ctx, o, at); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordObservationSighting(ctx, o, at.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if ok, err := originStore(t, s).RecordObservationSightingWithChronicleOrigin(ctx, o, at, receipt); err != nil || !ok {
		t.Fatalf("first timestamp retry: %v %v", ok, err)
	}
	if count, last, found, err := s.ObservationSightingStats(ctx, o.ContentID()); err != nil || !found || count != 2 || !last.Equal(at.Add(2*time.Hour)) {
		t.Fatalf("visit count after first proof %d %v %v %v", count, last, found, err)
	}
	if err := s.deleteSourceStaged(ctx, o.ContentID(), nil); err != nil {
		t.Fatalf("staged chain erasure: %v", err)
	}
	if _, found, err := originStore(t, s).ChronicleObservationOrigin(ctx, o.ContentID(), at); err != nil || found {
		t.Fatalf("staged erasure left origin %v %v", found, err)
	}
}

func TestChronicleOriginConcurrentDeletionCannotLeaveEligibleOldVisit(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 29, 12, 10, 0, 0, time.UTC)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "Capture while recap is removed", 512)
	receipt, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	store := originStore(t, s)
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, err := store.PutObservationAtWithChronicleOrigin(ctx, o, at.Add(time.Second), receipt)
		errs <- err
	}()
	go func() { defer wg.Done(); <-start; errs <- s.DeleteChronicle(ctx, observationTimelineHourID(at)) }()
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, found, err := originStore(t, s).ChronicleObservationOrigin(ctx, o.ContentID(), at); err != nil || found {
		t.Fatalf("old visit eligible after deletion %v %v", found, err)
	}
	if _, found, err := s.GetObservation(ctx, o.ContentID()); err != nil || !found {
		t.Fatalf("source lost %v %v", found, err)
	}
}

func TestChronicleOriginInterruptedStagedErasureAcrossVisitHours(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xd5)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 29, 12, 10, 0, 0, time.UTC)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "Many visits to a source", 512)
	other, _ := capture.SanitizeObservation("editor.app", "", "Unrelated retained source", 512)
	receipt, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := originStore(t, s).PutObservationAtWithChronicleOrigin(ctx, o, at, receipt); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := s.PutObservationAt(ctx, other, at); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 9; i++ {
		if err := s.RecordObservationSighting(ctx, o, at.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.deleteSourceStaged(ctx, o.ContentID(), func() error { return context.Canceled }); !errors.Is(err, context.Canceled) {
		t.Fatalf("failed to interrupt erasure: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if _, found, err := s.GetObservation(ctx, o.ContentID()); err != nil || found {
		t.Fatalf("interrupted erasure did not finish: %v %v", found, err)
	}
	if _, found, err := s.GetObservation(ctx, other.ContentID()); err != nil || !found {
		t.Fatalf("unrelated source lost: %v %v", found, err)
	}
}

func TestChronicleOriginBudgetFallbackRollsBackMarkerAndSavesSource(t *testing.T) {
	for _, injected := range []error{ErrTransactionBudget, ErrCorrupt, context.Canceled} {
		t.Run(injected.Error(), func(t *testing.T) {
			ctx := context.Background()
			s := openReplicaTestStore(t)
			at := time.Date(2026, 11, 29, 12, 10, 0, 0, time.UTC)
			o, _ := capture.SanitizeObservation("reader.app", "example.com", "Source under provenance write pressure", 512)
			receipt, err := s.BeginChronicleAcquisition(ctx, at)
			if err != nil {
				t.Fatal(err)
			}
			before := s.state.topicPublicationEpoch
			eligible, err := s.saveObservationWithOriginWriter(ctx, o, at, receipt, true, func(tx *Tx, id string, at time.Time, receipt chronicle.AcquisitionReceipt) (bool, error) {
				ok, err := tx.recordChronicleOrigin(id, at, receipt)
				if err != nil || !ok {
					t.Fatalf("could not write provisional marker: %v %v", ok, err)
				}
				return false, injected
			})
			if eligible {
				t.Fatal("failed provenance returned eligibility")
			}
			if errors.Is(injected, ErrTransactionBudget) {
				if err != nil {
					t.Fatalf("source-only fallback failed: %v", err)
				}
			} else if !errors.Is(err, injected) {
				t.Fatalf("error was hidden: %v", err)
			}
			_, found, err := s.GetObservation(ctx, o.ContentID())
			if err != nil || found != errors.Is(injected, ErrTransactionBudget) {
				t.Fatalf("unexpected source state: %v %v", found, err)
			}
			if s.state.topicPublicationEpoch != before {
				t.Fatal("fallback invalidated topic authority")
			}
			if err := s.view(ctx, func(r bolt.Reader) error {
				for _, id := range []string{o.ContentID(), sightingHourKey(o.ContentID(), observationTimelineHourID(at)), sightingMonthKey(o.ContentID(), at)} {
					data, found, err := s.readIndexValueReader(r, observationSightingNS, id, maxSightingHourBytes)
					clear(data)
					if err != nil {
						return err
					}
					if found {
						t.Fatalf("rolled-back provenance left sighting metadata: %s", id)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestChronicleOriginBudgetFallbackKeepsEarlierProofForRevisit(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	at := time.Date(2026, 11, 29, 12, 10, 0, 0, time.UTC)
	o, _ := capture.SanitizeObservation("reader.app", "example.com", "Previously proven source revisited", 512)
	receipt, err := s.BeginChronicleAcquisition(ctx, at)
	if err != nil {
		t.Fatal(err)
	}
	store := originStore(t, s)
	if ok, err := store.PutObservationAtWithChronicleOrigin(ctx, o, at, receipt); err != nil || !ok {
		t.Fatal(ok, err)
	}
	revisit := at.Add(time.Minute)
	receipt, err = s.BeginChronicleAcquisition(ctx, revisit)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.saveObservationWithOriginWriter(ctx, o, revisit, receipt, false, func(tx *Tx, id string, at time.Time, receipt chronicle.AcquisitionReceipt) (bool, error) {
		if ok, err := tx.recordChronicleOrigin(id, at, receipt); err != nil || !ok {
			t.Fatalf("provisional revisit proof: %v %v", ok, err)
		}
		return false, ErrTransactionBudget
	}); err != nil || ok {
		t.Fatalf("revisit fallback: %v %v", ok, err)
	}
	if got, found, err := store.ChronicleObservationOrigin(ctx, o.ContentID(), at); err != nil || !found || !got.Equal(at) {
		t.Fatalf("fallback changed earlier proof: %v %v %v", got, found, err)
	}
	if count, last, found, err := s.ObservationSightingStats(ctx, o.ContentID()); err != nil || !found || count != 2 || !last.Equal(revisit) {
		t.Fatalf("fallback duplicated or lost revisit: %d %v %v %v", count, last, found, err)
	}
}
