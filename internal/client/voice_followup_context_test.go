package client

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/meetings"
	"github.com/hazcod/blur/internal/search"
	"github.com/hazcod/blur/internal/storage/durable"
)

func TestVoiceFollowupKeepsAuthenticatedRecordingContext(t *testing.T) {
	c, store, _, _ := singleSearchFixture(t)
	c.localAI = nil
	ctx, now := context.Background(), time.Now()
	c.askNow = func() time.Time { return now }
	_, ids := appendArchiveVoice(t, store, "context-voice", "Launch recording", now.Add(-time.Minute), []string{"Cedar Lantern launch review is Thursday.", "Morgan owns the checklist.", "The reference code is Sapphire4827."})
	appendArchiveVoice(t, store, "yesterday-other-context", "Other recording", now.Add(-24*time.Hour), []string{"Jordan owns the checklist."})
	decoy, _ := capture.SanitizeObservation("com.apple.terminal", "", "Jordan owns the checklist. The reference code is Ruby9932. Cedar Lantern was discussed in Terminal.", 4096)
	if err := store.PutObservationAt(ctx, decoy, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	question := "What did I say in my voice note about Cedar Lantern?"
	anchor, err := c.AskMemory(ctx, question)
	if err != nil || anchor.Answer.InsufficientEvidence || len(anchor.Sources) != 1 || anchor.Sources[0].SourceID != ids[0] {
		t.Fatal(anchor, err)
	}
	history := quickHistoryTurns(appendQuickConversation(nil, question, anchor))
	for _, terms := range [][]string{{"mina", "patel"}, {"capital", "france"}} {
		matched, err := c.CitedSourcesMatch(ctx, anchor.Answer.SourceIDs, terms)
		if err != nil || matched {
			t.Fatal("recording context hijacked a new subject", terms, matched, err)
		}
	}
	for i, follow := range []string{"Who owns the checklist?", "What was the reference code?", "Show the original"} {
		answer, err := c.AskMemoryWithHistory(ctx, follow, history)
		want := ids[(i+1)%3]
		if err != nil || answer.Answer.InsufficientEvidence || len(answer.Sources) != 1 || answer.Sources[0].SourceID != want {
			t.Fatal("voice context lost", follow, answer, err)
		}
		if i == 0 {
			conversation := appendQuickConversation(nil, question, anchor)
			conversation = appendQuickConversation(conversation, follow, answer)
			dated, err := c.AskMemoryWithHistory(ctx, "And yesterday?", quickHistoryTurns(conversation))
			if err != nil || !dated.Answer.InsufficientEvidence || len(dated.Sources) != 0 {
				t.Fatal("date after attribute escaped recording context", dated, err)
			}
			for _, next := range []string{"And in Terminal?", "And in Terminal yesterday?"} {
				changed, err := c.AskMemoryWithHistory(ctx, next, quickHistoryTurns(conversation))
				if err != nil {
					t.Fatal(changed, err)
				}
				if next == "And in Terminal?" && (len(changed.Sources) != 1 || changed.Sources[0].SourceID != decoy.ContentID()) {
					t.Fatal("explicit app change retained voice route", changed)
				}
				for _, source := range changed.Sources {
					if source.AppID != "com.apple.terminal" {
						t.Fatal("explicit app change admitted recording", source)
					}
				}
			}
		}
	}
	answer, err := c.AskMemoryWithHistory(ctx, "And yesterday?", history)
	if err != nil || !answer.Answer.InsufficientEvidence || len(answer.Sources) != 0 {
		t.Fatal("date followup ignored recording context", answer, err)
	}
	answer, err = c.AskMemory(ctx, "Wat zei ik in mijn spraaknotitie over Cedar Lantern?")
	if err != nil || answer.Answer.InsufficientEvidence || len(answer.Sources) != 1 || answer.Sources[0].SourceID != ids[0] {
		t.Fatal("Dutch voice query lost recording context", answer, err)
	}
}

type unavailableVoiceSearch struct{ *durable.Store }

func (*unavailableVoiceSearch) SearchExact(context.Context, search.ExactQuery) (search.ExactPage, error) {
	return search.ExactPage{}, errors.New("synthetic search outage")
}

func TestVoiceFollowupUsesAuthenticatedCitationWithoutRerunningSearch(t *testing.T) {
	c, store, _, _ := singleSearchFixture(t)
	c.localAI = nil
	ctx, now := context.Background(), time.Now()
	c.askNow = func() time.Time { return now }
	_, old := appendArchiveVoice(t, store, "voice-direct-anchor", "Cobalt planning", now.Add(-time.Hour), []string{"Cobalt launch owner is Mira."})
	question := "What did I say in my voice note about Cobalt?"
	first, err := c.AskMemory(ctx, question)
	if err != nil || first.Answer.InsufficientEvidence || len(first.Sources) != 1 || first.Sources[0].SourceID != old[0] {
		t.Fatalf("fixture missing original recording: %+v err=%v", first, err)
	}
	history := quickHistoryTurns(appendQuickConversation(nil, question, first))
	c.data = &unavailableVoiceSearch{Store: store}
	got, err := c.AskMemoryWithHistory(ctx, "Make it shorter", history)
	if err != nil || got.Answer.InsufficientEvidence || len(got.Sources) != 1 || got.Sources[0].SourceID != old[0] {
		t.Fatalf("search outage hid an authenticated cited recording: %+v err=%v", got, err)
	}
}

func TestVoiceTitleFollowupKeepsTranscriptAcrossDateBoundary(t *testing.T) {
	t.Setenv("TZ", "UTC")
	c, store, _, _ := singleSearchFixture(t)
	c.localAI = nil
	ctx := context.Background()
	start := time.Date(2026, 11, 20, 23, 59, 59, 500000000, time.UTC)
	c.askNow = func() time.Time { return start.Add(48 * time.Hour) }
	_, ids := appendArchiveVoice(t, store, "midnight-voice", "Quasar planning", start, []string{"The final decision is to roll forward."})
	question := "What did we discuss in the meeting about Quasar on November 20 2026?"
	first, err := c.AskMemory(ctx, question)
	if err != nil || first.Answer.InsufficientEvidence || len(first.Sources) != 1 || first.Sources[0].SourceID != ids[0] {
		t.Fatalf("fixture missing title-matched recording: %+v err=%v", first, err)
	}
	got, err := c.AskMemoryWithHistory(ctx, "Make it shorter", quickHistoryTurns(appendQuickConversation(nil, question, first)))
	if err != nil || got.Answer.InsufficientEvidence || len(got.Sources) != 1 || got.Sources[0].SourceID != ids[0] || !got.Sources[0].CapturedAt.Equal(start) || !got.Sources[0].EndAt.Equal(start.Add(time.Second)) {
		t.Fatalf("follow-up lost the dated transcript interval: %+v err=%v", got, err)
	}
	plan := got.Plan
	plan.Scope.Start, plan.Scope.End = plan.Scope.End, plan.Scope.End.Add(24*time.Hour)
	nextDay, _, err := c.citedVoiceSources(ctx, plan, ids)
	if err != nil || len(nextDay) != 1 || !nextDay[0].CapturedAt.Equal(start.Add(time.Second)) || !nextDay[0].EndAt.IsZero() {
		t.Fatalf("finalization day lost indexed timestamp: %+v err=%v", nextDay, err)
	}
	plan.Scope.Start, plan.Scope.End = plan.Scope.Start.Add(-48*time.Hour), plan.Scope.Start.Add(-24*time.Hour)
	otherDay, _, err := c.citedVoiceSources(ctx, plan, ids)
	if err != nil || len(otherDay) != 0 {
		t.Fatalf("unrelated day admitted transcript: %+v err=%v", otherDay, err)
	}
}

func TestVoiceTopicSearchFindsStartDayAcrossMidnightBeyondRecentCatalog(t *testing.T) {
	t.Setenv("TZ", "UTC")
	c, store, _, _ := singleSearchFixture(t)
	c.localAI = nil
	ctx := context.Background()
	start := time.Date(2026, 11, 20, 23, 59, 59, 500000000, time.UTC)
	c.askNow = func() time.Time { return start.Add(48 * time.Hour) }
	_, target := appendArchiveVoice(t, store, "midnight-topic", "General meeting", start, []string{"Cobalt deployment owner is Mira."})
	for i := 0; i < 8; i++ {
		appendArchiveVoice(t, store, fmt.Sprintf("newer-midnight-%d", i), "Unrelated meeting", start.Add(time.Duration(i+1)*time.Hour), []string{"Ordinary travel planning."})
	}
	first, err := c.AskMemory(ctx, "What did we discuss in the meeting about Cobalt on November 20 2026?")
	if err != nil || first.Answer.InsufficientEvidence || len(first.Sources) != 1 || first.Sources[0].SourceID != target[0] || !first.Sources[0].CapturedAt.Equal(start) || !first.Sources[0].EndAt.Equal(start.Add(time.Second)) {
		t.Fatalf("start-day topic search lost its authenticated interval: ids=%v sources=%d err=%v", first.Answer.SourceIDs, len(first.Sources), err)
	}
	dated, err := c.AskMemory(ctx, "Summarize my voice notes on November 20 2026.")
	if err != nil || dated.Answer.InsufficientEvidence || len(dated.Sources) != 1 || dated.Sources[0].SourceID != target[0] || !dated.Sources[0].CapturedAt.Equal(start) || !dated.Sources[0].EndAt.Equal(start.Add(time.Second)) {
		t.Fatalf("date-only voice recall lost the start-day transcript: ids=%v sources=%d err=%v", dated.Answer.SourceIDs, len(dated.Sources), err)
	}
	follow, err := c.AskMemoryWithHistory(ctx, "Make it shorter", quickHistoryTurns(appendQuickConversation(nil, first.Plan.Question, first)))
	if err != nil || len(follow.Sources) != 1 || follow.Sources[0].SourceID != target[0] || !follow.Sources[0].CapturedAt.Equal(start) || !follow.Sources[0].EndAt.Equal(start.Add(time.Second)) {
		t.Fatalf("follow-up lost start-day transcript: ids=%v err=%v", follow.Answer.SourceIDs, err)
	}
	last, err := c.AskMemory(ctx, "What did we discuss in the meeting about Cobalt on November 21 2026?")
	if err != nil || len(last.Sources) != 1 || last.Sources[0].SourceID != target[0] || !last.Sources[0].CapturedAt.Equal(start.Add(time.Second)) {
		t.Fatalf("finalization-day search lost transcript: ids=%v err=%v", last.Answer.SourceIDs, err)
	}
	outside, err := c.AskMemory(ctx, "What did we discuss in the meeting about Cobalt on November 19 2026?")
	if err != nil || len(outside.Sources) != 0 || !outside.Answer.InsufficientEvidence {
		t.Fatalf("unrelated day admitted transcript: ids=%v err=%v", outside.Answer.SourceIDs, err)
	}
}

func TestVoiceRecallQualifiesSpeechInSegmentSpanningRequestedDay(t *testing.T) {
	t.Setenv("TZ", "UTC")
	c, store, _, _ := singleSearchFixture(t)
	c.localAI = nil
	ctx := context.Background()
	start := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	c.askNow = func() time.Time { return start.Add(72 * time.Hour) }
	m := meetings.Meeting{ID: "multiday-voice", Title: "General recording", Locale: "en-US", StartedAt: start, State: meetings.Running, Tracks: []string{"microphone"}, Revision: 1}
	if err := store.PutMeeting(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	r := meetings.Record{Key: m.ID + "/transcript/microphone/long", Kind: meetings.TranscriptFinal, SessionID: m.ID, Event: meetings.Event{Kind: meetings.Final, SessionID: m.ID, TrackID: "microphone", SegmentID: "long", Revision: 1, Start: 0, End: 48 * time.Hour, Text: "Cobalt rollout owner is Mira."}}
	receipt, err := store.Append(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	for _, question := range []string{"What did we discuss in the meeting about Cobalt on November 21 2026?", "Summarize my voice notes on November 21 2026.", "What did I say in my voice notes on November 21 2026?"} {
		result, err := c.AskMemory(ctx, question)
		if err != nil || len(result.Sources) != 1 || result.Sources[0].SourceID != receipt.SourceID || !result.CoverageLimited || !strings.Contains(strings.ToLower(result.Answer.Text), "when") || !result.Sources[0].CapturedAt.Equal(start) || !result.Sources[0].EndAt.Equal(start.Add(48*time.Hour)) {
			t.Fatalf("interior-day speech lacked source or timing qualification: question=%q text=%q ids=%v err=%v", question, result.Answer.Text, result.Answer.SourceIDs, err)
		}
	}
}

func TestVoiceFollowupRespectsUnavailableMeetingCapability(t *testing.T) {
	c, store, _, _ := singleSearchFixture(t)
	c.localAI = nil
	ctx, now := context.Background(), time.Now()
	c.askNow = func() time.Time { return now }
	_, ids := appendArchiveVoice(t, store, "voice-unavailable", "Cobalt planning", now.Add(-time.Hour), []string{"Cobalt launch owner is Mira."})
	question := "What did I say in my voice note about Cobalt?"
	first, err := c.AskMemory(ctx, question)
	if err != nil || len(first.Sources) != 1 || first.Sources[0].SourceID != ids[0] {
		t.Fatalf("fixture missing original recording: %+v err=%v", first, err)
	}
	history := quickHistoryTurns(appendQuickConversation(nil, question, first))
	previous := c.meetings
	c.meetings = nil
	defer func() { c.meetings = previous }()
	got, err := c.AskMemoryWithHistory(ctx, "Make it shorter", history)
	if err != nil || !got.Answer.InsufficientEvidence || len(got.Sources) != 0 {
		t.Fatalf("voice follow-up bypassed unavailable meeting capability: %+v err=%v", got, err)
	}
}

func TestVoiceFollowupKeepsCitedSourceAfterNewerMatches(t *testing.T) {
	c, store, _, _ := singleSearchFixture(t)
	c.localAI = nil
	ctx, now := context.Background(), time.Now()
	c.askNow = func() time.Time { return now }
	_, old := appendArchiveVoice(t, store, "voice-anchored-old", "Cobalt planning", now.Add(-3*time.Hour), []string{"Cobalt launch owner is Mira."})
	question := "What did I say in my voice note about Cobalt?"
	first, err := c.AskMemory(ctx, question)
	if err != nil || first.Answer.InsufficientEvidence || len(first.Sources) != 1 || first.Sources[0].SourceID != old[0] {
		t.Fatalf("fixture missing original recording: %+v err=%v", first, err)
	}
	history := quickHistoryTurns(appendQuickConversation(nil, question, first))
	for i := 0; i < 24; i++ {
		appendArchiveVoice(t, store, fmt.Sprintf("voice-decoy-%02d", i), "Cobalt planning", now.Add(-time.Duration(i+1)*time.Minute), []string{fmt.Sprintf("Cobalt unrelated meeting entry %02d.", i)})
	}
	got, err := c.AskMemoryWithHistory(ctx, "Make it shorter", history)
	if err != nil || got.Answer.InsufficientEvidence || len(got.Sources) != 1 || got.Sources[0].SourceID != old[0] {
		t.Fatalf("newer matches hid an authenticated cited recording: %+v err=%v", got, err)
	}
}

func TestVoiceFollowupKeepsIdentifierFoundOnlyInRecordingTitle(t *testing.T) {
	c, store, _, _ := singleSearchFixture(t)
	c.localAI = nil
	ctx, now := context.Background(), time.Now()
	c.askNow = func() time.Time { return now }
	title := strings.Repeat("Long title context ", 10) + "agent_build_01"
	_, ids := appendArchiveVoice(t, store, "voice-title-identifier", title, now.Add(-time.Hour), []string{"The release is ready for review."})
	question := "What did we discuss in the meeting about agent_build_01?"
	first, err := c.AskMemory(ctx, question)
	if err != nil || first.Answer.InsufficientEvidence || len(first.Sources) != 1 || first.Sources[0].SourceID != ids[0] {
		t.Fatalf("fixture missing title-only technical source: %+v err=%v", first, err)
	}
	history := quickHistoryTurns(appendQuickConversation(nil, question, first))
	got, err := c.AskMemoryWithHistory(ctx, "Make it shorter", history)
	if err != nil || got.Answer.InsufficientEvidence || len(got.Sources) != 1 || got.Sources[0].SourceID != ids[0] {
		t.Fatalf("title-only identifier was lost on follow-up: %+v err=%v", got, err)
	}
}

type limitedVoiceContextRepo struct{ *durable.Store }

func (*limitedVoiceContextRepo) MeetingRecords(context.Context, string, meetings.PageRequest) (meetings.RecordPage, error) {
	return meetings.RecordPage{}, meetings.ErrLimit
}

func TestVoiceContextBudgetDoesNotPermitGlobalFallback(t *testing.T) {
	c, store, _, _ := singleSearchFixture(t)
	c.localAI = nil
	ctx, now := context.Background(), time.Now()
	appendArchiveVoice(t, store, "limited-context-voice", "Launch recording", now.Add(-time.Minute), []string{"Cedar Lantern launch review is Thursday.", "Morgan owns the checklist."})
	decoy, _ := capture.SanitizeObservation("com.apple.terminal", "", "Jordan owns the checklist.", 4096)
	if err := store.PutObservationAt(ctx, decoy, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	question := "What did I say in my voice note about Cedar Lantern?"
	anchor, err := c.AskMemory(ctx, question)
	if err != nil || anchor.Answer.InsufficientEvidence {
		t.Fatal(anchor, err)
	}
	c.meetings.repo = &limitedVoiceContextRepo{Store: store}
	answer, err := c.AskMemoryWithHistory(ctx, "Who owns the checklist?", quickHistoryTurns(appendQuickConversation(nil, question, anchor)))
	if err != nil || !answer.Answer.InsufficientEvidence || len(answer.Sources) != 0 || !answer.CoverageLimited {
		t.Fatal("limited recording probe became an unrelated answer or hid coverage", answer, err)
	}
}

func TestVoiceAttributeFollowupFindsRecordingTailBeyondPageLimit(t *testing.T) {
	c, store, _, _ := singleSearchFixture(t)
	c.localAI = nil
	ctx, now := context.Background(), time.Now()
	texts := []string{"Cedar Lantern launch review is Thursday."}
	for i := 0; i < 90; i++ {
		texts = append(texts, fmt.Sprintf("Unrelated transcript passage number %d.", i))
	}
	texts = append(texts, "Zara owns the checklist.")
	_, ids := appendArchiveVoice(t, store, "long-context-voice", "Long launch recording", now.Add(-time.Hour), texts)
	decoy, _ := capture.SanitizeObservation("com.apple.terminal", "", "Jordan owns the checklist.", 4096)
	if err := store.PutObservationAt(ctx, decoy, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	question := "What did I say in my voice note about Cedar Lantern?"
	anchor, err := c.AskMemory(ctx, question)
	if err != nil || anchor.Answer.InsufficientEvidence || len(anchor.Sources) != 1 || anchor.Sources[0].SourceID != ids[0] {
		t.Fatal(anchor, err)
	}
	answer, err := c.AskMemoryWithHistory(ctx, "Who owns the checklist?", quickHistoryTurns(appendQuickConversation(nil, question, anchor)))
	if err != nil || answer.Answer.InsufficientEvidence || len(answer.Sources) != 1 || answer.Sources[0].SourceID != ids[len(ids)-1] {
		t.Fatal("long transcript attribute hidden or broadened", answer, err)
	}
}

type budgetedVoiceIntervalSearch struct{ *durable.Store }

func (s *budgetedVoiceIntervalSearch) SearchExact(ctx context.Context, q search.ExactQuery) (search.ExactPage, error) {
	if q.MeetingIntervalOnly {
		return search.ExactPage{}, search.ErrIndexBudget
	}
	return s.Store.SearchExact(ctx, q)
}

func TestVoiceDatedBrowsePreservesResultsWhenIntervalScanHitsBudget(t *testing.T) {
	c, store, _, _ := singleSearchFixture(t)
	c.localAI = nil
	day := time.Date(2026, 11, 20, 12, 0, 0, 0, time.Local)
	c.askNow = func() time.Time { return day.Add(24 * time.Hour) }
	_, ids := appendArchiveVoice(t, store, "budget-voice", "A saved recording", day, []string{"Cobalt owner is Mira."})
	c.data = &budgetedVoiceIntervalSearch{store}
	start := time.Date(2026, 11, 20, 0, 0, 0, 0, time.Local)
	evidence, limited, err := c.indexedMeetingTopicEvidence(context.Background(), assistant.Plan{}, nil, start, start.AddDate(0, 0, 1))
	if err != nil || len(evidence) == 0 || evidence[0].SourceID != ids[0] || !limited {
		t.Fatalf("budgeted supplementary scan discarded ordinary dated evidence: %+v limited=%t %v", evidence, limited, err)
	}
}

func TestMergeMeetingIntervalHitsReservesRoomAndDisclosesDroppedResults(t *testing.T) {
	page := search.ExactPage{Hits: []search.IndexHit{{SourceID: "a"}, {SourceID: "b"}, {SourceID: "c"}, {SourceID: "d"}}}
	crossing := search.ExactPage{Hits: []search.IndexHit{{SourceID: "a"}, {SourceID: "e"}, {SourceID: "f"}, {SourceID: "g"}}}
	got := mergeMeetingIntervalHits(page, crossing, 4)
	if len(got.Hits) != 4 || got.Hits[0].SourceID != "a" || got.Hits[1].SourceID != "b" || got.Hits[2].SourceID != "e" || got.Hits[3].SourceID != "f" || !got.HasMore || !got.CoverageLimited {
		t.Fatalf("unexpected merged evidence: %+v", got)
	}
}
