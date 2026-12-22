package search

import (
	"slices"
	"testing"
)

func TestInflectionVariants(t *testing.T) {
	for _, test := range []struct {
		term string
		want []string
	}{
		{"picks", []string{"pick"}},
		{"pick", []string{"picks", "picked", "picking"}},
		{"invoices", []string{"invoice"}},
		{"pdfs", []string{"pdf"}},
		{"plan", []string{"plans", "planned", "planning"}},
		{"planning", []string{"plan"}},
		{"arrive", []string{"arrives", "arrived", "arriving"}},
		{"expire", []string{"expires"}},
		{"deliveries", []string{"delivery"}},
		{"delivery", []string{"deliveries"}},
		{"boxes", []string{"box"}},
		// Dutch plurals change the vowel or double the consonant.
		{"afspraak", []string{"afspraken"}},
		{"afspraken", []string{"afspraak"}},
		{"factuur", []string{"facturen"}},
		{"facturen", []string{"factuur"}},
		{"tandarts", []string{"tandartsen"}},
		{"brillen", []string{"bril"}},
		{"betaal", []string{"betaalt"}},
		{"betaalt", []string{"betaal"}},
	} {
		got := InflectionVariants(test.term)
		for _, want := range test.want {
			if !slices.Contains(got, want) {
				t.Errorf("InflectionVariants(%q) = %v, missing %q", test.term, got, want)
			}
		}
		if len(got) > maxInflectionVariants || slices.Contains(got, test.term) {
			t.Errorf("InflectionVariants(%q) = %v is unbounded or repeats the term", test.term, got)
		}
	}
	// Identifiers, numbers and very short words are never respelled, and a
	// plain word does not grow into an unrelated one.
	for _, term := range []string{"2pm", "v2", "is", "", "threat_bot"} {
		if got := InflectionVariants(term); len(got) != 0 {
			t.Errorf("InflectionVariants(%q) = %v, want none", term, got)
		}
	}
	for term, unwanted := range map[string]string{"plan": "plant", "notes": "not", "bring": "br", "class": "clas", "open": "op"} { //nolint:misspell // "clas" is a deliberately wrong stem.
		if got := InflectionVariants(term); slices.Contains(got, unwanted) {
			t.Errorf("InflectionVariants(%q) = %v contains %q", term, got, unwanted)
		}
	}
}
