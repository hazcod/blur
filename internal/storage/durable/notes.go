package durable

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/localzone"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/tasks"
	"github.com/hazcod/blur/internal/today"
)

var ErrInvalidNote = errors.New("durable store: invalid note")

var _ notes.Repository = (*Store)(nil)

// SaveNote atomically encrypts the user-authored source and updates its local
// Today projection. Exact duplicate notes reuse the existing source record.
func (s *Store) SaveNote(ctx context.Context, observation capture.SanitizedObservation, at time.Time) error {
	if s == nil || s.state == nil || ctx == nil || ctx.Err() != nil || observation.Validate() != nil || observation.AppID() != "sh.blur.notes" || observation.Domain() != "local" || len(observation.Text()) == 0 || len(observation.Text()) > notes.MaxNoteBytes || at.IsZero() {
		return ErrInvalidNote
	}
	state := s.state
	state.noteMu.Lock()
	defer state.noteMu.Unlock()
	return s.saveNoteLocked(ctx, observation, at, false)
}

// SaveNoteForProcessing atomically saves a note and accepts background work.
// The caller must have checked the current model and note-processing consent.
func (s *Store) SaveNoteForProcessing(ctx context.Context, observation capture.SanitizedObservation, at time.Time) error {
	if s == nil || s.state == nil || ctx == nil || ctx.Err() != nil || observation.Validate() != nil || observation.AppID() != "sh.blur.notes" || observation.Domain() != "local" || len(observation.Text()) == 0 || len(observation.Text()) > notes.MaxNoteBytes || at.IsZero() {
		return ErrInvalidNote
	}
	s.state.noteMu.Lock()
	defer s.state.noteMu.Unlock()
	return s.saveNoteLocked(ctx, observation, at, true)
}

func (s *Store) saveNoteLocked(ctx context.Context, observation capture.SanitizedObservation, at time.Time, processing bool) error {
	date, zone := localDate(at)
	snapshot, err := s.noteSnapshot(ctx, date, zone, at, observation.ContentID(), observation.Text())
	if err != nil {
		return err
	}
	window, err := noteDayWindow(date, snapshot.Zone)
	if err != nil || at.Before(window.start) || !at.Before(window.end) {
		window = noteSourceDay{}
	}
	return s.noteDocumentUpdate(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		if err := tx.checkSourceAdmissionLocked(observation.ContentID(), at); err != nil {
			tx.mu.Unlock()
			return err
		}
		key := s.logicalKey(groupRecord, kindObservation, "", observation.ContentID())
		exists, err := tx.writer.Has(key)
		clear(key)
		tx.mu.Unlock()
		if err != nil {
			return mapStorePhysicalError(err)
		}
		if !exists {
			if err := tx.PutObservationAt(observation, at); err != nil {
				return err
			}
		} else if err := tx.recordObservationSighting(observation, at); err != nil {
			return err
		}
		tx.mu.Lock()
		if !exists {
			err = tx.admitLegacyNoteLocked(observation, at, window)
		} else {
			err = tx.admitLegacyNoteLocked(observation, at)
		}
		tx.mu.Unlock()
		if err != nil {
			return err
		}
		if err := tx.putTodaySnapshot(snapshot); err != nil {
			return err
		}
		if processing && window.date != "" && hasSource(snapshot.SourceIDs, observation.ContentID()) {
			tx.mu.Lock()
			defer tx.mu.Unlock()
			return tx.queueNoteWorkLocked(observation.ContentID(), at, window, snapshot)
		}
		return nil
	})
}

// SaveProposals stores only validated, source-linked, unconfirmed results in
// the encrypted Today projection. It never creates a notification or fires an
// external reminder.
func (s *Store) SaveProposals(ctx context.Context, sourceID string, proposals []notes.Proposal) error {
	return s.saveProposals(ctx, sourceID, proposals, time.Time{}, time.Time{}, time.Time{})
}

// SaveProposalsInWindow replays a saved source into its existing day rather
// than reinterpreting the capture timestamp in the machine's current zone.
func (s *Store) SaveProposalsInWindow(ctx context.Context, sourceID string, proposals []notes.Proposal, start, end time.Time) error {
	if start.IsZero() || !end.After(start) {
		return ErrInvalidNote
	}
	return s.saveProposals(ctx, sourceID, proposals, start, end, time.Time{})
}

// SaveProposalsForSighting binds a repeated save to its exact authenticated
// visit and source-linked day, rather than to the source's first capture.
func (s *Store) SaveProposalsForSighting(ctx context.Context, sourceID string, proposals []notes.Proposal, at, start, end time.Time) error {
	if !validCaptureTime(at) || !validCaptureTime(at.Add(time.Nanosecond)) || start.IsZero() || !end.After(start) || end.Sub(start) > 48*time.Hour || at.Before(start) || !at.Before(end) {
		return ErrInvalidNote
	}
	return s.saveProposals(ctx, sourceID, proposals, start, end, at)
}

func (s *Store) saveProposals(ctx context.Context, sourceID string, proposals []notes.Proposal, start, end, sighting time.Time) error {
	if s == nil || s.state == nil || ctx == nil || ctx.Err() != nil || len(proposals) == 0 || len(proposals) > notes.MaxProposals || len(sourceID) != 64 {
		return ErrInvalidNote
	}
	for i := range sourceID {
		c := sourceID[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ErrInvalidNote
		}
	}
	state := s.state
	state.noteMu.Lock()
	defer state.noteMu.Unlock()
	current, err := s.IsCurrentNoteSource(ctx, sourceID)
	if err != nil {
		return err
	}
	if !current {
		return notes.ErrSourceUnavailable
	}
	observation, found, err := s.GetObservation(ctx, sourceID)
	if err != nil || !found || observation.AppID() != "sh.blur.notes" {
		return ErrInvalidNote
	}
	var at time.Time
	for _, proposal := range proposals {
		if proposal.SourceID != sourceID || proposal.Confirmed || !validOpaqueID(proposal.ID) || !validNoteProposal(proposal) {
			return ErrInvalidNote
		}
		if at.IsZero() || proposal.CreatedAt.Before(at) {
			at = proposal.CreatedAt
		}
	}
	if at.IsZero() {
		return ErrInvalidNote
	}
	date, _ := localDate(at)
	if !start.IsZero() {
		if sighting.IsZero() {
			originalStart, originalEnd, err := s.SavedNoteWindow(ctx, sourceID)
			if err != nil {
				return err
			}
			if start.Format("2006-01-02") != originalStart.Format("2006-01-02") || !start.Equal(originalStart) || !end.Equal(originalEnd) {
				return notes.ErrWindowedSuggestionsUnavailable
			}
		} else {
			visit, found, err := s.ObservationSightingAt(ctx, sourceID, sighting, sighting.Add(time.Nanosecond))
			if err != nil {
				return err
			}
			if !found || !visit.Equal(sighting) {
				return notes.ErrSourceUnavailable
			}
		}
		date = start.Format("2006-01-02")
	}
	snapshot, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil {
		return err
	}
	if !found || !hasSource(snapshot.SourceIDs, sourceID) {
		return ErrInvalidNote
	}
	var previous today.Snapshot
	if !start.IsZero() {
		if snapshot.Zone == "Local" {
			return notes.ErrWindowedSuggestionsUnavailable
		}
		capturedAt := sighting
		if sighting.IsZero() {
			_, capturedAt, found, err = s.GetObservationWithCaptureTime(ctx, sourceID)
			if err != nil {
				return err
			}
			if !found || capturedAt.IsZero() || !s.IsObservationTimeKnown(capturedAt) {
				return notes.ErrSourceTimeUnknown
			}
			if capturedAt.Before(start) || !capturedAt.Before(end) {
				return notes.ErrSourceUnavailable
			}
		} else {
			// A source can be referenced on many dates. Require the matching
			// explicit save event, not just arbitrary source membership.
			matched := false
			for _, change := range snapshot.RecentChanges {
				if change.Origin == today.ChangeOriginUser && change.At.Equal(sighting) && len(change.SourceIDs) == 1 && change.SourceIDs[0] == sourceID {
					matched = true
					break
				}
			}
			if !matched {
				return notes.ErrWindowedSuggestionsUnavailable
			}
		}
		for _, proposal := range proposals {
			if !proposal.CreatedAt.Equal(capturedAt) {
				return ErrInvalidNote
			}
		}
		previous = snapshot.Clone()
	}
	changed := false
	for _, proposal := range proposals {
		if hasTodo(snapshot.ConfirmedTodos, proposal.ID) {
			continue
		}
		text := proposal.Text
		switch proposal.Kind {
		case notes.Question:
			if !hasQuestion(snapshot.Questions, proposal.ID) {
				if len(snapshot.Questions) >= today.MaxQuestions {
					return notes.ErrSuggestionCapacity
				}
				snapshot.Questions = append(snapshot.Questions, today.Question{ID: proposal.ID, Text: proposal.Text, Reason: "Possible missing follow-up after this meeting.", SourceIDs: []string{sourceID}, CreatedAt: proposal.CreatedAt})
				changed = true
			}
			continue
		case notes.Reminder:
			text = "Reminder: " + text
		case notes.FollowUp:
			text = "Follow up: " + text
		}
		if proposal.Due != "" {
			text += " · " + proposal.Due
		}
		if len(text) > today.MaxTextBytes {
			text = truncateNoteText(text, today.MaxTextBytes)
		}
		if !hasTodo(snapshot.TodoCandidates, proposal.ID) && !hasTodo(snapshot.DismissedTodos, proposal.ID) {
			if len(snapshot.TodoCandidates) >= today.MaxTodos {
				return notes.ErrSuggestionCapacity
			}
			snapshot.TodoCandidates = append(snapshot.TodoCandidates, today.Todo{ID: proposal.ID, Text: text, SourceIDs: []string{sourceID}})
			changed = true
		}
	}
	if !changed {
		return nil
	}
	zone, err := time.LoadLocation(snapshot.Zone)
	if err != nil {
		return ErrInvalidNote
	}
	if at.After(snapshot.GeneratedAt) && at.In(zone).Format("2006-01-02") == snapshot.Date {
		snapshot.GeneratedAt = at
	}
	snapshot.GenerationID = "note-" + sourceID
	if !found || snapshot.Validate() != nil {
		return ErrInvalidNote
	}
	if start.IsZero() {
		return s.PutTodaySnapshot(ctx, snapshot)
	}
	// A Today refresh can run outside noteMu. Do not overwrite a changed
	// projection or switch its zone after the scoped read; a later review can
	// retry the replay against the fresh snapshot.
	return s.Update(ctx, func(tx *Tx) error {
		encoded, found, err := tx.readIndexValue(todayNamespace, date, today.MaxSnapshotBytes)
		if err != nil {
			return err
		}
		defer clear(encoded)
		var current today.Snapshot
		if !found || json.Unmarshal(encoded, &current) != nil || current.Validate() != nil {
			return ErrInvalidNote
		}
		// GetTodaySnapshot filters retired note revisions. Compare the same
		// visible view inside the write transaction before publishing, rather
		// than treating the hidden stale rows as a concurrent change.
		if err := s.filterNoteDocumentTodayReader(tx.writer, &current); err != nil {
			return err
		}
		if err := s.filterBulkChronicleQuestionsReader(tx.writer, &current); err != nil {
			return err
		}
		if !today.Equal(current, previous) {
			return ErrInvalidNote
		}
		return tx.putTodaySnapshot(snapshot)
	})
}

// DismissQuestion records an explicit user dismissal; it never deletes the
// source note or changes a task/reminder.
func (s *Store) DismissQuestion(ctx context.Context, date, questionID string) error {
	return s.resolveQuestion(ctx, date, questionID, "", time.Time{}, true)
}

// AnswerQuestion stores the answer as a new encrypted user note and links its
// source ID to the original question. The question is resolved only after the
// answer has been durably saved.
func (s *Store) AnswerQuestion(ctx context.Context, date, questionID, answer string, at time.Time) error {
	if s == nil || s.state == nil || ctx == nil || ctx.Err() != nil || !validTodayDate(date) || !validOpaqueID(questionID) || len(answer) == 0 || len(answer) > notes.MaxNoteBytes || !utf8.ValidString(answer) || strings.TrimSpace(answer) == "" || at.IsZero() {
		return ErrInvalidNote
	}
	questionSnapshot, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil || !found {
		return ErrInvalidNote
	}
	observation, err := capture.SanitizeObservation("sh.blur.notes", "local", answer, notes.MaxNoteBytes)
	if err != nil || !hasSource(questionSnapshot.SourceIDs, observation.ContentID()) && len(questionSnapshot.SourceIDs) >= today.MaxSources {
		return ErrInvalidNote
	}
	questionFound := false
	for _, question := range questionSnapshot.Questions {
		if question.ID == questionID && !question.Resolved {
			questionFound = true
			break
		}
	}
	if !questionFound {
		return ErrInvalidNote
	}
	if err := s.SaveNote(ctx, observation, at); err != nil {
		return err
	}
	return s.resolveQuestion(ctx, date, questionID, observation.ContentID(), at, false)
}

func (s *Store) resolveQuestion(ctx context.Context, date, questionID, answerSourceID string, at time.Time, dismissed bool) error {
	if s == nil || s.state == nil || ctx == nil || ctx.Err() != nil || !validTodayDate(date) || !validOpaqueID(questionID) || (!dismissed && (!validDigestID(answerSourceID) || at.IsZero())) {
		return ErrInvalidNote
	}
	s.state.noteMu.Lock()
	defer s.state.noteMu.Unlock()
	snapshot, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil || !found {
		return ErrInvalidNote
	}
	for i := range snapshot.Questions {
		question := &snapshot.Questions[i]
		if question.ID != questionID {
			continue
		}
		if question.Resolved {
			return ErrInvalidNote
		}
		question.Resolved, question.Dismissed, question.AnswerSourceID = true, dismissed, answerSourceID
		if !dismissed && !hasSource(snapshot.SourceIDs, answerSourceID) {
			if len(snapshot.SourceIDs) >= today.MaxSources {
				return ErrInvalidNote
			}
			snapshot.SourceIDs = append(snapshot.SourceIDs, answerSourceID)
			sort.Strings(snapshot.SourceIDs)
		}
		return s.PutTodaySnapshot(ctx, snapshot)
	}
	return ErrInvalidNote
}

// ConfirmProposal creates a source-linked task and its Today receipt atomically.
// It does not schedule notifications or mutate any source application.
func (s *Store) ConfirmProposal(ctx context.Context, date, proposalID string) error {
	if s == nil || s.state == nil || ctx == nil || ctx.Err() != nil || !validTodayDate(date) || !validOpaqueID(proposalID) {
		return ErrInvalidNote
	}
	snapshot, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil || !found {
		return ErrInvalidNote
	}
	if candidate, ok := findTodayTodo(snapshot, proposalID); ok {
		_, err := s.ConfirmTodayTask(ctx, tasks.TodayCandidate{Date: date, ID: proposalID, Text: candidate.Text, SourceIDs: candidate.SourceIDs}, time.Now())
		return err
	}
	return ErrInvalidNote
}

func validNoteProposal(p notes.Proposal) bool {
	if len(p.Text) == 0 || len(p.Text) > notes.MaxProposalBytes || !utf8.ValidString(p.Text) || strings.TrimSpace(p.Text) != p.Text || strings.ContainsRune(p.Text, 0) || len(p.Due) > 64 || strings.ContainsRune(p.Due, 0) || p.CreatedAt.IsZero() {
		return false
	}
	switch p.Kind {
	case notes.Task, notes.Reminder, notes.FollowUp:
		return true
	case notes.Question:
		return strings.HasSuffix(p.Text, "?") && p.Due == ""
	default:
		return false
	}
}

func (s *Store) noteSnapshot(ctx context.Context, date, zone string, at time.Time, sourceID, text string) (today.Snapshot, error) {
	snapshot, found, err := s.GetTodaySnapshot(ctx, date)
	if err != nil {
		return today.Snapshot{}, err
	}
	if !found {
		preview := truncateNoteText(strings.ReplaceAll(strings.ReplaceAll(text, "\n", " "), "\r", " "), today.MaxTextBytes)
		return today.Build(today.Input{Date: date, Zone: zone, GeneratedAt: at, GenerationID: "note-" + sourceID, Evidence: []today.Evidence{{SourceID: sourceID, At: at, Change: preview, ChangeOrigin: today.ChangeOriginUser}}})
	}
	// Earlier builds persisted Go's machine-local alias. Upgrade only a
	// compatible calendar day, retaining every existing derived item/source.
	if snapshot.Zone == "Local" && snapshot.Date == date {
		location, err := time.LoadLocation(zone)
		if err == nil && snapshot.GeneratedAt.In(location).Format("2006-01-02") == date {
			snapshot.Zone = zone
		}
	}
	if snapshot.Date != date {
		return today.Snapshot{}, ErrInvalidNote
	}
	location, err := time.LoadLocation(zone)
	if err != nil || at.In(location).Format("2006-01-02") != date {
		return today.Snapshot{}, ErrInvalidNote
	}
	if snapshot.Zone != zone || snapshot.GeneratedAt.In(location).Format("2006-01-02") != date || at.After(snapshot.GeneratedAt) {
		snapshot.GeneratedAt = at
	}
	snapshot.Zone = zone
	snapshot.GenerationID = "note-" + sourceID
	if !hasSource(snapshot.SourceIDs, sourceID) {
		if len(snapshot.SourceIDs) >= today.MaxSources {
			snapshot.Completeness.SourcesOmitted++
			snapshot.Completeness.ChangesOmitted++
			snapshot.Completeness.EvidenceOmitted++
			if snapshot.Validate() != nil {
				return today.Snapshot{}, ErrInvalidNote
			}
			return snapshot, nil
		}
		snapshot.SourceIDs = append(snapshot.SourceIDs, sourceID)
		sort.Strings(snapshot.SourceIDs)
	}
	preview := truncateNoteText(strings.ReplaceAll(strings.ReplaceAll(text, "\n", " "), "\r", " "), today.MaxTextBytes)
	change := today.Change{At: at, Text: preview, SourceIDs: []string{sourceID}, Origin: today.ChangeOriginUser}
	snapshot.RecentChanges = append(snapshot.RecentChanges, change)
	sort.Slice(snapshot.RecentChanges, func(i, j int) bool {
		if snapshot.RecentChanges[i].At.Equal(snapshot.RecentChanges[j].At) {
			return snapshot.RecentChanges[i].SourceIDs[0] < snapshot.RecentChanges[j].SourceIDs[0]
		}
		return snapshot.RecentChanges[i].At.After(snapshot.RecentChanges[j].At)
	})
	if len(snapshot.RecentChanges) > today.MaxChanges {
		snapshot.Completeness.ChangesOmitted += len(snapshot.RecentChanges) - today.MaxChanges
		snapshot.RecentChanges = snapshot.RecentChanges[:today.MaxChanges]
	}
	snapshot.Completeness.EvidenceSeen++
	if snapshot.Validate() != nil {
		return today.Snapshot{}, ErrInvalidNote
	}
	return snapshot, nil
}

func localDate(at time.Time) (string, string) {
	zone := localzone.Name()
	location, err := time.LoadLocation(zone)
	if err != nil {
		location = time.UTC
		zone = "UTC"
	}
	return at.In(location).Format("2006-01-02"), zone
}

func truncateNoteText(value string, max int) string {
	// This helper formats derived display text, never the source observation.
	// Today requires trimmed preview text even when a short note fits in full.
	value = strings.TrimSpace(value)
	if len(value) <= max {
		return value
	}
	value = value[:max]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return strings.TrimSpace(value)
}

func hasSource(ids []string, id string) bool {
	i := sort.SearchStrings(ids, id)
	return i < len(ids) && ids[i] == id
}

func hasTodo(todos []today.Todo, id string) bool {
	for _, item := range todos {
		if item.ID == id {
			return true
		}
	}
	return false
}

func hasQuestion(questions []today.Question, id string) bool {
	for _, question := range questions {
		if question.ID == id {
			return true
		}
	}
	return false
}

func validDigestID(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := range value {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
