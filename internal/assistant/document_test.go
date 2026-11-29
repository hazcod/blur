package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

type constrainedDocumentCounter struct{ pairTokens int }

func (c constrainedDocumentCounter) CountInputTokens(_ context.Context, _, user string) (int, error) {
	var p documentPayload
	if err := json.Unmarshal([]byte(user), &p); err != nil {
		return 0, err
	}
	if len(p.Evidence) > 1 {
		return c.pairTokens, nil
	}
	return 100, nil
}

type boundedDocumentGenerator struct{ calls int }

type cancelDocumentGenerator struct{ cancel context.CancelFunc }

func (g cancelDocumentGenerator) Generate(context.Context, PackedContext, int) (ModelAnswer, error) {
	g.cancel()
	return ModelAnswer{}, ErrAnswer
}

var errDocumentRepeated = errors.New("document reduction did not converge")

func (g *boundedDocumentGenerator) Generate(_ context.Context, p PackedContext, _ int) (ModelAnswer, error) {
	g.calls++
	if g.calls > 20 {
		return ModelAnswer{}, errDocumentRepeated
	}
	return ModelAnswer{Text: "A supported detail.", SourceIDs: append([]string(nil), p.SourceIDs...)}, nil
}

func TestDocumentReductionMakesProgressOrStopsAtBudget(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pairTokens int
		wantBudget bool
	}{
		{"reduced output reserve permits merge", 600, false},
		{"even compact merge exceeds budget", 1000, true},
	} {
		for _, count := range []int{2, wholeDocumentFanout} {
			t.Run(tc.name+"/"+strconv.Itoa(count), func(t *testing.T) {
				g := &boundedDocumentGenerator{}
				r := &documentReducer{ctx: context.Background(), plan: Plan{Question: "Summarize"}, service: &Service{generator: g, counter: constrainedDocumentCounter{tc.pairTokens}, contextLimit: PromptTemplateReserve + wholeDocumentMapOut + 300}}
				for i := 0; i < count; i++ {
					id := strings.Repeat(strconv.FormatInt(int64(i+1), 16), 64)
					err := r.pushAt(0, documentNode{input: documentInput{id: id, text: "A supported detail.", origins: []string{id}}})
					if err != nil {
						if tc.wantBudget && errors.Is(err, ErrTokenBudget) {
							return
						}
						t.Fatalf("push: %v", err)
					}
				}
				root, err := r.finish()
				if tc.wantBudget {
					if !errors.Is(err, ErrTokenBudget) {
						t.Fatalf("error = %v; want token budget", err)
					}
					return
				}
				if err != nil || len(root.input.origins) != count {
					t.Fatalf("root origins = %v, error = %v", root.input.origins, err)
				}
			})
		}
	}
}

type documentTestCounter struct{}

func (documentTestCounter) CountInputTokens(_ context.Context, system, user string) (int, error) {
	return (len(system) + len(user)) / 4, nil
}

type documentTestGenerator struct {
	calls   int
	seen    []string
	systems []string
	labels  [][]string
	invalid bool
}

func (g *documentTestGenerator) Generate(_ context.Context, packed PackedContext, _ int) (ModelAnswer, error) {
	g.calls++
	var payload struct {
		Evidence []struct {
			Label string `json:"label"`
			Text  string `json:"text"`
		} `json:"evidence"`
	}
	if err := json.Unmarshal([]byte(packed.User), &payload); err != nil {
		return ModelAnswer{}, err
	}
	g.systems = append(g.systems, packed.System)
	labels := make([]string, len(payload.Evidence))
	for _, evidence := range payload.Evidence {
		g.seen = append(g.seen, evidence.Text)
	}
	for i, evidence := range payload.Evidence {
		labels[i] = evidence.Label
	}
	g.labels = append(g.labels, labels)
	if g.invalid {
		return ModelAnswer{Text: "unverified claim", SourceIDs: []string{strings.Repeat("f", 64)}}, nil
	}
	if strings.Contains(packed.System, "FINAL WHOLE-DOCUMENT ANSWER") {
		return ModelAnswer{Text: "The rollback owner is Mira.", SourceIDs: append([]string(nil), packed.SourceIDs...)}, nil
	}
	for _, row := range payload.Evidence {
		if strings.Contains(row.Text, "TAIL_ONLY") || strings.Contains(row.Text, "rollback owner is Mira") {
			return ModelAnswer{Text: "A source passage states that the rollback owner is Mira.", SourceIDs: append([]string(nil), packed.SourceIDs...)}, nil
		}
	}
	return ModelAnswer{Text: "The document discusses architecture, design, and migration.", SourceIDs: append([]string(nil), packed.SourceIDs...)}, nil
}

type documentTestRetriever struct {
	parts      []Evidence
	candidates []Evidence
	byID       map[string]Evidence
}

type cancelingDocumentRetriever struct {
	*documentTestRetriever
	cancel context.CancelFunc
}

func (r *cancelingDocumentRetriever) RetrieveSources(ctx context.Context, plan Plan, ids []string) (Retrieval, error) {
	result, err := r.documentTestRetriever.RetrieveSources(ctx, plan, ids)
	r.cancel()
	return result, err
}

func (r *documentTestRetriever) Retrieve(context.Context, string) ([]Evidence, error) {
	return append([]Evidence(nil), r.candidates...), nil
}
func (r *documentTestRetriever) KnownApps(context.Context) ([]KnownApp, error) { return nil, nil }
func (r *documentTestRetriever) AskTime() time.Time {
	return time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
}
func (r *documentTestRetriever) RetrievePlan(context.Context, Plan) (Retrieval, error) {
	return Retrieval{Evidence: append([]Evidence(nil), r.candidates...)}, nil
}
func (r *documentTestRetriever) StreamWholeDocumentParts(ctx context.Context, source Evidence, yield func(Evidence) error) error {
	for _, part := range r.parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := yield(part); err != nil {
			return err
		}
	}
	return nil
}
func (r *documentTestRetriever) RetrieveSources(_ context.Context, _ Plan, ids []string) (Retrieval, error) {
	var sources []Evidence
	for _, id := range ids {
		if item, ok := r.byID[id]; ok {
			sources = append(sources, item)
		}
	}
	return Retrieval{Evidence: sources}, nil
}

func TestWholeDocumentAskReadsEveryPartAndReturnsOriginalPartCitations(t *testing.T) {
	ctx := context.Background()
	family, edition, publication := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	intro := strings.Repeat("Architecture and migration notes. ", 12000)
	tail := "TAIL_ONLY: rollback owner is Mira."
	parts := []Evidence{
		{SourceID: strings.Repeat("1", 64), AppID: "com.example.Browser", Domain: "docs.example.test", Text: intro, Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartIndex: 0, PartCount: 2, TotalBytes: int64(len(intro) + len(tail)), Start: 0, End: int64(len(intro))}},
		{SourceID: strings.Repeat("2", 64), AppID: "com.example.Browser", Domain: "docs.example.test", Text: tail, Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartIndex: 1, PartCount: 2, TotalBytes: int64(len(intro) + len(tail)), Start: int64(len(intro)), End: int64(len(intro) + len(tail))}},
	}
	candidate := parts[0]
	byID := map[string]Evidence{parts[0].SourceID: parts[0], parts[1].SourceID: parts[1]}
	retriever := &documentTestRetriever{parts: parts, candidates: []Evidence{candidate}, byID: byID}
	generator := &documentTestGenerator{}
	service := NewService(retriever, generator, documentTestCounter{}, 2048)
	result, err := service.Ask(ctx, "Summarize the page about architecture")
	if err != nil {
		t.Fatal(err)
	}
	if result.Answer.Text != "The rollback owner is Mira." || result.Plan.WholeDocument == false || len(result.Sources) != 2 {
		t.Fatalf("whole-document answer lost its tail or cited parts: result=%+v", result)
	}
	joined := strings.Join(generator.seen, "\n")
	if !strings.Contains(joined, "Architecture and migration notes.") || !strings.Contains(joined, "TAIL_ONLY: rollback owner is Mira.") {
		t.Fatal("selected model did not see every document segment, including the tail")
	}
	for _, id := range result.Answer.SourceIDs {
		if id != parts[0].SourceID && id != parts[1].SourceID {
			t.Fatalf("answer citation did not resolve to an original part: %q", id)
		}
	}
	if result.SentItems == 0 || result.SentBytes == 0 {
		t.Fatalf("document analysis omitted request accounting: %+v", result)
	}
	for i, system := range generator.systems {
		if !strings.Contains(system, "source_labels") {
			t.Fatalf("document stage %d does not request evidence labels", i)
		}
		for j, label := range generator.labels[i] {
			if label != "S"+strconv.Itoa(j+1) {
				t.Fatalf("document stage %d label %d = %q", i, j, label)
			}
		}
	}
}

func TestWholeDocumentAskClarifiesMultipleFamiliesWithoutCallingModel(t *testing.T) {
	familyA, familyB := strings.Repeat("a", 64), strings.Repeat("d", 64)
	candidates := []Evidence{
		{SourceID: strings.Repeat("1", 64), Text: "First page", Document: DocumentProvenance{EditionID: strings.Repeat("b", 64), FamilyID: familyA, Publication: strings.Repeat("c", 64), PartCount: 1, TotalBytes: 10}},
		{SourceID: strings.Repeat("2", 64), Text: "Second page", Document: DocumentProvenance{EditionID: strings.Repeat("e", 64), FamilyID: familyB, Publication: strings.Repeat("f", 64), PartCount: 1, TotalBytes: 11}},
	}
	generator := &documentTestGenerator{}
	service := NewService(&documentTestRetriever{candidates: candidates}, generator, documentTestCounter{}, 2048)
	result, err := service.Ask(context.Background(), "Summarize the whole page")
	if err != nil {
		t.Fatal(err)
	}
	if !result.Answer.InsufficientEvidence || !strings.Contains(strings.ToLower(result.Answer.Text), "which") || generator.calls != 0 {
		t.Fatalf("ambiguous whole-document request was not clarified: result=%+v model calls=%d", result, generator.calls)
	}
}

func TestWholeDocumentAskRejectsUnverifiedModelCitation(t *testing.T) {
	part := Evidence{SourceID: strings.Repeat("1", 64), AppID: "com.example.Browser", Domain: "docs.example.test", Text: "The rollback owner is Mira."}
	generator := &documentTestGenerator{invalid: true}
	service := NewService(&documentTestRetriever{parts: []Evidence{part}, candidates: []Evidence{part}, byID: map[string]Evidence{part.SourceID: part}}, generator, documentTestCounter{}, 2048)
	result, err := service.Ask(context.Background(), "Summarize the whole page")
	if err != nil {
		t.Fatal(err)
	}
	if result.Answer.Text == "unverified claim" || len(result.Sources) != 0 || result.GenerationIssue != GenerationInvalidResponse {
		t.Fatalf("unverified whole-document answer escaped validation: %+v", result)
	}
}

func TestWholeDocumentAskRejectsUnverifiedCitationDuringStreaming(t *testing.T) {
	text := strings.Repeat("Planning detail. ", 2000)
	id := strings.Repeat("1", 64)
	part := Evidence{SourceID: id, AppID: "com.example.Browser", Text: text, Document: DocumentProvenance{EditionID: strings.Repeat("b", 64), FamilyID: strings.Repeat("a", 64), Publication: strings.Repeat("c", 64), PartCount: 1, TotalBytes: int64(len(text)), End: int64(len(text))}}
	generator := &documentTestGenerator{invalid: true}
	service := NewService(&documentTestRetriever{parts: []Evidence{part}, candidates: []Evidence{part}, byID: map[string]Evidence{id: part}}, generator, documentTestCounter{}, 2048)
	result, err := service.Ask(context.Background(), "Summarize the whole page")
	if err != nil || result.GenerationIssue != GenerationInvalidResponse || !result.Answer.InsufficientEvidence || len(result.Sources) != 0 || strings.Contains(result.Answer.Text, "unverified claim") {
		t.Fatalf("unverified streaming result = %+v, err = %v", result, err)
	}
}

func TestWholeDocumentStreamingCancellationIsNotReplacedByRecovery(t *testing.T) {
	text := strings.Repeat("Planning detail. ", 2000)
	id := strings.Repeat("1", 64)
	part := Evidence{SourceID: id, AppID: "com.example.Browser", Text: text, Document: DocumentProvenance{EditionID: strings.Repeat("b", 64), FamilyID: strings.Repeat("a", 64), Publication: strings.Repeat("c", 64), PartCount: 1, TotalBytes: int64(len(text)), End: int64(len(text))}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service := NewService(&documentTestRetriever{parts: []Evidence{part}, candidates: []Evidence{part}}, cancelDocumentGenerator{cancel}, documentTestCounter{}, 2048)
	result, err := service.Ask(ctx, "Summarize the whole page")
	if !errors.Is(err, context.Canceled) || result.Answer.Text != "" {
		t.Fatalf("result = %+v, err = %v; want cancellation", result, err)
	}
}

func TestWholeDocumentAskWithoutModelReturnsLabelledExcerptOfBothEnds(t *testing.T) {
	family, edition, publication := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	intro := "OPENING_MARK. " + strings.Repeat("Architecture and migration notes. ", 12000)
	tail := " Closing thought: CLOSING_MARK."
	prov := func(i, count int64, start, end int) DocumentProvenance {
		return DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartIndex: i, PartCount: count, TotalBytes: int64(len(intro) + len(tail)), Start: int64(start), End: int64(end)}
	}
	parts := []Evidence{
		{SourceID: strings.Repeat("1", 64), AppID: "com.example.Browser", Domain: "docs.example.test", Text: intro, Document: prov(0, 2, 0, len(intro))},
		{SourceID: strings.Repeat("2", 64), AppID: "com.example.Browser", Domain: "docs.example.test", Text: tail, Document: prov(1, 2, len(intro), len(intro)+len(tail))},
	}
	retriever := &documentTestRetriever{parts: parts, candidates: []Evidence{parts[0]}, byID: map[string]Evidence{parts[0].SourceID: parts[0], parts[1].SourceID: parts[1]}}
	service := NewService(retriever, nil, nil, 2048)
	result, err := service.Ask(context.Background(), "Summarize the page about architecture")
	if err != nil {
		t.Fatal(err)
	}
	text := result.Answer.Text
	if result.Answer.InsufficientEvidence || !result.CoverageLimited || len(result.Sources) != 2 || result.Sources[0].SourceID != parts[0].SourceID || result.Sources[1].SourceID != parts[1].SourceID || len(result.Answer.SourceIDs) != 2 || result.Answer.SourceIDs[1] != parts[1].SourceID {
		t.Fatalf("unexpected result flags or citations: insufficient=%t limited=%t source_count=%d ids=%v", result.Answer.InsufficientEvidence, result.CoverageLimited, len(result.Sources), result.Answer.SourceIDs)
	}
	if !strings.Contains(text, "OPENING_MARK") || !strings.Contains(text, "CLOSING_MARK") || !strings.Contains(text, "No AI model is configured") {
		t.Fatalf("excerpt lost an end or its model-less label: %q", text)
	}
	if len(text) > 1200+400+400 {
		t.Fatalf("excerpt not bounded: %d bytes", len(text))
	}
	retriever.candidates = []Evidence{parts[1]} // Search may select a tail part first.
	again, err := service.Ask(context.Background(), "Summarize the page about architecture")
	if err != nil || len(again.Sources) != 2 || again.Sources[0].SourceID != parts[0].SourceID || again.Sources[1].SourceID != parts[1].SourceID {
		t.Fatalf("selected tail part replaced the true excerpt sources: ids=%v err=%v", again.Answer.SourceIDs, err)
	}
}

func TestModelFreeWholeDocumentExcerptsNeverQuoteUncitedParts(t *testing.T) {
	const count = 30
	family, edition, publication := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	var parts []Evidence
	byID := make(map[string]Evidence)
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("%064x", i+1)
		text := fmt.Sprintf("PART%02d ", i)
		part := Evidence{SourceID: id, AppID: "com.example.Browser", Text: text, Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartIndex: int64(i), PartCount: count, TotalBytes: count * int64(len(text)), Start: int64(i * len(text)), End: int64((i + 1) * len(text))}}
		parts = append(parts, part)
		byID[id] = part
	}
	r := &documentTestRetriever{parts: parts, candidates: []Evidence{parts[0]}, byID: byID}
	result, err := NewService(r, nil, nil, 2048).Ask(context.Background(), "Summarize the whole page")
	if err != nil || result.Answer.InsufficientEvidence || !result.CoverageLimited || len(result.Sources) == 0 || len(result.Sources) > MaxEvidenceItems || !strings.Contains(result.Answer.Text, "excerpt") || !strings.Contains(result.Answer.Text, "PART00") || !strings.Contains(result.Answer.Text, "PART29") {
		t.Fatalf("many-part excerpt was not bounded and honestly labelled: %+v err=%v", result, err)
	}
	cited := make(map[string]bool)
	for _, id := range result.Answer.SourceIDs {
		cited[id] = true
	}
	for _, part := range parts {
		quoted := strings.Contains(result.Answer.Text, strings.TrimSpace(part.Text))
		if quoted && !cited[part.SourceID] {
			t.Fatalf("quoted %q without its original source", part.Text)
		}
	}
}

func TestWholeDocumentDisclosesSampledSourcesForManySmallParts(t *testing.T) {
	const count = 30
	family, edition, publication := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	text := "The rollout owner is Mira. "
	var parts []Evidence
	byID := make(map[string]Evidence)
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("%064x", i+1)
		part := Evidence{SourceID: id, AppID: "com.example.Browser", Text: text, Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartIndex: int64(i), PartCount: count, TotalBytes: count * int64(len(text)), Start: int64(i * len(text)), End: int64((i + 1) * len(text))}}
		parts = append(parts, part)
		byID[id] = part
	}
	r := &documentTestRetriever{parts: parts, candidates: []Evidence{parts[0]}, byID: byID}
	g := &documentTestGenerator{}
	result, err := NewService(r, g, documentTestCounter{}, 2048).Ask(context.Background(), "Summarize the whole page")
	if err != nil || result.Answer.InsufficientEvidence || !result.CoverageLimited || len(result.Sources) != MaxEvidenceItems || !strings.Contains(strings.ToLower(result.Answer.Text), "representative") || !strings.Contains(result.Answer.Text, "Mira") {
		t.Fatalf("sampled source provenance was not disclosed: answer=%q source_count=%d limited=%t err=%v", result.Answer.Text, len(result.Sources), result.CoverageLimited, err)
	}
	if seen := strings.Count(strings.Join(g.seen, ""), text); seen != count {
		t.Fatalf("model saw %d of %d original parts", seen, count)
	}
}

func TestWholeDocumentRejectsDiscontinuousOrReplacedPart(t *testing.T) {
	for _, mode := range []string{"model", "extractive"} {
		for _, mutation := range []string{"offset", "publication"} {
			t.Run(mode+"/"+mutation, func(t *testing.T) {
				family, edition, publication := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
				parts := []Evidence{
					{SourceID: strings.Repeat("1", 64), Text: "First part. ", Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartIndex: 0, PartCount: 2, TotalBytes: 24, Start: 0, End: 12}},
					{SourceID: strings.Repeat("2", 64), Text: "Second part!", Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartIndex: 1, PartCount: 2, TotalBytes: 24, Start: 12, End: 24}},
				}
				if mutation == "offset" {
					parts[1].Document.Start, parts[1].Document.End = 0, 12
				} else {
					parts[1].Document.Publication = strings.Repeat("d", 64)
				}
				r := &documentTestRetriever{parts: parts, candidates: []Evidence{parts[0]}, byID: map[string]Evidence{parts[0].SourceID: parts[0], parts[1].SourceID: parts[1]}}
				var g Generator
				var counter TokenCounter
				if mode == "model" {
					g, counter = &documentTestGenerator{}, documentTestCounter{}
				}
				result, err := NewService(r, g, counter, 2048).Ask(context.Background(), "Summarize the whole page")
				if !errors.Is(err, ErrContext) || result.Answer.Text != "" {
					t.Fatalf("changed part was published: answer=%q err=%v", result.Answer.Text, err)
				}
			})
		}
	}
}

func TestModelFreeWholeDocumentHandlesWhitespaceAtEitherEnd(t *testing.T) {
	for _, tc := range []struct {
		name, first, last, marker string
		wantPart                  int
	}{
		{"trailing", "Beginning marker. " + strings.Repeat("x", 1600), strings.Repeat(" ", 1000), "Beginning marker.", 0},
		{"leading", strings.Repeat(" ", 1600), "Ending marker.", "Ending marker.", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			total := len(tc.first) + len(tc.last)
			family, edition, publication := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
			parts := []Evidence{
				{SourceID: strings.Repeat("1", 64), Text: tc.first, Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartCount: 2, TotalBytes: int64(total), End: int64(len(tc.first))}},
				{SourceID: strings.Repeat("2", 64), Text: tc.last, Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartIndex: 1, PartCount: 2, TotalBytes: int64(total), Start: int64(len(tc.first)), End: int64(total)}},
			}
			r := &documentTestRetriever{parts: parts, candidates: []Evidence{parts[0]}, byID: map[string]Evidence{parts[0].SourceID: parts[0], parts[1].SourceID: parts[1]}}
			result, err := NewService(r, nil, nil, 2048).Ask(context.Background(), "Summarize the whole page")
			if err != nil || !result.CoverageLimited || !strings.Contains(result.Answer.Text, tc.marker) || len(result.Answer.SourceIDs) != 1 || result.Answer.SourceIDs[0] != parts[tc.wantPart].SourceID {
				t.Fatalf("whitespace obscured an available sourced excerpt: text=%q ids=%v err=%v", result.Answer.Text, result.Answer.SourceIDs, err)
			}
		})
	}
}

func TestModelFreeWholeDocumentFindsTextBetweenWhitespaceEnds(t *testing.T) {
	family, edition, publication := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	texts := []string{strings.Repeat(" ", 1600), "Middle marker.", strings.Repeat(" ", 1000)}
	total := len(texts[0]) + len(texts[1]) + len(texts[2])
	var parts []Evidence
	byID := make(map[string]Evidence)
	offset := 0
	for i, text := range texts {
		id := fmt.Sprintf("%064x", i+1)
		part := Evidence{SourceID: id, Text: text, Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartIndex: int64(i), PartCount: 3, TotalBytes: int64(total), Start: int64(offset), End: int64(offset + len(text))}}
		parts, byID[id], offset = append(parts, part), part, offset+len(text)
	}
	r := &documentTestRetriever{parts: parts, candidates: []Evidence{parts[0]}, byID: byID}
	result, err := NewService(r, nil, nil, 2048).Ask(context.Background(), "Summarize the whole page")
	if err != nil || !result.CoverageLimited || !strings.Contains(result.Answer.Text, "Middle marker.") || len(result.Answer.SourceIDs) != 1 || result.Answer.SourceIDs[0] != parts[1].SourceID {
		t.Fatalf("middle text was not shown with its source: text=%q ids=%v err=%v", result.Answer.Text, result.Answer.SourceIDs, err)
	}
}

func TestModelFreeWholeDocumentRejectsMissingOriginalOnReload(t *testing.T) {
	family, edition, publication := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	first, last := "Beginning. "+strings.Repeat("x", 1600), "End marker."
	total := len(first) + len(last)
	parts := []Evidence{
		{SourceID: strings.Repeat("1", 64), Text: first, Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartCount: 2, TotalBytes: int64(total), End: int64(len(first))}},
		{SourceID: strings.Repeat("2", 64), Text: last, Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartIndex: 1, PartCount: 2, TotalBytes: int64(total), Start: int64(len(first)), End: int64(total)}},
	}
	r := &documentTestRetriever{parts: parts, candidates: []Evidence{parts[0]}, byID: map[string]Evidence{parts[0].SourceID: parts[0]}}
	result, err := NewService(r, nil, nil, 2048).Ask(context.Background(), "Summarize the whole page")
	if !errors.Is(err, ErrWholeDocumentChanged) || result.Answer.Text != "" {
		t.Fatalf("missing tail source was published: text=%q err=%v", result.Answer.Text, err)
	}
}

func TestModelFreeShortWholePageCitesEveryQuotedPart(t *testing.T) {
	family, edition, publication := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	parts := []Evidence{
		{SourceID: strings.Repeat("1", 64), Text: "First part. ", Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartCount: 2, TotalBytes: 24, End: 12}},
		{SourceID: strings.Repeat("2", 64), Text: "Second part!", Document: DocumentProvenance{EditionID: edition, FamilyID: family, Publication: publication, PartIndex: 1, PartCount: 2, TotalBytes: 24, Start: 12, End: 24}},
	}
	r := &documentTestRetriever{parts: parts, candidates: []Evidence{parts[1]}, byID: map[string]Evidence{parts[0].SourceID: parts[0], parts[1].SourceID: parts[1]}}
	result, err := NewService(r, nil, nil, 2048).Ask(context.Background(), "Summarize the whole page")
	if err != nil || !strings.Contains(result.Answer.Text, "First part. Second part!") || len(result.Answer.SourceIDs) != 2 || result.Answer.SourceIDs[0] != parts[0].SourceID || result.Answer.SourceIDs[1] != parts[1].SourceID {
		t.Fatalf("short page was missing original citations: text=%q ids=%v err=%v", result.Answer.Text, result.Answer.SourceIDs, err)
	}
}

func TestModelFreeWholePageCancellationDuringSourceReloadDoesNotPublish(t *testing.T) {
	id := strings.Repeat("1", 64)
	source := Evidence{SourceID: id, Text: "A saved source."}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	retriever := &cancelingDocumentRetriever{documentTestRetriever: &documentTestRetriever{byID: map[string]Evidence{id: source}}, cancel: cancel}
	result, err := NewService(retriever, nil, nil, 2048).extractiveWholeDocument(ctx, Plan{WholeDocument: true}, source)
	if !errors.Is(err, context.Canceled) || result.Answer.Text != "" {
		t.Fatalf("source reload cancellation published text: %q err=%v", result.Answer.Text, err)
	}
}
