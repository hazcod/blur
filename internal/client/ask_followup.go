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
	return c.retrieveSources(ctx, plan, ids, nil)
}

func (c *Client) RetrieveSourcesWithCorrectionSubjects(ctx context.Context, plan assistant.Plan, ids []string, subjects map[string]string) (assistant.Retrieval, error) {
	if len(subjects) > assistant.MaxEvidenceItems {
		return assistant.Retrieval{}, ErrInvalidRequest
	}
	return c.retrieveSources(ctx, plan, ids, subjects)
}

func (c *Client) retrieveSources(ctx context.Context, plan assistant.Plan, ids []string, subjects map[string]string) (assistant.Retrieval, error) {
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
		var scopedOriginals []assistant.Evidence
		var followupAuthority *topicAuthority
		historical := topicRequestsHistoricalSource(plan.Question)
		if !plan.WholeDocument && historical && len(subjects) > 0 {
			originals, guard, limited, err := c.correctionOriginals(ctx, plan, ids, subjects)
			if err != nil {
				return assistant.Retrieval{}, err
			}
			if plan.Scope.Explicit {
				scopedOriginals = originals
			} else {
				raw = append(raw, originals...)
			}
			publication = guard
			result.Diagnosis.LibraryRecallLimited = limited
		}
		// Rehydrated citations are current claims unless the user explicitly
		// requests the original. Re-check authority before replaying them.
		if !plan.WholeDocument && !historical {
			if repository, ok := c.inferredRepository(); ok {
				read, stable := c.beginTopicPublication()
				if !stable {
					return assistant.Retrieval{}, ErrMemoryChanging
				}
				reader, _ := c.data.(enrich.FactSnapshotReader)
				authority := newTopicAuthority(repository, reader)
				followupAuthority = authority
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
				hintLimited, err := projectHintedCorrectionSubjects(ctx, authority, ids, subjects)
				if err != nil {
					return assistant.Retrieval{}, err
				}
				filtered = filtered || hintLimited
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
								item.CorrectionSubjectID = entityID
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
		for _, item := range scopedOriginals {
			if item.AppID != appidentity.BundleID && followupSourceInScope(item, plan) {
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
		if followupAuthority != nil {
			var cited []assistant.Evidence
			for _, item := range fresh.Evidence {
				if item.Layer == assistant.LayerSource && slices.Contains(ids, item.SourceID) {
					cited = append(cited, item)
				}
			}
			checked, limited, err := followupAuthority.filterSources(ctx, cited)
			if err != nil {
				return assistant.Retrieval{}, err
			}
			allowed := make(map[string]bool, len(checked))
			for _, item := range checked {
				allowed[item.SourceID] = true
			}
			filtered := fresh.Evidence[:0]
			for _, item := range fresh.Evidence {
				if item.Layer != assistant.LayerSource || !slices.Contains(ids, item.SourceID) || allowed[item.SourceID] {
					filtered = append(filtered, item)
				}
			}
			fresh.Evidence = filtered
			fresh.Diagnosis.LibraryRecallLimited = fresh.Diagnosis.LibraryRecallLimited || limited
		}
		limited := result.Diagnosis.LibraryRecallLimited
		result.Diagnosis = fresh.Diagnosis
		result.Diagnosis.LibraryRecallLimited = result.Diagnosis.LibraryRecallLimited || limited
		var selected []assistant.Evidence
		for _, item := range fresh.Evidence {
			if item.Origin == assistant.OriginUserCorrection && (plan.Kind != assistant.KindEntity || len(subjects) > 0) && !wholeSubjectCorrections[item.SourceID] && !slices.Contains(ids, item.SourceID) {
				if replacement, ok := anchoredCorrections[item.SourceID]; ok {
					selected = append(selected, replacement...)
					delete(anchoredCorrections, item.SourceID)
				}
				continue
			}
			if slices.Contains(ids, item.SourceID) || item.Origin == assistant.OriginUserCorrection && plan.Kind == assistant.KindEntity && len(subjects) == 0 || item.Origin == assistant.OriginUserCorrection && wholeSubjectCorrections[item.SourceID] {
				selected = append(selected, item)
			}
		}
		// A cited source can name a subject that the follow-up itself does not.
		// Exact supersession edges still bind its replacement even when a fresh
		// name search cannot discover that subject from the question alone.
		if plan.Kind != assistant.KindEntity || len(subjects) > 0 {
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

// Subject hints are navigation aids, not authority. Every returned fact must
// still match its cited handle and an authenticated, revision-fenced snapshot.
func projectHintedCorrectionSubjects(ctx context.Context, authority *topicAuthority, ids []string, subjects map[string]string) (bool, error) {
	limited := false
	for _, id := range ids {
		entityID := subjects[id]
		if !enrich.IsEntityID(entityID) {
			continue
		}
		if _, known := authority.subjects[entityID]; known {
			continue
		}
		if authority.subjectLookups == 0 {
			limited = true
			break
		}
		authority.subjectLookups--
		entity, found, err := authority.repository.GetInferredKnowledge(ctx, entityID)
		if err != nil {
			return false, err
		}
		if !found {
			continue
		}
		if entity.ID != entityID {
			return false, errKnowledgePage
		}
		_, _, complete, err := authority.project(ctx, entity)
		if err != nil {
			return false, err
		}
		limited = limited || !complete
	}
	return limited, nil
}

func (c *Client) correctionOriginals(ctx context.Context, plan assistant.Plan, ids []string, subjects map[string]string) ([]assistant.Evidence, assistant.PublicationGuard, bool, error) {
	repository, ok := c.inferredRepository()
	if !ok {
		return nil, nil, false, nil
	}
	read, stable := c.beginTopicPublication()
	if !stable {
		return nil, nil, false, ErrMemoryChanging
	}
	reader, _ := c.data.(enrich.FactSnapshotReader)
	authority := newTopicAuthority(repository, reader)
	limited, err := projectHintedCorrectionSubjects(ctx, authority, ids, subjects)
	if err != nil {
		return nil, nil, false, err
	}
	var sourceIDs []string
	seen := make(map[string]bool)
	scopeChecks := 0
	for _, id := range ids {
		entityID := subjects[id]
		entity, ok := authority.projected[entityID]
		if !ok {
			continue
		}
		for _, fact := range entity.Facts {
			if syntheticID("library-correction-fact", entityID, fact.ID) != id || !slices.ContainsFunc(fact.Sources, func(source knowledge.Source) bool { return source.UserAuthored }) {
				continue
			}
			for _, sourceID := range fact.Supersedes {
				if seen[sourceID] {
					continue
				}
				seen[sourceID] = true
				if plan.Scope.Explicit {
					if scopeChecks == assistant.MaxEvidenceItems*8 {
						limited = true
						continue
					}
					scopeChecks++
					one, scopedFact := entity, fact
					scopedFact.Sources = []knowledge.Source{{UserAuthored: true}}
					scopedFact.Supersedes = []string{sourceID}
					one.Facts, one.OpenLoops, one.ActivitySourceIDs = []knowledge.Fact{scopedFact}, nil, nil
					matches, err := c.datedLibraryEntities(ctx, plan, []knowledge.Entity{one})
					if err != nil {
						return nil, nil, false, err
					}
					if len(matches) == 0 {
						continue
					}
				}
				if len(sourceIDs) == assistant.MaxEvidenceItems {
					limited = true
					continue
				}
				sourceIDs = append(sourceIDs, sourceID)
			}
		}
	}
	originals, err := c.hydrateSources(ctx, sourceIDs, nil, assistant.MaxEvidenceItems)
	if err != nil {
		return nil, nil, false, err
	}
	if plan.Scope.Explicit {
		start, end, _, _ := c.planWindow(plan)
		for i := range originals {
			if originals[i].CapturedAt.IsZero() || originals[i].CapturedAt.Before(start) || !originals[i].CapturedAt.Before(end) {
				// A different visit established the scope; do not present an
				// out-of-window capture timestamp as that visit's time.
				originals[i].CapturedAt, originals[i].TimeUnknown = time.Time{}, true
			}
		}
	}
	limited = limited || len(originals) < len(sourceIDs)
	return originals, &memoryAnswerPublication{client: c, read: read}, limited, nil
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
