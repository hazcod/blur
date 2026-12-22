package client

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/localapi"
	"github.com/hazcod/blur/internal/search"
)

// openSearchStart is where a period with no beginning starts. A dated search
// walks its period in windows, so it needs one; no Blur memory is older.
const openSearchStart = 2020

// searchFilter is what a caller states outright next to the query. Each kind
// replaces the same kind read from the query's words and is never widened. The
// zero value is a search by the words alone.
type searchFilter struct {
	// appIDs, or appDomains for a name that means a website, when app is set.
	app                bool
	appIDs, appDomains []string
	// domains are the spellings of the website asked for.
	domains []string
	// from and to are the period as asked, [from, to); zero leaves a side
	// open. start and end are the same period made finite for the index.
	from, to   time.Time
	start, end time.Time
	// none marks filters nothing can satisfy, such as an app never seen.
	none   bool
	newest bool
}

func (f searchFilter) dated() bool { return !f.from.IsZero() || !f.to.IsZero() }

// kinds names the filters given, for the hint.
func (f searchFilter) kinds() []string {
	var kinds []string
	if f.app {
		kinds = append(kinds, "app")
	}
	if len(f.domains) > 0 {
		kinds = append(kinds, "website")
	}
	if f.dated() {
		kinds = append(kinds, "dates")
	}
	return kinds
}

// hint explains an empty filtered search whose words do match without the
// filters.
func (f searchFilter) hint() string {
	kinds := f.kinds()
	if len(kinds) == 1 {
		return "Nothing matched with the " + kinds[0] + " filter. Without it this query has matches."
	}
	last := len(kinds) - 1
	return "Nothing matched with the " + strings.Join(kinds[:last], ", ") + " and " + kinds[last] + " filters. Without them this query has matches."
}

// apply replaces what the plan read from the query's words with what the
// caller stated.
func (f searchFilter) apply(plan *assistant.Plan) {
	if f.app {
		plan.AppIDs, plan.AppNames = f.appIDs, nil
		if len(f.appDomains) > 0 {
			plan.Domains = f.appDomains
		}
	}
	if len(f.domains) > 0 {
		plan.Domains = f.domains
	}
	if f.dated() {
		plan.Scope = assistant.Scope{Start: f.start, End: f.end, Explicit: true}
	}
}

func searchZone() *time.Location {
	zone, err := loadZone(localZoneName())
	if err != nil {
		return time.UTC
	}
	return zone
}

// searchFilterFor resolves the optional search_memory inputs.
func (c *Client) searchFilterFor(ctx context.Context, params mcpSearchParams) (searchFilter, error) {
	zone := searchZone()
	checked, err := params.wire().Filters(zone)
	if err != nil {
		return searchFilter{}, ErrInvalidRequest
	}
	f := searchFilter{from: checked.Start, to: checked.End, newest: params.Sort == localapi.SearchSortNewest}
	if checked.Domain != "" {
		f.domains = []string{checked.Domain, "www." + checked.Domain}
	}
	if params.App != "" {
		apps, err := c.KnownApps(ctx)
		if ctx.Err() != nil {
			return searchFilter{}, ctx.Err()
		}
		if err != nil {
			apps = nil // as for a question: the built-in names still apply
		}
		f.app = true
		f.appIDs, f.appDomains = assistant.ResolveAppFilter(params.App, apps)
		f.none = len(f.appIDs)+len(f.appDomains) == 0
		// An app that is really a website cannot also be another website.
		if len(f.appDomains) > 0 && len(f.domains) > 0 {
			f.none = !slices.ContainsFunc(f.appDomains, func(d string) bool { return slices.Contains(f.domains, d) })
		}
	}
	if f.dated() {
		f.start, f.end = f.from, f.to
		if floor := time.Date(openSearchStart, 1, 1, 0, 0, 0, 0, zone); f.start.Before(floor) {
			f.start = floor
		}
		if ceiling := c.askClock().Add(24 * time.Hour); f.end.IsZero() || f.end.After(ceiling) {
			f.end = ceiling
		}
		f.none = f.none || !f.end.After(f.start)
	}
	return f, nil
}

// lastSeen is when a source was last on screen, as search_memory reports it.
func (c *Client) lastSeen(ctx context.Context, id string, captured time.Time) (time.Time, error) {
	captured, unknown, err := c.sourceCaptureTime(ctx, id, captured)
	if err != nil || unknown {
		captured = time.Time{}
	}
	_, seen, err := c.mcpSighting(ctx, id, captured)
	if err != nil {
		return time.Time{}, err
	}
	if at, err := time.Parse(time.RFC3339Nano, seen); err == nil {
		return at, nil
	}
	return captured, ctx.Err()
}

// sortNewestHits orders one candidate group by last sighting, newest first.
func (c *Client) sortNewestHits(ctx context.Context, hits []search.IndexHit) error {
	seen := make(map[string]time.Time, len(hits))
	for _, hit := range hits {
		at, err := c.lastSeen(ctx, hit.SourceID, hit.CapturedAt)
		if err != nil {
			return err
		}
		seen[hit.SourceID] = at
	}
	sort.SliceStable(hits, func(i, j int) bool { return seen[hits[i].SourceID].After(seen[hits[j].SourceID]) })
	return nil
}

// sortNewestRows orders a finished page, tasks included: full matches first,
// then closest matches, each newest first.
func (c *Client) sortNewestRows(ctx context.Context, hits []SearchHit) error {
	seen := make(map[string]time.Time, len(hits))
	for _, hit := range hits {
		if hit.Task != nil {
			seen[hit.SourceID] = hit.Task.UpdatedAt
			continue
		}
		at, err := c.lastSeen(ctx, hit.SourceID, hit.CapturedAt)
		if err != nil {
			return err
		}
		seen[hit.SourceID] = at
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Relaxed != hits[j].Relaxed {
			return !hits[i].Relaxed
		}
		return seen[hits[i].SourceID].After(seen[hits[j].SourceID])
	})
	return nil
}
