package client

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/capture"
)

func TestReadingHistoryUsesSavedSitesAndTopicSearch(t *testing.T) {
	c, store, now := todayTaskClient(t)
	ctx := context.Background()
	add := func(domain, text string, when time.Time) string {
		t.Helper()
		o, err := capture.SanitizeObservation("com.apple.Safari", domain, text, 4096)
		if err != nil {
			t.Fatal(err)
		}
		if err = store.PutObservationAt(ctx, o, when); err != nil {
			t.Fatal(err)
		}
		return o.ContentID()
	}
	article := add("hln.be", "City transport plan released", now.Add(-2*time.Hour))
	topic := add("hln.be", "TLS certificate changes explained", now.Add(-time.Hour))
	other := add("other.example", "Other unrelated morning news", now.Add(-30*time.Minute))
	if _, err := store.IndexPendingExact(ctx, 100); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		question string
		kind     assistant.Kind
		domain   string
		wanted   []string
		omitted  []string
	}{
		{"what did I read?", assistant.KindCapture, "", []string{article, topic, other}, nil},
		{"what did I read on hln.be today?", assistant.KindCapture, "hln.be", []string{article, topic}, []string{other}},
		{"what did I read on HLN today?", assistant.KindCapture, "hln.be", []string{article, topic}, []string{other}},
		{"what did I read about TLS today?", assistant.KindLookup, "", []string{topic}, []string{article, other}},
	} {
		t.Run(tc.question, func(t *testing.T) {
			got, err := c.AskMemory(ctx, tc.question)
			if err != nil {
				t.Fatal(err)
			}
			if got.Plan.Kind != tc.kind || (tc.domain != "" && !slices.Contains(got.Plan.Domains, tc.domain)) {
				t.Fatalf("wrong plan: %+v", got.Plan)
			}
			var ids []string
			for _, e := range got.Sources {
				ids = append(ids, e.SourceID)
			}
			for _, id := range tc.wanted {
				if !slices.Contains(ids, id) {
					t.Errorf("missing saved source %s, plan=%+v text=%q", id, got.Plan, got.Answer.Text)
				}
			}
			for _, id := range tc.omitted {
				if slices.Contains(ids, id) {
					t.Errorf("wrong-domain or unrelated source %s", id)
				}
			}
			if strings.Contains(strings.Join(got.Plan.Terms, " "), "read") {
				t.Fatalf("grammar became required search text: %+v", got.Plan)
			}
		})
	}
}
