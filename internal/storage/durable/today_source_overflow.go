package durable

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

const todaySourceOverflowGroup byte = 0x43
const todaySourceOverflowKind byte = 0x01
const todaySourceOverflowNamespace = "today-source-overflow-v1"

type todaySourceOverflowRow struct {
	Source string `json:"source"`
	Date   string `json:"date"`
}

// The keyed prefix permits bounded source-local scans without disclosing a
// source ID or date. It does reveal which opaque rows belong to the same source.
func (s *Store) todaySourceOverflowKey(source, date string) []byte {
	a := s.logicalKey(todaySourceOverflowGroup, todaySourceOverflowKind, "today-overflow-source", source)
	b := s.logicalKey(todaySourceOverflowGroup, todaySourceOverflowKind, "today-overflow-date", source+"\x00"+date)
	defer clear(a)
	defer clear(b)
	key := make([]byte, physicalKeyBytes)
	key[0], key[1] = todaySourceOverflowGroup, todaySourceOverflowKind
	copy(key[2:18], a[2:18])
	copy(key[18:], b[2:18])
	return key
}

func (s *Store) readTodaySourceOverflow(reader bolt.Reader, source, date string) (bool, error) {
	key := s.todaySourceOverflowKey(source, date)
	defer clear(key)
	value, found, err := reader.Get(key)
	if err != nil {
		return false, mapStorePhysicalError(err)
	}
	if !found {
		return false, nil
	}
	defer clear(value)
	row, err := s.decodeTodaySourceOverflow(key, value, source)
	if err == nil && row.Date != date {
		err = ErrCorrupt
	}
	return err == nil, err
}

func (s *Store) decodeTodaySourceOverflow(key, value []byte, source string) (todaySourceOverflowRow, error) {
	var row todaySourceOverflowRow
	plain, err := s.open(key, todaySourceOverflowNamespace, value)
	if err != nil {
		return row, ErrCorrupt
	}
	defer clear(plain)
	if decodeCanonicalJSON(plain, &row) != nil || row.Source != source || !validOpaqueID(row.Source) || !validTodayDate(row.Date) {
		return row, ErrCorrupt
	}
	expected := s.todaySourceOverflowKey(row.Source, row.Date)
	defer clear(expected)
	if !bytes.Equal(expected, key) {
		return row, ErrCorrupt
	}
	return row, nil
}

func (tx *Tx) setTodaySourceOverflow(source, date string, add bool) error {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	key := tx.store.todaySourceOverflowKey(source, date)
	defer clear(key)
	value, found, err := tx.writer.Get(key)
	if err != nil {
		return mapStorePhysicalError(err)
	}
	if found {
		var row todaySourceOverflowRow
		row, err = tx.store.decodeTodaySourceOverflow(key, value, source)
		clear(value)
		if err != nil {
			return err
		}
		if row.Date != date {
			return ErrCorrupt
		}
		if add {
			return nil
		}
		return tx.deleteEntryLocked(key)
	}
	if !add {
		return nil
	}
	plain, err := json.Marshal(todaySourceOverflowRow{Source: source, Date: date})
	if err != nil {
		return ErrCorrupt
	}
	defer clear(plain)
	encoded, err := tx.store.seal(key, todaySourceOverflowNamespace, plain)
	if err != nil {
		return err
	}
	defer clear(encoded)
	return tx.writeEntryLocked(key, encoded, false)
}

// The opaque cursor sorts after legacy YYYY-MM-DD cursors. It reveals no date.
func validTodaySourceCursor(cursor string) bool {
	if validTodayDate(cursor) {
		return true
	}
	if !strings.HasPrefix(cursor, "~") {
		return false
	}
	raw, err := hex.DecodeString(cursor[1:])
	return err == nil && len(raw) == physicalKeyBytes && raw[0] == todaySourceOverflowGroup && raw[1] == todaySourceOverflowKind && hex.EncodeToString(raw) == cursor[1:]
}

func (tx *Tx) nextTodaySourceOverflow(source, after string) (date, cursor string, found bool, err error) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	key := tx.store.todaySourceOverflowKey(source, "")
	prefix := append([]byte(nil), key[:18]...)
	clear(key)
	defer clear(prefix)
	var afterKey []byte
	if after != "" {
		if !strings.HasPrefix(after, "~") || !validTodaySourceCursor(after) {
			return "", "", false, ErrCorrupt
		}
		afterKey, _ = hex.DecodeString(after[1:])
		defer clear(afterKey)
		if !bytes.HasPrefix(afterKey, prefix) {
			return "", "", false, ErrCorrupt
		}
	}
	entries, more, e := tx.writer.Scan(prefix, afterKey, 1, 4096)
	if e != nil {
		return "", "", false, mapStorePhysicalError(e)
	}
	defer clearBoltEntries(entries)
	if len(entries) == 0 {
		if more {
			return "", "", false, ErrCorrupt
		}
		return "", "", false, nil
	}
	row, e := tx.store.decodeTodaySourceOverflow(entries[0].Key, entries[0].Value, source)
	if e != nil {
		return "", "", false, e
	}
	return row.Date, "~" + hex.EncodeToString(entries[0].Key), true, nil
}
