package durable

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"

	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
	"github.com/hazcod/blur/internal/today"
)

const (
	noteWorkGroup     byte = 0x42
	noteWorkKind      byte = 0x01
	noteWorkNamespace      = "note-work-v1"
	maxNoteWorkBytes       = 16 << 10
)

type noteWorkEntry struct {
	Date               string `json:"d"`
	At                 int64  `json:"a"`
	Start              int64  `json:"s"`
	End                int64  `json:"e"`
	Generation         uint64 `json:"v,omitempty"`
	ReceiptID          string `json:"id,omitempty"`
	FailedRun          string `json:"fr,omitempty"`
	CapacityGeneration uint64 `json:"cg,omitempty"`
}

type noteWorkRecord struct {
	SourceID string          `json:"source_id"`
	Items    []noteWorkEntry `json:"items"`
}

func (s *Store) noteWorkKey(sourceID string) []byte {
	return s.logicalKey(noteWorkGroup, noteWorkKind, noteWorkNamespace, sourceID)
}

func validNoteWorkEntry(item noteWorkEntry) bool {
	if item.FailedRun != "" && !validNoteWorkRun(item.FailedRun) || item.FailedRun == "" && item.CapacityGeneration != 0 || item.ReceiptID != "" && !validNoteWorkRun(item.ReceiptID) {
		return false
	}
	if !validTodayDate(item.Date) || item.End <= item.Start || uint64(item.End)-uint64(item.Start) > uint64((48*time.Hour)/time.Second) {
		return false
	}
	midnight, err := time.Parse("2006-01-02", item.Date)
	offset := midnight.Unix() - item.Start
	if err != nil || offset < -24*60*60 || offset > 24*60*60 {
		return false
	}
	at := time.Unix(0, item.At)
	return !at.Before(time.Unix(item.Start, 0)) && at.Before(time.Unix(item.End, 0))
}

func validNoteWorkRun(run string) bool {
	decoded, err := hex.DecodeString(run)
	return err == nil && len(decoded) == 16 && hex.EncodeToString(decoded) == run
}

func decodeNoteWork(data []byte, sourceID string) (noteWorkRecord, error) {
	var record noteWorkRecord
	if len(data) > maxNoteWorkBytes || json.Unmarshal(data, &record) != nil || !validHash(record.SourceID) || sourceID != "" && record.SourceID != sourceID || len(record.Items) == 0 || len(record.Items) > maxTodaySourceDates {
		return noteWorkRecord{}, ErrCorrupt
	}
	for i, item := range record.Items {
		if !validNoteWorkEntry(item) || i > 0 && record.Items[i-1].Date >= item.Date {
			return noteWorkRecord{}, ErrCorrupt
		}
	}
	return record, nil
}

func (tx *Tx) queueNoteWorkLocked(sourceID string, at time.Time, window noteSourceDay, snapshot today.Snapshot) error {
	if !validHash(sourceID) || !validCaptureTime(at) || window.date == "" || at.Before(window.start) || !at.Before(window.end) {
		return notes.ErrInvalid
	}
	key := tx.store.noteWorkKey(sourceID)
	defer clear(key)
	encoded, found, err := tx.searchIndexPlainLocked(key, noteWorkNamespace)
	if err != nil {
		return err
	}
	var record noteWorkRecord
	if found {
		record, err = decodeNoteWork(encoded, sourceID)
		clear(encoded)
		if err != nil {
			return err
		}
	} else {
		record.SourceID = sourceID
	}
	i := sort.Search(len(record.Items), func(i int) bool { return record.Items[i].Date >= window.date })
	if i < len(record.Items) && record.Items[i].Date == window.date {
		item := &record.Items[i]
		if item.Generation == ^uint64(0) {
			return notes.ErrSuggestionCapacity
		}
		item.Generation++
		item.FailedRun, item.CapacityGeneration = "", 0
		// A repeat is publishable only while its explicit save event is in the
		// bounded Today projection. Keep the original receipt while it remains
		// there, but refresh to the newly accepted save if it has been evicted.
		// The generation change fences any work still using the old occurrence.
		if !hasNoteWorkSaveEvent(snapshot, sourceID, time.Unix(0, item.At)) && hasNoteWorkSaveEvent(snapshot, sourceID, at) {
			first, err := tx.store.observationCapturedAtReader(tx.writer, sourceID)
			if err != nil {
				return err
			}
			// The original capture is independently authenticated by its source
			// record and does not need a surviving explicit repeat-save event.
			if !first.Equal(time.Unix(0, item.At)) {
				item.At, item.Start, item.End = at.UnixNano(), window.start.Unix(), window.end.Unix()
			}
		}
	} else {
		if len(record.Items) >= maxTodaySourceDates {
			return notes.ErrSuggestionCapacity
		}
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return err
		}
		item := noteWorkEntry{Date: window.date, At: at.UnixNano(), Start: window.start.Unix(), End: window.end.Unix(), ReceiptID: hex.EncodeToString(id[:])}
		if !validNoteWorkEntry(item) {
			return notes.ErrInvalid
		}
		record.Items = append(record.Items, noteWorkEntry{})
		copy(record.Items[i+1:], record.Items[i:])
		record.Items[i] = item
	}
	encoded, err = json.Marshal(record)
	if err != nil || len(encoded) > maxNoteWorkBytes {
		clear(encoded)
		return notes.ErrInvalid
	}
	defer clear(encoded)
	return tx.putSearchIndexValueLocked(key, noteWorkNamespace, encoded, true)
}

func hasNoteWorkSaveEvent(snapshot today.Snapshot, sourceID string, at time.Time) bool {
	for _, change := range snapshot.RecentChanges {
		if change.Origin == today.ChangeOriginUser && change.At.Equal(at) && len(change.SourceIDs) == 1 && change.SourceIDs[0] == sourceID {
			return true
		}
	}
	return false
}

func (tx *Tx) removeNoteWorkLocked(sourceID string) error {
	key := tx.store.noteWorkKey(sourceID)
	defer clear(key)
	found, err := tx.writer.Has(key)
	if err != nil {
		return mapStorePhysicalError(err)
	}
	if !found {
		return nil
	}
	return tx.deleteEntryLocked(key)
}

// AcknowledgeNoteWork removes only the exact completed receipt. A stale
// completion cannot consume a newer save or recreate erased work.
func (s *Store) AcknowledgeNoteWork(ctx context.Context, item notes.PendingWork) error {
	if ctx == nil || !validHash(item.SourceID) || !validTodayDate(item.Date) || !validCaptureTime(item.At) || item.Start.IsZero() || !item.End.After(item.Start) || item.Start.Format("2006-01-02") != item.Date {
		return notes.ErrInvalid
	}
	return s.Update(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		key := s.noteWorkKey(item.SourceID)
		defer clear(key)
		encoded, found, err := tx.searchIndexPlainLocked(key, noteWorkNamespace)
		if err != nil || !found {
			clear(encoded)
			return err
		}
		record, err := decodeNoteWork(encoded, item.SourceID)
		clear(encoded)
		if err != nil {
			return err
		}
		i := sort.Search(len(record.Items), func(i int) bool { return record.Items[i].Date >= item.Date })
		if i == len(record.Items) || record.Items[i].Date != item.Date {
			return nil
		}
		row := record.Items[i]
		if row.At != item.At.UnixNano() || row.Start != item.Start.Unix() || row.End != item.End.Unix() || row.Generation != item.Generation || row.ReceiptID != item.ReceiptID {
			return nil
		}
		record.Items = append(record.Items[:i], record.Items[i+1:]...)
		if len(record.Items) == 0 {
			return tx.deleteEntryLocked(key)
		}
		encoded, err = json.Marshal(record)
		if err != nil || len(encoded) > maxNoteWorkBytes {
			clear(encoded)
			return ErrCorrupt
		}
		defer clear(encoded)
		return tx.putSearchIndexValueLocked(key, noteWorkNamespace, encoded, true)
	})
}

// MarkNoteWorkFailed records a retry hint on the exact receipt, without
// recreating work that was acknowledged or erased while inference was running.
// A zero generation marks a provider failure; a nonzero generation marks a
// capacity failure retryable after that generation changes.
func (s *Store) MarkNoteWorkFailed(ctx context.Context, item notes.PendingWork, run string, generation uint64) (bool, error) {
	if ctx == nil || !validHash(item.SourceID) || !validTodayDate(item.Date) || !validCaptureTime(item.At) || item.Start.IsZero() || !item.End.After(item.Start) || item.Start.Format("2006-01-02") != item.Date || !validNoteWorkRun(run) {
		return false, notes.ErrInvalid
	}
	applied := false
	err := s.Update(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		key := s.noteWorkKey(item.SourceID)
		defer clear(key)
		encoded, found, err := tx.searchIndexPlainLocked(key, noteWorkNamespace)
		if err != nil || !found {
			clear(encoded)
			return err
		}
		record, err := decodeNoteWork(encoded, item.SourceID)
		clear(encoded)
		if err != nil {
			return err
		}
		i := sort.Search(len(record.Items), func(i int) bool { return record.Items[i].Date >= item.Date })
		if i == len(record.Items) || record.Items[i].Date != item.Date {
			return nil
		}
		row := &record.Items[i]
		if row.At != item.At.UnixNano() || row.Start != item.Start.Unix() || row.End != item.End.Unix() || row.Generation != item.Generation || row.ReceiptID != item.ReceiptID {
			return nil
		}
		row.FailedRun, row.CapacityGeneration = run, generation
		encoded, err = json.Marshal(record)
		if err != nil || len(encoded) > maxNoteWorkBytes {
			clear(encoded)
			return ErrCorrupt
		}
		defer clear(encoded)
		if err := tx.putSearchIndexValueLocked(key, noteWorkNamespace, encoded, true); err != nil {
			return err
		}
		applied = true
		return nil
	})
	return applied && err == nil, err
}

// RetryNoteWork clears a failed hint on a newly saved, still-live occurrence
// and returns its coalesced receipt for exact acknowledgement and failure writes.
func (s *Store) RetryNoteWork(ctx context.Context, sourceID, date string) (notes.PendingWork, bool, error) {
	if ctx == nil || !validHash(sourceID) || !validTodayDate(date) {
		return notes.PendingWork{}, false, notes.ErrInvalid
	}
	var item notes.PendingWork
	foundItem := false
	err := s.Update(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		key := s.noteWorkKey(sourceID)
		defer clear(key)
		encoded, found, err := tx.searchIndexPlainLocked(key, noteWorkNamespace)
		if err != nil || !found {
			clear(encoded)
			return err
		}
		record, err := decodeNoteWork(encoded, sourceID)
		clear(encoded)
		if err != nil {
			return err
		}
		i := sort.Search(len(record.Items), func(i int) bool { return record.Items[i].Date >= date })
		if i == len(record.Items) || record.Items[i].Date != date {
			return nil
		}
		row := &record.Items[i]
		item = pendingNoteWorkItem(sourceID, *row)
		foundItem = true
		if row.FailedRun == "" {
			return nil
		}
		row.FailedRun, row.CapacityGeneration = "", 0
		encoded, err = json.Marshal(record)
		if err != nil || len(encoded) > maxNoteWorkBytes {
			clear(encoded)
			return ErrCorrupt
		}
		defer clear(encoded)
		return tx.putSearchIndexValueLocked(key, noteWorkNamespace, encoded, true)
	})
	return item, foundItem && err == nil, err
}

func pendingNoteWorkItem(sourceID string, item noteWorkEntry) notes.PendingWork {
	midnight, _ := time.Parse("2006-01-02", item.Date)
	zone := time.FixedZone("Recorded local day", int(midnight.Unix()-item.Start))
	return notes.PendingWork{SourceID: sourceID, Date: item.Date, At: time.Unix(0, item.At).UTC(), Start: time.Unix(item.Start, 0).In(zone), End: time.Unix(item.End, 0).In(zone), Generation: item.Generation, ReceiptID: item.ReceiptID}
}

// PendingNoteWork reads at most limit source records. Next is an opaque
// physical-key cursor; source IDs and day receipts remain encrypted at rest.
func (s *Store) PendingNoteWork(ctx context.Context, after string, limit int) (notes.PendingWorkPage, error) {
	return s.pendingNoteWork(ctx, after, limit, "", 0)
}

// PendingNoteWorkEligible skips failures from this run while retaining bounded
// physical pagination. A fresh run retries all failures; advancing generation
// retries capacity failures without retrying unrelated provider errors.
func (s *Store) PendingNoteWorkEligible(ctx context.Context, after string, limit int, run string, generation uint64) (notes.PendingWorkPage, error) {
	if !validNoteWorkRun(run) || generation == 0 {
		return notes.PendingWorkPage{}, notes.ErrInvalid
	}
	return s.pendingNoteWork(ctx, after, limit, run, generation)
}

func (s *Store) pendingNoteWork(ctx context.Context, after string, limit int, run string, generation uint64) (notes.PendingWorkPage, error) {
	if ctx == nil || limit < 1 || limit > 8 {
		return notes.PendingWorkPage{}, notes.ErrInvalid
	}
	var cursor []byte
	if after != "" {
		var err error
		cursor, err = hex.DecodeString(after)
		if err != nil || len(cursor) != physicalKeyBytes || cursor[0] != noteWorkGroup || cursor[1] != noteWorkKind {
			return notes.PendingWorkPage{}, notes.ErrInvalid
		}
	}
	var page notes.PendingWorkPage
	err := s.view(ctx, func(reader bolt.Reader) error {
		entries, more, err := reader.Scan([]byte{noteWorkGroup, noteWorkKind}, cursor, limit, limit*(maxNoteWorkBytes+1024))
		if err != nil {
			return mapStorePhysicalError(err)
		}
		defer clearBoltEntries(entries)
		if more && len(entries) == 0 {
			return ErrCorrupt
		}
		for _, entry := range entries {
			plain, err := s.open(entry.Key, noteWorkNamespace, entry.Value)
			if err != nil {
				return ErrCorrupt
			}
			record, err := decodeNoteWork(plain, "")
			clear(plain)
			if err != nil {
				return err
			}
			expected := s.noteWorkKey(record.SourceID)
			matches := bytes.Equal(expected, entry.Key)
			clear(expected)
			if !matches {
				return ErrCorrupt
			}
			for _, item := range record.Items {
				if run != "" && item.FailedRun == run && (item.CapacityGeneration == 0 || item.CapacityGeneration == generation) {
					continue
				}
				page.Items = append(page.Items, pendingNoteWorkItem(record.SourceID, item))
			}
		}
		if more {
			page.Next = hex.EncodeToString(entries[len(entries)-1].Key)
		}
		return nil
	})
	if err != nil {
		return notes.PendingWorkPage{}, err
	}
	return page, nil
}
