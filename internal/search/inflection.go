package search

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxInflectionVariants = 12
	minInflectionRunes    = 3
	maxInflectionRunes    = 32
)

// InflectionVariants lists other English and Dutch spellings of a query term:
// singular and plural, and the common verb forms. The index stores words as
// written, so a question that says "invoices" or "picks" would otherwise miss
// "invoice" and "pick". It is deliberately not a stemmer: callers look each
// candidate up and use only those a saved source really contains, so a
// candidate that is not a word costs one index probe and nothing else. term
// is a folded token; identifiers and numbers are never respelled.
func InflectionVariants(term string) []string {
	n := utf8.RuneCountInString(term)
	if n < minInflectionRunes || n > maxInflectionRunes || strings.ContainsFunc(term, func(r rune) bool { return !unicode.IsLetter(r) }) {
		return nil
	}
	var out []string
	add := func(word string) {
		if utf8.RuneCountInString(word) >= minInflectionRunes && word != term && len(out) < maxInflectionVariants && !slices.Contains(out, word) {
			out = append(out, word)
		}
	}
	// stripped is the word without suffix, when enough of it remains.
	stripped := func(suffix string) (string, bool) {
		stem, ok := strings.CutSuffix(term, suffix)
		return stem, ok && utf8.RuneCountInString(stem) >= minInflectionRunes
	}

	// An inflected word goes back to its base form.
	inflected := false
	if stem, ok := strings.CutSuffix(term, "ies"); ok && len(stem) >= 2 {
		add(stem + "y")
		inflected = true
	}
	if stem, ok := stripped("es"); ok && sibilantEnd(stem) {
		add(stem)
	}
	if stem, ok := stripped("s"); ok && !strings.HasSuffix(stem, "s") {
		add(stem)
		// A Dutch noun may simply end in "s": "tandarts", "tandartsen".
		add(term + "en")
		inflected = true
	}
	if stem, ok := stripped("ied"); ok || len(stem) == 2 && strings.HasSuffix(term, "ied") {
		add(stem + "y")
		inflected = true
	}
	for _, suffix := range []string{"ed", "ing"} {
		if stem, ok := stripped(suffix); ok {
			if single, doubled := undouble(stem); doubled {
				add(single)
			}
			add(stem)
			add(stem + "e")
			inflected = true
		}
	}
	// Dutch "-en" covers plurals and the infinitive: "facturen", "brillen".
	if stem, ok := strings.CutSuffix(term, "en"); ok && len(stem) >= 2 {
		if single, doubled := undouble(stem); doubled {
			add(single)
			inflected = true
		} else if long, ok := lengthenVowel(stem); ok {
			add(long)
			if utf8.RuneCountInString(stem) > minInflectionRunes {
				add(stem)
			}
		}
	}
	// A Dutch third person adds "t" to the stem. Only stems that look Dutch
	// by their long vowel qualify, so "plan" never becomes "plant".
	if stem, ok := stripped("t"); ok && longVowelStem(stem) {
		add(stem)
		inflected = true
	}
	if inflected {
		return out
	}

	// A base form gains its plural and verb endings.
	switch {
	case consonantY(term):
		add(strings.TrimSuffix(term, "y") + "ies")
		add(strings.TrimSuffix(term, "y") + "ied")
		add(term + "ing")
	case sibilantEnd(term):
		add(term + "es")
		add(term + "ed")
		add(term + "ing")
	case strings.HasSuffix(term, "e"):
		add(term + "s")
		add(term + "d")
		add(strings.TrimSuffix(term, "e") + "ing")
	default:
		add(term + "s")
		if doubles(term) {
			last := term[len(term)-1:]
			add(term + last + "ed")
			add(term + last + "ing")
		}
		add(term + "ed")
		add(term + "ing")
	}
	if short, ok := shortenVowel(term); ok {
		add(short + "en")
	} else {
		if doubles(term) {
			add(term + term[len(term)-1:] + "en")
		}
		add(term + "en")
	}
	if longVowelStem(term) {
		add(term + "t")
	}
	return out
}

func isVowel(b byte) bool { return strings.IndexByte("aeiou", b) >= 0 }

func isConsonant(b byte) bool { return b >= 'a' && b <= 'z' && !isVowel(b) }

func sibilantEnd(word string) bool {
	for _, end := range []string{"s", "x", "z", "ch", "sh"} {
		if strings.HasSuffix(word, end) {
			return true
		}
	}
	return false
}

func consonantY(word string) bool {
	return len(word) >= 3 && word[len(word)-1] == 'y' && isConsonant(word[len(word)-2])
}

// doubles reports a short vowel before one final consonant ("plan", "bril"),
// which doubles that consonant before an ending.
func doubles(word string) bool {
	n := len(word)
	return n >= 3 && isConsonant(word[n-1]) && strings.IndexByte("wxy", word[n-1]) < 0 && isVowel(word[n-2]) && !isVowel(word[n-3])
}

func undouble(stem string) (string, bool) {
	n := len(stem)
	if n < 4 || stem[n-1] != stem[n-2] || !isConsonant(stem[n-1]) || !isVowel(stem[n-3]) {
		return "", false
	}
	return stem[:n-1], true
}

// longVowelStem reports a Dutch stem spelled with a doubled vowel before its
// final consonant: "afspraak", "betaal", "factuur".
func longVowelStem(word string) bool {
	n := len(word)
	return n >= 3 && isConsonant(word[n-1]) && word[n-2] == word[n-3] && strings.IndexByte("aeou", word[n-2]) >= 0
}

// shortenVowel writes a long vowel once, as an open syllable does:
// "afspraak" to "afsprak", before "-en".
func shortenVowel(word string) (string, bool) {
	if !longVowelStem(word) {
		return "", false
	}
	n := len(word)
	return word[:n-2] + word[n-1:], true
}

// lengthenVowel is the reverse: the stem of "afspraken" is "afspraak".
func lengthenVowel(stem string) (string, bool) {
	n := len(stem)
	if n < 3 || !isConsonant(stem[n-1]) || strings.IndexByte("aou", stem[n-2]) < 0 || isVowel(stem[n-3]) {
		return "", false
	}
	return stem[:n-1] + stem[n-2:], true
}
