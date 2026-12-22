package durable

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestLegacyRecapDenseSourceErasureContinuation(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	row, a, _, other := followupDependencyFixture(t, s, false)
	for i := 0; i < 290; i++ {
		o, err := capture.SanitizeObservation("editor.app", "", fmt.Sprintf("Synthetic historical source %d", i), 1024)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.PutObservationAt(ctx, o, row.Start.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if err = s.Update(ctx, func(tx *Tx) error { return tx.addChronicleSource(o.ContentID(), row.HourID) }); err != nil {
			t.Fatal(err)
		}
		row.SourceIDs = append(row.SourceIDs, o.ContentID())
	}
	sort.Strings(row.SourceIDs)
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Update(ctx, func(tx *Tx) error { return tx.putIndexRecord(chronicleNS, row.HourID, encoded) }); err != nil {
		t.Fatal(err)
	}
	if err = s.deleteSourceStaged(ctx, a.ContentID(), nil); err != nil {
		t.Fatalf("source erasure failed: %v", err)
	}
	if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || found {
		t.Fatal("recap remained", found, err)
	}
	if _, found, err := s.GetObservation(ctx, other.ContentID()); err != nil || !found {
		t.Fatal("unrelated evidence missing", found, err)
	}
}

func TestSourceRecapContinuationResumesAcrossStages(t *testing.T) {
	for _, stage := range []int{-1, 0, 1, 2, 3} {
		t.Run(fmt.Sprint(stage), func(t *testing.T) {
			t.Setenv("TZ", "UTC")
			ctx := context.Background()
			path, key := durableTestPath(t), durableTestKey(t, 0xb3)
			s, err := OpenDurable(path, key, CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			row, a, b, other := followupDependencyFixture(t, s, true)
			date, _ := localDate(row.Start.Add(10 * time.Minute))
			snapshot, found, err := s.GetTodaySnapshot(ctx, date)
			if err != nil || !found || len(snapshot.Questions) != 1 {
				t.Fatal(found, err)
			}
			if err = s.AnswerQuestion(ctx, date, snapshot.Questions[0].ID, "An authored answer survives.", row.Start.Add(30*time.Minute)); err != nil {
				t.Fatal(err)
			}
			snapshot, _, err = s.GetTodaySnapshot(ctx, date)
			if err != nil {
				t.Fatal(err)
			}
			answer := snapshot.Questions[0].AnswerSourceID
			ownerIndex := sort.SearchStrings(row.DependencyIDs(), b.ContentID())
			interrupted := false
			err = s.deleteSourceStaged(ctx, b.ContentID(), func() error {
				j, found, err := s.readSourceErasureLocked(ctx)
				if err != nil || !found {
					t.Fatal("invalid persisted journal", found, err)
				}
				match := j.Phase == 5 && j.RecapHour == row.HourID && ((stage == -1 && !j.RecapLinks) || (stage == 0 && j.RecapLinks && j.RecapIndex > ownerIndex) || (stage > 0 && j.RecapStage == stage))
				if match {
					interrupted = true
					return context.Canceled
				}
				return nil
			})
			if !interrupted || !errors.Is(err, context.Canceled) {
				t.Fatal("did not interrupt requested stage", stage, err)
			}
			if _, _, err = s.GetObservation(ctx, other.ContentID()); !errors.Is(err, ErrDeletionPending) {
				t.Fatal("partial state was readable", err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = OpenDurable(path, key, OpenExisting)
			if err != nil {
				t.Fatal("resume", err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			if _, found, err = s.GetChronicle(ctx, row.HourID); err != nil || found {
				t.Fatal("recap survived", found, err)
			}
			for _, id := range []string{a.ContentID(), other.ContentID(), answer} {
				if _, found, err = s.GetObservation(ctx, id); err != nil || !found {
					t.Fatal("unrelated evidence lost", id, found, err)
				}
			}
			if _, found, err = s.GetObservation(ctx, b.ContentID()); err != nil || found {
				t.Fatal("erased source survived", found, err)
			}
		})
	}
}

func TestCaptureRecapContinuationResumesNestedOwner(t *testing.T) {
	for _, ranged := range []bool{false, true} {
		t.Run(fmt.Sprint(ranged), func(t *testing.T) {
			t.Setenv("TZ", "UTC")
			ctx := context.Background()
			path, key := durableTestPath(t), durableTestKey(t, 0xb4)
			s, err := OpenDurable(path, key, CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			at := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
			input := "partuniqueword ordinary ending."
			word := "partuniqueword"
			if ranged {
				word = "seamquartzproof"
				input = strings.Repeat(" ", capture.MaxCapturePartTextBytes-8) + word + " ordinary ending."
			}
			summary := publishIndexedFixture(t, s, input, at)
			drainCaptureIndex(t, s)
			page, err := s.SearchExact(ctx, scopedQuery(word))
			if err != nil || len(page.Hits) != 1 {
				t.Fatal("search fixture", page, err)
			}
			source := page.Hits[0].SourceID
			var isRange bool
			if err = s.view(ctx, func(r bolt.Reader) error {
				mapping, found, e := s.captureIndexPartReader(r, source)
				if e != nil {
					return e
				}
				if !found {
					return fmt.Errorf("missing source mapping")
				}
				isRange = mapping.Range
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if isRange != ranged {
				t.Fatal("wrong source kind", isRange)
			}
			row := chronicle.Summary{HourID: observationTimelineHourID(at), Start: at, End: at.Add(time.Hour), Text: "A synthetic recap.", SourceIDs: []string{source}}
			if err = s.PutChronicle(ctx, row); err != nil {
				t.Fatal("recap fixture", err)
			}
			interrupted := false
			err = s.deleteSourceStaged(ctx, summary.ContentID(), func() error {
				j, found, e := s.readSourceErasureLocked(ctx)
				if e != nil || !found {
					t.Fatal("invalid persisted journal", found, e)
				}
				if j.Phase == 8 && j.RecapOwner == source && j.RecapStage == 1 && ((!ranged && j.PartPhase == 5 && j.RangeID == "") || (ranged && j.RangePhase == 5 && j.RangeID == source)) {
					interrupted = true
					return context.Canceled
				}
				return nil
			})
			if !interrupted || !errors.Is(err, context.Canceled) {
				t.Fatal("nested cursor not reached", err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = OpenDurable(path, key, OpenExisting)
			if err != nil {
				t.Fatal("resume", err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || found {
				t.Fatal("recap survived", found, err)
			}
			if _, found, err := s.GetCapture(ctx, summary.ContentID()); err != nil || found {
				t.Fatal("capture survived", found, err)
			}
		})
	}
}

func TestSourceRecapContinuationUpgradesPendingSchema16(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xb5)
	writeSchemaVersionFixture(t, path, key, 16)
	state, err := newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{state: state}
	if err = old.readIdentityWithSchemaLimit(ctx, 16); err != nil {
		t.Fatal(err)
	}
	row, a, _, other := followupDependencyFixture(t, old, false)
	if err = old.Update(ctx, func(tx *Tx) error {
		return tx.putIndexRecord(erasureNamespace, erasureJournalID, mustJSON(sourceErasure{SourceID: a.ContentID(), Phase: 5}))
	}); err != nil {
		t.Fatal(err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal("upgrade and resume", err)
	}
	if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || found {
		t.Fatal("recap survived", found, err)
	}
	if _, found, err := s.GetObservation(ctx, other.ContentID()); err != nil || !found {
		t.Fatal("unrelated source lost", found, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	state, err = newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	old = &Store{state: state}
	defer func(close func() error) { _ = close() }(old.Close)
	if err = old.readIdentityWithSchemaLimit(ctx, 16); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatal("older reader accepted schema 17", err)
	}
}

func TestAuthoredSourceRecapContinuationResumes(t *testing.T) {
	for _, kind := range []string{"note", "meeting"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("TZ", "UTC")
			ctx := context.Background()
			path, key := durableTestPath(t), durableTestKey(t, 0xb6)
			s, err := OpenDurable(path, key, CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			var source, id string
			var revision uint64
			var at time.Time
			if kind == "note" {
				at = time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
				doc, e := s.CreateNoteDocument(ctx, "A synthetic authored note.", at)
				if e != nil {
					t.Fatal(e)
				}
				source, id, revision = doc.SourceID, doc.ID, doc.Revision
			} else {
				meeting := fixtureMeeting("recap-continuation")
				if e := s.PutMeeting(ctx, meeting, 0); e != nil {
					t.Fatal(e)
				}
				receipt, e := s.Append(ctx, fixtureMeetingFinal(meeting.ID, "one", "Synthetic meeting evidence."))
				if e != nil {
					t.Fatal(e)
				}
				source, id = receipt.SourceID, meeting.ID
				_, at, _, e = s.GetObservationWithCaptureTime(ctx, source)
				if e != nil {
					t.Fatal(e)
				}
			}
			start := at.Truncate(time.Hour)
			row := chronicle.Summary{HourID: observationTimelineHourID(start), Start: start, End: start.Add(time.Hour), Text: "A synthetic recap.", SourceIDs: []string{source}}
			if err = s.PutChronicle(ctx, row); err != nil {
				t.Fatal("recap fixture", err)
			}
			stop := func() error {
				j, found, e := s.readSourceErasureLocked(ctx)
				if e != nil || !found {
					t.Fatal("invalid persisted journal", found, e)
				}
				if j.Phase == 5 && j.RecapOwner == source && j.RecapStage == 1 {
					return context.Canceled
				}
				return nil
			}
			if kind == "note" {
				err = s.deleteNoteDocument(ctx, id, revision, nil, stop)
			} else {
				err = s.deleteMeetingWithHook(ctx, id, stop)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatal("nested cursor not reached", err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = OpenDurable(path, key, OpenExisting)
			if err != nil {
				t.Fatal("resume", err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			if _, found, err := s.GetChronicle(ctx, row.HourID); err != nil || found {
				t.Fatal("recap survived", found, err)
			}
			if _, found, err := s.GetObservation(ctx, source); err != nil || found {
				t.Fatal("source survived", found, err)
			}
		})
	}
}

// Historical rollups could contain 256 links; current generation caps them at 64.
// Install authenticated legacy rows and their reverse edges in bounded writes.
func TestSourceRecapContinuationWithFullLegacyRollups(t *testing.T) {
	ctx := context.Background()
	s := openReplicaTestStore(t)
	s.SetChronicleZone(func() string { return rollupTestZone })
	row, _, owner, other := followupDependencyFixture(t, s, true)
	day := chronicle.DayRollupID(chronicle.DayKeyAt(row.Start, time.FixedZone("CET", 3600)))
	parents, ok := chronicle.RollupAncestorIDs(day)
	if !ok {
		t.Fatal("invalid day")
	}
	var err error
	ids := []string{day, parents[0]}
	for n, id := range ids {
		sources := make([]string, 0, chronicle.MaxRollupSources)
		for i := 0; i < chronicle.MaxRollupSources; i++ {
			sources = append(sources, fmt.Sprintf("%064x", i+1+n*chronicle.MaxRollupSources))
		}
		if n == 0 {
			sources[0] = owner.ContentID()
		}
		sort.Strings(sources)
		children := []string{row.HourID}
		if n == 1 {
			children = []string{day}
		}
		rollup := rollupTestRecord(t, id, "Synthetic historical rollup.", children, sources)
		for _, source := range sources {
			source := source
			if err = s.Update(ctx, func(tx *Tx) error { return tx.appendRollupSourceYear(source, id) }); err != nil {
				t.Fatal("link fixture", err)
			}
		}
		if err = s.Update(ctx, func(tx *Tx) error {
			old, found, e := tx.readRollup(id)
			if e != nil {
				return e
			}
			if !found {
				return fmt.Errorf("missing rollup placeholder %s", id)
			}
			rollup.Revision = old.Revision
			return tx.putIndexRecord(chronicleRollupNS, id, mustJSON(rollup))
		}); err != nil {
			t.Fatal("rollup fixture", err)
		}
	}
	if err = s.deleteSourceStaged(ctx, owner.ContentID(), nil); err != nil {
		t.Fatal("full rollup erasure", err)
	}
	for _, id := range ids {
		r, found, err := s.GetChronicleRollup(ctx, id)
		if err != nil || !found || r.Text != "" || !r.Dirty {
			t.Fatal("rollup retained deleted evidence", id, found, err)
		}
	}
	if _, found, err := s.GetObservation(ctx, other.ContentID()); err != nil || !found {
		t.Fatal("unrelated source lost", found, err)
	}
}

func TestSourceRecapJournalRejectsInvalidOwnerAndPhase(t *testing.T) {
	owner := strings.Repeat("a", 64)
	other := strings.Repeat("b", 64)
	base := sourceErasure{SourceID: owner, Phase: 5, RecapOwner: owner, RecapHour: "hour:20261106T00Z", RecapZone: "UTC"}
	if !base.valid() {
		t.Fatal("valid source child rejected")
	}
	cases := map[string]func(*sourceErasure){
		"wrong owner":               func(j *sourceErasure) { j.RecapOwner = other },
		"wrong phase":               func(j *sourceErasure) { j.Phase = 6 },
		"missing hour":              func(j *sourceErasure) { j.RecapHour = "" },
		"missing zone":              func(j *sourceErasure) { j.RecapZone = "" },
		"links before date":         func(j *sourceErasure) { j.RecapLinks = true; j.RecapAfter = "2026-11-06" },
		"index before links":        func(j *sourceErasure) { j.RecapIndex = 1 },
		"finalization before links": func(j *sourceErasure) { j.RecapStage = 1 },
		"bad stage":                 func(j *sourceErasure) { j.RecapStage = 4; j.RecapLinks = true },
		"bad final index":           func(j *sourceErasure) { j.RecapStage = 3; j.RecapLinks = true; j.RecapIndex = 1 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			j := base
			mutate(&j)
			if j.valid() {
				t.Fatal("invalid cursor accepted", j)
			}
		})
	}
	nested := base
	nested.Phase = 8
	nested.PartPhase = 5
	nested.SourceID = other
	if !nested.valid() {
		t.Fatal("valid part child rejected")
	}
	nested.RangeID = owner
	nested.RangePhase = 5
	if !nested.valid() {
		t.Fatal("valid range child rejected")
	}
	nested.RecapOwner = other
	if nested.valid() {
		t.Fatal("wrong range owner accepted")
	}
	// Even the longest plausible parent metadata stays below the journal read cap.
	nested.RecapOwner = owner
	nested.RecapZone = "America/Argentina/ComodRivadavia"
	nested.RequestedID = other
	nested.StageAfter = ""
	nested.RecapLinks = true
	nested.RecapIndex = 4096
	if !nested.valid() || len(mustJSON(nested)) > 2048 {
		t.Fatal("valid nested cursor does not fit", len(mustJSON(nested)))
	}
}
