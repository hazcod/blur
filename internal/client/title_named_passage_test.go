package client

import (
	"strings"
	"testing"

	"github.com/hazcod/blur/internal/assistant"
)

func focusedText(t *testing.T, title, text string, terms ...string) string {
	t.Helper()
	item := assistant.Evidence{Layer: assistant.LayerSource, AppID: "com.apple.Notes", Title: title, Text: text}
	focusEvidence(assistant.Plan{Kind: assistant.KindLookup}, &item, terms)
	if item.MatchEnd == 0 {
		return item.Text
	}
	return item.Text[item.MatchStart:item.MatchEnd]
}

// "what's on my shopping list" names the note. Its words are in the note's
// title and nowhere in the list, so the whole list is the answer.
func TestTitleNamedSourceIsShownBelowItsHeading(t *testing.T) {
	items := []string{"milk", "eggs", "mascarpone", "ladyfingers", "coffee beans", "dishwasher tablets", "olive oil", "tomatoes", "basil",
		"parmesan", "spaghetti", "garlic", "onions", "butter", "bread", "apples", "bananas", "yoghurt", "toothpaste", "bin bags"}
	text := "Notes\nFile Edit Format View Window Help\niCloud\nAll iCloud\nNotes\nRecently Deleted\nShopping list\n" + strings.Join(items, "\n") + "\n"
	got := focusedText(t, "Shopping list", text, "list", "shopping")
	if !strings.HasPrefix(got, "milk\n") || !strings.Contains(got, "bin bags") {
		t.Fatalf("passage = %q, want the whole list from its first item", got)
	}
	if strings.Contains(got, "File Edit Format View") || strings.Contains(got, "Recently Deleted") {
		t.Fatalf("passage = %q, want nothing from above the note's heading", got)
	}
}

// A page names its site in the footer as well. That is not where its content
// starts.
func TestSiteNameInTheFooterIsNotAHeading(t *testing.T) {
	text := "Thank you, your stay is confirmed.\nCheck-in: Friday 4 December 2026 from 15:00\nTotal: 318 euro including breakfast\nHotel Les Sources\nPrivacy  Terms\n"
	got := focusedText(t, "Booking confirmation - Hotel Les Sources", text, "hotel")
	if !strings.HasPrefix(got, "Thank you") || !strings.Contains(got, "Total: 318 euro") {
		t.Fatalf("passage = %q, want the page from its top", got)
	}
}

// The title line holds both words, a line of the letter only one. The letter's
// own line is still what answers.
func TestContentLineAnswersBeforeTheTitleLine(t *testing.T) {
	text := "Preview\nFile Edit View Go Tools Window Help\nschool-letter-november.pdf\nBasisschool De Regenboog\nDear parents,\n" +
		"The school is closed on Friday 27 November for a teacher training day.\nPage 1 of 1\n"
	got := focusedText(t, "school-letter-november.pdf", text, "closed", "school")
	if !strings.Contains(got, "closed on Friday 27 November") || strings.Contains(got, "File Edit View") {
		t.Fatalf("passage = %q, want the line of the letter that answers", got)
	}
}

// A long page named only by its title is cut on a whole line.
func TestTitleNamedLongSourceEndsOnAWholeLine(t *testing.T) {
	line := "Section text that goes on for a while without any of the question's words in it.\n"
	text := "Annual report\n" + strings.Repeat(line, 200)
	got := focusedText(t, "Annual report", text, "annual", "report")
	if len(got) > assistant.MaxEvidenceBytes || !strings.HasPrefix(got, "Section text") || !strings.HasSuffix(got, "in it.") {
		t.Fatalf("passage is %d bytes, starts %q, ends %q", len(got), got[:20], got[len(got)-20:])
	}
}
