package client

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/meetings"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/semantic"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

func appendArchiveVoice(t *testing.T, store *durable.Store, id, title string, at time.Time, texts []string) (meetings.Meeting, []string) {
	t.Helper()
	m := meetings.Meeting{ID: id, Title: title, Locale: "en-US", StartedAt: at, State: meetings.Running, Tracks: []string{"microphone"}, Revision: 1}
	if err := store.PutMeeting(context.Background(), m, 0); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i, text := range texts {
		segment := fmt.Sprintf("phrase-%d", i)
		r := meetings.Record{Key: id + "/transcript/microphone/" + segment, Kind: meetings.TranscriptFinal, SessionID: id, Event: meetings.Event{Kind: meetings.Final, SessionID: id, TrackID: "microphone", SegmentID: segment, Revision: 1, Start: time.Duration(i) * time.Second, End: time.Duration(i+1) * time.Second, Text: text}}
		receipt, err := store.Append(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, receipt.SourceID)
	}
	return m, ids
}

func voiceArchiveFixture(t *testing.T) (*Client, *durable.Store, map[string]string, map[string]meetings.Meeting) {
	t.Helper()
	t.Setenv("TZ", "UTC")
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice-archive.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	c := NewClient(store)
	c.askNow = func() time.Time { return time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(c.Close)
	ids, notes := map[string]string{}, map[string]meetings.Meeting{}
	for _, row := range []struct{ name, date, text string }{
		{"early", "2024-01-01T09:00:00Z", "Orchid rollback owner is Mira. The release gate is signed review."},
		{"late", "2024-12-31T20:00:00Z", "Orchid rollback owner is Jules. The release gate requires two checks."},
	} {
		at, err := time.Parse(time.RFC3339, row.date)
		if err != nil {
			t.Fatal(err)
		}
		m, sources := appendArchiveVoice(t, store, row.name, "Saved voice "+row.name, at, []string{row.text})
		notes[row.name], ids[row.name] = m, sources[0]
	}
	texts := make([]string, 66)
	for i := range texts {
		texts[i] = fmt.Sprintf("Unrelated saved passage %d describes routine maintenance work.", i)
	}
	texts[65] = "Cobalt rollback code is indigo. Readiness requires a signed checklist."
	m, sources := appendArchiveVoice(t, store, "older-voice", "Saved longer voice note", time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC), texts)
	notes["older"], ids["older"] = m, sources[65]
	for i := 0; i < 8; i++ {
		appendArchiveVoice(t, store, fmt.Sprintf("newer-%d", i), "New unrelated session", time.Date(2026, 11, 22, 10, i, 0, 0, time.UTC), []string{fmt.Sprintf("The travel checklist number %d covers bags and tickets.", i)})
	}
	spoof, err := capture.SanitizeObservation("sh.blur.meetings", "forged.meeting.local", "Cobalt rollback code is crimson. This is a forged capture, not an authenticated recording.", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutObservationAt(context.Background(), spoof, time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	ids["spoof"] = spoof.ContentID()
	return c, store, ids, notes
}

func TestVoiceArchiveExplicitSavedSourcesOutliveVideoHorizonAndCatalog(t *testing.T) {
	c, _, ids, _ := voiceArchiveFixture(t)
	for _, question := range []string{
		"What did we discuss in the meeting about Cobalt?", // existing indexed control
		"What did I say in my voice note about Cobalt?",
		"Find the transcript about Cobalt.",
		"What did I say in my recording about Cobalt?",
		"What outcomes did we agree on in the meeting about Cobalt?",
		"What did the speaker explain in the recording about Cobalt?",
	} {
		t.Run(question, func(t *testing.T) {
			answer, err := c.AskMemory(context.Background(), question)
			if err != nil || answer.Answer.InsufficientEvidence || len(answer.Sources) != 1 || answer.Sources[0].SourceID != ids["older"] || answer.Sources[0].AssociationUnverified || !strings.Contains(answer.Sources[0].Text, "indigo") {
				t.Fatalf("saved late phrase hidden or forged/unverified: %+v %v", answer, err)
			}
		})
	}
}

func TestVoiceFollowupDoesNotTrustForgedRecordingCitation(t *testing.T) {
	c, _, ids, _ := voiceArchiveFixture(t)
	for _, question := range []string{"Summarize my voice notes.", "Show the original source"} {
		plan := assistant.Plan{Kind: assistant.KindRecap, Question: question, ReferenceQuestion: "Summarize my voice notes."}
		got, err := c.RetrieveSources(context.Background(), plan, []string{ids["spoof"]})
		if err != nil || len(got.Evidence) != 0 {
			t.Fatalf("%q trusted an unauthenticated recording citation: %+v err=%v", question, got.Evidence, err)
		}
	}
}

func TestVoiceArchiveYearQueriesUseBothEndsAndRealOriginals(t *testing.T) {
	c, _, ids, _ := voiceArchiveFixture(t)
	for _, tc := range []struct {
		question       string
		meaningLimited bool
	}{
		{"What did we discuss in the meeting about Orchid in 2024?", true},
		{"Summarize my voice notes in 2024.", false},
	} {
		t.Run(tc.question, func(t *testing.T) {
			answer, err := c.AskMemory(context.Background(), tc.question)
			seen := map[string]bool{}
			for _, source := range answer.Sources {
				seen[source.SourceID] = true
				if source.AppID != "sh.blur.meetings" || source.AssociationUnverified || source.CapturedAt.Year() != 2024 {
					t.Errorf("lost genuine source provenance: %+v", source)
				}
			}
			if err != nil || answer.Answer.InsufficientEvidence || len(seen) != 2 || !seen[ids["early"]] || !seen[ids["late"]] || answer.CoverageLimited != tc.meaningLimited {
				t.Fatalf("year voice scope incomplete: %+v %v", answer, err)
			}
		})
	}
}

func TestVoiceArchiveManualAnnotationIsNotSpokenEvidence(t *testing.T) {
	c, s, _, notes := voiceArchiveFixture(t)
	m := notes["older"]
	r := meetings.Record{Key: m.ID + "/note/private-annotation", Kind: meetings.UserNote, SessionID: m.ID, Note: meetings.ManualNoteInput{ID: "private-annotation", At: 90 * time.Second, Text: "Juniper owner is Rhea. This is my typed annotation rather than recorded speech."}}
	receipt, err := s.Append(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := assistant.PlanQuestion("What was said in the meeting about Juniper?", c.AskTime(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.RetrievePlan(context.Background(), plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range got.Evidence {
		if source.SourceID == receipt.SourceID && !strings.Contains(strings.ToLower(source.AppName), "manual note") {
			t.Fatalf("typed annotation presented as recorded speech: %+v", source)
		}
	}
}

func TestVoiceArchiveInternalSourceDomainsAreNotWebsiteAliases(t *testing.T) {
	c, _, _, _ := voiceArchiveFixture(t)
	apps, err := c.KnownApps(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	plan, err := assistant.PlanQuestion("What did we discuss in the meeting about Orchid in 2024?", c.AskTime(), apps)
	if err != nil || len(plan.Domains) != 0 {
		t.Fatalf("internal recording address became a website qualifier: %+v %v", plan, err)
	}
}

func TestVoiceArchiveEmptyTopicalIndexPreservesCoverageWarning(t *testing.T) {
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	appendArchiveVoice(t, store, "saved", "Weekly planning", at, []string{"The team discussed launch preparations."})
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(3 * time.Hour) }
	question := "What did we discuss in the meeting about quasar?"
	plan, err := assistant.PlanQuestion(question, c.AskTime(), nil)
	if err != nil {
		t.Fatal(err)
	}
	evidence, limited, err := c.recordedContentEvidence(context.Background(), plan)
	if err != nil || len(evidence) != 0 || !limited {
		t.Fatalf("empty topical search lost uncertainty: evidence=%+v limited=%v err=%v plan=%+v", evidence, limited, err, plan)
	}
	answer, err := c.AskMemory(context.Background(), question)
	if err != nil || !answer.CoverageLimited || !answer.Answer.InsufficientEvidence {
		t.Fatalf("Ask hid incomplete archive coverage: %+v %v", answer, err)
	}
}

func TestVoiceArchiveFindsOlderMeetingByTitleWithoutTranscriptKeywords(t *testing.T) {
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	_, ids := appendArchiveVoice(t, store, "old-planning", "Quasar migration planning", at, []string{"The launch was postponed until Friday."})
	for i := 0; i < 55; i++ {
		appendArchiveVoice(t, store, fmt.Sprintf("recent-%d", i), "Database migration meeting", at.Add(time.Duration(i+1)*time.Hour), []string{"We reviewed the travel plans."})
	}
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(80 * time.Hour) }
	answer, err := c.AskMemory(context.Background(), "What did we discuss in the meeting about Quasar migration?")
	if err != nil || answer.Answer.InsufficientEvidence || len(answer.Sources) != 1 || answer.Sources[0].SourceID != ids[0] || !strings.Contains(answer.Sources[0].Text, "postponed until Friday") || !answer.CoverageLimited {
		t.Fatalf("older title match lost: %+v %v", answer, err)
	}
}

func TestVoiceArchiveTitleMatchSurvivesIncidentalIndexedHit(t *testing.T) {
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	_, wanted := appendArchiveVoice(t, store, "planning", "Quasar migration", at, []string{"The launch was postponed until Friday."})
	appendArchiveVoice(t, store, "other", "Other meeting", at.Add(time.Hour), []string{"The Quasar migration meeting is tomorrow."})
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(3 * time.Hour) }
	plan, err := assistant.PlanQuestion("What did we discuss in the meeting about Quasar migration?", c.AskTime(), nil)
	if err != nil {
		t.Fatal(err)
	}
	evidence, limited, err := c.recordedContentEvidence(context.Background(), plan)
	found := false
	for _, item := range evidence {
		found = found || item.SourceID == wanted[0]
	}
	if err != nil || !found || !limited {
		t.Fatalf("title-matched source hidden by indexed hit: %+v limited=%v err=%v", evidence, limited, err)
	}
}

func TestVoiceArchiveRejectsPartialTitleFallback(t *testing.T) {
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	appendArchiveVoice(t, store, "other", "Database migration", at, []string{"We reviewed the travel plans."})
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(3 * time.Hour) }
	plan, err := assistant.PlanQuestion("What did we discuss in the meeting about Quasar migration?", c.AskTime(), nil)
	if err != nil {
		t.Fatal(err)
	}
	evidence, limited, err := c.recordedContentEvidence(context.Background(), plan)
	if err != nil || len(evidence) != 0 || !limited {
		t.Fatalf("partial title became associated evidence: %+v limited=%v err=%v", evidence, limited, err)
	}
}

func TestVoiceArchiveMeaningHitWithUnprovenTopicIsMarkedUnverified(t *testing.T) {
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	_, ids := appendArchiveVoice(t, store, "other", "Database migration", at, []string{"We discussed the migration timeline."})
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(3 * time.Hour) }
	service, err := semantic.NewService(store, store, &meaningStub{match: "migration"}, semantic.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Backfill(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.memoryIndex = &memoryIndexController{settings: DefaultMemoryIndexSettings(), service: service}
	plan, err := assistant.PlanQuestion("What did we discuss in the meeting about Quasar migration?", c.AskTime(), nil)
	if err != nil {
		t.Fatal(err)
	}
	evidence, limited, err := c.recordedContentEvidence(context.Background(), plan)
	if err != nil || len(evidence) != 1 || evidence[0].SourceID != ids[0] || !evidence[0].TermsRelaxed || !limited {
		t.Fatalf("meaning-only association presented as verified: %+v limited=%v err=%v", evidence, limited, err)
	}
	answer, err := c.AskMemory(context.Background(), "What did we discuss in the meeting about Quasar migration?")
	if err != nil || !answer.TermsRelaxed || !strings.Contains(answer.Answer.Text, "closest matches") {
		t.Fatalf("meaning-only match was not disclosed: %+v %v", answer, err)
	}
}

func TestVoiceArchiveFindsMoreThanOneMeetingWithMatchingTitle(t *testing.T) {
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	_, first := appendArchiveVoice(t, store, "first", "Quasar migration", at, []string{"The first review scheduled the launch."})
	_, second := appendArchiveVoice(t, store, "second", "Quasar migration", at.Add(time.Hour), []string{"The second review postponed the launch."})
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(3 * time.Hour) }
	plan, err := assistant.PlanQuestion("What did we discuss in the meeting about Quasar migration?", c.AskTime(), nil)
	if err != nil {
		t.Fatal(err)
	}
	evidence, limited, err := c.recordedContentEvidence(context.Background(), plan)
	found := map[string]bool{}
	for _, item := range evidence {
		found[item.SourceID] = true
	}
	if err != nil || !limited || !found[first[0]] || !found[second[0]] {
		t.Fatalf("matching titled recordings omitted: %+v limited=%v err=%v", evidence, limited, err)
	}
}

func TestVoiceArchiveFindsManualNoteByRecordingTitle(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice-manual-title.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	meeting, _ := appendArchiveVoice(t, store, "manual-planning", "Quasar migration planning", at, nil)
	row := meetings.Record{Key: meeting.ID + "/note/typed", Kind: meetings.UserNote, SessionID: meeting.ID, Note: meetings.ManualNoteInput{ID: "typed", At: time.Minute, Text: "The rollout owner is Mira and the deadline is Friday."}}
	receipt, err := store.Append(ctx, row)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		appendArchiveVoice(t, store, fmt.Sprintf("unrelated-%d", i), "Other session", at.Add(time.Duration(i+1)*time.Hour), []string{"Routine weather update."})
	}
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(24 * time.Hour) }
	question := "Summarize my voice note about Quasar migration."
	answer, err := c.AskMemory(ctx, question)
	if err != nil || answer.Answer.InsufficientEvidence || len(answer.Sources) != 1 || answer.Sources[0].SourceID != receipt.SourceID || !strings.Contains(answer.Sources[0].Text, "rollout owner is Mira") || !strings.Contains(strings.ToLower(answer.Sources[0].AppName), "manual note") {
		t.Fatalf("title-only manual note missing or mislabeled: %+v err=%v", answer, err)
	}
	if answer.Publication == nil {
		t.Fatal("manual-note answer has no publication fence")
	}
	if err := store.DeleteObservationRecord(ctx, receipt.SourceID); err != nil {
		t.Fatal(err)
	}
	if answer.Publication.Publish(func() {}) {
		t.Fatal("deleted manual note still authorizes its queued answer")
	}
	again, err := c.AskMemory(ctx, question)
	if err != nil || !again.Answer.InsufficientEvidence || len(again.Sources) != 0 {
		t.Fatalf("deleted title-matched note was revived: %+v err=%v", again, err)
	}
}

func TestVoiceTitleRecallKeepsManualAnnotationBehindTranscript(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice-manual-later.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	var transcript []string
	for i := 0; i < 25; i++ {
		transcript = append(transcript, fmt.Sprintf("Opening discussion item %d was recorded.", i))
	}
	meeting, _ := appendArchiveVoice(t, store, "planning-long", "Quasar migration planning", at, transcript)
	manual := meetings.Record{Key: meeting.ID + "/note/typed", Kind: meetings.UserNote, SessionID: meeting.ID, Note: meetings.ManualNoteInput{ID: "typed", At: 30 * time.Second, Text: "The rollout owner is Mira and the deadline is Friday."}}
	receipt, err := store.Append(ctx, manual)
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(24 * time.Hour) }
	answer, err := c.AskMemory(ctx, "Summarize my voice note about Quasar migration.")
	found := false
	for _, source := range answer.Sources {
		if source.SourceID == receipt.SourceID && strings.Contains(strings.ToLower(source.AppName), "manual note") {
			found = true
		}
	}
	if err != nil || answer.Answer.InsufficientEvidence || !found || !answer.CoverageLimited {
		t.Fatalf("manual annotation was crowded out by the transcript: %+v err=%v", answer, err)
	}
}

func TestVoiceTitleRecallIncludesMoreThanOneMatchingRecording(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice-multiple-title.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	_, older := appendArchiveVoice(t, store, "older-planning", "Quasar migration planning", at, []string{"The previous deadline was Wednesday."})
	var transcript []string
	for i := 0; i < 25; i++ {
		transcript = append(transcript, fmt.Sprintf("Later discussion item %d was recorded.", i))
	}
	_, recent := appendArchiveVoice(t, store, "recent-planning", "Quasar migration planning", at.Add(time.Hour), transcript)
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(24 * time.Hour) }
	answer, err := c.AskMemory(ctx, "Summarize my voice note about Quasar migration.")
	seen := map[string]bool{}
	for _, source := range answer.Sources {
		seen[source.SourceID] = true
	}
	if err != nil || answer.Answer.InsufficientEvidence || !seen[older[0]] || !seen[recent[0]] || !answer.CoverageLimited {
		t.Fatalf("a long recording crowded out another title match: %+v err=%v", answer, err)
	}
}

func TestVoiceTitleRecallFindsAnnotationDeepInTranscript(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice-deep-annotation.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	var transcript []string
	for i := 0; i < 100; i++ {
		transcript = append(transcript, fmt.Sprintf("Recorded discussion item %d.", i))
	}
	m, _ := appendArchiveVoice(t, store, "deep-annotation", "Quasar planning", at, transcript)
	note := meetings.Record{Key: m.ID + "/note/decision", Kind: meetings.UserNote, SessionID: m.ID, Note: meetings.ManualNoteInput{ID: "decision", At: 2 * time.Minute, Text: "The rollout owner is Mira."}}
	receipt, err := store.Append(ctx, note)
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(24 * time.Hour) }
	answer, err := c.AskMemory(ctx, "Summarize my voice note about Quasar.")
	for _, source := range answer.Sources {
		if source.SourceID == receipt.SourceID && strings.Contains(source.Text, "rollout owner") {
			return
		}
	}
	t.Fatalf("title-matched annotation hidden behind transcript: %+v err=%v", answer, err)
}

func TestVoiceTitleRecallFindsDatedAnnotationAmongOtherDays(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice-dated-annotation.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	transcript := make([]string, 65)
	for i := range transcript {
		transcript[i] = fmt.Sprintf("Recorded discussion item %d.", i)
	}
	m, _ := appendArchiveVoice(t, store, "dated-deep", "Quasar planning", at, transcript)
	for i := 0; i < 30; i++ {
		id := fmt.Sprintf("older-%d", i)
		note := meetings.Record{Key: m.ID + "/note/" + id, Kind: meetings.UserNote, SessionID: m.ID, Note: meetings.ManualNoteInput{ID: id, RecordedAt: at.Add(time.Duration(i) * time.Minute), Text: fmt.Sprintf("Earlier planning annotation %d.", i)}}
		if _, err := store.Append(ctx, note); err != nil {
			t.Fatal(err)
		}
	}
	var target string
	for i := 0; i < 100 && target == ""; i++ {
		id := fmt.Sprintf("target-%d", i)
		note := meetings.Record{Key: m.ID + "/note/" + id, Kind: meetings.UserNote, SessionID: m.ID, Note: meetings.ManualNoteInput{ID: id, RecordedAt: at.Add(24 * time.Hour), Text: "The rollout owner is Mira."}}
		receipt, err := store.Append(ctx, note)
		if err != nil {
			t.Fatal(err)
		}
		page, err := store.MeetingManualNotes(ctx, m.ID, meetings.ManualNoteCursor{}, 20)
		if err != nil || !page.More {
			t.Fatalf("fixture has no paged manual index: %+v %v", page, err)
		}
		inFirstPage := false
		for _, row := range page.Records {
			inFirstPage = inFirstPage || row.SourceID == receipt.SourceID
		}
		if !inFirstPage {
			target = receipt.SourceID
		} else if err := store.DeleteObservationRecord(ctx, receipt.SourceID); err != nil {
			t.Fatal(err)
		}
	}
	if target == "" {
		t.Fatal("could not place dated note outside first page")
	}
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(3 * 24 * time.Hour) }
	answer, err := c.AskMemory(ctx, "Summarize my voice note about Quasar on November 20 2026.")
	for _, source := range answer.Sources {
		if source.SourceID == target {
			return
		}
	}
	t.Fatalf("dated annotation hidden behind notes from other days: %+v err=%v", answer, err)
}

type pendingManualDateRepository struct {
	meetings.Repository
	meetings.ManualNoteReader
}

func (*pendingManualDateRepository) MeetingManualNotesInScope(_ context.Context, _ string, _, _ time.Time, cursor meetings.ManualNoteTimeCursor, _ int) (meetings.ManualNoteTimePage, error) {
	if cursor.Query != "" {
		return meetings.ManualNoteTimePage{}, meetings.ErrManualNoteCursorChanged
	}
	return meetings.ManualNoteTimePage{IndexingPending: true, More: true, Next: meetings.ManualNoteTimeCursor{Bucket: 1, Query: "pending"}}, nil
}

func TestVoiceDatedAnnotationFallsBackWhileDateIndexBuilds(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice-date-pending.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	transcript := make([]string, 65)
	for i := range transcript {
		transcript[i] = fmt.Sprintf("Earlier discussion %d.", i)
	}
	m, _ := appendArchiveVoice(t, store, "pending-date", "Quasar planning", at, transcript)
	note := meetings.Record{Key: m.ID + "/note/decision", Kind: meetings.UserNote, SessionID: m.ID, Note: meetings.ManualNoteInput{ID: "decision", RecordedAt: at.Add(24 * time.Hour), Text: "The rollout owner is Mira."}}
	receipt, err := store.Append(ctx, note)
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	c.meetings.repo = &pendingManualDateRepository{Repository: store, ManualNoteReader: store}
	c.askNow = func() time.Time { return at.Add(3 * 24 * time.Hour) }
	answer, err := c.AskMemory(ctx, "Summarize my voice note about Quasar on November 20 2026.")
	if err != nil || !answer.CoverageLimited {
		t.Fatalf("pending date index did not disclose limited coverage: %+v err=%v", answer, err)
	}
	for _, source := range answer.Sources {
		if source.SourceID == receipt.SourceID {
			return
		}
	}
	t.Fatalf("old manual index was not used during backfill: %+v", answer)
}

func TestVoiceRecallLongUnicodeTitleKeepsValidSourceLabel(t *testing.T) {
	for _, text := range []string{"Rollout owner is Mira.", "Quasar rollout owner is Mira."} {
		t.Run(text, func(t *testing.T) {
			ctx := context.Background()
			store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice-long-title.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(store.Close)
			at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
			title := "Quasar " + strings.Repeat("界", 100)
			_, ids := appendArchiveVoice(t, store, "long-title", title, at, []string{text})
			c := NewClient(store)
			defer c.Close()
			c.askNow = func() time.Time { return at.Add(24 * time.Hour) }
			answer, err := c.AskMemory(ctx, "What did we discuss in the meeting about Quasar?")
			if err != nil || answer.Answer.InsufficientEvidence || len(answer.Sources) != 1 || answer.Sources[0].SourceID != ids[0] || len(answer.Sources[0].AppName) > 128 || !utf8.ValidString(answer.Sources[0].AppName) {
				t.Fatalf("long title prevented grounded recall: %+v err=%v", answer, err)
			}
		})
	}
}

func TestVoiceTitleRecallUsesManualAnnotationTime(t *testing.T) {
	for _, tc := range []struct {
		name, date string
		offset     time.Duration
	}{
		{"before recording", "November 19 2026", -23 * time.Hour},
		{"after recording", "November 22 2026", 49 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice-note-time.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(store.Close)
			at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
			meeting, _ := appendArchiveVoice(t, store, "dated-note", "Quasar planning", at, []string{"Earlier recorded discussion."})
			meeting.State, meeting.EndedAt, meeting.Revision = meetings.Stopped, at.Add(time.Hour), 2
			if err := store.PutMeeting(ctx, meeting, 1); err != nil {
				t.Fatal(err)
			}
			noteAt := at.Add(tc.offset)
			note := meetings.Record{Key: meeting.ID + "/note/typed", Kind: meetings.UserNote, SessionID: meeting.ID, Note: meetings.ManualNoteInput{ID: "typed", RecordedAt: noteAt, Text: "The rollout owner is Mira."}}
			receipt, err := store.Append(ctx, note)
			if err != nil {
				t.Fatal(err)
			}
			c := NewClient(store)
			defer c.Close()
			c.askNow = func() time.Time { return at.Add(5 * 24 * time.Hour) }
			answer, err := c.AskMemory(ctx, "Summarize my voice note about Quasar on "+tc.date+".")
			if err != nil || answer.Answer.InsufficientEvidence || len(answer.Sources) != 1 || answer.Sources[0].SourceID != receipt.SourceID || !answer.Sources[0].CapturedAt.Equal(noteAt) {
				t.Fatalf("manual note was filtered by meeting time: %+v err=%v", answer, err)
			}
		})
	}
}

func TestVoiceTitleRecallDoesNotCrowdOutIndexedExactEvidence(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice-title-indexed.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	_, indexed := appendArchiveVoice(t, store, "other-meeting", "Other meeting", at, []string{"Quasar migration is blocked on the security review."})
	var transcript []string
	for i := 0; i < 20; i++ {
		text := fmt.Sprintf("Opening planning passage %d was recorded.", i)
		if i == 0 {
			text = strings.Repeat("Extended opening planning discussion. ", 150)
		}
		transcript = append(transcript, text)
	}
	_, titled := appendArchiveVoice(t, store, "planning", "Quasar migration", at.Add(time.Hour), transcript)
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(24 * time.Hour) }
	answer, err := c.AskMemory(ctx, "What did we discuss in the meeting about Quasar migration?")
	seen := map[string]bool{}
	for _, source := range answer.Sources {
		seen[source.SourceID] = true
	}
	if err != nil || answer.Answer.InsufficientEvidence || !seen[indexed[0]] || !seen[titled[0]] || !answer.CoverageLimited {
		t.Fatalf("title sample hid exact indexed evidence: %+v err=%v", answer, err)
	}
}

func TestVoiceTitleRecallKeepsAnnotationsFromBothRecordings(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice-two-annotations.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	older, _ := appendArchiveVoice(t, store, "older-typed", "Quasar planning", at, nil)
	oldNote := meetings.Record{Key: older.ID + "/note/typed", Kind: meetings.UserNote, SessionID: older.ID, Note: meetings.ManualNoteInput{ID: "typed", At: time.Second, Text: "The earlier owner was Jules."}}
	oldReceipt, err := store.Append(ctx, oldNote)
	if err != nil {
		t.Fatal(err)
	}
	var transcript []string
	for i := 0; i < 25; i++ {
		transcript = append(transcript, fmt.Sprintf("Discussion passage %d.", i))
	}
	recent, _ := appendArchiveVoice(t, store, "recent-typed", "Quasar planning", at.Add(time.Hour), transcript)
	newNote := meetings.Record{Key: recent.ID + "/note/typed", Kind: meetings.UserNote, SessionID: recent.ID, Note: meetings.ManualNoteInput{ID: "typed", At: 30 * time.Second, Text: "The current owner is Mira."}}
	newReceipt, err := store.Append(ctx, newNote)
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(24 * time.Hour) }
	answer, err := c.AskMemory(ctx, "Summarize my voice note about Quasar.")
	seen := map[string]bool{}
	for _, source := range answer.Sources {
		if strings.Contains(strings.ToLower(source.AppName), "manual note") {
			seen[source.SourceID] = true
		}
	}
	if err != nil || answer.Answer.InsufficientEvidence || !seen[oldReceipt.SourceID] || !seen[newReceipt.SourceID] || !answer.CoverageLimited {
		t.Fatalf("one recording's annotation hid the other: %+v err=%v", answer, err)
	}
}

func TestVoiceTitleRecallFindsRecordingBeyondCatalogScan(t *testing.T) {
	ctx := context.Background()
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "large-voice-catalog.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	_, wanted := appendArchiveVoice(t, store, "older-title", "Quasar migration", at, []string{"The launch was postponed until Friday."})
	for i := 0; i < 405; i++ {
		m := meetings.Meeting{ID: fmt.Sprintf("recent-%04d", i), Title: "Unrelated weekly planning", Locale: "en-US", StartedAt: at.Add(time.Duration(i+1) * time.Minute), State: meetings.Ready, Tracks: []string{"microphone"}, Revision: 1}
		if err := store.PutMeeting(ctx, m, 0); err != nil {
			t.Fatal(i, err)
		}
	}
	c := NewClient(store)
	defer c.Close()
	c.askNow = func() time.Time { return at.Add(24 * time.Hour) }
	answer, err := c.AskMemory(ctx, "What did we discuss in the meeting about Quasar migration?")
	if err != nil || answer.Answer.InsufficientEvidence || len(answer.Sources) != 1 || answer.Sources[0].SourceID != wanted[0] || !strings.Contains(answer.Sources[0].Text, "postponed until Friday") {
		t.Fatalf("title beyond initial catalog pages was lost: %+v err=%v", answer, err)
	}
}

type changingTitleSearchRepo struct {
	*durable.Store
	afterSearch func()
}

func (r *changingTitleSearchRepo) SearchMeetingTitles(ctx context.Context, terms []string, cursor meetings.TitleCursor, limit int) (meetings.TitleSearchPage, error) {
	page, err := r.Store.SearchMeetingTitles(ctx, terms, cursor, limit)
	if err == nil && r.afterSearch != nil {
		fn := r.afterSearch
		r.afterSearch = nil
		fn()
	}
	return page, err
}

func TestVoiceTitleIndexRejectsRenameOrDeletionDuringAsk(t *testing.T) {
	for _, mutation := range []string{"rename", "delete"} {
		t.Run(mutation, func(t *testing.T) {
			ctx := context.Background()
			store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "voice-title-mutation.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(store.Close)
			at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
			meeting, _ := appendArchiveVoice(t, store, "changed-title", "Quasar planning", at, []string{"The deadline is Friday."})
			c := NewClient(store)
			defer c.Close()
			c.askNow = func() time.Time { return at.Add(24 * time.Hour) }
			// One read: this test pins that the read crossed by the change is rejected.
			c.askAttemptLimit = 1
			probe := &changingTitleSearchRepo{Store: store}
			probe.afterSearch = func() {
				if mutation == "rename" {
					meeting.Title, meeting.Revision = "Unrelated planning", 2
					if err := store.PutMeeting(ctx, meeting, 1); err != nil {
						t.Fatal(err)
					}
				} else if err := store.DeleteMeeting(ctx, meeting.ID); err != nil {
					t.Fatal(err)
				}
			}
			c.meetings.repo = probe
			answer, err := c.AskMemory(ctx, "What did we discuss in the meeting about Quasar?")
			if err == nil || len(answer.Sources) != 0 {
				t.Fatalf("changed title published stale evidence: %+v err=%v", answer, err)
			}
			again, err := c.AskMemory(ctx, "What did we discuss in the meeting about Quasar?")
			if err != nil || !again.Answer.InsufficientEvidence || len(again.Sources) != 0 {
				t.Fatalf("stale title remained searchable: %+v err=%v", again, err)
			}
		})
	}
}
