package durable

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

const noteRetirementCursorID = "note-retirement-sweep-v1"

type noteRetirementCursor struct {
	After string `json:"after"`
}

func (s *Store) readNoteRetirementCursor(reader bolt.Reader) (string, error) {
	encoded, found, err := s.readIndexValueReader(reader, inferredMetaNS, noteRetirementCursorID, 256)
	defer clear(encoded)
	if err != nil || !found {
		return "", err
	}
	var cursor noteRetirementCursor
	if json.Unmarshal(encoded, &cursor) != nil || !enrich.IsEntityID(cursor.After) {
		return "", ErrCorrupt
	}
	return cursor.After, nil
}

// ResumeNoteClaimRetirement advances one authenticated directory entry in a
// bounded transaction before attempting one retirement transaction. A crash or
// a failed subject body cannot block subsequent entries: later passes revisit it.
func (s *Store) ResumeNoteClaimRetirement(ctx context.Context) (more, changed, incomplete bool, err error) {
	var id string
	var missing bool
	err = s.inferredUpdate(ctx, func(tx *Tx) error {
		after, err := s.readNoteRetirementCursor(tx.writer)
		if err != nil {
			if !errors.Is(err, ErrCorrupt) {
				return err
			}
			if err := tx.deleteInferredIndex(inferredMetaNS, noteRetirementCursorID); err != nil {
				return err
			}
			after = ""
		}
		var afterKey []byte
		if after != "" {
			afterKey = s.logicalKey(groupOrder, kindInferredEntity, inferredEntityNS, after)
		}
		defer clear(afterKey)
		entries, hasMore, err := tx.writer.Scan([]byte{groupOrder, kindInferredEntity}, afterKey, 1, 1024)
		if err != nil {
			return mapStorePhysicalError(err)
		}
		defer clearBoltEntries(entries)
		more = hasMore
		if len(entries) != 0 {
			order, err := s.decodeInferredOrder(kindInferredEntity, entries[0].Key, entries[0].Value)
			if err != nil {
				return err
			}
			key := s.logicalKey(groupRecord, kindIndex, "index:"+inferredEntityNS, order.ID)
			found, err := tx.writer.Has(key)
			clear(key)
			if err != nil {
				return mapStorePhysicalError(err)
			}
			missing = !found
			id = order.ID
		}
		if !more {
			if after != "" {
				return tx.deleteInferredIndex(inferredMetaNS, noteRetirementCursorID)
			}
			return nil
		}
		if id == "" {
			return ErrCorrupt
		}
		return tx.putIndexValueLocked(inferredMetaNS, noteRetirementCursorID, mustJSON(noteRetirementCursor{After: id}))
	})
	if err != nil || id == "" {
		return more, false, false, err
	}
	if missing {
		return more, false, true, ErrCorrupt
	}
	changed, _, done, err := s.retireSupersededNoteEntityClaims(ctx, id, false)
	return more, changed, changed || !done, err
}
