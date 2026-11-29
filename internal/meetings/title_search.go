package meetings

import (
	"context"
	"errors"
	"sort"
	"strings"
	"unicode"

	"github.com/hazcod/blur/internal/search"
)

// TitleWords is shared by title discovery and its persistent index. Combining
// accents remain attached to their words before the common search fold.
func TitleWords(title string) []string {
	seen := make(map[string]bool)
	for _, word := range strings.FieldsFunc(title, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !search.IsCombiningAccent(r)
	}) {
		if folded := search.FoldWord(word); folded != "" {
			seen[folded] = true
		}
	}
	words := make([]string, 0, len(seen))
	for word := range seen {
		words = append(words, word)
	}
	sort.Strings(words)
	return words
}

// TitleCursor is an opaque continuation for one query and archive revision.
// Callers must pass it back unchanged with the same terms while the store is
// open. It contains a query term and keyed digests, but no meeting ID or title.
type TitleCursor struct {
	Term     string
	After    string
	Query    string
	Revision uint64
}

var ErrTitleCursorChanged = errors.New("meetings: title search changed")

type TitleSearchPage struct {
	Meetings              []Meeting
	Next                  TitleCursor
	More, IndexingPending bool
}

// TitleSearcher exposes bounded, resumable exact-token title discovery. The
// authenticated meeting headers remain the authority for every returned row.
type TitleSearcher interface {
	SearchMeetingTitles(context.Context, []string, TitleCursor, int) (TitleSearchPage, error)
}
