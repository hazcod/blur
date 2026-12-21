package search

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFocusPassage(t *testing.T) {
	long := strings.Repeat("filler words here ", 30)
	tests := []struct {
		name, text string
		terms      []string
		max        int
		want       string
	}{
		{name: "no match", text: "one line\nanother line", terms: []string{"absent"}, max: 768},
		{name: "no terms", text: "one line", max: 768},
		{name: "list after a heading", max: 768, terms: []string{"shopping", "list"},
			text: "Notes\nFile Edit Format View Window Help\niCloud\nShopping list\nmilk\neggs\n",
			want: "iCloud\nShopping list\nmilk\neggs"},
		{name: "chat lines keep the speaker and leave the chat list", max: 768, terms: []string{"mama", "bring"},
			text: "Search or start a new chat\nMama\nLotte\nMama\nMama  18:58\n" + strings.Repeat("Dinner is on Saturday. ", 5) + "\nMama  18:59\nCan you bring the dessert?\nType a message\n",
			want: "Mama  18:59\nCan you bring the dessert?\nType a message"},
		{name: "a sidebar name does not stretch the passage", max: 768, terms: []string{"dima", "retest"},
			text: "Direct messages\nDima Vermeulen\n# general\nDima Vermeulen 14:42\nThe external retest is scheduled for Thursday.\n",
			want: "# general\nDima Vermeulen 14:42\nThe external retest is scheduled for Thursday."},
		{name: "a far sidebar name does not join a message", max: 768, terms: []string{"dima", "pentest"},
			text: "Direct messages\nDima Vermeulen\nSamira Peeters\n# general\n# random\nNiels 09:18\nI will send my pentest summary today.\n",
			want: "Niels 09:18\nI will send my pentest summary today."},
		{name: "a heading stays with the figures under it", max: 768, terms: []string{"mascarpone", "tiramisu"},
			text: "Recipes\n" + strings.Repeat("z", 90) + "\nClassic tiramisu\nServes 6\nIngredients\n500 g mascarpone\n",
			want: "Classic tiramisu\nServes 6\nIngredients\n500 g mascarpone"},
		{name: "lines holding two question words beat a shorter run", max: 768, terms: []string{"energy", "bill"},
			text: "Home\nSubject: Your energy bill\n" + strings.Repeat("x", 90) + "\nYour energy bill is ready.\n" + strings.Repeat("y", 120),
			want: "Home\nSubject: Your energy bill\n" + strings.Repeat("x", 90) + "\nYour energy bill is ready."},
		{name: "a sentence beats a name for a single word", max: 768, terms: []string{"plumber"},
			text: "Plumber\n" + strings.Repeat("z", 90) + "\nThe plumber comes on Tuesday.\n" + strings.Repeat("z", 120),
			want: "The plumber comes on Tuesday."},
		{name: "short names alone keep every matching line", max: 768, terms: []string{"mama"},
			text: "Mama\nLotte\nMama\n" + strings.Repeat("z", 120),
			want: "Mama\nLotte\nMama"},
		{name: "most distinct words win over the first match", max: 40, terms: []string{"red", "fox"},
			text: "red one\n" + strings.Repeat("q", 90) + "\nred\nfox\n",
			want: "red\nfox"},
		{name: "earliest of equal runs", max: 768, terms: []string{"fox"},
			text: "a fox ran over there\n" + strings.Repeat("q", 900) + "\nb fox ran over there\n",
			want: "a fox ran over there"},
		{name: "accent folded and multi byte", max: 768, terms: []string{"cafe", "uber"},
			text: "Überschrift\nTreffen im Café über dem Bahnhof – 📍\n",
			want: "Überschrift\nTreffen im Café über dem Bahnhof – 📍"},
		{name: "windows line endings", max: 768, terms: []string{"fox"},
			text: "Title\r\na fox ran over there\r\n",
			want: "Title\r\na fox ran over there"},
		{name: "a long line is cut at words", max: 80, terms: []string{"needle"},
			text: long + "needle in it " + long,
			want: "filler words here needle in it filler words here filler words here filler"},
		{name: "a long previous line is left out", max: 768, terms: []string{"needle"},
			text: strings.Repeat("p", 81) + "\nthe needle is here today\n",
			want: "the needle is here today"},
		{name: "follow-ups stop at 100 bytes", max: 768, terms: []string{"needle"},
			text: "the needle is here today\n" + strings.Repeat("a", 60) + "\n" + strings.Repeat("b", 60) + "\n",
			want: "the needle is here today\n" + strings.Repeat("a", 60)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			start, end := FocusPassage(test.text, test.terms, test.max)
			if start < 0 || end < start || end > len(test.text) || end-start > test.max {
				t.Fatalf("span %d:%d out of bounds", start, end)
			}
			got := test.text[start:end]
			if !utf8.ValidString(got) || got != test.want {
				t.Fatalf("passage = %q, want %q", got, test.want)
			}
		})
	}
}

func TestFocusContentPassageTakesNoMatchFromAHeading(t *testing.T) {
	text := "File Edit View\nschool-letter-november.pdf\nDear parents,\nThe meeting is on Thursday.\n"
	heading := func(line string) bool { return line == "school-letter-november.pdf" }
	if start, end := FocusContentPassage(text, []string{"letter", "school"}, 768, heading); end != 0 {
		t.Fatalf("passage = %q, want none: only the heading holds the words", text[start:end])
	}
	start, end := FocusContentPassage(text, []string{"meeting", "school"}, 768, heading)
	if got := text[start:end]; !strings.Contains(got, "The meeting is on Thursday.") || strings.Contains(got, "File Edit View") {
		t.Fatalf("passage = %q, want the line of the letter", got)
	}
	if start, end := FocusPassage(text, []string{"letter", "school"}, 768); !strings.Contains(text[start:end], "school-letter-november.pdf") {
		t.Fatalf("FocusPassage = %q, want the heading as before", text[start:end])
	}
}
