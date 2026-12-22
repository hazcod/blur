package client

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/appidentity"
	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/search"
)

// recencyEvidence lists the newest captures in the plan window. A "just now"
// question first looks at its own window; when that holds nothing it widens
// once to assistant.ScopeJustNowWiden and reports how far it looked, so the
// answer can say so instead of claiming an empty past hour. Authentication
// pages never answer a recency question, and Blur's own interface is already
// excluded from every recent-capture read.
func (c *Client) recencyEvidence(ctx context.Context, plan assistant.Plan, start, end time.Time, scoped []activity.Segment, limit int) (items []assistant.Evidence, widened time.Duration, segments []activity.Segment, err error) {
	justNow := plan.Scope.Label == assistant.ScopeJustNow
	items, err = c.recentPlanEvidence(ctx, plan, start, end, scoped, limit)
	if err != nil || !justNow {
		return items, 0, scoped, err
	}
	items = withoutAuthenticationPages(items)
	if len(items) > 0 {
		return items, 0, scoped, nil
	}
	wideStart := end.Add(-assistant.ScopeJustNowWiden)
	if _, ok := c.planActivity(); ok {
		wide, err := c.windowSegments(ctx, wideStart, end, MaxActivityReportSegments)
		if err != nil {
			return nil, 0, scoped, err
		}
		scoped = filterSegments(wide, plan)
	}
	items, err = c.recentPlanEvidence(ctx, plan, wideStart, end, scoped, limit)
	if err != nil {
		return nil, 0, scoped, err
	}
	return withoutAuthenticationPages(items), assistant.ScopeJustNowWiden, scoped, nil
}

// widenedRecencyLookup repeats a topic lookup once over assistant.ScopeJustNowWiden
// when the "just now" window held no match, mirroring recencyEvidence. It
// returns the widened span even when that also finds nothing, so the answer
// can say how far it looked.
func (c *Client) widenedRecencyLookup(ctx context.Context, plan assistant.Plan, diagnosis *assistant.Diagnosis, alternates *[]string, queries []string) ([]assistant.Evidence, bool, time.Duration, error) {
	wide := plan
	wide.Scope.Start = plan.Scope.End.Add(-assistant.ScopeJustNowWiden)
	start, end, bounded, _ := c.planWindow(wide)
	var segments, scoped []activity.Segment
	if _, ok := c.planActivity(); ok {
		var err error
		if segments, err = c.windowSegments(ctx, start, end, MaxActivityReportSegments); err != nil {
			return nil, false, 0, err
		}
		scoped = filterSegments(segments, wide)
	}
	items, pending, err := c.lookupEvidenceWithExpansion(ctx, wide, bounded, segments, scoped, diagnosis, alternates, queries)
	if err != nil {
		return nil, false, 0, err
	}
	diagnosis.SourcesInScope = max(diagnosis.SourcesInScope, uniqueSources(scoped))
	return withoutAuthenticationPages(items), pending, assistant.ScopeJustNowWiden, nil
}

// namesPeriodAndTopic reports a lookup that named both a period and a topic,
// so the period can also be read as part of what was said. A question about
// what the person did in that period is not one of them: it stays in the
// period. "Just now" has its own widening.
func namesPeriodAndTopic(plan assistant.Plan, bounded bool) bool {
	return bounded && plan.Scope.Explicit && plan.Scope.Label != assistant.ScopeJustNow && len(plan.Terms) > 0 &&
		!plan.MatchOnly && !plan.WholeDocument && !plan.Conversation && len(plan.TechnicalSubjects) == 0 &&
		!assistant.PeriodIsOwnActivity(plan.Question)
}

// anyTimeLookup repeats a lookup that found no match in the period it named,
// over all of memory: first every word of the question as text, the period's
// words included, then the topic alone. Either pass returns matches or
// nothing, never the latest unrelated sources.
func (c *Client) anyTimeLookup(ctx context.Context, plan assistant.Plan, alternates *[]string, queries []string) ([]assistant.Evidence, bool, error) {
	wide := plan
	wide.Scope, wide.MatchOnly = assistant.Scope{}, true
	passes := []assistant.Plan{wide}
	if topic, err := assistant.QuestionSearchQuery(plan.Question); err == nil {
		if words, err := search.NormalizeTokens(topic, search.MaxTerms); err == nil && len(words) > len(plan.Terms) {
			literal := wide
			literal.Terms, literal.Literal = words, true
			passes = []assistant.Plan{literal, wide}
		}
	}
	pending := false
	for _, pass := range passes {
		start, end, bounded, _ := c.planWindow(pass)
		var segments, scoped []activity.Segment
		if _, ok := c.planActivity(); ok {
			var err error
			if segments, err = c.windowSegments(ctx, start, end, MaxActivityReportSegments); err != nil {
				return nil, false, err
			}
			scoped = filterSegments(segments, pass)
		}
		// The first lookup's diagnosis stands; this one only adds evidence.
		var scratch assistant.Diagnosis
		items, passPending, err := c.lookupEvidenceWithExpansion(ctx, pass, bounded, segments, scoped, &scratch, alternates, queries)
		if err != nil {
			return nil, false, err
		}
		pending = pending || passPending
		if items = withoutAuthenticationPages(items); len(items) > 0 {
			return items, pending, nil
		}
	}
	return nil, pending, nil
}

// conversationEvidence gathers the saved conversation with one person: up to
// assistant.MaxEvidenceSources captures that are about the named person,
// messaging and mail apps first, listed oldest first so the recap reads as a
// timeline. A chat sidebar lists every contact once, so captures that only
// mention the name in passing are dropped when others are clearly about it.
func (c *Client) conversationEvidence(ctx context.Context, plan assistant.Plan, bounded bool, windowSegs []activity.Segment) ([]assistant.Evidence, bool, error) {
	if len(plan.Terms) == 0 || strings.TrimSpace(plan.Entity) == "" {
		return nil, false, nil
	}
	lexical := plan
	lexical.Literal = true // exact name matches only: a conversation recap is not a semantic search
	pool := min(planLookupPool, MaxSearchResults)
	page, err := c.planSearchCandidates(ctx, lexical, bounded, windowSegs, pool, pool, min(search.MaxIndexRows, pool*16))
	if err != nil {
		return nil, false, err
	}
	items, err := c.pageEvidence(ctx, lexical, page, windowSegs)
	if err != nil {
		return nil, false, err
	}
	about := assistant.DominantMentions(items, plan.Entity)
	counts := make(map[string]int, len(about))
	for _, item := range about {
		counts[item.SourceID] = assistant.NameMentions(item.Text, plan.Entity)
	}
	sort.SliceStable(about, func(i, j int) bool {
		mi, mj := isMessagingEvidence(about[i]), isMessagingEvidence(about[j])
		if mi != mj {
			return mi
		}
		if counts[about[i].SourceID] != counts[about[j].SourceID] {
			return counts[about[i].SourceID] > counts[about[j].SourceID]
		}
		return about[i].CapturedAt.After(about[j].CapturedAt)
	})
	limited := page.HasMore || len(about) > assistant.MaxEvidenceSources
	if len(about) > assistant.MaxEvidenceSources {
		about = about[:assistant.MaxEvidenceSources]
	}
	sort.SliceStable(about, func(i, j int) bool {
		if !about[i].CapturedAt.Equal(about[j].CapturedAt) {
			return about[i].CapturedAt.Before(about[j].CapturedAt)
		}
		return about[i].SourceID < about[j].SourceID
	})
	return about, limited || page.IndexingPending, nil
}

func isMessagingEvidence(item assistant.Evidence) bool {
	return appidentity.IsMessagingApp(item.AppID) || appidentity.IsMessagingApp(item.Domain)
}
