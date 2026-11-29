package durable

import (
	"context"
	"errors"
	"testing"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
)

func TestInferredFactSnapshotFencesEditsAndAppends(t *testing.T) {
	for _, mode := range []string{"correct", "dismiss", "append", "source"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			path, key := durableTestPath(t), durableTestKey(t, 0xe2)
			s, err := OpenDurable(path, key, CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
			seedSparseInferredFacts(t, s, id, 3, 1)
			first, err := s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{Limit: 1})
			if err != nil || first.Revision == "" || !first.HasMore || first.Next == "" || len(first.Facts) != 1 {
				t.Fatalf("initial snapshot: %+v %v", first, err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = OpenDurable(path, key, OpenExisting)
			if err != nil {
				t.Fatal(err)
			}
			next, err := s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{After: first.Next, Revision: first.Revision, Limit: 1})
			if err != nil || len(next.Facts) != 1 || next.Revision != first.Revision {
				t.Fatalf("snapshot after reopen: %+v %v", next, err)
			}
			switch mode {
			case "correct":
				err = s.CorrectInferredFact(ctx, id, first.Facts[0].ID, "Atlas fact was corrected.")
			case "dismiss":
				err = s.DismissInferredFact(ctx, id, first.Facts[0].ID)
			case "append", "source":
				err = s.inferredUpdate(ctx, func(tx *Tx) error {
					record, _, err := s.readInferredRecord(tx.writer, id)
					if err != nil {
						return err
					}
					if mode == "append" {
						err = tx.appendInferredFact(&record, knowledge.Fact{ID: "late", Text: "Late detail", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}})
					} else {
						err = tx.appendInferredSource(&record, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
					}
					if err != nil {
						return err
					}
					return tx.putInferredRecord(record, true)
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{After: first.Next, Revision: first.Revision, Limit: 1})
			if !errors.Is(err, enrich.ErrStale) {
				t.Fatalf("%s did not invalidate snapshot: %v", mode, err)
			}
			if mode == "append" {
				if _, err = s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: first.Next, Limit: 1}); err != nil {
					t.Fatalf("ordinary cursor invalidated on append: %v", err)
				}
			}
		})
	}
}

func TestInferredFactSnapshotFencesOverflowConfirmation(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xe3), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	chunk := enrichmentFixture(t, s, "work.example", "Atlas ships Friday.", derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: "Atlas ships Friday."})
	if err = s.ApplyEnrichment(ctx, chunk); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	first, err := s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{Limit: 1})
	if err != nil || len(first.Facts) != 1 {
		t.Fatal(first, err)
	}
	if err = s.ConfirmInferredFact(ctx, id, first.Facts[0]); err != nil {
		t.Fatal(err)
	}
	_, err = s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{Revision: first.Revision, Limit: 1})
	if !errors.Is(err, enrich.ErrStale) {
		t.Fatalf("confirmation did not invalidate snapshot: %v", err)
	}
}

func TestInferredFactSnapshotFencesLargeDirectoryContinuation(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0xe4)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	id, _ := seedLargeSourceFactCursor(t, s)
	first, err := s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{Limit: 1})
	if err != nil || len(first.Facts) != 0 || !first.HasMore || first.Revision == "" {
		t.Fatalf("first source scan: %+v %v", first, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	complete, err := s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{After: first.Next, Revision: first.Revision, Limit: 1})
	if err != nil || len(complete.Facts) != 1 || complete.Revision != first.Revision {
		t.Fatalf("continued source scan: %+v %v", complete, err)
	}
	err = s.inferredUpdate(ctx, func(tx *Tx) error {
		record, _, err := s.readInferredRecord(tx.writer, id)
		if err != nil {
			return err
		}
		if err = tx.appendInferredSource(&record, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"); err != nil {
			return err
		}
		return tx.putInferredRecord(record, true)
	})
	if err != nil {
		t.Fatal(err)
	}
	stale, err := s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{After: first.Next, Revision: first.Revision, Limit: 1})
	if !errors.Is(err, enrich.ErrStale) || len(stale.Facts) != 0 || stale.Revision != "" {
		t.Fatalf("source mutation leaked stale page: %+v %v", stale, err)
	}
}

func TestInferredFactSnapshotRejectsUnboundContinuation(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xe5), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	seedSparseInferredFacts(t, s, id, 3, 1)
	first, err := s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []enrich.FactSnapshotRequest{{After: first.Next, Limit: 1}, {Revision: "bad", Limit: 1}, {After: first.Next, Revision: first.Revision, Limit: 0}} {
		if _, err = s.ListInferredFactSnapshot(ctx, id, req); !errors.Is(err, enrich.ErrInvalid) {
			t.Fatalf("invalid snapshot accepted: %+v %v", req, err)
		}
	}
}

func TestInferredFactSnapshotHonorsPhysicalReadBudget(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xe6), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	seedSparseInferredFacts(t, s, id, 3, 1)
	for _, request := range []enrich.FactSnapshotRequest{
		{Limit: 2, MaxReadOps: 1, MaxReadBytes: 6 << 20},
		{Limit: 2, MaxReadOps: 100, MaxReadBytes: 1},
	} {
		page, err := s.ListInferredFactSnapshot(ctx, id, request)
		if !errors.Is(err, enrich.ErrCapacity) || len(page.Facts) != 0 || page.Revision != "" || page.Next != "" {
			t.Fatalf("budget exhaustion published a partial snapshot: page=%+v err=%v", page, err)
		}
	}
	page, err := s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{Limit: 2, MaxReadOps: 100, MaxReadBytes: 6 << 20})
	if err != nil || len(page.Facts) != 2 || page.Revision == "" {
		t.Fatalf("bounded snapshot did not succeed: %+v %v", page, err)
	}
	for _, request := range []enrich.FactSnapshotRequest{{Limit: 1, MaxReadOps: 1}, {Limit: 1, MaxReadBytes: 1}, {Limit: 1, MaxReadOps: -1, MaxReadBytes: 1}} {
		if _, err := s.ListInferredFactSnapshot(ctx, id, request); !errors.Is(err, enrich.ErrInvalid) {
			t.Fatalf("invalid budget accepted: %+v %v", request, err)
		}
	}
}

func TestOverflowConfirmationPreservesLegacyFactCursor(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0xe6), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	chunk := enrichmentFixture(t, s, "work.example", "Atlas ships Friday.", derive.Proposal{Kind: knowledge.Project, Name: "Atlas", Fact: "Atlas ships Friday."})
	if err = s.ApplyEnrichment(ctx, chunk); err != nil {
		t.Fatal(err)
	}
	id := enrich.EntityID(knowledge.Project, "Atlas", "chat.app", "work.example")
	first, err := s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{Limit: 1})
	if err != nil || len(first.Facts) != 1 {
		t.Fatal(first, err)
	}
	proposed := first.Facts[0]
	err = s.inferredUpdate(ctx, func(tx *Tx) error {
		record, _, err := s.readInferredRecord(tx.writer, id)
		if err != nil {
			return err
		}
		record.FactPagesVersion = 0
		record.FactCount = 2
		record.Entity.Facts = []knowledge.Fact{{ID: "inline", Text: "Saved inline fact", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}}}
		return tx.putIndexValueLocked(inferredEntityNS, id, mustJSON(record))
	})
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{Limit: 1})
	if err != nil || page.Next == "" {
		t.Fatal(page, err)
	}
	snapshot, err := s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfirmInferredFact(ctx, id, proposed); err != nil {
		t.Fatal(err)
	}
	next, err := s.ListInferredFactsPage(ctx, id, knowledge.FactPageRequest{After: page.Next, Limit: 1})
	if err != nil || len(next.Facts) != 1 || next.Facts[0].State != knowledge.Confirmed {
		t.Fatalf("confirmation invalidated legacy cursor: %+v %v", next, err)
	}
	if _, err = s.ListInferredFactSnapshot(ctx, id, enrich.FactSnapshotRequest{After: snapshot.Next, Revision: snapshot.Revision, Limit: 1}); !errors.Is(err, enrich.ErrStale) {
		t.Fatalf("confirmation did not fence snapshot: %v", err)
	}
}
