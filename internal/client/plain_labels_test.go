package client

import (
	"strings"
	"testing"

	"github.com/hazcod/blur/internal/knowledge"
)

// A recap's sources are named the way the rest of the app names them, never
// by an app's internal identifier.
func TestRecapSourcesNameTheAppNotItsIdentifier(t *testing.T) {
	for _, test := range []struct {
		hit  SearchHit
		want string
	}{
		{SearchHit{AppID: "com.apple.mail"}, "Mail"},
		{SearchHit{AppID: "com.apple.Safari", Domain: "trains.example"}, "Safari, trains.example"},
		{SearchHit{AppID: "sh.blur.notes"}, "Note"},
		{SearchHit{AppID: "sh.blur.meetings"}, "Voice note"},
		{SearchHit{Domain: "trains.example"}, "trains.example"},
		{SearchHit{}, ""},
	} {
		if got := sourceOriginLabel(test.hit); got != test.want {
			t.Errorf("sourceOriginLabel(%q, %q) = %q, want %q", test.hit.AppID, test.hit.Domain, got, test.want)
		}
	}
	d := &desktop{chronicleSources: []SearchHit{
		{SourceID: strings.Repeat("a", 64), AppID: "com.apple.mail", Text: "Quote for the second tablet stand"},
		{SourceID: strings.Repeat("b", 64), AppID: "com.apple.Safari", Domain: "trains.example", Text: "Timetable to Ghent"},
	}}
	text := mountedLibraryText(t, d.chronicleSourceList())
	for _, want := range []string{"Mail", "Safari, trains.example"} {
		if !strings.Contains(text, want) {
			t.Errorf("recap sources lack %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "com.apple") {
		t.Errorf("recap sources show an app identifier:\n%s", text)
	}
}

// A Library card says how sure an entry is in everyday words.
func TestLibraryCardSaysItsStateInPlainWords(t *testing.T) {
	d := &desktop{}
	for state, want := range map[knowledge.State]string{
		knowledge.Confirmed:     "Person, confirmed",
		knowledge.Deterministic: "Person, added automatically",
		knowledge.Proposed:      "Person, suggested",
	} {
		text := mountedLibraryText(t, d.knowledgeEntityCard(knowledge.Entity{ID: "manual-x", Name: "Ada", Kind: knowledge.Person, State: state}))
		if !strings.Contains(text, want) {
			t.Errorf("state %q: want %q in:\n%s", state, want, text)
		}
		if strings.Contains(text, "deterministic") || strings.Contains(text, "proposed") {
			t.Errorf("state %q shows an internal word:\n%s", state, text)
		}
	}
}
