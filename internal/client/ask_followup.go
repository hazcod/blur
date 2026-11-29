package client

import (
	"context"
	"encoding/hex"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hazcod/blur/internal/appidentity"
	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/enrich"
)

// RetrieveSources is a bounded read of an earlier answer's handles, never a
// replay of its cached text. Raw sources are rehydrated, derived items are
// selected again from current storage, and current authored corrections win.
func (c *Client) RetrieveSources(ctx context.Context, plan assistant.Plan, ids []string) (assistant.Retrieval, error) {
	if c == nil || c.data == nil || ctx == nil {
		return assistant.Retrieval{}, ErrNotConfigured
	}
	if len(ids) > assistant.MaxEvidenceItems {
		return assistant.Retrieval{}, ErrInvalidRequest
	}
	for _, id := range ids {
		decoded, err := hex.DecodeString(id)
		if err != nil || len(decoded) != 32 || hex.EncodeToString(decoded) != id {
			return assistant.Retrieval{}, ErrInvalidRequest
		}
	}
	if err := ctx.Err(); err != nil {
		return assistant.Retrieval{}, err
	}
	epoch, stable := c.BeginMemoryRead()
	if !stable {
		return assistant.Retrieval{}, ErrMemoryChanging
	}
	var result assistant.Retrieval
	var publication assistant.PublicationGuard
	recordingContext := false
	if plan.ContextFollowup {
		var err error
		result, recordingContext, err = c.citedRecordingContext(ctx, plan, ids)
		if err != nil {
			return assistant.Retrieval{}, err
		}
	}
	if recordingContext {
		// The recording context has already selected exact current originals.
	} else if plan.SubjectFollowup {
		// Factual questions may need a source never cited in the preceding
		// answer. The planner pins the named subject and current filters;
		// MatchOnly forbids an unrelated recent-source fallback.
		if strings.TrimSpace(plan.Entity) == "" || len(plan.Terms) == 0 || !plan.MatchOnly {
			return assistant.Retrieval{}, ErrInvalidRequest
		}
		lookup := plan
		lookup.Kind = assistant.KindLookup
		fresh, err := c.RetrievePlan(ctx, lookup)
		if err != nil {
			return assistant.Retrieval{}, err
		}
		result = fresh
	} else if plan.Kind == assistant.KindTime {
		direct, handled, err := c.AnswerDirect(ctx, plan)
		if err != nil {
			return assistant.Retrieval{}, err
		}
		publication = direct.Publication
		if handled && !direct.InsufficientEvidence && direct.Text != "" {
			text := "Recorded foreground activity: " + direct.Text + " This measures saved app activity, not attention or productivity. It cannot account for periods when capture was paused or unavailable."
			result.Evidence = []assistant.Evidence{{SourceID: syntheticID("activity-followup", plan.Question, plan.Scope.Start.UTC().Format(time.RFC3339Nano), plan.Scope.End.UTC().Format(time.RFC3339Nano), direct.Text), AppID: "blur.activity", AppName: "Recorded activity", Text: text}}
		}
	} else if len(ids) > 0 {
		raw, err := c.hydrateSources(ctx, uniqueStrings(ids), nil, assistant.MaxEvidenceItems)
		if err != nil {
			return assistant.Retrieval{}, err
		}
		anchoredCorrections := make(map[string][]assistant.Evidence)
		wholeSubjectCorrections := make(map[string]bool)
		// Rehydrated citations are current claims unless the user explicitly
		// requests the original. Re-check authority before replaying them.
		if !plan.WholeDocument && !topicRequestsHistoricalSource(plan.Question) {
			if repository, ok := c.inferredRepository(); ok {
				read, stable := c.beginTopicPublication()
				if !stable {
					return assistant.Retrieval{}, ErrMemoryChanging
				}
				reader, _ := c.data.(enrich.FactSnapshotReader)
				authority := newTopicAuthority(repository, reader)
				_, limited, _, err := c.inferredTopicEvidenceWithAuthority(ctx, plan, authority)
				if err != nil {
					return assistant.Retrieval{}, err
				}
				if len(plan.Terms) == 0 {
					authority.discoveryLimited = true
				}
				var filtered bool
				raw, filtered, err = authority.filterSources(ctx, raw)
				if err != nil {
					return assistant.Retrieval{}, err
				}
				// A correction gets its own synthetic handle. Link it to a
				// previously cited capture only through that capture's saved
				// enrichment receipt, or to a cited Library item for the same
				// subject. This keeps unrelated fresh topics out of a rewrite.
				linked := make(map[string]map[string]bool)
				for _, id := range ids {
					receipt, checked, err := authority.receipt(ctx, id)
					if err != nil {
						return assistant.Retrieval{}, err
					}
					if checked && receipt.found {
						for _, entityID := range receipt.entities {
							if linked[entityID] == nil {
								linked[entityID] = make(map[string]bool)
							}
							linked[entityID][id] = true
						}
					}
				}
				correctionCount := 0
				subjectIDs := make([]string, 0, len(authority.subjects))
				for entityID := range authority.subjects {
					subjectIDs = append(subjectIDs, entityID)
				}
				sort.Strings(subjectIDs)
				for _, entityID := range subjectIDs {
					correctionID := syntheticID("library", entityID, string(assistant.OriginUserCorrection))
					if slices.Contains(ids, syntheticID("library", entityID, string(assistant.OriginInferred))) || slices.Contains(ids, syntheticID("library", entityID, string(assistant.OriginUserCorrection))) {
						wholeSubjectCorrections[correctionID] = true
						continue
					}
					entity, ok := authority.projected[entityID]
					if !ok {
						continue
					}
					for _, fact := range entity.Facts {
						factID := syntheticID("library-correction-fact", entityID, fact.ID)
						if !slices.Contains(ids, factID) && !slices.ContainsFunc(fact.Supersedes, func(source string) bool { return linked[entityID][source] }) {
							continue
						}
						if correctionCount >= assistant.MaxEvidenceItems {
							filtered = true
							break
						}
						one := entity
						one.Facts, one.OpenLoops, one.ActivitySourceIDs = []knowledge.Fact{fact}, nil, nil
						scoped, err := c.datedLibraryEntities(ctx, plan, []knowledge.Entity{one})
						if err != nil {
							return assistant.Retrieval{}, err
						}
						items, err := c.inferredEntitiesEvidence(ctx, plan, scoped, false)
						if err != nil {
							return assistant.Retrieval{}, err
						}
						for _, item := range items {
							if item.Origin == assistant.OriginUserCorrection {
								item.SourceID = factID
								anchoredCorrections[correctionID] = append(anchoredCorrections[correctionID], item)
								correctionCount++
							}
						}
					}
				}
				publication = &memoryAnswerPublication{client: c, read: read}
				result.Diagnosis.LibraryRecallLimited = limited || filtered
			}
		}
		for _, item := range raw {
			if !plan.Scope.Explicit && item.AppID != appidentity.BundleID && followupSourceInScope(item, plan) {
				result.Evidence = append(result.Evidence, item)
			}
		}
		// Current summaries/corrections may use app-owned synthetic handles. A
		// fresh selection replaces only the anchored items; it never admits the
		// whole recent window to a request to rewrite an earlier answer.
		fresh, err := c.RetrievePlan(ctx, plan)
		if err != nil {
			return assistant.Retrieval{}, err
		}
		limited := result.Diagnosis.LibraryRecallLimited
		result.Diagnosis = fresh.Diagnosis
		result.Diagnosis.LibraryRecallLimited = result.Diagnosis.LibraryRecallLimited || limited
		var selected []assistant.Evidence
		for _, item := range fresh.Evidence {
			if item.Origin == assistant.OriginUserCorrection && plan.Kind != assistant.KindEntity && !wholeSubjectCorrections[item.SourceID] && !slices.Contains(ids, item.SourceID) {
				if replacement, ok := anchoredCorrections[item.SourceID]; ok {
					selected = append(selected, replacement...)
					delete(anchoredCorrections, item.SourceID)
				}
				continue
			}
			if slices.Contains(ids, item.SourceID) || item.Origin == assistant.OriginUserCorrection && plan.Kind == assistant.KindEntity || item.Origin == assistant.OriginUserCorrection && wholeSubjectCorrections[item.SourceID] {
				selected = append(selected, item)
			}
		}
		// A cited source can name a subject that the follow-up itself does not.
		// Exact supersession edges still bind its replacement even when a fresh
		// name search cannot discover that subject from the question alone.
		if plan.Kind != assistant.KindEntity {
			correctionIDs := make([]string, 0, len(anchoredCorrections))
			for id := range anchoredCorrections {
				correctionIDs = append(correctionIDs, id)
			}
			sort.Strings(correctionIDs)
			for _, id := range correctionIDs {
				selected = append(selected, anchoredCorrections[id]...)
			}
		}
		// Current task/profile direct reads are safe only for handles which still
		// match; changed/deleted records cannot validate an old answer's prose.
		if direct, handled, err := c.AnswerDirect(ctx, plan); err != nil {
			return assistant.Retrieval{}, err
		} else if handled {
			for _, item := range direct.Sources {
				if slices.Contains(ids, item.SourceID) {
					selected = append(selected, item)
				}
			}
			result.Targets = direct.Targets
		}
		seen := map[string]bool{}
		for _, item := range selected {
			seen[item.SourceID] = true
		}
		for _, item := range result.Evidence {
			if !seen[item.SourceID] {
				selected = append(selected, item)
				seen[item.SourceID] = true
			}
		}
		if len(selected) > assistant.MaxEvidenceItems {
			selected = selected[:assistant.MaxEvidenceItems]
			result.Diagnosis.LibraryRecallLimited = true
		}
		result.Evidence = selected
		for _, target := range fresh.Targets {
			if seen[target.SourceID] {
				result.Targets = append(result.Targets, target)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return assistant.Retrieval{}, err
	}
	if !c.MemoryReadCurrent(epoch) {
		return assistant.Retrieval{}, ErrMemoryChanging
	}
	if publication != nil && !publication.Publish(func() {}) {
		return assistant.Retrieval{}, ErrMemoryChanging
	}
	return result, nil
}

func followupSourceInScope(item assistant.Evidence, plan assistant.Plan) bool {
	if !technicalSubjectSupport(plan.TechnicalSubjects, item.Text, item.AppName) {
		return false
	}
	if len(plan.AppIDs) > 0 && !slices.ContainsFunc(plan.AppIDs, func(id string) bool { return strings.EqualFold(id, item.AppID) }) {
		return false
	}
	if len(plan.Domains) > 0 && !slices.ContainsFunc(plan.Domains, func(domain string) bool { return strings.EqualFold(domain, item.Domain) }) {
		return false
	}
	return true
}

var _ assistant.SourceRetriever = (*Client)(nil)
