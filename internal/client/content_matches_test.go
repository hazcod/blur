package client

import (
	"slices"
	"testing"

	"github.com/hazcod/blur/internal/search"
)

func TestWindowContentDiscountsSharedChrome(t *testing.T) {
	spellings := [][]string{{"lotte"}, {"plumber", "plumbers"}}
	captures := []windowCapture{
		{app: "chat", title: "Mama", text: "Lotte\nMama\nDinner on Saturday\nType a message", matched: 1},
		{app: "chat", title: "Lotte", text: "Lotte\nMama\nThe plumbers come Tuesday\nType a message", matched: 3},
		// Another app's identical line is not this app's chrome.
		{app: "notes", title: "Ideas", text: "Lotte", matched: 1},
		// A capture that was not read keeps its reported words.
		{app: "chat", matched: 2},
	}
	masks, titled := windowContent(captures, spellings)
	if want := []uint32{0, 3, 1, 2}; !slices.Equal(masks, want) {
		t.Fatalf("masks = %v, want %v", masks, want)
	}
	if want := []int{0, 1, 0, 0}; !slices.Equal(titled, want) {
		t.Fatalf("titled = %v, want %v", titled, want)
	}
	// With no other candidate holding the word in its own content, chrome
	// still counts.
	if masks, _ := windowContent([]windowCapture{
		{app: "chat", title: "Mama", text: "Lotte\nhello", matched: 1},
		{app: "chat", title: "Jeroen", text: "Lotte\nbye", matched: 1},
	}, spellings); !slices.Equal(masks, []uint32{1, 1}) {
		t.Fatalf("masks without own content = %v", masks)
	}
}

func TestKeepNamedConversation(t *testing.T) {
	hits := []search.IndexHit{{SourceID: "samira", MatchedTerms: 2}, {SourceID: "article", MatchedTerms: 1}}
	facts := map[string]lookupSourceFacts{"samira": {conversational: true, title: "Samira Peeters (DM)"}, "article": {title: "Latency"}}
	spellings := [][]string{{"change"}, {"samira"}}
	if got := keepNamedConversation(hits, facts, spellings, "what did samira want me to change"); len(got) != 1 || got[0].SourceID != "samira" {
		t.Fatalf("a question about a named person kept %+v", got)
	}
	if got := keepNamedConversation(hits, facts, spellings, "samira change"); len(got) != 2 {
		t.Fatalf("a topic question was narrowed: %+v", got)
	}
}

func TestSpellingQueries(t *testing.T) {
	// A word no source holds is left out; match bits stay on the question's
	// own term positions.
	queries := spellingQueries([][]string{nil, {"parcel"}, {"picks", "pick"}})
	if len(queries) != 2 || !slices.Equal(queries[0].terms, []string{"parcel", "picks"}) || !slices.Equal(queries[1].terms, []string{"parcel", "pick"}) {
		t.Fatalf("queries = %+v", queries)
	}
	if got := queries[1].report(1); got != 2 {
		t.Fatalf("parcel reported as bits %b", got)
	}
	if got := queries[1].report(2); got != 4 {
		t.Fatalf("pick reported as bits %b", got)
	}
	if got := spellingQueries([][]string{nil, nil}); len(got) != 0 {
		t.Fatalf("unknown words still searched: %+v", got)
	}
}
