package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/localapi"
)

type filteredSearch struct {
	mcpSearchResponse
	Hint string `json:"hint"`
	wire []byte
}

func (c *scenarioCorpus) search(t *testing.T, args map[string]any) filteredSearch {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := c.client.HandleMCPRead(context.Background(), localapi.RPCSearchMemory, raw)
	if err != nil {
		t.Fatalf("search_memory %s: %v", raw, err)
	}
	out := filteredSearch{wire: wire}
	if err := json.Unmarshal(wire, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (c *scenarioCorpus) rowLabels(response filteredSearch) []string {
	labels := []string{}
	for _, item := range response.Results {
		labels = append(labels, c.label(item.SourceID))
	}
	return labels
}

// wantRows asserts the rows as a set: ordering has its own tests.
func (c *scenarioCorpus) wantRows(t *testing.T, args map[string]any, want ...string) filteredSearch {
	t.Helper()
	response := c.search(t, args)
	got := c.rowLabels(response)
	sorted := slices.Sorted(slices.Values(got))
	slices.Sort(want)
	if !slices.Equal(sorted, want) {
		t.Errorf("search %v = %v, want %v", args, got, want)
	}
	return response
}

// queryOnlyPins is what a caller sending only query and limit got before the
// filter inputs existed.
var queryOnlyPins = map[string]string{
	"dima retest":               "relaxed=true truncated=true outside=\"\"\nslack-dima-retest partial=false seen=2026-11-15T13:49:00Z terms=[dima retest]\nnotion-pentest-plan partial=false seen=2026-11-16T14:07:00Z terms=[dima retest]\nslack-samira-4 partial=true seen=2026-11-15T16:07:00Z terms=[dima]\nslack-samira-3 partial=true seen=2026-11-15T09:32:00Z terms=[dima]\nokta-login partial=true seen=2026-11-15T08:02:00Z terms=[dima]\nslack-dima-2 partial=true seen=2026-11-14T15:42:00Z terms=[dima]\nchronicle:hour:20261115T13Z",
	"Dima pentest":              "relaxed=true truncated=true outside=\"\"\nokta-login partial=false seen=2026-11-15T08:02:00Z terms=[dima pentest]\nslack-dima-1 partial=false seen=2026-11-14T09:14:00Z terms=[dima pentest]\nnotion-pentest-plan partial=false seen=2026-11-16T14:07:00Z terms=[dima pentest]\nslack-samira-2 partial=false seen=2026-11-14T08:22:00Z terms=[dima pentest]\nmail-chloe partial=true seen=2026-11-14T07:57:00Z terms=[pentest]\nslack-samira-4 partial=true seen=2026-11-15T16:07:00Z terms=[dima]\nchronicle:hour:20261115T13Z",
	"AG presentations in Slack": "relaxed=false truncated=false outside=\"\"\nslack-samira-4 partial=false seen=2026-11-15T16:07:00Z terms=[ag presentations]\nslack-samira-3 partial=false seen=2026-11-15T09:32:00Z terms=[ag presentations]\nslack-samira-2 partial=false seen=2026-11-14T08:22:00Z terms=[ag presentations]\nslack-samira-1 partial=false seen=2026-11-13T10:07:00Z terms=[ag presentations]",
	"dinner saturday":           "relaxed=false truncated=false outside=\"on Saturday 14 November\"\nwa-mama-dinner partial=false seen=2026-11-11T18:07:00Z terms=[dinner saturday]",
	"pentest yesterday":         "relaxed=false truncated=false outside=\"\"\nokta-login partial=false seen=2026-11-15T08:02:00Z terms=[pentest]\nchronicle:hour:20261115T13Z",
	"saturday":                  "relaxed=false truncated=true outside=\"\"\nsafari-recipe partial=false seen=2026-11-14T16:42:00Z terms=[]\nnotes-shopping partial=false seen=2026-11-14T15:57:00Z terms=[]\nslack-dima-2 partial=false seen=2026-11-14T15:42:00Z terms=[]\nsafari-parcel partial=false seen=2026-11-14T11:07:00Z terms=[]\npreview-resume partial=false seen=2026-11-14T10:22:00Z terms=[]\nslack-dima-1 partial=false seen=2026-11-14T09:14:00Z terms=[]",
}

func (c *scenarioCorpus) render(response filteredSearch) string {
	var b strings.Builder
	fmt.Fprintf(&b, "relaxed=%t truncated=%t outside=%q", response.Relaxed, response.Truncated, response.OutsideScope)
	for _, item := range response.Results {
		fmt.Fprintf(&b, "\n%s partial=%t seen=%s terms=%v", c.label(item.SourceID), item.PartialMatch, item.LastSeenAt, item.MatchedTerms)
	}
	for _, summary := range response.Summaries {
		fmt.Fprintf(&b, "\n%s", summary.ID)
	}
	return b.String()
}

func TestSearchFiltersQueryOnlyIsUnchanged(t *testing.T) {
	corpus := newScenarioCorpus(t)
	for query, want := range queryOnlyPins {
		response := corpus.search(t, map[string]any{"query": query, "limit": 6})
		if got := corpus.render(response); got != want {
			t.Errorf("query-only %q changed:\n%s\nwant:\n%s", query, got, want)
		}
		if strings.Contains(string(response.wire), `"hint"`) {
			t.Errorf("query-only %q carries a hint", query)
		}
		same := corpus.search(t, map[string]any{"query": query, "limit": 6, "sort": "relevance"})
		if string(same.wire) != string(response.wire) {
			t.Errorf("sort=relevance differs from no sort for %q", query)
		}
	}
}

func TestSearchFilterByApp(t *testing.T) {
	corpus := newScenarioCorpus(t)
	for _, app := range []string{"Preview", "com.apple.Preview", " PREVIEW "} {
		corpus.wantRows(t, map[string]any{"query": "Youssef", "limit": 20, "app": app}, "preview-programme", "preview-resume")
	}
	// A query without topic words reads the app's recent captures, including
	// for a bundle identifier with capital letters.
	corpus.wantRows(t, map[string]any{"query": "today", "limit": 20, "app": "com.kagi.kagimacOS"}, "orion-article")
	// An app Blur never saw matches nothing; it never falls back to all apps.
	for _, app := range []string{"Nonesuch Writer", "com.example.nonesuch"} {
		corpus.wantRows(t, map[string]any{"query": "Youssef", "limit": 20, "app": app})
	}
}

func TestSearchFilterByDomain(t *testing.T) {
	corpus := newScenarioCorpus(t)
	for _, domain := range []string{"notion.so", "WWW.Notion.SO"} {
		corpus.wantRows(t, map[string]any{"query": "pentest", "limit": 20, "domain": domain}, "notion-pentest-plan")
	}
}

func TestSearchFilterByDates(t *testing.T) {
	corpus := newScenarioCorpus(t)
	query := func(extra map[string]any) map[string]any {
		extra["query"], extra["limit"] = "AG presentations", 20
		extra["app"] = "Slack"
		return extra
	}
	corpus.wantRows(t, query(map[string]any{"from": "2026-11-14", "to": "2026-11-14"}), "slack-samira-2")
	corpus.wantRows(t, query(map[string]any{"from": "2026-11-15"}), "slack-samira-3", "slack-samira-4")
	corpus.wantRows(t, query(map[string]any{"from": "2026-11-15T17:00:00+01:00"}), "slack-samira-4")
	corpus.wantRows(t, query(map[string]any{"to": "2026-11-13"}), "slack-samira-1")
	corpus.wantRows(t, query(map[string]any{"to": "2026-11-14T09:30:00+01:00"}), "slack-samira-1", "slack-samira-2")
}

func TestSearchFilterTakesPrecedenceOverQueryWords(t *testing.T) {
	corpus := newScenarioCorpus(t)
	response := corpus.wantRows(t, map[string]any{"query": "AG presentations yesterday", "limit": 20, "app": "Slack", "from": "2026-11-13", "to": "2026-11-13"}, "slack-samira-1")
	if response.OutsideScope != "" {
		t.Errorf("explicit dates widened: %q", response.OutsideScope)
	}
	corpus.wantRows(t, map[string]any{"query": "pentest in Slack", "limit": 20, "app": "Notion"}, "notion-pentest-plan")
	corpus.wantRows(t, map[string]any{"query": "planning in Notion", "limit": 20, "app": "Preview"})
	corpus.wantRows(t, map[string]any{"query": "retest tiiny.ai", "limit": 20, "domain": "app.slack.com"}, "slack-dima-retest")
}

func TestSearchFilterIsStrictAndExplains(t *testing.T) {
	corpus := newScenarioCorpus(t)
	for _, tc := range []struct {
		args  map[string]any
		kinds []string
	}{
		{map[string]any{"from": "2026-11-12", "to": "2026-11-12"}, []string{"dates"}},
		{map[string]any{"app": "Mail"}, []string{"app"}},
		{map[string]any{"domain": "tiiny.ai"}, []string{"website"}},
		{map[string]any{"app": "Nonesuch Writer", "domain": "tiiny.ai", "to": "2026-11-01"}, []string{"app", "website", "dates"}},
	} {
		tc.args["query"], tc.args["limit"] = "Orfit retest", 20
		response := corpus.wantRows(t, tc.args)
		if response.OutsideScope != "" || len(response.Summaries) != 0 {
			t.Errorf("%v widened: %q %v", tc.args, response.OutsideScope, response.Summaries)
		}
		if response.Hint == "" || len(response.Hint) > 200 {
			t.Errorf("%v hint = %q", tc.args, response.Hint)
		}
		for _, kind := range []string{"app", "website", "dates"} {
			if named := strings.Contains(response.Hint, kind); named != slices.Contains(tc.kinds, kind) {
				t.Errorf("%v hint %q names %s = %t", tc.args, response.Hint, kind, named)
			}
		}
	}
}

func TestSearchFilterHintOnlyWhenTheFilterHidMatches(t *testing.T) {
	corpus := newScenarioCorpus(t)
	nothing := corpus.wantRows(t, map[string]any{"query": "zzqx qqzz", "app": "Mail", "limit": 20})
	if nothing.Hint != "" {
		t.Errorf("hint without any match: %q", nothing.Hint)
	}
	found := corpus.search(t, map[string]any{"query": "consultant reporting", "app": "Mail", "limit": 20})
	if len(found.Results) == 0 || found.Hint != "" {
		t.Errorf("results %v with hint %q", corpus.rowLabels(found), found.Hint)
	}
}

func TestSearchSortNewest(t *testing.T) {
	corpus := newScenarioCorpus(t)
	args := map[string]any{"query": "Dima pentest", "limit": 30}
	relevance := corpus.search(t, args)
	args["sort"] = "newest"
	newest := corpus.search(t, args)
	full, partial := 0, 0
	for i, item := range newest.Results {
		if item.PartialMatch {
			partial++
		} else {
			full++
		}
		if i == 0 {
			continue
		}
		previous := newest.Results[i-1]
		if previous.PartialMatch && !item.PartialMatch {
			t.Errorf("a full match follows a closest match: %v", corpus.rowLabels(newest))
		}
		if previous.PartialMatch == item.PartialMatch && mustTime(t, previous.LastSeenAt).Before(mustTime(t, item.LastSeenAt)) {
			t.Errorf("%s is older than %s after it", corpus.label(previous.SourceID), corpus.label(item.SourceID))
		}
	}
	if full < 2 || partial < 2 {
		t.Fatalf("the corpus query needs both groups: full %d partial %d %v", full, partial, corpus.rowLabels(newest))
	}
	if slices.Equal(corpus.rowLabels(relevance), corpus.rowLabels(newest)) {
		t.Errorf("newest did not reorder: %v", corpus.rowLabels(newest))
	}
	// The limit keeps the newest rows, not the best ranked ones.
	args["limit"] = 2
	if got, want := corpus.rowLabels(corpus.search(t, args)), corpus.rowLabels(newest)[:2]; !slices.Equal(got, want) {
		t.Errorf("newest limit 2 = %v, want %v", got, want)
	}
}

func TestSearchFilterRejectsBadValues(t *testing.T) {
	corpus := newScenarioCorpus(t)
	for _, args := range []string{
		`"from":"last week"`, `"to":"2026-13-01"`, `"from":"2026-11-15","to":"2026-11-14"`,
		`"from":"2026-11-15T10:00:00Z","to":"2026-11-15T09:00:00Z"`, `"domain":"https://example.com/x"`,
		`"sort":"oldest"`, `"app":"` + strings.Repeat("a", 129) + `"`,
	} {
		_, err := corpus.client.HandleMCPRead(context.Background(), localapi.RPCSearchMemory, json.RawMessage(`{"query":"pentest","limit":5,`+args+`}`))
		if !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: err = %v, want invalid request", args, err)
		}
	}
}

func mustTime(t *testing.T, value string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// Recaps and tasks are rows too: a stated period holds for both.
func TestSearchFilterDatesHoldForRecapsAndTasks(t *testing.T) {
	corpus := newScenarioCorpus(t)
	seedSearchRollups(t, corpus)
	response := corpus.search(t, map[string]any{"query": "pentest retest", "limit": 20, "from": "2026-11-15", "to": "2026-11-15"})
	for _, summary := range response.Summaries {
		if summary.Level == "week" || summary.Level == "day" && summary.Period != "2026-11-15" {
			t.Errorf("recap outside the stated day: %s", summary.ID)
		}
	}
	// The task is changed today, 16 November; its words name a due date.
	if _, err := corpus.client.CreateTask(context.Background(), "Book zebra vaccination", nil); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"zebra vaccination", "show my zebra vaccination tasks"} {
		old := corpus.search(t, map[string]any{"query": query, "limit": 20, "from": "2026-11-10", "to": "2026-11-11"})
		if len(old.Results) != 0 || old.Hint == "" {
			t.Errorf("%q: a task changed outside the period: %d rows, hint %q", query, len(old.Results), old.Hint)
		}
	}
}

func TestSearchFilterToAloneReachesOldMemory(t *testing.T) {
	c, _, ids := longSearchFixture(t)
	for _, args := range []string{`"to":"2023-12-31"`, `"from":"2023-01-01","to":"2023-12-31"`} {
		raw, err := c.HandleMCPRead(context.Background(), localapi.RPCSearchMemory, json.RawMessage(`{"query":"orchid invoice","limit":8,`+args+`}`))
		if err != nil {
			t.Fatal(err)
		}
		var response mcpSearchResponse
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		if len(response.Results) != 1 || response.Results[0].SourceID != ids["legacy"] {
			t.Errorf("%s = %s", args, raw)
		}
	}
}
