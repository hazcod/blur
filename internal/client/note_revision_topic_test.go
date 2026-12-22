package client

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

// This adapter simulates a subject name directory whose candidate prefix is
// incomplete even though the returned candidate's facts can be checked.
type incompleteDetailedNameStore struct{ *durable.Store }

func (s incompleteDetailedNameStore) FindInferredKnowledgeByNamesDetailedInScope(ctx context.Context, names []string, limit int, apps, domains []string) ([]knowledge.Entity, bool, bool, error) {
	entities, _, facts, err := s.Store.FindInferredKnowledgeByNamesDetailedInScope(ctx, names, limit, apps, domains)
	return entities, true, facts, err
}

type unknownRejectionStateStore struct{ *durable.Store }

func (s unknownRejectionStateStore) ListInferredFactSnapshot(ctx context.Context, id string, request enrich.FactSnapshotRequest) (enrich.FactSnapshotPage, error) {
	page, err := s.Store.ListInferredFactSnapshot(ctx, id, request)
	page.RejectionStateKnown, page.HasUserRejections = false, false
	return page, err
}

// Confirmed historical facts remain saved, but must not hide the current note
// from an ordinary topic question when the first fact window is obsolete.
func TestTopicAskFindsCurrentNoteBeyondObsoleteConfirmedFacts(t *testing.T) {
	ctx := context.Background()
	s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	at := time.Now().Add(-time.Hour)
	var doc notes.Document
	const revisions = 145
	id := enrich.EntityID(knowledge.Project, "Atlas", "sh.blur.notes", "local")
	for i := 1; i <= revisions; i++ {
		text := fmt.Sprintf("Atlas revision %03d uses Go.", i)
		if i == 1 {
			doc, err = s.CreateNoteDocument(ctx, text, at)
		} else {
			doc, err = s.UpdateNoteDocument(ctx, doc.ID, doc.Revision, text, at.Add(time.Duration(i)*time.Second))
		}
		if err != nil {
			t.Fatalf("revision %d: %v", i, err)
		}
		chunk := enrich.Chunk{SourceID: doc.SourceID, ModelKey: enrich.ModelKey("note-topic-regression"), End: len(text), Next: len(text), Complete: true, Proposals: []derive.Proposal{{Kind: knowledge.Project, Name: "Atlas", Fact: text, SourceID: doc.SourceID}}}
		if err := s.ApplyEnrichment(ctx, chunk); err != nil {
			t.Fatalf("enrich %d: %v", i, err)
		}
		if i < revisions {
			fact := knowledge.Fact{ID: enrich.FactID(doc.SourceID, text), Text: text, State: knowledge.Proposed, Sources: []knowledge.Source{{ID: doc.SourceID}}}
			if err := s.ConfirmInferredFact(ctx, id, fact); err != nil {
				t.Fatalf("confirm %d: %v", i, err)
			}
		}
	}
	c := NewClient(s)
	defer c.Close()
	answer, err := c.AskMemory(ctx, "What does Atlas use?")
	if err != nil || answer.Answer.InsufficientEvidence || !strings.Contains(answer.Answer.Text, "Atlas revision 145 uses Go.") {
		t.Fatalf("natural Ask missed the current note: %+v err=%v", answer, err)
	}
	var found bool
	for _, item := range answer.Sources {
		found = found || item.Layer == assistant.LayerDigest && item.Origin == assistant.OriginInferred && strings.Contains(item.Text, "Atlas revision 145 uses Go.")
		if strings.Contains(item.Text, "Atlas revision 001 uses Go.") {
			t.Fatalf("obsolete claim escaped: %+v", item)
		}
	}
	if !found {
		t.Fatalf("current Library fact missing from natural Ask: %+v", answer)
	}
	identity, err := c.AskMemory(ctx, "What do you remember about Atlas?")
	if err != nil || identity.Answer.InsufficientEvidence || !strings.Contains(identity.Answer.Text, "Atlas revision 145 uses Go.") {
		t.Fatalf("identity question missed the current note: %+v err=%v", identity, err)
	}
	model := &singleSearchModel{answer: assistant.ModelAnswer{InsufficientEvidence: true}}
	apple := NewClient(s)
	defer apple.Close()
	apple.localAI = &localAIController{settings: LocalAISettings{Enabled: true, Provider: ProviderApple, Model: AppleSystemModel}, askModel: model, service: notes.NewService(s, nil, nil)}
	appleAnswer, err := apple.AskMemory(ctx, "What do you remember about Atlas?")
	if err != nil || appleAnswer.Answer.InsufficientEvidence || !strings.Contains(appleAnswer.Answer.Text, "Atlas revision 145 uses Go.") || model.answerCalls != 0 {
		t.Fatalf("Apple identity path missed the current note: %+v calls=%d err=%v", appleAnswer, model.answerCalls, err)
	}
	incomplete := NewClient(incompleteDetailedNameStore{s})
	defer incomplete.Close()
	uncertain, handled, err := incomplete.AnswerDirect(ctx, assistant.Plan{Kind: assistant.KindEntity, Entity: "Atlas", Question: "What do you remember about Atlas?"})
	if err != nil || !handled || !uncertain.InsufficientEvidence || !uncertain.CoverageLimited || len(uncertain.Sources) != 0 {
		t.Fatalf("incomplete candidate search was treated as authoritative: %+v handled=%t err=%v", uncertain, handled, err)
	}
	unknown := NewClient(unknownRejectionStateStore{s})
	defer unknown.Close()
	unverified, handled, err := unknown.AnswerDirect(ctx, assistant.Plan{Kind: assistant.KindEntity, Entity: "Atlas", Question: "What do you remember about Atlas?"})
	if err != nil || !handled || !unverified.InsufficientEvidence || !unverified.CoverageLimited || len(unverified.Sources) != 0 {
		t.Fatalf("unknown rejection state was treated as authoritative: %+v handled=%t err=%v", unverified, handled, err)
	}
	if identity.Publication == nil || !identity.Publication.Publish(func() {}) {
		t.Fatal("recovered answer did not carry a current publication guard")
	}
	if err := s.CorrectInferredFact(ctx, id, enrich.FactID(doc.SourceID, "Atlas revision 145 uses Go."), "Atlas now uses Rust."); err != nil {
		t.Fatal(err)
	}
	if identity.Publication.Publish(func() {}) {
		t.Fatal("a later correction failed to invalidate the recovered answer")
	}
}
