package client

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/enrich"
)

// Explicit source/history requests can still inspect an original, including
// a passage corrected for current answers. Search itself always keeps it.
func topicRequestsHistoricalSource(question string) bool {
	trimmed := strings.TrimSpace(strings.ToLower(question))
	// A second clause can ask for current truth even after a historical opener.
	body := strings.TrimRight(trimmed, "?.! ")
	if body == "show original" || body == "show the original" {
		return true
	}
	if strings.ContainsAny(body, "?!;\n\r") {
		return false
	}
	words := strings.FieldsFunc(body, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for i, word := range words {
		if i > 0 {
			switch word {
			case "what", "who", "where", "when", "why", "how", "which", "but", "now", "current", "currently", "owns", "is", "are", "tell", "say", "explain", "describe":
				return false
			}
		}
		if i > 0 && words[i-1] == "and" {
			switch word {
			case "tell", "say", "explain", "describe", "is", "are", "does", "do", "owns":
				return false
			}
		}
	}
	if len(words) >= 4 && words[0] == "what" && words[1] == "did" && words[2] == "i" && (words[3] == "read" || words[3] == "see") {
		return true
	}
	var source, historical bool
	for _, word := range words {
		switch word {
		case "source", "sources", "page", "pages", "document", "documents", "capture", "captures", "screenshot", "screenshots":
			source = true
		case "original", "originally", "historical", "previous", "previously", "earlier":
			historical = true
		}
	}
	return source && historical
}

func (a *topicAuthority) filterSources(ctx context.Context, evidence []assistant.Evidence) ([]assistant.Evidence, bool, error) {
	filtered := make([]assistant.Evidence, 0, len(evidence))
	limited := false
	// Resolve linked subjects before evaluating unlinked captures, so a
	// correction discovered later in the result cannot let an earlier raw
	// capture slip through just because of search ordering.
	for _, item := range evidence {
		if item.Layer != assistant.LayerSource || !enrich.ValidHash(item.SourceID) {
			continue
		}
		receipt, checked, err := a.receipt(ctx, item.SourceID)
		if err != nil {
			return nil, false, err
		}
		if !checked {
			continue
		}
		for _, entityID := range receipt.entities {
			if _, known := a.subjects[entityID]; known || a.subjectLookups == 0 || !enrich.IsEntityID(entityID) {
				continue
			}
			a.subjectLookups--
			entity, found, err := a.repository.GetInferredKnowledge(ctx, entityID)
			if err != nil {
				return nil, false, err
			}
			if !found {
				continue
			}
			if _, _, _, err := a.project(ctx, entity); err != nil {
				return nil, false, err
			}
		}
	}
	for _, item := range evidence {
		if item.Layer != assistant.LayerSource || !enrich.ValidHash(item.SourceID) {
			filtered = append(filtered, item)
			continue
		}
		receipt, checked, err := a.receipt(ctx, item.SourceID)
		if err != nil {
			return nil, false, err
		}
		if !checked || receipt.found && receipt.suppressed {
			limited = true
			continue
		}
		unverified := false
		for _, entityID := range receipt.entities {
			complete, known := a.subjects[entityID]
			if !known {
				if a.subjectLookups == 0 || !enrich.IsEntityID(entityID) {
					unverified = true
					break
				}
				a.subjectLookups--
				entity, found, err := a.repository.GetInferredKnowledge(ctx, entityID)
				if err != nil {
					return nil, false, err
				}
				if !found {
					unverified = true
					break
				}
				if _, _, _, err := a.project(ctx, entity); err != nil {
					return nil, false, err
				}
				complete = a.subjects[entityID]
			}
			if !complete || a.corrected[entityID] {
				unverified = true
				break
			}
		}
		if unverified || a.superseded[item.SourceID] || (!receipt.found || len(receipt.entities) == 0) && (a.discoveryLimited || len(a.corrected) > 0) {
			limited = true
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered, limited, nil
}

// Topic authority work is bounded independently from search and answer size.
// A limit or a stale snapshot never proves that an unseen correction is absent.
const (
	topicAuthorityMaxPages        = 16
	topicAuthorityPagesPerSubject = 4
	topicAuthorityMaxReceipts     = 256
	topicAuthorityMaxBytes        = 1 << 20
	// Each snapshot request has its own hard physical budget in addition to
	// the aggregate request count. MaxValueBytes must fit one stored record.
	topicAuthorityReadOps        = 384
	topicAuthorityReadBytes      = 6 << 20
	topicAuthoritySubjectLookups = 4
)

type topicAuthority struct {
	repository             enrich.Repository
	reader                 enrich.FactSnapshotReader
	pages, receipts, bytes int
	checked                map[string]topicReceipt
	subjects               map[string]bool
	rejectionKnown         map[string]bool
	corrected              map[string]bool
	projected              map[string]knowledge.Entity
	discoveryLimited       bool
	superseded             map[string]bool
	subjectLookups         int
}

type topicReceipt struct {
	found, suppressed bool
	entities          []string
}

func newTopicAuthority(repository enrich.Repository, reader enrich.FactSnapshotReader) *topicAuthority {
	return &topicAuthority{repository: repository, reader: reader, pages: topicAuthorityMaxPages, receipts: topicAuthorityMaxReceipts, bytes: topicAuthorityMaxBytes, checked: make(map[string]topicReceipt), subjects: make(map[string]bool), rejectionKnown: make(map[string]bool), corrected: make(map[string]bool), projected: make(map[string]knowledge.Entity), superseded: make(map[string]bool), subjectLookups: topicAuthoritySubjectLookups}
}

func (a *topicAuthority) receipt(ctx context.Context, id string) (topicReceipt, bool, error) {
	if receipt, ok := a.checked[id]; ok {
		return receipt, true, nil
	}
	if a.receipts == 0 {
		return topicReceipt{}, false, nil
	}
	a.receipts--
	progress, found, err := a.repository.GetEnrichmentProgress(ctx, id)
	if err != nil {
		return topicReceipt{}, false, err
	}
	if found && progress.SourceID != id {
		return topicReceipt{}, false, errKnowledgePage
	}
	receipt := topicReceipt{found: found, suppressed: progress.Suppressed, entities: slices.Clone(progress.Entities)}
	a.checked[id] = receipt
	return receipt, true, nil
}

// project reads all facts under one subject revision before accepting any
// current claim. It retains later corrections ahead of ordinary facts, checks
// each inferred support receipt, and preserves full supersession metadata.
func (a *topicAuthority) project(ctx context.Context, entity knowledge.Entity) (knowledge.Entity, []string, bool, error) {
	unverified := func() (knowledge.Entity, []string, bool, error) {
		delete(a.projected, entity.ID)
		a.subjects[entity.ID] = false
		a.rejectionKnown[entity.ID] = false
		entity.Facts, entity.OpenLoops, entity.ActivitySourceIDs = nil, nil, nil
		return entity, nil, false, nil
	}
	if a.reader == nil {
		return unverified()
	}
	var facts []knowledge.Fact
	seenIDs, seenCursors := map[string]bool{}, map[string]bool{}
	after, revision := "", ""
	complete := false
	var rejectionKnown, hasRejections bool
	for step := 0; step < topicAuthorityPagesPerSubject && a.pages > 1; step++ {
		if err := ctx.Err(); err != nil {
			return knowledge.Entity{}, nil, false, err
		}
		a.pages--
		page, err := a.reader.ListInferredFactSnapshot(ctx, entity.ID, enrich.FactSnapshotRequest{After: after, Revision: revision, Limit: 64, MaxReadOps: topicAuthorityReadOps, MaxReadBytes: topicAuthorityReadBytes})
		if errors.Is(err, enrich.ErrStale) || errors.Is(err, enrich.ErrCapacity) {
			return unverified()
		}
		if err != nil {
			return knowledge.Entity{}, nil, false, err
		}
		if page.Revision == "" || len(page.Revision) > 128 || !utf8.ValidString(page.Revision) || strings.ContainsRune(page.Revision, 0) || revision != "" && revision != page.Revision || len(page.Facts) > 64 || page.HasMore != (page.Next != "") || len(page.Next) > 4096 || !utf8.ValidString(page.Next) || strings.ContainsRune(page.Next, 0) || page.HasMore && (page.Next == after || seenCursors[page.Next]) {
			return knowledge.Entity{}, nil, false, errKnowledgePage
		}
		if page.HasUserRejections && !page.RejectionStateKnown || step > 0 && (page.RejectionStateKnown != rejectionKnown || page.HasUserRejections != hasRejections) {
			return knowledge.Entity{}, nil, false, errKnowledgePage
		}
		rejectionKnown, hasRejections = page.RejectionStateKnown, page.HasUserRejections
		revision = page.Revision
		for _, fact := range page.Facts {
			probe := knowledge.Entity{ID: entity.ID, Kind: entity.Kind, Name: entity.Name, State: entity.State, Facts: []knowledge.Fact{fact}}
			if probe.Validate() != nil || seenIDs[fact.ID] {
				return knowledge.Entity{}, nil, false, errKnowledgePage
			}
			seenIDs[fact.ID] = true
			a.bytes -= len(fact.Text) + len(fact.ID) + len(fact.Sources)*128 + len(fact.Supersedes)*64
			if a.bytes < 0 {
				return unverified()
			}
			facts = append(facts, fact)
		}
		if !page.HasMore {
			complete = true
			break
		}
		after = page.Next
		seenCursors[after] = true
	}
	if !complete {
		return unverified()
	}
	var corrections, ordinary []knowledge.Fact
	var superseded []string
	legacyCorrection := false
	for _, fact := range facts {
		if fact.State == knowledge.Dismissed {
			continue
		}
		authored := false
		for _, source := range fact.Sources {
			authored = authored || source.UserAuthored
		}
		if authored {
			corrections = append(corrections, fact)
			superseded = append(superseded, fact.Supersedes...)
			legacyCorrection = legacyCorrection || len(fact.Supersedes) == 0
		}
	}
	hasCorrections := len(corrections) > 0 || rejectionKnown && hasRejections
	completeOutput := len(corrections) <= knowledge.MaxFacts
	authorityComplete := true
	if len(corrections) > knowledge.MaxFacts {
		corrections = corrections[:knowledge.MaxFacts]
	}
	suppressed := make(map[string]bool, len(superseded))
	for _, id := range superseded {
		suppressed[id] = true
	}
	if legacyCorrection {
		authorityComplete = false // Older corrections lack exact source edges.
		for _, id := range entity.ActivitySourceIDs {
			suppressed[id] = true
			superseded = append(superseded, id)
		}
		completeOutput = completeOutput && !entity.ActivityHasMore
	}
	for _, fact := range facts {
		if fact.State == knowledge.Dismissed {
			continue
		}
		authored := false
		for _, source := range fact.Sources {
			authored = authored || source.UserAuthored
		}
		if authored {
			continue
		}
		var sources []knowledge.Source
		for _, source := range fact.Sources {
			if suppressed[source.ID] || hasCorrections {
				completeOutput = false
				continue
			}
			receipt, checked, err := a.receipt(ctx, source.ID)
			if err != nil {
				return knowledge.Entity{}, nil, false, err
			}
			if !checked || !receipt.found || receipt.suppressed || !slices.Contains(receipt.entities, entity.ID) {
				if !checked || !receipt.found || !slices.Contains(receipt.entities, entity.ID) {
					authorityComplete = false
				}
				completeOutput = false
				continue
			}
			sources = append(sources, source)
		}
		if len(sources) == 0 {
			continue
		}
		fact.Sources = sources
		if len(corrections)+len(ordinary) >= knowledge.MaxFacts {
			completeOutput = false
			continue
		}
		ordinary = append(ordinary, fact)
	}
	// Receipt currentness can change without changing the subject revision; the
	// caller must additionally publish behind the durable read fence.
	a.pages--
	verified, err := a.reader.ListInferredFactSnapshot(ctx, entity.ID, enrich.FactSnapshotRequest{Revision: revision, Limit: 1, MaxReadOps: topicAuthorityReadOps, MaxReadBytes: topicAuthorityReadBytes})
	if errors.Is(err, enrich.ErrStale) || errors.Is(err, enrich.ErrCapacity) {
		return unverified()
	}
	if err != nil {
		return knowledge.Entity{}, nil, false, err
	}
	if verified.Revision != revision || verified.RejectionStateKnown != rejectionKnown || verified.HasUserRejections != hasRejections || len(verified.Facts) > 1 || verified.HasMore != (verified.Next != "") {
		return knowledge.Entity{}, nil, false, errKnowledgePage
	}
	a.subjects[entity.ID] = authorityComplete
	a.rejectionKnown[entity.ID] = rejectionKnown
	if hasCorrections {
		a.corrected[entity.ID] = true
	}
	for _, id := range superseded {
		a.superseded[id] = true
	}
	entity.Facts = append(corrections, ordinary...)
	// Loops are not included in fact snapshots and cannot borrow their proof.
	if len(entity.OpenLoops) > 0 {
		entity.OpenLoops = nil
		completeOutput = false
	}
	a.projected[entity.ID] = entity
	return entity, superseded, completeOutput, nil
}
