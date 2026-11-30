package durable

import (
	"bytes"
	"encoding/json"
	"sort"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

const noteWorkYearKind byte = 0x02
const noteWorkYearNamespace = "note-work-year-v1"
const maxNoteWorkYearBytes = 128 << 10
const maxNoteWorkYearsPerAtomicRetirement = 64

func (s *Store) noteWorkYearKey(source, year string) []byte {
	a := s.logicalKey(noteWorkGroup, noteWorkYearKind, "note-work-year-source", source)
	b := s.logicalKey(noteWorkGroup, noteWorkYearKind, "note-work-year-date", source+"\x00"+year)
	defer clear(a)
	defer clear(b)
	key := make([]byte, physicalKeyBytes)
	key[0], key[1] = noteWorkGroup, noteWorkYearKind
	copy(key[2:18], a[2:18])
	copy(key[18:], b[2:18])
	return key
}

func decodeNoteWorkYear(data []byte, source, year string) (noteWorkRecord, error) {
	var record noteWorkRecord
	if len(data) > maxNoteWorkYearBytes || json.Unmarshal(data, &record) != nil || !validHash(record.SourceID) || source != "" && record.SourceID != source || len(record.Items) == 0 || len(record.Items) > 366 {
		return noteWorkRecord{}, ErrCorrupt
	}
	for i, item := range record.Items {
		if !validNoteWorkEntry(item) || len(item.Date) < 4 || year != "" && item.Date[:4] != year || i > 0 && record.Items[i-1].Date >= item.Date || i > 0 && item.Date[:4] != record.Items[0].Date[:4] {
			return noteWorkRecord{}, ErrCorrupt
		}
	}
	return record, nil
}

type noteWorkBucket struct {
	key       []byte
	namespace string
	record    noteWorkRecord
	index     int
	found     bool
}

// Caller holds tx.mu. Existing legacy entries win; new entries use their year
// bucket after the bounded legacy record fills. A missing receipt is not made
// visible until the caller actually writes its bucket.
func (tx *Tx) noteWorkBucketLocked(source, date string) (noteWorkBucket, error) {
	var bucket noteWorkBucket
	legacyKey := tx.store.noteWorkKey(source)
	plain, exists, err := tx.searchIndexPlainLocked(legacyKey, noteWorkNamespace)
	if err != nil {
		clear(legacyKey)
		return bucket, err
	}
	legacy := noteWorkRecord{SourceID: source}
	if exists {
		legacy, err = decodeNoteWork(plain, source)
		clear(plain)
		if err != nil {
			clear(legacyKey)
			return bucket, err
		}
	}
	i := sort.Search(len(legacy.Items), func(i int) bool { return legacy.Items[i].Date >= date })
	if i < len(legacy.Items) && legacy.Items[i].Date == date {
		return noteWorkBucket{legacyKey, noteWorkNamespace, legacy, i, true}, nil
	}
	year := date[:4]
	yearKey := tx.store.noteWorkYearKey(source, year)
	plain, exists, err = tx.searchIndexPlainLocked(yearKey, noteWorkYearNamespace)
	if err != nil {
		clear(legacyKey)
		clear(yearKey)
		return bucket, err
	}
	if exists {
		record, e := decodeNoteWorkYear(plain, source, year)
		clear(plain)
		clear(legacyKey)
		if e != nil {
			clear(yearKey)
			return bucket, e
		}
		j := sort.Search(len(record.Items), func(i int) bool { return record.Items[i].Date >= date })
		return noteWorkBucket{yearKey, noteWorkYearNamespace, record, j, j < len(record.Items) && record.Items[j].Date == date}, nil
	}
	if len(legacy.Items) < maxTodaySourceDates {
		clear(yearKey)
		return noteWorkBucket{legacyKey, noteWorkNamespace, legacy, i, false}, nil
	}
	clear(legacyKey)
	return noteWorkBucket{yearKey, noteWorkYearNamespace, noteWorkRecord{SourceID: source}, 0, false}, nil
}

func (tx *Tx) writeNoteWorkBucketLocked(b noteWorkBucket) error {
	if len(b.record.Items) == 0 {
		return tx.deleteEntryLocked(b.key)
	}
	encoded, err := json.Marshal(b.record)
	if err != nil {
		return ErrCorrupt
	}
	defer clear(encoded)
	limit := maxNoteWorkBytes
	if b.namespace == noteWorkYearNamespace {
		limit = maxNoteWorkYearBytes
	}
	if len(encoded) > limit {
		return ErrCorrupt
	}
	return tx.putSearchIndexValueLocked(b.key, b.namespace, encoded, true)
}

func (tx *Tx) removeNoteWorkBatchLocked(source string, limit int) (bool, error) {
	if limit < 1 {
		return false, ErrCorrupt
	}
	used := 0
	legacy := tx.store.noteWorkKey(source)
	defer clear(legacy)
	found, err := tx.writer.Has(legacy)
	if err != nil {
		return false, mapStorePhysicalError(err)
	}
	if found {
		if err := tx.deleteEntryLocked(legacy); err != nil {
			return false, err
		}
		used++
	}
	key := tx.store.noteWorkYearKey(source, "")
	prefix := append([]byte(nil), key[:18]...)
	clear(key)
	defer clear(prefix)
	for {
		entries, more, err := tx.writer.Scan(prefix, nil, 1, maxNoteWorkYearBytes+1024)
		if err != nil {
			return false, mapStorePhysicalError(err)
		}
		if len(entries) == 0 {
			clearBoltEntries(entries)
			if more {
				return false, ErrCorrupt
			}
			return true, nil
		}
		if used >= limit {
			clearBoltEntries(entries)
			return false, nil
		}
		entry := entries[0]
		plain, err := tx.store.open(entry.Key, noteWorkYearNamespace, entry.Value)
		if err != nil {
			clearBoltEntries(entries)
			return false, ErrCorrupt
		}
		record, err := decodeNoteWorkYear(plain, source, "")
		clear(plain)
		if err == nil {
			expected := tx.store.noteWorkYearKey(source, record.Items[0].Date[:4])
			if !bytes.Equal(expected, entry.Key) {
				err = ErrCorrupt
			}
			clear(expected)
		}
		if err != nil {
			clearBoltEntries(entries)
			return false, err
		}
		err = tx.deleteKnownEntryLocked(entry.Key, entry.Value)
		clearBoltEntries(entries)
		if err != nil {
			return false, err
		}
		used++
	}
}

func (s *Store) decodeNoteWorkScanned(entry bolt.Entry) (noteWorkRecord, error) {
	if len(entry.Key) != physicalKeyBytes || entry.Key[0] != noteWorkGroup {
		return noteWorkRecord{}, ErrCorrupt
	}
	namespace := noteWorkNamespace
	if entry.Key[1] == noteWorkYearKind {
		namespace = noteWorkYearNamespace
	} else if entry.Key[1] != noteWorkKind {
		return noteWorkRecord{}, ErrCorrupt
	}
	plain, err := s.open(entry.Key, namespace, entry.Value)
	if err != nil {
		return noteWorkRecord{}, ErrCorrupt
	}
	defer clear(plain)
	var record noteWorkRecord
	if namespace == noteWorkNamespace {
		record, err = decodeNoteWork(plain, "")
	} else {
		record, err = decodeNoteWorkYear(plain, "", "")
	}
	if err != nil {
		return noteWorkRecord{}, err
	}
	var expected []byte
	if namespace == noteWorkNamespace {
		expected = s.noteWorkKey(record.SourceID)
	} else {
		expected = s.noteWorkYearKey(record.SourceID, record.Items[0].Date[:4])
	}
	defer clear(expected)
	if !bytes.Equal(expected, entry.Key) {
		return noteWorkRecord{}, ErrCorrupt
	}
	return record, nil
}
