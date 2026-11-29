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
)

// Confirmed historical facts remain saved, but must not hide the current note
// from an ordinary topic question when the first fact window is obsolete.
func TestTopicAskFindsCurrentNoteBeyondObsoleteConfirmedFacts(t *testing.T) {
	ctx := context.Background()
	s, err := durable.OpenDurable(filepath.Join(t.TempDir(), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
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
}
