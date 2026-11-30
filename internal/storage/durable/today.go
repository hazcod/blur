package durable

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"sort"
	"time"

	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
	"github.com/hazcod/blur/internal/storage/recordcodec"
	"github.com/hazcod/blur/internal/today"
)

const todayNamespace = "today"
const todaySourceNamespace = "today-src"

const maxTodaySourceDates = 64

// PutTodaySnapshot atomically replaces the encrypted, per-local-date
// materialized snapshot. The generation ID and source IDs are encrypted with
// the snapshot; readers never scan the activity or observation stores.
func (s *Store) PutTodaySnapshot(ctx context.Context, snapshot today.Snapshot) error {
	if ctx == nil || snapshot.Validate() != nil || !validTodayDate(snapshot.Date) {
		return &storage.StoreError{Code: storage.Invalid}
	}
	return s.Update(ctx, func(tx *Tx) error { return tx.putTodaySnapshot(snapshot) })
}

func (tx *Tx) putTodaySnapshot(snapshot today.Snapshot) error {
	return tx.putTodaySnapshotRemovingSource(snapshot, "")
}

func (tx *Tx) putTodaySnapshotRemovingSource(snapshot today.Snapshot, removedSource string) error {
	if tx == nil || snapshot.Validate() != nil || !validTodayDate(snapshot.Date) {
		return &storage.StoreError{Code: storage.Invalid}
	}
	if err := bolt.AllowProjectionReadBudget(tx.writer); err != nil {
		return mapStorePhysicalError(err)
	}
	j, pending, err := tx.store.chronicleErasureReader(tx.writer)
	if err != nil {
		return err
	}
	bulkHours := pending && j.Hours
	if bulkHours {
		snapshot = snapshot.Clone()
		stripGeneratedChronicleQuestions(&snapshot)
	}
	oldBytes, found, err := tx.readIndexValue(todayNamespace, snapshot.Date, today.MaxSnapshotBytes)
	if err != nil {
		return err
	}
	oldSources := make([]string, 0)
	if found {
		var previous today.Snapshot
		if json.Unmarshal(oldBytes, &previous) != nil || previous.Date != snapshot.Date || previous.Validate() != nil {
			clear(oldBytes)
			return ErrCorrupt
		}
		oldSources = previous.SourceIDs
		if bulkHours {
			stripGeneratedChronicleQuestions(&previous)
		}
		// Explicit erasure must not restore a dismissed receipt from the
		// previous projection while primary evidence is still being removed.
		if removedSource != "" {
			previous, err = today.WithoutSource(previous, removedSource)
			if err != nil {
				clear(oldBytes)
				return ErrCorrupt
			}
		}
		snapshot, err = retainTodayTaskReceipts(previous, snapshot)
		if err != nil {
			clear(oldBytes)
			return &storage.StoreError{Code: storage.Invalid}
		}
		// Retired note revisions can remain in the raw projection while readers
		// hide their unresolved questions. Do not resurrect those hidden rows or
		// let them consume capacity when a current note publishes suggestions.
		questionPrevious := today.Snapshot{}
		for _, q := range previous.Questions {
			if _, _, generated := generatedChronicleQuestion(q); generated {
				questionPrevious.Questions = append(questionPrevious.Questions, q)
			}
		}
		if err := tx.store.filterNoteDocumentTodayReader(tx.writer, &questionPrevious); err != nil {
			clear(oldBytes)
			return err
		}
		snapshot, err = retainTodayChronicleQuestions(questionPrevious, snapshot)
		if err != nil {
			clear(oldBytes)
			return &storage.StoreError{Code: storage.Invalid}
		}
	}
	clear(oldBytes)
	// A caller may have prepared this projection before a recap was removed or
	// its input dependencies changed. Never let that stale projection restore a
	// generated question that the current recap no longer authorizes. Check a
	// private copy because the validator compacts its question slice in place.
	checked := snapshot
	checked.Questions = append([]today.Question(nil), snapshot.Questions...)
	stale, err := tx.removeOrphanChronicleQuestions(&checked, false)
	if err != nil {
		return err
	}
	if stale {
		return &storage.StoreError{Code: storage.Invalid}
	}
	// A prepared snapshot may outlive a deletion. Check primary membership
	// once, after retaining user decisions, so full 512-source projections
	// remain within the transaction budget. This reads only bounded metadata.
	if err := tx.validateTodaySources(snapshot.SourceIDs); err != nil {
		return err
	}
	oldSet := make(map[string]struct{}, len(oldSources))
	newSet := make(map[string]struct{}, len(snapshot.SourceIDs))
	for _, id := range oldSources {
		oldSet[id] = struct{}{}
	}
	for _, id := range snapshot.SourceIDs {
		newSet[id] = struct{}{}
	}
	for _, id := range oldSources {
		if _, keep := newSet[id]; !keep {
			if err := tx.updateTodaySourceDate(id, snapshot.Date, false); err != nil {
				return err
			}
		}
	}
	for _, id := range snapshot.SourceIDs {
		if _, already := oldSet[id]; !already {
			if err := tx.updateTodaySourceDate(id, snapshot.Date, true); err != nil {
				return err
			}
		}
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil || len(encoded) > today.MaxSnapshotBytes {
		clear(encoded)
		return &storage.StoreError{Code: storage.Invalid}
	}
	defer clear(encoded)
	return tx.PutIndexRecord(todayNamespace, snapshot.Date, encoded)
}

// A prepared projection can predate a question or a user's resolution. Keep
// the last committed generated question and decision while admitting newer
// authorized dependencies. Source erasure filters previous before this call.
func retainTodayChronicleQuestions(previous, next today.Snapshot) (today.Snapshot, error) {
	cloned := false
	for _, old := range previous.Questions {
		if _, _, generated := generatedChronicleQuestion(old); !generated {
			continue
		}
		if !cloned {
			next = next.Clone()
			cloned = true
		}
		index := -1
		for i := range next.Questions {
			if next.Questions[i].ID == old.ID {
				index = i
				break
			}
		}
		if index < 0 {
			if len(next.Questions) >= today.MaxQuestions {
				return today.Snapshot{}, today.ErrInvalid
			}
			next.Questions = append(next.Questions, old)
			index = len(next.Questions) - 1
		} else if _, _, generated := generatedChronicleQuestion(next.Questions[index]); !generated {
			return today.Snapshot{}, today.ErrInvalid
		} else if old.Resolved {
			q := &next.Questions[index]
			if q.Resolved && (q.Dismissed != old.Dismissed || q.AnswerSourceID != old.AnswerSourceID) {
				return today.Snapshot{}, today.ErrInvalid
			}
			q.Resolved, q.Dismissed, q.AnswerSourceID = true, old.Dismissed, old.AnswerSourceID
		}
		q := next.Questions[index]
		for _, id := range append(append([]string(nil), q.SourceIDs...), q.AnswerSourceID) {
			if id != "" && !hasSource(next.SourceIDs, id) {
				next.SourceIDs = append(next.SourceIDs, id)
				sort.Strings(next.SourceIDs)
			}
		}
	}
	if cloned && next.Validate() != nil {
		return today.Snapshot{}, today.ErrInvalid
	}
	return next, nil
}

func (tx *Tx) validateTodaySources(ids []string) error {
	type membership struct {
		publication string
		parts       int64
	}
	editions := make(map[string]membership)
	for _, id := range ids {
		key := tx.store.logicalKey(groupRecord, kindObservation, "", id)
		found, err := tx.writer.Has(key)
		clear(key)
		if err != nil {
			return mapStorePhysicalError(err)
		}
		if found {
			continue
		}
		mapping, found, err := tx.store.captureIndexPartReader(tx.writer, id)
		if err != nil {
			return err
		}
		if !found {
			return ErrSourceDeleted
		}
		live, known := editions[mapping.EditionID]
		if !known {
			edition, summary, found, err := tx.store.captureLiveReader(tx.writer, mapping.EditionID)
			if err != nil {
				return err
			}
			if !found {
				return ErrSourceDeleted
			}
			live = membership{publication: edition.Publication, parts: summary.PartCount()}
			editions[mapping.EditionID] = live
		}
		if live.publication != mapping.Publication || mapping.Index >= live.parts {
			return ErrSourceDeleted
		}
	}
	return nil
}

func (tx *Tx) readIndexValue(namespace, id string, maxBytes int) ([]byte, bool, error) {
	if tx == nil || !validNamespace(namespace) || !validOpaqueID(id) || maxBytes < 1 || maxBytes > recordcodec.MaxPlaintextBytes-5 {
		return nil, false, &storage.StoreError{Code: storage.Invalid}
	}
	key := tx.store.logicalKey(groupRecord, kindIndex, "index:"+namespace, id)
	defer clear(key)
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if err := tx.checkLocked(); err != nil {
		return nil, false, tx.failLocked(err)
	}
	stored, found, err := tx.writer.Get(key)
	if err != nil {
		return nil, false, mapStorePhysicalError(err)
	}
	if !found {
		return nil, false, nil
	}
	if len(stored) > maxBytes+1024 {
		clear(stored)
		return nil, false, ErrCorrupt
	}
	plain, err := tx.store.open(key, "index:"+namespace, stored)
	clear(stored)
	if err != nil {
		return nil, false, ErrCorrupt
	}
	defer clear(plain)
	if len(plain) < 5 || plain[0] != valueVersion || binary.BigEndian.Uint32(plain[1:5]) != uint32(len(plain)-5) || len(plain)-5 > maxBytes {
		return nil, false, ErrCorrupt
	}
	return append([]byte(nil), plain[5:]...), true, nil
}

func (tx *Tx) updateTodaySourceDate(sourceID, date string, add bool) error {
	if !validOpaqueID(sourceID) || !validTodayDate(date) {
		return &storage.StoreError{Code: storage.Invalid}
	}
	encoded, found, err := tx.readIndexValue(todaySourceNamespace, sourceID, 2048)
	if err != nil {
		return err
	}
	var dates []string
	if found {
		if json.Unmarshal(encoded, &dates) != nil || len(dates) > maxTodaySourceDates {
			clear(encoded)
			return ErrCorrupt
		}
		clear(encoded)
		for i, value := range dates {
			if !validTodayDate(value) || i > 0 && dates[i-1] >= value {
				return ErrCorrupt
			}
		}
	}
	index := sort.SearchStrings(dates, date)
	exists := index < len(dates) && dates[index] == date
	if add && !exists {
		tx.mu.Lock()
		overflow, err := tx.store.readTodaySourceOverflow(tx.writer, sourceID, date)
		tx.mu.Unlock()
		if err != nil {
			return err
		}
		if overflow {
			return nil
		}
		if len(dates) >= maxTodaySourceDates {
			return tx.setTodaySourceOverflow(sourceID, date, true)
		}
		dates = append(dates, "")
		copy(dates[index+1:], dates[index:])
		dates[index] = date
	} else if !add {
		if err := tx.setTodaySourceOverflow(sourceID, date, false); err != nil {
			return err
		}
		if !exists {
			return nil
		}
		copy(dates[index:], dates[index+1:])
		dates = dates[:len(dates)-1]
	} else {
		return nil
	}
	if len(dates) == 0 {
		return tx.deleteKnowledgeRecord(todaySourceNamespace, sourceID)
	}
	encoded, err = json.Marshal(dates)
	if err != nil {
		return ErrCorrupt
	}
	defer clear(encoded)
	return tx.PutIndexRecord(todaySourceNamespace, sourceID, encoded)
}

func (tx *Tx) removeTodaySource(sourceID string) error {
	done, err := tx.removeTodaySourceBatch(sourceID, maxTodaySourceDates)
	if err == nil && !done {
		return ErrTransactionBudget
	}
	return err
}

func (tx *Tx) removeTodaySourceBatch(sourceID string, limit int) (bool, error) {
	if limit < 1 {
		return false, ErrCorrupt
	}
	encoded, found, err := tx.readIndexValue(todaySourceNamespace, sourceID, 2048)
	if err != nil {
		return false, err
	}
	var dates []string
	if found {
		if json.Unmarshal(encoded, &dates) != nil || len(dates) > maxTodaySourceDates {
			clear(encoded)
			return false, ErrCorrupt
		}
		for i, date := range dates {
			if !validTodayDate(date) || i > 0 && dates[i-1] >= date {
				clear(encoded)
				return false, ErrCorrupt
			}
		}
	}
	clear(encoded)
	used := 0
	for _, date := range dates {
		if used == limit {
			return false, nil
		}
		if err := tx.removeTodaySourceDate(sourceID, date); err != nil {
			return false, err
		}
		used++
	}
	for {
		date, _, found, err := tx.nextTodaySourceOverflow(sourceID, "")
		if err != nil || !found {
			return !found, err
		}
		if used == limit {
			return false, nil
		}
		if err := tx.removeTodaySourceDate(sourceID, date); err != nil {
			return false, err
		}
		used++
	}
}

func (tx *Tx) removeTodaySourceDate(sourceID, date string) error {
	snapshotBytes, found, err := tx.readIndexValue(todayNamespace, date, today.MaxSnapshotBytes)
	if err != nil {
		return err
	}
	if !found {
		return tx.updateTodaySourceDate(sourceID, date, false)
	}
	var snapshot today.Snapshot
	if json.Unmarshal(snapshotBytes, &snapshot) != nil || snapshot.Date != date || snapshot.Validate() != nil {
		clear(snapshotBytes)
		return ErrCorrupt
	}
	clear(snapshotBytes)
	if !hasSource(snapshot.SourceIDs, sourceID) {
		return ErrCorrupt
	}
	cleaned, err := today.WithoutSource(snapshot, sourceID)
	if err != nil {
		return ErrCorrupt
	}
	if todaySnapshotEmpty(cleaned) {
		if err := tx.deleteKnowledgeRecord(todayNamespace, date); err != nil {
			return err
		}
		return tx.updateTodaySourceDate(sourceID, date, false)
	}
	return tx.putTodaySnapshotRemovingSource(cleaned, sourceID)
}

func todaySnapshotEmpty(snapshot today.Snapshot) bool {
	return len(snapshot.SourceIDs) == 0 && len(snapshot.ActiveSubjects) == 0 && len(snapshot.RecentChanges) == 0 &&
		len(snapshot.ConfirmedTodos) == 0 && len(snapshot.TodoCandidates) == 0 && len(snapshot.DismissedTodos) == 0 && len(snapshot.OpenLoops) == 0 &&
		len(snapshot.Questions) == 0 && len(snapshot.TimeSplit) == 0
}

// GetTodaySnapshot performs one bounded lookup of the fixed local-date key.
// It does not materialize, scan, tokenize, or call any model/provider.
func (s *Store) GetTodaySnapshot(ctx context.Context, date string) (today.Snapshot, bool, error) {
	if ctx == nil || !validTodayDate(date) {
		return today.Snapshot{}, false, &storage.StoreError{Code: storage.Invalid}
	}
	if s == nil || s.state == nil {
		return today.Snapshot{}, false, &storage.StoreError{Code: storage.Closed}
	}
	key := s.logicalKey(groupRecord, kindIndex, "index:"+todayNamespace, date)
	defer clear(key)
	var out today.Snapshot
	var found bool
	err := s.view(ctx, func(reader bolt.Reader) error {
		stored, ok, err := reader.Get(key)
		if err != nil {
			return mapStorePhysicalError(err)
		}
		if !ok {
			return nil
		}
		found = true
		if len(stored) > today.MaxSnapshotBytes+1024 {
			clear(stored)
			return ErrCorrupt
		}
		plain, err := s.open(key, "index:"+todayNamespace, stored)
		clear(stored)
		if err != nil {
			return ErrCorrupt
		}
		defer clear(plain)
		if len(plain) < 5 || plain[0] != valueVersion || binary.BigEndian.Uint32(plain[1:5]) != uint32(len(plain)-5) || len(plain)-5 > today.MaxSnapshotBytes {
			return ErrCorrupt
		}
		if err := json.Unmarshal(plain[5:], &out); err != nil || out.Date != date || out.Validate() != nil {
			return ErrCorrupt
		}
		if err := s.filterNoteDocumentTodayReader(reader, &out); err != nil {
			return err
		}
		return s.filterBulkChronicleQuestionsReader(reader, &out)
	})
	if err != nil {
		return today.Snapshot{}, false, err
	}
	if !found {
		return today.Snapshot{}, false, nil
	}
	return out.Clone(), true, nil
}

func validTodayDate(date string) bool {
	t, err := time.Parse("2006-01-02", date)
	return err == nil && t.Format("2006-01-02") == date
}

// A bulk-hour erasure hides only questions generated by a recap. Authored
// answers, ordinary questions and all source evidence remain available.
func stripGeneratedChronicleQuestions(snapshot *today.Snapshot) {
	questions := snapshot.Questions[:0]
	for _, q := range snapshot.Questions {
		if _, _, generated := generatedChronicleQuestion(q); !generated {
			questions = append(questions, q)
		}
	}
	clear(snapshot.Questions[len(questions):])
	snapshot.Questions = questions
}

func (s *Store) filterBulkChronicleQuestionsReader(reader bolt.Reader, snapshot *today.Snapshot) error {
	j, pending, err := s.chronicleErasureReader(reader)
	if err != nil {
		return err
	}
	if pending && j.Hours {
		stripGeneratedChronicleQuestions(snapshot)
	}
	return nil
}
