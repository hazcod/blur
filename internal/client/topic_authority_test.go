package client

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/enrich"
)

func TestTopicAuthorityFindsLaterCorrectionAndValidatesFacts(t *testing.T) {
	oldID, goodID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	entityID := "auto-" + strings.Repeat("b", 64)
	old := knowledge.Fact{ID: "old", Text: "Atlas uses Go", State: knowledge.Proposed, Sources: []knowledge.Source{{ID: oldID}}}
	good := knowledge.Fact{ID: "good", Text: "Atlas meets on Tuesdays", State: knowledge.Proposed, Sources: []knowledge.Source{{ID: goodID}}}
	corrected := knowledge.Fact{ID: "new", Text: "Atlas uses Rust", State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}, Supersedes: []string{oldID}}
	_, data, entity := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": snapshotPage([]knowledge.Fact{old, good}, "next"), "next": snapshotPage([]knowledge.Fact{corrected}, "")}, map[string]enrich.Progress{goodID: {SourceID: goodID, Entities: []string{entityID}}})
	a := newTopicAuthority(data, data)
	projected, superseded, complete, err := a.project(context.Background(), entity)
	if err != nil || complete || !a.subjects[entity.ID] || !slices.Contains(superseded, oldID) || len(projected.Facts) != 1 || projected.Facts[0].ID != "new" {
		t.Fatalf("later correction was not authoritative: %+v superseded=%v complete=%t err=%v", projected.Facts, superseded, complete, err)
	}
	a.checked[goodID] = topicReceipt{found: true, entities: []string{entity.ID}}
	evidence, limited, err := a.filterSources(context.Background(), []assistant.Evidence{{SourceID: goodID, Layer: assistant.LayerSource, Text: good.Text}})
	if err != nil || !limited || len(evidence) != 0 {
		t.Fatalf("independent source for corrected subject escaped: %+v limited=%t err=%v", evidence, limited, err)
	}
}

func TestTopicAuthorityWithholdsStaleOrIncompleteSubjects(t *testing.T) {
	oldID := strings.Repeat("a", 64)
	old := knowledge.Fact{ID: "old", Text: "Atlas uses Go", State: knowledge.Proposed, Sources: []knowledge.Source{{ID: oldID}}}
	_, data, entity := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": snapshotPage([]knowledge.Fact{old}, "next")}, nil)
	entity.Facts = []knowledge.Fact{old}
	data.staleAt = "next"
	a := newTopicAuthority(data, data)
	projected, _, complete, err := a.project(context.Background(), entity)
	if err != nil || complete || len(projected.Facts) != 0 || a.subjects[entity.ID] {
		t.Fatalf("stale facts escaped: %+v complete=%t err=%v", projected, complete, err)
	}
	a.checked[oldID] = topicReceipt{found: true, entities: []string{entity.ID}}
	evidence, limited, err := a.filterSources(context.Background(), []assistant.Evidence{{SourceID: oldID, Layer: assistant.LayerSource, Text: old.Text}})
	if err != nil || !limited || len(evidence) != 0 {
		t.Fatalf("unresolved subject allowed a current claim: %+v limited=%t err=%v", evidence, limited, err)
	}
}

func TestTopicAuthorityKeepsOriginalOnlyForUnmixedHistoricalRequests(t *testing.T) {
	for _, tc := range []struct {
		question   string
		historical bool
	}{
		{"What did I read about Mira?", true},
		{"What did I read today about Mira and Bob?", true},
		{"What did I read about Mira? What's her role?", false},
		{"What did I read about Mira, tell me her role?", false},
		{"Show the original source for Mira, explain her role?", false},
		{"What did I read about Mira and her current role?", false},
		{"Show the original source; what is her role?", false},
		{"Show the original source for Mira", true},
		{"Show original", true},
		{"Show the original", true},
		{"What did I read about Mira and who owns it now?", false},
		{"Show the original source and say who owns it", false},
		{"Find who owns Mira's project", false},
		{"Who owns Mira's project today?", false},
	} {
		if got := topicRequestsHistoricalSource(tc.question); got != tc.historical {
			t.Errorf("%q historical=%t", tc.question, got)
		}
	}
}

func TestTopicAuthorityRejectsUnverifiedReceipt(t *testing.T) {
	source := strings.Repeat("a", 64)
	_, data, _ := snapshotSearchFixture(t, nil, map[string]enrich.Progress{source: {SourceID: strings.Repeat("c", 64)}})
	a := newTopicAuthority(data, data)
	if _, _, err := a.receipt(context.Background(), source); err == nil {
		t.Fatal("mismatched receipt was accepted")
	}
	a.receipts = 0
	evidence, limited, err := a.filterSources(context.Background(), []assistant.Evidence{{SourceID: source, Layer: assistant.LayerSource}})
	if err != nil || !limited || len(evidence) != 0 {
		t.Fatalf("exhausted receipt budget published source: %+v limited=%t err=%v", evidence, limited, err)
	}
}

func TestTopicAuthorityWithholdsUnlinkedSourcesWhenDiscoveryIncomplete(t *testing.T) {
	source := strings.Repeat("d", 64)
	_, data, _ := snapshotSearchFixture(t, nil, nil)
	a := newTopicAuthority(data, data)
	a.discoveryLimited = true
	got, limited, err := a.filterSources(context.Background(), []assistant.Evidence{{SourceID: source, Layer: assistant.LayerSource}})
	if err != nil || !limited || len(got) != 0 {
		t.Fatalf("unlinked source survived incomplete discovery: %+v limited=%t err=%v", got, limited, err)
	}
	a.checked[source] = topicReceipt{found: true}
	got, limited, err = a.filterSources(context.Background(), []assistant.Evidence{{SourceID: source, Layer: assistant.LayerSource}})
	if err != nil || !limited || len(got) != 0 {
		t.Fatalf("receipt without linked subjects survived incomplete discovery: %+v limited=%t err=%v", got, limited, err)
	}
}

func TestTopicAuthorityRetainsUnrelatedLinkedSubject(t *testing.T) {
	source := strings.Repeat("d", 64)
	other := "auto-" + strings.Repeat("e", 64)
	_, data, _ := snapshotSearchFixture(t, nil, nil)
	a := newTopicAuthority(data, data)
	a.corrected["auto-"+strings.Repeat("f", 64)] = true
	a.subjects[other] = true
	a.checked[source] = topicReceipt{found: true, entities: []string{other}}
	got, limited, err := a.filterSources(context.Background(), []assistant.Evidence{{SourceID: source, Layer: assistant.LayerSource}})
	if err != nil || limited || len(got) != 1 {
		t.Fatalf("unrelated subject was withheld: %+v limited=%t err=%v", got, limited, err)
	}
}

func TestTopicAuthorityRejectsInconsistentRejectionState(t *testing.T) {
	first, second := snapshotPage(nil, "next"), snapshotPage(nil, "")
	first.RejectionStateKnown = true
	second.RejectionStateKnown, second.HasUserRejections = true, true
	_, data, entity := snapshotSearchFixture(t, map[string]enrich.FactSnapshotPage{"": first, "next": second}, nil)
	a := newTopicAuthority(data, data)
	if _, _, _, err := a.project(context.Background(), entity); err == nil {
		t.Fatal("inconsistent rejection state was accepted across snapshot pages")
	}
}
