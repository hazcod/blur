package localapi

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hazcod/blur/internal/search"
)

// SearchSortNewest orders search_memory rows by when they were last seen. The
// empty value and "relevance" both mean the ranked order.
const (
	SearchSortRelevance = "relevance"
	SearchSortNewest    = "newest"
	// MaxSearchAppBytes bounds the app filter: a name or bundle identifier.
	MaxSearchAppBytes = 128
)

// Filter errors are plain sentences: the MCP process shows them to its caller.
var (
	errSearchApp    = errors.New("app must be an app name or bundle identifier of at most 128 bytes")
	errSearchDomain = errors.New("domain must be a website host such as example.com, without https:// or a path")
	errSearchFrom   = errors.New("from must be an RFC 3339 time or a YYYY-MM-DD date")
	errSearchTo     = errors.New("to must be an RFC 3339 time or a YYYY-MM-DD date")
	errSearchOrder  = errors.New("from is later than to")
	errSearchSort   = errors.New(`sort must be "relevance" or "newest"`)
)

// SearchFilters is the checked form of the optional search_memory inputs.
type SearchFilters struct {
	// Domain is the website host in lower case without a leading "www.".
	Domain string
	// Start and End bound the half-open period [Start, End). A zero value
	// leaves that side open.
	Start, End time.Time
}

// Filters checks the optional inputs. Dates are days in zone.
func (p SearchMemoryParams) Filters(zone *time.Location) (SearchFilters, error) {
	var out SearchFilters
	if len(p.App) > MaxSearchAppBytes || !utf8.ValidString(p.App) || strings.ContainsRune(p.App, 0) || p.App != "" && strings.TrimSpace(p.App) == "" {
		return out, errSearchApp
	}
	if p.Domain != "" {
		host := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(p.Domain)), "www.")
		host, err := search.CanonicalDomain(host)
		if err != nil || host == "" {
			return out, errSearchDomain
		}
		out.Domain = host
	}
	if p.From != "" {
		at, _, err := searchMoment(p.From, zone)
		if err != nil {
			return out, errSearchFrom
		}
		out.Start = at
	}
	if p.To != "" {
		_, after, err := searchMoment(p.To, zone)
		if err != nil {
			return out, errSearchTo
		}
		out.End = after
	}
	if !out.Start.IsZero() && !out.End.IsZero() && !out.End.After(out.Start) {
		return out, errSearchOrder
	}
	if p.Sort != "" && p.Sort != SearchSortRelevance && p.Sort != SearchSortNewest {
		return out, errSearchSort
	}
	return out, nil
}

// searchMoment returns the first instant a value names and the first instant
// after it: a date covers its whole day, a time only itself.
func searchMoment(value string, zone *time.Location) (first, after time.Time, err error) {
	if day, err := time.ParseInLocation(time.DateOnly, value, zone); err == nil {
		first, after = day, day.AddDate(0, 0, 1)
	} else if at, err := time.Parse(time.RFC3339Nano, value); err == nil {
		first, after = at, at.Add(time.Nanosecond)
	} else {
		return time.Time{}, time.Time{}, err
	}
	// Outside these years a time has no exact stored form.
	if first.Year() < 1700 || first.Year() > 2200 {
		return time.Time{}, time.Time{}, errSearchFrom
	}
	return first, after, nil
}
