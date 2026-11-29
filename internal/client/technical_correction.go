package client

import (
	"context"
	"slices"
	"strings"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/search"
)

// Size the authority quantum by actual linked subjects, including multiple
// subjects derived from the same source. The existing byte and per-subject
// limits still apply, and unvisited links report incomplete coverage.
func prepareTechnicalAuthority(ctx context.Context, authority *topicAuthority, evidence []assistant.Evidence) error {
	subjects := make(map[string]bool)
	for _, item := range evidence {
		if item.Layer != assistant.LayerSource || !enrich.ValidHash(item.SourceID) {
			continue
		}
		receipt, checked, err := authority.receipt(ctx, item.SourceID)
		if err != nil {
			return err
		}
		if !checked || !receipt.found {
			continue
		}
		for _, id := range receipt.entities {
			if enrich.IsEntityID(id) {
				subjects[id] = true
			}
		}
	}
	count := min(len(subjects), enrich.MaxSourceEntities)
	authority.subjectLookups = max(authority.subjectLookups, count)
	authority.pages = max(authority.pages, (topicAuthorityPagesPerSubject+1)*count+1)
	return nil
}

// technicalCorrectionEvidence replaces a withheld technical source only with
// corrections that both supersede it and name the requested identifier. The
// original order preserves comparison fairness across independent subjects.
func (c *Client) technicalCorrectionEvidence(ctx context.Context, plan assistant.Plan, authority *topicAuthority, original, allowed []assistant.Evidence) ([]assistant.Evidence, bool, error) {
	allowedByID := make(map[string]assistant.Evidence, len(allowed))
	for _, item := range allowed {
		allowedByID[item.SourceID] = item
	}
	var result []assistant.Evidence
	seen := make(map[string]int)
	limited := false
	limit := technicalEvidenceLimit(plan)
	identifierTerms, err := search.NormalizeTokens(strings.Join(plan.TechnicalSubjects, " "), search.MaxTerms)
	if err != nil {
		return nil, false, err
	}
	admit := func(item assistant.Evidence) {
		if index, ok := seen[item.SourceID]; ok {
			if index >= 0 {
				for _, subject := range item.TechnicalSubjects {
					if !slices.Contains(result[index].TechnicalSubjects, subject) {
						result[index].TechnicalSubjects = append(result[index].TechnicalSubjects, subject)
					}
				}
			}
			return
		}
		if len(result) == limit {
			seen[item.SourceID] = -1
			limited = true
			return
		}
		seen[item.SourceID] = len(result)
		result = append(result, item)
	}
	for _, source := range original {
		if item, ok := allowedByID[source.SourceID]; ok {
			admit(item)
			continue
		}
		if source.Layer != assistant.LayerSource {
			continue
		}
		receipt, checked, err := authority.receipt(ctx, source.SourceID)
		if err != nil {
			return nil, false, err
		}
		if !checked || !receipt.found {
			continue
		}
		for _, entityID := range receipt.entities {
			entity, ok := authority.projected[entityID]
			if !ok {
				continue
			}
			for _, fact := range entity.Facts {
				if !slices.Contains(fact.Supersedes, source.SourceID) || !slices.ContainsFunc(fact.Sources, func(s knowledge.Source) bool { return s.UserAuthored }) {
					continue
				}
				var supported []string
				if technicalComparison(plan) {
					for _, subject := range source.TechnicalSubjects {
						if technicalSubjectSupport([]string{subject}, fact.Text) {
							supported = append(supported, subject)
						}
					}
					if len(supported) == 0 {
						continue
					}
				} else {
					if !technicalSubjectSupport(plan.TechnicalSubjects, fact.Text) || numberedSubjectSupport(plan.NumberedSubjects, fact.Text) < len(plan.NumberedSubjects) {
						continue
					}
					terms, err := search.NormalizeTokens(fact.Text, len(fact.Text)+1)
					if err != nil {
						return nil, false, err
					}
					if slices.ContainsFunc(plan.Terms, func(term string) bool {
						return !slices.Contains(identifierTerms, term) && !slices.Contains(terms, term)
					}) {
						continue
					}
				}
				one := entity
				one.Facts, one.OpenLoops, one.ActivitySourceIDs = []knowledge.Fact{fact}, nil, nil
				scoped, err := c.datedLibraryEntities(ctx, plan, []knowledge.Entity{one})
				if err != nil {
					return nil, false, err
				}
				items, err := c.inferredEntitiesEvidence(ctx, plan, scoped, false)
				if err != nil {
					return nil, false, err
				}
				for _, item := range items {
					if item.Origin != assistant.OriginUserCorrection {
						continue
					}
					item.SourceID = syntheticID("library-correction-fact", entityID, fact.ID)
					item.CorrectionSubjectID, item.TechnicalSubjects = entityID, supported
					admit(item)
				}
			}
		}
	}
	return result, limited, nil
}
