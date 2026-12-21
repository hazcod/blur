package client

import (
	"slices"
	"strings"

	"github.com/hazcod/blur/internal/search"
)

// A chat or mail window repeats things that are not its content: every contact
// in the sidebar, the input box's "Type a message". Such a line appears
// verbatim in other captures of the same app whose window title differs. A
// question word found only there says nothing about that capture, as long as
// some other candidate holds the word in content of its own.
type windowCapture struct {
	app, title, text string
	// matched has bit i set when the index reports question term i.
	matched uint32
}

// wordBits is the set of question terms that text holds in any spelling.
func wordBits(text string, spellings [][]string) uint32 {
	var mask uint32
	for _, word := range compoundWords(text) {
		for i, forms := range spellings {
			if i < 32 && slices.Contains(forms, word.token) {
				mask |= 1 << uint(i)
			}
		}
	}
	return mask
}

// windowContent returns each capture's match mask with chrome-only words
// removed, and the number of question terms its window title holds. A capture
// with no text, one that was not read, keeps its mask.
func windowContent(captures []windowCapture, spellings [][]string) (masks []uint32, titled []int) {
	type line struct{ app, text string }
	// shared records the first title a line was seen under, and whether it was
	// then seen under a different one.
	type seen struct {
		title  string
		shared bool
	}
	lines := map[line]seen{}
	for _, capture := range captures {
		for _, text := range strings.Split(capture.text, "\n") {
			key := line{capture.app, strings.TrimSpace(text)}
			if key.text == "" {
				continue
			}
			previous, found := lines[key]
			switch {
			case !found:
				lines[key] = seen{title: capture.title}
			case previous.title != capture.title:
				previous.shared = true
				lines[key] = previous
			}
		}
	}
	masks, titled = make([]uint32, len(captures)), make([]int, len(captures))
	own, chrome := make([]uint32, len(captures)), make([]uint32, len(captures))
	var anyOwn uint32
	for i, capture := range captures {
		title := wordBits(capture.title, spellings)
		for bit := range 32 {
			titled[i] += int(title >> bit & 1)
		}
		own[i] = title
		for _, text := range strings.Split(capture.text, "\n") {
			if lines[line{capture.app, strings.TrimSpace(text)}].shared {
				chrome[i] |= wordBits(text, spellings)
			} else {
				own[i] |= wordBits(text, spellings)
			}
		}
		anyOwn |= own[i]
	}
	for i, capture := range captures {
		// A word not located at all (a compound, or a source not read) stays.
		masks[i] = capture.matched &^ (chrome[i] &^ own[i] & anyOwn)
	}
	return masks, titled
}

// discountChrome applies windowContent to a candidate pool and drops the
// candidates left without a matching word, never all of them.
func discountChrome(hits []search.IndexHit, facts map[string]lookupSourceFacts, spellings [][]string) ([]search.IndexHit, map[string]int) {
	captures := make([]windowCapture, len(hits))
	for i, hit := range hits {
		fact := facts[hit.SourceID]
		captures[i] = windowCapture{app: fact.app, title: fact.title, text: fact.text, matched: hit.MatchedTerms}
	}
	masks, counts := windowContent(captures, spellings)
	titled := make(map[string]int, len(hits))
	kept := make([]search.IndexHit, 0, len(hits))
	for i, hit := range hits {
		titled[hit.SourceID] = counts[i]
		if masks[i] == 0 && hit.MatchedTerms != 0 {
			continue
		}
		hit.MatchedTerms = masks[i]
		kept = append(kept, hit)
	}
	if len(kept) == 0 {
		return hits, titled
	}
	return kept, titled
}

// keepNamedConversation narrows a question about what somebody said or wants
// to the captures that hold the name. A question word in the window title of a
// conversation names who it is with, so a source without that word is about
// something else ("what did samira want me to change" is not about a change in
// latency). Without such a candidate nothing is narrowed.
func keepNamedConversation(hits []search.IndexHit, facts map[string]lookupSourceFacts, spellings [][]string, question string) []search.IndexHit {
	if !questionHasSpeechVerb(question) && !questionHasWish(question) {
		return hits
	}
	var names uint32
	for _, hit := range hits {
		if fact := facts[hit.SourceID]; fact.conversational {
			names |= wordBits(fact.title, spellings)
		}
	}
	kept := make([]search.IndexHit, 0, len(hits))
	for _, hit := range hits {
		if hit.MatchedTerms&names != 0 {
			kept = append(kept, hit)
		}
	}
	if len(kept) == 0 {
		return hits
	}
	return kept
}

// questionHasWish reports a question about what somebody wants from the user.
func questionHasWish(question string) bool {
	words, err := search.NormalizeTokens(question, 64)
	return err == nil && slices.ContainsFunc(words, func(word string) bool {
		switch word {
		case "want", "wants", "wanted", "need", "needs", "needed":
			return true
		}
		return false
	})
}

// keepLookupEntity applies the entity requirement again after the discount,
// unless that would leave nothing.
func keepLookupEntity(hits []search.IndexHit, entityMask uint32) []search.IndexHit {
	if kept := filterLookupEntity(hits, entityMask); len(kept) > 0 {
		return kept
	}
	return hits
}
