package client

import (
	"slices"
	"strings"
	"unicode/utf8"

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
	title := newWindowTitle(item.Title)
	if _, end := search.FocusContentPassage(item.Text, terms, focusPassageBytes, title.repeatedBy); end > 0 {
		// A line of the window's own holds a question word. The heading that
		// repeats the title may hold another and then belongs to the passage.
		if start, end := search.FocusPassage(item.Text, terms, focusPassageBytes); end > start {
			item.MatchStart, item.MatchEnd = start, end
		}
		return
	}
	// Only the title holds the question's words. A question that names the
	// window ("what does the school letter say", "how much was the hotel") asks
	// for what is in it, so its text is shown from below its heading.
	if wordBits(item.Title, plainSpellings(terms)) == 0 {
		return
	}
	if start, end := title.textBelow(item.Text, assistant.MaxEvidenceBytes); start > 0 || end < len(item.Text) {
		item.MatchStart, item.MatchEnd = start, end
	}
}

// windowTitle is a window title as the words the index reads.
type windowTitle []string

func newWindowTitle(title string) windowTitle {
	var words windowTitle
	for _, word := range compoundWords(title) {
		words = append(words, word.token)
	}
	return words
}

// repeatedBy reports a line made only of the title's words: the tab, heading
// or chat header that names the window in its own text.
func (t windowTitle) repeatedBy(line string) bool {
	words := compoundWords(line)
	for _, word := range words {
		if !slices.Contains(t, word.token) {
			return false
		}
	}
	return len(words) > 0
}

// headedBy reports a line that reads as the title does from its first word:
// the heading of the page, document or conversation. A site or app name, which
// a title ends with, also stands in menus and footers and is not one.
func (t windowTitle) headedBy(line string) bool {
	words := compoundWords(line)
	if len(words) == 0 || len(words) > len(t) {
		return false
	}
	for i, word := range words {
		if t[i] != word.token {
			return false
		}
	}
	return true
}

// textBelow is the text under the window's heading, at most maxBytes long and
// ending on a whole line. Without a heading, or with nothing under it, the text
// is taken from the top.
func (t windowTitle) textBelow(text string, maxBytes int) (start, end int) {
	for offset := 0; offset < len(text); {
		line, next := text[offset:], len(text)
		if i := strings.IndexByte(line, '\n'); i >= 0 {
			line, next = line[:i], offset+i+1
		}
		if t.headedBy(line) {
			start = next
			break
		}
		offset = next
	}
	if strings.TrimSpace(text[start:]) == "" {
		start = 0
	}
	end = len(text)
	if end-start > maxBytes {
		end = start + maxBytes
		if i := strings.LastIndexByte(text[start:end], '\n'); i > 0 {
			end = start + i
		} else {
			for end > start && !utf8.RuneStart(text[end]) {
				end--
			}
		}
	}
	return start, end
}
