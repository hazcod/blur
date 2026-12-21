package client

import (
	"context"
	"slices"
	"strings"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/search"
)

// The index matches words as written, so "picks" does not find "pick". Each
// question term is looked up together with its inflections, and a source
// holding any spelling counts as holding the term. A term no saved source
// holds in any spelling cannot tell sources apart, so it does not count toward
// the words a candidate must match. Match reports stay on the question's own
// terms, and a source missing such a word is still reported as a partial match.
const (
	// spellingMaxProbes and spellingRowBudget cap the existence probes of one
	// question.
	spellingMaxProbes = 128
	spellingRowBudget = 8192
	// spellingMaxQueries caps the substituted term sets searched.
	spellingMaxQueries = 8
)

// spellingQuery is one term set to search. bits[i] is the set of question-term
// match bits that a hit on terms[i] stands for.
type spellingQuery struct {
	terms []string
	bits  []uint32
}

func (q spellingQuery) report(mask uint32) uint32 {
	var out uint32
	for i, bit := range q.bits {
		if mask&(1<<uint(i)) != 0 {
			out |= bit
		}
	}
	return out
}

// plainSpellings is every term as the question wrote it.
func plainSpellings(terms []string) [][]string {
	out := make([][]string, len(terms))
	for i, term := range terms {
		out[i] = []string{term}
	}
	return out
}

// inflects reports whether a plan's terms may be respelled and discounted. A
// quoted or identifier search is literal, and a conversation recap names a
// person.
func inflects(plan assistant.Plan) bool {
	return !plan.Literal && !plan.Conversation && len(plan.TechnicalSubjects) == 0 &&
		(plan.Kind == assistant.KindLookup || plan.Kind == assistant.KindEntity)
}

// termSpellings lists, per term, the spellings some saved source holds. An
// empty list is a word no source holds. A probe the index cannot answer inside
// its budget counts the typed word as present. The words of the plan's entity
// are never dropped: a question about an unknown person must find nothing.
func (c *Client) termSpellings(ctx context.Context, plan assistant.Plan, filters []memoryFilter, terms []string) ([][]string, error) {
	scope := compoundScope{filters: filters, windows: singleSearchWindow(searchScopeWindow{})}
	r := &compoundResolver{c: c, scope: scope, probes: spellingMaxProbes, rows: spellingRowBudget}
	entity := lookupEntityMask(plan.Entity, terms)
	out := make([][]string, len(terms))
	// Typed words come first, so a tight budget is never spent on inflections.
	for i, term := range terms {
		hits, _, ok, err := r.probe(ctx, scope, []string{term}, 1, compoundProbeRows)
		if err != nil {
			return nil, err
		}
		if !ok || len(hits) > 0 || i < 32 && entity&(1<<uint(i)) != 0 {
			out[i] = []string{term}
		}
	}
	for i, term := range terms {
		for _, variant := range search.InflectionVariants(term) {
			// A function word that happens to be an inflection away is found
			// in every source and says nothing about this term.
			if slices.Contains(terms, variant) || !assistant.TopicWord(variant) {
				continue
			}
			hits, _, ok, err := r.probe(ctx, scope, []string{variant}, 1, compoundProbeRows)
			if err != nil {
				return nil, err
			}
			if ok && len(hits) > 0 {
				out[i] = append(out[i], variant)
			}
		}
	}
	return out, nil
}

// spellingQueries lists the term sets to search: every present term in its
// first spelling, then each further spelling substituted on its own, then all
// of them at once. A question without inflections or unknown words yields its
// own terms and nothing else.
func spellingQueries(spellings [][]string) []spellingQuery {
	build := func(pick func(i int) string) spellingQuery {
		bits := map[string]uint32{}
		var q spellingQuery
		for i, words := range spellings {
			if len(words) == 0 || i >= 32 {
				continue
			}
			word := pick(i)
			if _, seen := bits[word]; !seen {
				q.terms = append(q.terms, word)
			}
			bits[word] |= 1 << uint(i)
		}
		slices.Sort(q.terms)
		for _, word := range q.terms {
			q.bits = append(q.bits, bits[word])
		}
		return q
	}
	first := func(i int) string { return spellings[i][0] }
	base := build(first)
	if len(base.terms) == 0 {
		return nil
	}
	out := []spellingQuery{base}
	respelled := 0
	for i, words := range spellings {
		if len(words) < 2 {
			continue
		}
		respelled++
		for _, word := range words[1:] {
			if len(out) < spellingMaxQueries {
				out = append(out, build(func(j int) string {
					if i == j {
						return word
					}
					return first(j)
				}))
			}
		}
	}
	if respelled > 1 && len(out) < spellingMaxQueries {
		out = append(out, build(func(i int) string { return spellings[i][min(1, len(spellings[i])-1)] }))
	}
	return out
}

// typedFirstSpellings keeps, for every word a saved source holds as typed, that
// spelling alone. A word no source holds as typed keeps all its spellings: none
// of them is the person's own.
func typedFirstSpellings(spellings [][]string, terms []string) [][]string {
	out := make([][]string, len(spellings))
	for i, words := range spellings {
		if i < len(terms) && len(words) > 0 && words[0] == terms[i] {
			out[i] = words[:1]
		} else {
			out[i] = words
		}
	}
	return out
}

// typedFirstQueries lists the term sets to search in order. The first widened
// queries use the words as typed; the rest respell them and are for the case
// that no source holds every typed word.
func typedFirstQueries(spellings [][]string, terms []string) (queries []spellingQuery, widened int) {
	queries = spellingQueries(typedFirstSpellings(spellings, terms))
	widened = len(queries)
	seen := map[string]bool{}
	for _, query := range queries {
		seen[strings.Join(query.terms, "\x00")] = true
	}
	for _, query := range spellingQueries(spellings) {
		if key := strings.Join(query.terms, "\x00"); !seen[key] && len(queries) < spellingMaxQueries {
			seen[key] = true
			queries = append(queries, query)
		}
	}
	return queries, widened
}

// addSpellingHit records one query's hit under the question's own match bits.
func addSpellingHit(into map[string]search.IndexHit, hit search.IndexHit) {
	if prev, ok := into[hit.SourceID]; ok {
		hit.MatchedTerms |= prev.MatchedTerms
		if prev.Score > hit.Score {
			hit.Score = prev.Score
		}
	}
	into[hit.SourceID] = hit
}

// promoteFullSpellingHits moves partial hits that hold every present term
// across their spellings into the all-terms set.
func promoteFullSpellingHits(exact, partial map[string]search.IndexHit, full uint32) {
	for id, hit := range partial {
		if prev, ok := exact[id]; ok {
			prev.MatchedTerms |= hit.MatchedTerms
			exact[id] = prev
			delete(partial, id)
		} else if hit.MatchedTerms&full == full {
			exact[id] = hit
			delete(partial, id)
		}
	}
}

// respellings lists the variant words searched, for cutting passages.
func respellings(spellings [][]string, terms []string) []string {
	var out []string
	for _, words := range spellings {
		for _, word := range words {
			if !slices.Contains(terms, word) && !slices.Contains(out, word) {
				out = append(out, word)
			}
		}
	}
	slices.Sort(out)
	return out
}
