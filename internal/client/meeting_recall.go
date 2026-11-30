package client

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/meetings"
	"github.com/hazcod/blur/internal/search"
	"github.com/hazcod/blur/internal/semantic"
)

const voiceRecallHorizon = 2 * time.Hour

// A transcript may span a scope boundary. Preserve its original interval and
// qualify its words whenever the saved segment lacks finer timing.
func qualifyMeetingEvidenceInScope(item *assistant.Evidence, kind meetings.RecordKind, start, end time.Time) bool {
	if item == nil || item.CapturedAt.IsZero() {
		return false
	}
	inScope := func(at time.Time) bool {
		return (start.IsZero() || !at.Before(start)) && (end.IsZero() || at.Before(end))
	}
	if kind != meetings.TranscriptFinal {
		return inScope(item.CapturedAt)
	}
	begin, finish := item.CapturedAt, item.EndAt
	if finish.IsZero() || finish.Before(begin) {
		return false
	}
	beginIn, finishIn := inScope(begin), inScope(finish)
	overlaps := (end.IsZero() || begin.Before(end)) && (start.IsZero() || finish.After(start))
	if !beginIn && !finishIn && !overlaps {
		return false
	}
	item.TimeScopeUncertain = (!start.IsZero() && begin.Before(start) && !finish.Before(start)) || (!end.IsZero() && begin.Before(end) && !finish.Before(end))
	item.CoverageLimited = item.CoverageLimited || item.TimeScopeUncertain
	if finishIn {
		// Preserve the existing indexed finalization-time convention when it
		// is in scope; the uncertainty flag prevents assigning all words to it.
		item.CapturedAt, item.EndAt = finish, time.Time{}
	}
	return true
}

func recordedAnswerNeedsPublication(result assistant.Result) bool {
	plan := result.Plan
	if asksRecordedContent(plan) {
		return true
	}
	if plan.ReferenceQuestion != "" {
		plan.Question = plan.ReferenceQuestion
		if asksRecordedContent(plan) {
			return true
		}
	}
	for _, source := range result.Sources {
		if source.AppID == "sh.blur.meetings" {
			return true
		}
	}
	return false
}

func (c *Client) recordedAnswerVoiceOnly(ctx context.Context, result assistant.Result) (bool, error) {
	reader, ok := c.data.(meetingSourceReader)
	kinds, knowsKind := c.data.(meetingRecordKindReader)
	if !ok || !knowsKind {
		return false, nil
	}
	for _, source := range result.Sources {
		if source.AppID != "sh.blur.meetings" || !strings.HasSuffix(source.Domain, ".meeting.local") {
			return false, nil
		}
		meeting, found, err := reader.MeetingForSource(ctx, source.SourceID)
		if err != nil {
			return false, err
		}
		if !found || meeting.Validate() != nil {
			return false, nil
		}
		kind, live, err := kinds.MeetingRecordKindForSource(ctx, source.SourceID)
		if err != nil {
			return false, err
		}
		if !live || kind != meetings.TranscriptFinal && kind != meetings.UserNote {
			return false, nil
		}
	}
	return true, nil
}

func recordedSessionWord(word string) bool {
	switch word {
	case "meeting", "meetings", "call", "calls", "standup", "sync", "session", "sessions",
		"interview", "interviews", "webinar", "webinars", "lecture", "lectures", "conference", "conferences", "podcast", "podcasts", "keynote", "keynotes",
		"vergadering", "vergaderingen", "overleg", "overleggen", "bijeenkomst", "bijeenkomsten":
		return true
	default:
		return false
	}
}

func voiceRecallTopics(plan assistant.Plan) map[string]bool {
	topics := make(map[string]bool)
	// The imperative in “give me a recap” describes the requested response,
	// not the meeting topic. Preserve the word if it also occurs later, where
	// it may name the subject of the conversation.
	questionWords := strings.FieldsFunc(strings.ToLower(plan.Question), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !search.IsCombiningAccent(r) })
	requestGive := len(questionWords) > 0 && questionWords[0] == "give"
	for i, word := range questionWords {
		if i > 0 && word == "give" {
			requestGive = false
			break
		}
	}
	for _, term := range plan.Terms {
		if term == "give" && requestGive {
			continue
		}
		switch term {
		case "video", "videos", "youtube", "recording", "recordings", "transcript", "transcripts", "voice", "note", "notes",
			"spraaknotitie", "spraaknotities", "voicenotitie", "voicenotities", "opname", "opnames",
			"besproken", "bespreken", "gezegd", "zei", "afgesproken", "besloten", "overlegd", "samenvatting", "samenvatten", "actiepunten", "besluiten",
			"discuss", "discussed", "discussing", "talk", "talked", "talking", "say", "said", "saying", "content", "about",
			"recap", "recapped", "recapping", "action", "item", "items", "key", "point", "points", "takeaway", "takeaways", "outcome", "outcomes",
			"commitment", "commitments", "promise", "promises", "promised", "settle", "settled", "assigned", "assignment", "assignments", "owner", "owners",
			"agree", "agreed", "decide", "decided", "decision", "decisions", "cover", "covered", "explain", "explained", "speaker", "presenter",
			"watch", "watched", "watching", "listen", "listened", "listening":
			continue
		}
		if recordedSessionWord(term) {
			continue
		}
		topics[term] = true
	}
	return topics
}

func voiceRecallTopicMatch(text string, topics map[string]bool) bool {
	if len(topics) == 0 {
		return true
	}
	// Plan terms are in the index's folded space, so fold each word of the
	// meeting text the same way ("Réunion" matches "reunion"). Combining marks
	// stay inside a word so decomposed text folds like composed text.
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !search.IsCombiningAccent(r) }) {
		if topics[search.FoldWord(word)] {
			return true
		}
	}
	return false
}

// A title is evidence for a named topic only when it covers every topic
// term; one shared word can belong to an unrelated recording.
func voiceRecallTitleMatch(title string, topics map[string]bool) bool {
	if len(topics) == 0 {
		return false
	}
	words := make(map[string]bool)
	for _, word := range meetings.TitleWords(title) {
		words[word] = true
	}
	for topic := range topics {
		if !words[topic] {
			return false
		}
	}
	return true
}

func asksRecordedContent(plan assistant.Plan) bool {
	if plan.Kind != assistant.KindLookup && plan.Kind != assistant.KindRecap && !(plan.Kind == assistant.KindCapture && savedVoiceNoteReference(plan.Question)) {
		return false
	}
	media, content := false, false
	for _, word := range strings.Fields(strings.ToLower(plan.Question)) {
		word = strings.Trim(word, "!?.,:;()[]{}\"'")
		if recordedSessionWord(word) {
			media = true
			continue
		}
		switch word {
		case "url", "link", "links", "file", "filename":
			return false
		case "video", "videos":
			media = true
		case "recording", "recordings", "transcript", "transcripts":
			media, content = true, true
		case "about", "said", "say", "saying", "content", "explained", "summary", "summarize", "summarise", "recap", "recapped", "recapping",
			"discuss", "discussed", "discussing", "talk", "talked", "talking", "covered", "agreed", "decide", "decided", "decisions", "mentioned", "happen", "happened",
			"action", "item", "items", "point", "points", "takeaway", "takeaways", "outcome", "outcomes", "commitment", "commitments", "promise", "promises", "promised", "settle", "settled", "assigned", "assignment", "assignments", "owner", "owners":
			content = true
		case "besproken", "bespreken", "gezegd", "zei", "afgesproken", "besloten", "overlegd", "samenvatting", "samenvatten", "actiepunten", "besluiten":
			content = true
		}
	}
	return media && content || savedVoiceNoteReference(plan.Question)
}

func asksAboutSavedRecording(plan assistant.Plan) bool {
	question := strings.ToLower(plan.Question)
	if savedVoiceNoteReference(question) {
		return true
	}
	for _, word := range strings.Fields(strings.ToLower(plan.Question)) {
		word = strings.Trim(word, "!?.,:;()[]{}\"'")
		if recordedSessionWord(word) || word == "recording" || word == "recordings" || word == "transcript" || word == "transcripts" {
			return true
		}
	}
	return false
}

func savedVoiceNoteReference(question string) bool {
	if strings.Contains(strings.ToLower(question), "voice note") {
		return true
	}
	for _, word := range strings.Fields(strings.ToLower(question)) {
		switch strings.Trim(word, "!?.,:;()[]{}\"'") {
		case "spraaknotitie", "spraaknotities", "voicenotitie", "voicenotities", "opname", "opnames":
			return true
		}
	}
	return false
}

// A website filter describes captured browser pages, not the provenance of
// separately recorded audio. Explicit saved-source requests use the archive;
// ambiguous video recall uses a bounded recent transcript page, with unverified
// website association. Browser chrome never becomes spoken content.
func (c *Client) recordedContentEvidence(ctx context.Context, plan assistant.Plan) ([]assistant.Evidence, bool, error) {
	if !asksRecordedContent(plan) || !c.CanUseMeetings() {
		return nil, false, nil
	}
	read, stable := c.beginVoicePublication()
	if !stable || read.fence == nil && plan.Scope.End.Sub(plan.Scope.Start) > searchWindowSpan {
		return nil, false, ErrMemoryChanging
	}
	evidence, limited, err := c.readRecordedContentEvidence(ctx, plan)
	if err != nil {
		return nil, false, err
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if !read.validateAskRead(ctx, c) {
		return nil, false, ErrMemoryChanging
	}
	return evidence, limited, nil
}

func (c *Client) readRecordedContentEvidence(ctx context.Context, plan assistant.Plan) ([]assistant.Evidence, bool, error) {
	start, end := plan.Scope.Start, plan.Scope.End
	now := c.askClock()
	// An explicit meeting reference identifies saved meeting content. The short
	// horizon is only a heuristic for associating a recording with nearby video
	// activity when the user asks about a video without naming a meeting.
	if start.IsZero() && !asksAboutSavedRecording(plan) {
		start = now.Add(-voiceRecallHorizon)
	}
	if end.IsZero() || end.After(now) {
		end = now.Add(time.Nanosecond)
	}
	if !end.After(start) {
		return nil, false, nil
	}
	topics := voiceRecallTopics(plan)
	indexedLimited := false
	if asksAboutSavedRecording(plan) && (len(topics) > 0 || !plan.Scope.IsZero()) {
		indexed, limited, err := c.indexedMeetingTopicEvidence(ctx, plan, topics, start, end)
		if err != nil {
			return nil, false, err
		}
		indexedLimited = limited
		if len(topics) > 0 && !plan.Literal {
			owners := make(map[string]string)
			titled, titleLimited, err := c.titledMeetingEvidence(ctx, plan, topics, start, end, owners)
			if err != nil {
				return nil, false, err
			}
			indexedLimited = indexedLimited || titleLimited
			if len(titled) > 0 {
				seen := make(map[string]bool, len(titled))
				for _, item := range titled {
					seen[item.SourceID] = true
				}
				replaced := 0
				for _, item := range indexed {
					if seen[item.SourceID] {
						continue
					}
					if len(titled) == assistant.MaxEvidenceItems {
						indexedLimited = true
						if item.TermsRelaxed || replaced == 3 {
							continue
						}
						counts := make(map[string]int)
						for _, selected := range titled {
							if owner := owners[selected.SourceID]; owner != "" {
								counts[owner]++
							}
						}
						// A strong indexed match deserves a slot, but do not
						// erase a recording's only sampled source or the typed
						// annotation retained by title selection.
						for i := len(titled) - 1; i >= 0; i-- {
							old := titled[i]
							if owner := owners[old.SourceID]; owner != "" && counts[owner] > 1 && !strings.HasPrefix(old.AppName, "Meeting manual note") {
								delete(seen, old.SourceID)
								titled[i] = item
								seen[item.SourceID] = true
								replaced++
								break
							}
						}
						continue
					}
					titled = append(titled, item)
					seen[item.SourceID] = true
				}
				return titled, indexedLimited, nil
			}
		}
		if len(indexed) > 0 {
			return indexed, indexedLimited, nil
		}
		// Falling back to recent sessions cannot establish what the indexed
		// archive search could not cover, even when its catalog page fits.
	}
	page, err := c.meetings.repo.ListMeetings(ctx, meetings.PageRequest{Limit: 6})
	if err != nil {
		return nil, false, err
	}
	if len(page.Meetings) > 6 {
		return nil, false, ErrInvalidRequest
	}
	for _, meeting := range page.Meetings {
		if meeting.Validate() != nil {
			return nil, false, ErrInvalidRequest
		}
	}
	anchor := func(m meetings.Meeting) time.Time {
		if !m.RecordingStartedAt.IsZero() {
			return m.RecordingStartedAt
		}
		return m.StartedAt
	}
	sort.SliceStable(page.Meetings, func(i, j int) bool { return anchor(page.Meetings[i]).After(anchor(page.Meetings[j])) })
	reads := 0
	for _, meeting := range page.Meetings {
		if !anchor(meeting).Before(end) || !meeting.EndedAt.IsZero() && meeting.EndedAt.Before(start) || meeting.RecordCount == 0 {
			continue
		}
		var evidence []assistant.Evidence
		matched := voiceRecallTopicMatch(meeting.Title, topics)
		if asksAboutSavedRecording(plan) && len(topics) > 0 {
			matched = voiceRecallTitleMatch(meeting.Title, topics)
		}
		after := uint64(0)
		for {
			if reads == 3 {
				if matched {
					return evidence, true, nil
				}
				return nil, true, nil
			}
			reads++
			rows, err := c.meetings.repo.MeetingRecords(ctx, meeting.ID, meetings.PageRequest{After: after, Limit: 20, MaxBytes: 128 << 10})
			if err != nil {
				return nil, false, err
			}
			if len(rows.Records) > 20 || rows.More && rows.Next <= after {
				return nil, false, ErrInvalidRequest
			}
			for _, row := range rows.Records {
				if row.Record.Kind != meetings.TranscriptFinal {
					continue
				}
				item, err := c.meetingSummaryEvidence(ctx, meeting, row)
				if err != nil {
					return nil, false, err
				}
				if !qualifyMeetingEvidenceInScope(&item, row.Record.Kind, start, end) {
					continue
				}
				indexedLimited = indexedLimited || item.TimeScopeUncertain
				if !technicalSubjectSupport(plan.TechnicalSubjects, item.Text, meeting.Title) {
					continue
				}
				item.AppName = "Voice transcript (" + row.Record.Event.TrackID + ")"
				// A named meeting directly identifies its transcript. Video recall
				// still carries an uncertain association because the recording may
				// not correspond to the visible video.
				item.AssociationUnverified = !asksAboutSavedRecording(plan)
				textMatched := voiceRecallTopicMatch(item.Text, topics)
				if asksAboutSavedRecording(plan) && len(topics) > 0 {
					textMatched = voiceRecallTitleMatch(item.Text, topics)
				}
				matched = matched || textMatched
				if len(evidence) == assistant.MaxEvidenceItems {
					copy(evidence, evidence[1:])
					evidence[len(evidence)-1] = item
				} else {
					evidence = append(evidence, item)
				}
				if matched && len(evidence) == assistant.MaxEvidenceItems {
					return evidence, indexedLimited || rows.More || row.Sequence != rows.Next || page.More, nil
				}
			}
			if !rows.More {
				break
			}
			after = rows.Next
		}
		if len(evidence) > 0 && matched {
			return evidence, indexedLimited || page.More, nil
		}
	}
	return nil, indexedLimited || page.More, nil
}

// titledMeetingEvidence finds recordings by their authenticated title even
// when the saved transcript or annotation does not repeat that title. Catalog
// and record work remain bounded and report incomplete coverage.
func (c *Client) titledMeetingEvidence(ctx context.Context, plan assistant.Plan, topics map[string]bool, start, end time.Time, owners map[string]string) ([]assistant.Evidence, bool, error) {
	const maxCatalogPages, maxRecordPages = 8, 3
	type cursor struct {
		meeting meetings.Meeting
		after   uint64
		done    bool
		likely  bool
	}
	var matches []cursor
	limited := false
	add := func(rows []meetings.Meeting) error {
		for _, meeting := range rows {
			if meeting.Validate() != nil {
				return ErrInvalidRequest
			}
			anchor := meeting.StartedAt
			if !meeting.RecordingStartedAt.IsZero() {
				anchor = meeting.RecordingStartedAt
			}
			if meeting.RecordCount == 0 || !voiceRecallTitleMatch(meeting.Title, topics) {
				continue
			}
			// A typed annotation has an independent wall time and can fall
			// outside the recording's start/end. Prefer overlapping recordings,
			// but filter only after authenticating each record's actual time.
			likely := anchor.Before(end) && (meeting.EndedAt.IsZero() || !meeting.EndedAt.Before(start))
			matches = append(matches, cursor{meeting: meeting, likely: likely})
		}
		return nil
	}
	useCatalog := true
	if searcher, ok := c.meetings.repo.(meetings.TitleSearcher); ok {
		terms := make([]string, 0, len(topics))
		for term := range topics {
			terms = append(terms, term)
		}
		sort.Strings(terms)
		var next meetings.TitleCursor
		for reads := 0; reads < maxCatalogPages; reads++ {
			page, err := searcher.SearchMeetingTitles(ctx, terms, next, meetings.MaxPageRows)
			if err != nil {
				if errors.Is(err, meetings.ErrTitleCursorChanged) {
					return nil, false, ErrMemoryChanging
				}
				return nil, false, err
			}
			if page.IndexingPending {
				matches = nil
				useCatalog = true
				limited = true
				break
			}
			if len(page.Meetings) > meetings.MaxPageRows || page.More && (page.Next.Term == "" || page.Next.After == "" || page.Next.Query == "" || page.Next == next) {
				return nil, false, ErrInvalidRequest
			}
			if err := add(page.Meetings); err != nil {
				return nil, false, err
			}
			useCatalog = false
			if !page.More {
				break
			}
			next = page.Next
			if reads == maxCatalogPages-1 {
				limited = true
			}
		}
	}
	if useCatalog {
		var after uint64
		for catalogReads := 0; catalogReads < maxCatalogPages; catalogReads++ {
			page, err := c.meetings.repo.ListMeetings(ctx, meetings.PageRequest{After: after, Limit: meetings.MaxPageRows})
			if err != nil {
				return nil, false, err
			}
			if len(page.Meetings) > meetings.MaxPageRows || page.More && (page.Next == 0 || after != 0 && page.Next >= after) {
				return nil, false, ErrInvalidRequest
			}
			if err := add(page.Meetings); err != nil {
				return nil, false, err
			}
			if !page.More {
				break
			}
			after = page.Next
			if catalogReads == maxCatalogPages-1 {
				limited = true
			}
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].likely != matches[j].likely {
			return matches[i].likely
		}
		if !matches[i].meeting.StartedAt.Equal(matches[j].meeting.StartedAt) {
			return matches[i].meeting.StartedAt.After(matches[j].meeting.StartedAt)
		}
		return matches[i].meeting.ID < matches[j].meeting.ID
	})
	type selectedSource struct {
		item      assistant.Evidence
		meetingID string
		manual    bool
	}
	var selected []selectedSource
	selectedIDs := make(map[string]bool)
	admit := func(item assistant.Evidence, meetingID string, manual bool) {
		if selectedIDs[item.SourceID] {
			return
		}
		if len(selected) < assistant.MaxEvidenceItems {
			selected = append(selected, selectedSource{item, meetingID, manual})
			selectedIDs[item.SourceID] = true
			return
		}
		limited = true
		counts := make(map[string]int)
		seenManual, seenMeeting := false, false
		for _, source := range selected {
			counts[source.meetingID]++
			seenManual = seenManual || source.manual && source.meetingID == meetingID
			seenMeeting = seenMeeting || source.meetingID == meetingID
		}
		if !(manual && !seenManual) && seenMeeting {
			return
		}
		// Retain distinct recordings and an annotation from each when a long
		// transcript would otherwise consume every evidence slot.
		for i := len(selected) - 1; i >= 0; i-- {
			if !selected[i].manual && counts[selected[i].meetingID] > 1 {
				delete(selectedIDs, selected[i].item.SourceID)
				selected[i] = selectedSource{item, meetingID, manual}
				selectedIDs[item.SourceID] = true
				return
			}
		}
		if !seenMeeting {
			for i := len(selected) - 1; i >= 0; i-- {
				if counts[selected[i].meetingID] > 1 {
					delete(selectedIDs, selected[i].item.SourceID)
					selected[i] = selectedSource{item, meetingID, manual}
					selectedIDs[item.SourceID] = true
					return
				}
			}
		}
	}
	reads := 0
	for {
		pending := false
		for i := range matches {
			current := &matches[i]
			if current.done {
				continue
			}
			pending = true
			if reads == maxRecordPages {
				limited = true
				break
			}
			reads++
			rows, err := c.meetings.repo.MeetingRecords(ctx, current.meeting.ID, meetings.PageRequest{After: current.after, Limit: 20, MaxBytes: 128 << 10})
			if err != nil {
				return nil, false, err
			}
			if len(rows.Records) > 20 || rows.More && rows.Next <= current.after {
				return nil, false, ErrInvalidRequest
			}
			for _, row := range rows.Records {
				if row.Record.Kind != meetings.TranscriptFinal && row.Record.Kind != meetings.UserNote {
					continue
				}
				item, err := c.meetingSummaryEvidence(ctx, current.meeting, row)
				if err != nil {
					return nil, false, err
				}
				if !qualifyMeetingEvidenceInScope(&item, row.Record.Kind, start, end) || !technicalSubjectSupport(plan.TechnicalSubjects, item.Text, current.meeting.Title) {
					continue
				}
				limited = limited || item.TimeScopeUncertain
				item.AppName = meetingEvidenceAppName(row.Record.Kind, current.meeting.Title)
				admit(item, current.meeting.ID, row.Record.Kind == meetings.UserNote)
			}
			current.after, current.done = rows.Next, !rows.More
		}
		if !pending || reads == maxRecordPages {
			break
		}
	}
	manualReader, hasManual := c.meetings.repo.(meetings.ManualNoteReader)
	timeReader, hasTime := c.meetings.repo.(meetings.ManualNoteTimeReader)
	if hasManual || hasTime {
		for i, match := range matches {
			if i == maxRecordPages {
				limited = true
				break
			}
			accept := func(rows []meetings.StoredRecord) error {
				if len(rows) > 20 {
					return ErrInvalidRequest
				}
				for _, row := range rows {
					if row.Record.Kind != meetings.UserNote {
						return ErrInvalidRequest
					}
					item, err := c.meetingSummaryEvidence(ctx, match.meeting, row)
					if err != nil {
						return err
					}
					if !qualifyMeetingEvidenceInScope(&item, row.Record.Kind, start, end) || !technicalSubjectSupport(plan.TechnicalSubjects, item.Text, match.meeting.Title) {
						continue
					}
					item.AppName = meetingEvidenceAppName(row.Record.Kind, match.meeting.Title)
					admit(item, match.meeting.ID, true)
				}
				return nil
			}
			fallback := !hasTime || start.IsZero()
			if !fallback {
				var cursor meetings.ManualNoteTimeCursor
				for reads := 0; reads < maxRecordPages; reads++ {
					page, err := timeReader.MeetingManualNotesInScope(ctx, match.meeting.ID, start, end, cursor, 20)
					if errors.Is(err, meetings.ErrManualNoteCursorChanged) {
						return nil, false, ErrMemoryChanging
					}
					if err != nil {
						return nil, false, err
					}
					if page.More && (page.Next.Query == "" || page.Next == cursor) {
						return nil, false, ErrInvalidRequest
					}
					if err := accept(page.Records); err != nil {
						return nil, false, err
					}
					fallback = fallback || page.IndexingPending
					limited = limited || page.IndexingPending
					if page.IndexingPending {
						// Backfill changes the index cursor continuously. Use the
						// existing annotation index instead of chasing a moving
						// multi-page scan and discarding already-found evidence.
						break
					}
					if !page.More {
						break
					}
					cursor = page.Next
					if reads == maxRecordPages-1 {
						limited = true
					}
				}
			}
			if fallback && hasManual {
				page, err := manualReader.MeetingManualNotes(ctx, match.meeting.ID, meetings.ManualNoteCursor{}, 20)
				if errors.Is(err, meetings.ErrManualNoteCursorChanged) {
					return nil, false, ErrMemoryChanging
				}
				if err != nil {
					return nil, false, err
				}
				limited = limited || page.More || page.IndexingPending
				if err := accept(page.Records); err != nil {
					return nil, false, err
				}
			}
		}
	}
	for _, match := range matches {
		if !match.done {
			limited = true
			break
		}
	}
	evidence := make([]assistant.Evidence, 0, len(selected))
	for _, source := range selected {
		evidence = append(evidence, source.item)
		owners[source.item.SourceID] = source.meetingID
	}
	return evidence, limited, nil
}

// Meeting titles may be longer than the answer context's app-label limit.
// Keep the full title in storage and use a valid bounded provenance label.
func meetingEvidenceAppName(kind meetings.RecordKind, title string) string {
	name := "Meeting transcript"
	if kind == meetings.UserNote {
		name = "Meeting manual note"
	}
	if strings.TrimSpace(title) != "" {
		name += ": " + title
	}
	return truncateUTF8Bytes(name, assistant.MaxEvidenceAppNameBytes)
}

// Topic-specific meeting recall uses the encrypted source index, so a relevant
// older transcript remains findable after it falls off the recent-meetings
// page. Both lexical and meaning search stay constrained to Blur meeting
// sources, and every returned source is checked against the authenticated
// meeting reverse edge before it can become Ask evidence.
func (c *Client) indexedMeetingTopicEvidence(ctx context.Context, plan assistant.Plan, topics map[string]bool, start, end time.Time) ([]assistant.Evidence, bool, error) {
	terms := make([]string, 0, len(topics))
	for term := range topics {
		terms = append(terms, term)
	}
	sort.Strings(terms)
	if len(plan.TechnicalSubjects) > 0 {
		terms = plan.LiteralTerms
	}
	if c.data == nil {
		return nil, false, nil
	}
	var page search.ExactPage
	var err error
	intervalIndex, intervalCapable := c.data.(search.MeetingIntervalIndex)
	_, hasSourceRecords := c.data.(meetings.SourceRecordReader)
	useMeetingInterval := !start.IsZero() && intervalCapable && intervalIndex.SupportsMeetingIntervalSearch() && hasSourceRecords
	if len(terms) == 0 {
		// A dated archive request is a browse of saved voice sources, not the
		// newest six sessions. Reuse the bounded shared source-window reader.
		voicePlan := assistant.Plan{AppIDs: []string{"sh.blur.meetings"}, Scope: assistant.Scope{Start: start, End: end}}
		page, err = c.browseSearchScope(ctx, voicePlan, planEvidenceItems)
		if err == nil && useMeetingInterval {
			var windows searchScopeWalk
			windows, err = splitSearchWindows(start, end)
			if err == nil {
				var crossing search.ExactPage
				crossing, err = c.searchExactWindows(ctx, search.ExactQuery{AppID: "sh.blur.meetings", TopK: planEvidenceItems, MaxRows: min(search.MaxIndexRows, planEvidenceItems*16), MaxBytes: search.MaxIndexBytes, MeetingInterval: true, MeetingIntervalOnly: true}, windows)
				if err == search.ErrIndexBudget || err == search.ErrIndexUnavailable {
					// A bounded supplemental scan could not prove its prefix.
					// Keep the ordinary browse while disclosing incomplete coverage.
					page.CoverageLimited, page.HasMore, err = true, true, nil
				} else if err == nil {
					page = mergeMeetingIntervalHits(page, crossing, planEvidenceItems)
				}
			}
		}
	} else {
		windows := singleSearchWindow(searchScopeWindow{})
		if !start.IsZero() {
			windows, err = splitSearchWindows(start, end)
		}
		if err != nil {
			return nil, false, err
		}
		// Voice sources already have immutable recording times; no foreground
		// activity membership scan is needed to query their source index.
		pool := planEvidenceItems
		if len(plan.TechnicalSubjects) > 0 {
			pool = planLookupPool
		}
		page, err = c.searchExactWindows(ctx, search.ExactQuery{
			Terms: terms, AppID: "sh.blur.meetings", TopK: pool,
			MaxRows: min(search.MaxIndexRows, pool*16), MaxBytes: search.MaxIndexBytes,
			MeetingInterval: useMeetingInterval,
		}, windows)
		if err == nil && !plan.Literal {
			// A topical query can miss related speech that uses different words,
			// even when every exact match fits in the returned page.
			page.CoverageLimited = true
			scope := semantic.Query{Limit: planEvidenceItems, AppIDs: []string{"sh.blur.meetings"}, Start: start, End: end}
			if start.IsZero() {
				scope.End = time.Time{}
			}
			page, err = c.hybridAskPage(ctx, plan.Question, page, scope, planEvidenceItems)
		}
	}
	if err != nil {
		return nil, false, err
	}
	page = boundSearchHydration(page)
	hits, err := c.hydrateSearchPage(ctx, page)
	if err != nil {
		return nil, false, err
	}
	reader, ok := c.data.(meetingSourceReader)
	kinds, knowsKind := c.data.(meetingRecordKindReader)
	records, hasRecords := c.data.(meetings.SourceRecordReader)
	if !hasRecords && (!ok || !knowsKind) {
		return nil, page.HasMore || page.CoverageLimited || page.IndexingPending, nil
	}
	evidence := make([]assistant.Evidence, 0, len(hits))
	for _, hit := range hits {
		if hit.AppID != "sh.blur.meetings" || !strings.HasSuffix(hit.Domain, ".meeting.local") {
			continue
		}
		var meeting meetings.Meeting
		var kind meetings.RecordKind
		var item assistant.Evidence
		if hasRecords {
			var row meetings.StoredRecord
			var found bool
			meeting, row, found, err = records.MeetingRecordForSource(ctx, hit.SourceID)
			if err != nil {
				return nil, false, err
			}
			if !found || meeting.Validate() != nil || row.SourceID != hit.SourceID {
				continue
			}
			item, err = c.meetingSummaryEvidence(ctx, meeting, row)
			if err != nil {
				return nil, false, err
			}
			if item.Text != hit.Text {
				return nil, false, ErrMemoryChanging
			}
			kind = row.Record.Kind
			if !qualifyMeetingEvidenceInScope(&item, kind, start, end) {
				continue
			}
			page.CoverageLimited = page.CoverageLimited || item.TimeScopeUncertain
		} else {
			var found bool
			meeting, found, err = reader.MeetingForSource(ctx, hit.SourceID)
			if err != nil {
				return nil, false, err
			}
			if !found || meeting.Validate() != nil {
				continue
			}
			var live bool
			kind, live, err = kinds.MeetingRecordKindForSource(ctx, hit.SourceID)
			if err != nil {
				return nil, false, err
			}
			if !live {
				continue
			}
			item = newEvidence(hit.SourceID, hit.AppID, hit.Domain, hit.Text)
			item.CapturedAt, item.TimeUnknown = hit.CapturedAt, hit.TimeUnknown
		}
		if !technicalSubjectSupport(plan.TechnicalSubjects, item.Text, meeting.Title) {
			continue
		}
		if !plan.Literal && len(topics) > 0 && !voiceRecallTitleMatch(meeting.Title, topics) && !voiceRecallTitleMatch(hit.Text, topics) {
			// A meaning candidate can be useful without repeating the topic,
			// but its relationship to this particular request is unverified.
			item.TermsRelaxed = true
		}
		switch kind {
		case meetings.TranscriptFinal, meetings.UserNote:
			item.AppName = meetingEvidenceAppName(kind, meeting.Title)
		default:
			continue
		}
		evidence = append(evidence, item)
		if len(evidence) == assistant.MaxEvidenceItems {
			break
		}
	}
	return evidence, page.HasMore || page.CoverageLimited || page.IndexingPending || !start.IsZero() && !useMeetingInterval, nil
}

// Keep ordinary dated results and reserve room for overlapping segments finalized outside the window.
// Both sources remain bounded; any dropped candidates are disclosed.
func mergeMeetingIntervalHits(page, crossing search.ExactPage, limit int) search.ExactPage {
	page.HasMore = page.HasMore || crossing.HasMore
	page.IndexingPending = page.IndexingPending || crossing.IndexingPending
	page.CoverageLimited = page.CoverageLimited || crossing.CoverageLimited
	seen := make(map[string]bool, len(page.Hits))
	for _, hit := range page.Hits {
		seen[hit.SourceID] = true
	}
	var extra []search.IndexHit
	for _, hit := range crossing.Hits {
		if !seen[hit.SourceID] {
			seen[hit.SourceID] = true
			extra = append(extra, hit)
		}
	}
	if len(extra) == 0 || limit < 1 {
		return page
	}
	reserved := min(len(extra), max(limit-len(page.Hits), max(1, limit/2)))
	keep := min(len(page.Hits), limit-reserved)
	if keep < len(page.Hits) || reserved < len(extra) {
		page.HasMore, page.CoverageLimited = true, true
	}
	page.Hits = append(page.Hits[:keep], extra[:reserved]...)
	return page
}
