package client

import (
	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/search"
)

// focusPassageBytes matches the passage size of the direct entity answers.
const focusPassageBytes = 768

func locateExactPassages(hits []SearchHit, terms []string) {
	for n := range hits {
		if hits[n].MatchEnd != 0 || len(hits[n].Text) <= assistant.MaxEvidenceBytes {
			continue
		} // semantic retrieval already selected a passage
		hits[n].MatchStart, hits[n].MatchEnd = search.MatchPassage(hits[n].Text, terms, assistant.MaxEvidenceBytes)
	}
}

// Budgeting source hydration is separate from accepting/indexing a document.
// Return the ranked prefix that fits instead of rejecting the entire query.
func boundSearchHydration(page search.ExactPage) search.ExactPage {
	used := 0
	for n, hit := range page.Hits {
		if hit.Bytes > MaxSearchBytes-used {
			page.Hits = page.Hits[:n]
			page.HasMore = true
			break
		}
		if hit.Bytes > 0 {
			used += hit.Bytes
		}
	}
	return page
}

// focusEvidence narrows a screen capture found by word match to the lines that
// decide a lookup, so the person reads an answer rather than the window's menus
// and less unrelated text reaches a model. Recaps, whole documents and
// technical comparisons choose their own passages, and notes and transcripts
// are not screens.
func focusEvidence(plan assistant.Plan, item *assistant.Evidence, terms []string) {
	if plan.Kind != assistant.KindLookup && plan.Kind != assistant.KindEntity || plan.Conversation || plan.WholeDocument || plan.TechnicalComparison ||
		item.Layer != assistant.LayerSource || item.AppID == "sh.blur.notes" || item.AppID == "sh.blur.meetings" {
		return
	}
	if start, end := search.FocusPassage(item.Text, terms, focusPassageBytes); end > start {
		item.MatchStart, item.MatchEnd = start, end
	}
}
