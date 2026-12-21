package search

import (
	"math/bits"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	focusHeadingBytes  = 80  // a longer previous line is content of its own, not a heading or speaker
	focusFollowUpBytes = 100 // short replies and list items after the last match
	focusSentenceWords = 4   // fewer words read as a name, header or tab label
	focusLabelLines    = 3   // how far a speaker line or heading reaches
)

// FocusPassage selects the whole lines of text that decide a question with
// these terms, at most maxBytes long, with the short lines around them that say
// who spoke or what followed. Offsets refer to the unchanged source. Zero End
// means no line holds a term.
func FocusPassage(text string, terms []string, maxBytes int) (start, end int) {
	return FocusContentPassage(text, terms, maxBytes, nil)
}

// FocusContentPassage is FocusPassage that takes no match from a line heading
// reports. A window repeats its own title in its text; a question word found
// there names the window and does not answer anything about it. Such a line
// can still be shown above the lines that do.
func FocusContentPassage(text string, terms []string, maxBytes int, heading func(line string) bool) (start, end int) {
	if maxBytes < 1 || len(terms) == 0 || len(terms) > MaxTerms || !utf8.ValidString(text) {
		return 0, 0
	}
	wanted := foldedTerms(terms)
	lines := textLines(text)
	var matching []focusLine
	for i, line := range lines {
		if heading != nil && heading(text[line.start:line.end]) {
			continue
		}
		if found := termMatches(text[line.start:line.end], wanted); len(found) > 0 {
			entry := focusLine{index: i, terms: termSet(found), sentence: isSentence(text[line.start:line.end])}
			entry.label = !entry.sentence && line.end-line.start <= focusHeadingBytes && bits.OnesCount64(entry.terms) == 1 &&
				!strings.ContainsFunc(text[line.start:line.end], unicode.IsDigit)
			matching = append(matching, entry)
		}
	}
	matching = nearbyLabels(matching)
	var best focusRun
	for i, first := range matching {
		from := lines[first.index].start
		if lines[first.index].end-from > maxBytes {
			// One line over the budget competes with a window inside it.
			window := focusWindow(text[from:lines[first.index].end], terms, maxBytes)
			run := focusRun{first: -1, start: from + window.start, end: from + window.end, lines: 1, sentences: 1}
			run.terms = termSet(termMatches(text[run.start:run.end], wanted))
			if run.betterThan(best) {
				best = run
			}
			continue
		}
		run := focusRun{first: first.index, start: from}
		for _, next := range matching[i:] {
			if lines[next.index].end-from > maxBytes {
				break
			}
			run.last, run.end = next.index, lines[next.index].end
			run.terms |= next.terms
			run.lines++
			if bits.OnesCount64(next.terms) > 1 {
				run.paired++
			}
			if next.sentence {
				run.sentences++
			}
			if run.betterThan(best) {
				best = run
			}
		}
	}
	if best.lines == 0 {
		return 0, 0
	}
	start, end = best.start, best.end
	if best.first < 0 {
		return start, end
	}
	if i := best.first - 1; i >= 0 {
		if line := lines[i]; line.end > line.start && line.end-line.start <= focusHeadingBytes && end-line.start <= maxBytes {
			start = line.start
		}
	}
	for _, line := range lines[best.last+1:] {
		if line.end-best.end > focusFollowUpBytes || line.end-start > maxBytes {
			break
		}
		if strings.TrimSpace(text[line.start:line.end]) != "" {
			end = line.end
		}
	}
	return start, end
}

type textSpan struct{ start, end int }

type focusLine struct {
	index    int
	terms    uint64
	sentence bool
	label    bool // a short line with one term and no figures: a name, heading or tab
}

// nearbyLabels drops a name or heading that stands far from every matching
// line with more to it. Chat lists and sidebars name people in every window,
// and such a name says nothing about a message further down.
func nearbyLabels(matching []focusLine) []focusLine {
	var content []int
	for _, line := range matching {
		if !line.label {
			content = append(content, line.index)
		}
	}
	if len(content) == 0 {
		return matching
	}
	return slices.DeleteFunc(matching, func(line focusLine) bool {
		at, _ := slices.BinarySearch(content, line.index)
		return line.label && (at == len(content) || content[at]-line.index > focusLabelLines) && (at == 0 || line.index-content[at-1] > focusLabelLines)
	})
}

// focusRun is a candidate passage: a stretch from one matching line to another.
type focusRun struct {
	first, last int // line indexes; first is -1 for a window inside one long line
	start, end  int
	terms       uint64
	lines       int // lines holding a term
	paired      int // lines holding at least two different terms
	sentences   int // matching lines that read as a sentence
}

// betterThan prefers the run holding the most distinct terms. A chat list or
// sidebar repeats single names in every window, so between equals a line that
// holds two terms together, then a sentence, says more than another short
// label, and the tighter run leaves the labels out. A later run never
// replaces an equal earlier one.
func (r focusRun) betterThan(other focusRun) bool {
	if a, b := bits.OnesCount64(r.terms), bits.OnesCount64(other.terms); a != b || a == 0 {
		return a > b
	}
	if r.paired != other.paired {
		return r.paired > other.paired
	}
	if bits.OnesCount64(r.terms) == 1 {
		// With one term there is nothing to combine, so more evidence wins;
		// bare labels count only when there is no sentence at all.
		if r.sentences != other.sentences {
			return r.sentences > other.sentences
		}
		if r.sentences == 0 && r.lines != other.lines {
			return r.lines > other.lines
		}
	} else if (r.sentences > 0) != (other.sentences > 0) {
		return r.sentences > 0
	}
	return r.end-r.start < other.end-other.start
}

func textLines(text string) []textSpan {
	var lines []textSpan
	for start := 0; start < len(text); {
		end, next := len(text), len(text)
		if i := strings.IndexByte(text[start:], '\n'); i >= 0 {
			end, next = start+i, start+i+1
		}
		if end > start && text[end-1] == '\r' {
			end--
		}
		lines = append(lines, textSpan{start, end})
		start = next
	}
	return lines
}

func termSet(matches []occurrence) uint64 {
	var set uint64
	for _, match := range matches {
		set |= 1 << (match.term % 64)
	}
	return set
}

func isSentence(line string) bool {
	words := 0
	for _, field := range strings.Fields(line) {
		if strings.IndexFunc(field, unicode.IsLetter) >= 0 {
			words++
		}
	}
	return words >= focusSentenceWords
}

// focusWindow narrows the best byte window of one long line to whole words.
func focusWindow(line string, terms []string, maxBytes int) textSpan {
	start, end := MatchPassage(line, terms, maxBytes)
	splits := func(at int) bool {
		if at <= 0 || at >= len(line) {
			return false
		}
		before, _ := utf8.DecodeLastRuneInString(line[:at])
		after, _ := utf8.DecodeRuneInString(line[at:])
		return !unicode.IsSpace(before) && !unicode.IsSpace(after)
	}
	from, to := start, end
	for from < to && splits(from) {
		_, size := utf8.DecodeRuneInString(line[from:])
		from += size
	}
	for to > from && splits(to) {
		_, size := utf8.DecodeLastRuneInString(line[:to])
		to -= size
	}
	// A run of text without spaces has no word boundary to move to.
	if strings.TrimSpace(line[from:to]) == "" {
		from, to = start, end
	}
	trimmed := strings.TrimLeftFunc(line[from:to], unicode.IsSpace)
	from = to - len(trimmed)
	to = from + len(strings.TrimRightFunc(trimmed, unicode.IsSpace))
	return textSpan{from, to}
}
