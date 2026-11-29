package durable

import (
	"bytes"
	"context"
	"encoding/hex"
	"strconv"

	"github.com/hazcod/blur/internal/meetings"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

const (
	kindMeetingManual         byte = 0x0f
	meetingManualNS                = "voice-manual-v1"
	meetingManualMetaNS            = "voice-manual-meta-v1"
	meetingManualCursorID          = "backfill-date-v2"
	meetingManualBackfillRows      = 24
)

var meetingManualPostings = namePostingKind{kindMeetingManual, meetingManualNS}
var _ meetings.ManualNoteReader = (*Store)(nil)

type meetingManualBackfill struct {
	Order    uint64 `json:"order,omitempty"`
	Sequence uint64 `json:"sequence,omitempty"`
	Complete bool   `json:"complete"`
}

func (s *Store) meetingManualCursorReader(r bolt.Reader) (meetingManualBackfill, error) {
	var cursor meetingManualBackfill
	data, found, err := s.readIndexValueReader(r, meetingManualMetaNS, meetingManualCursorID, 128)
	defer clear(data)
	if err != nil || !found {
		return cursor, err
	}
	if decodeCanonicalJSON(data, &cursor) != nil || cursor.Order >= 1<<48 || cursor.Sequence >= 1<<48 || cursor.Order == 0 && cursor.Sequence != 0 {
		return meetingManualBackfill{}, ErrCorrupt
	}
	return cursor, nil
}

func (s *Store) MeetingManualIndexPending(ctx context.Context) (bool, error) {
	if ctx == nil {
		return false, meetings.ErrInvalid
	}
	pending := false
	err := s.view(ctx, func(r bolt.Reader) error {
		cursor, err := s.meetingManualCursorReader(r)
		if err != nil || cursor.Complete {
			return err
		}
		directory, err := s.meetingDirectoryReader(r)
		if err != nil {
			return err
		}
		if cursor.Order > directory.Last+1 {
			return ErrCorrupt
		}
		pending = directory.Live != 0
		return nil
	})
	return pending, err
}

// IndexPendingMeetingManualNotes checkpoints each bounded ordinal range. New
// writes and erasures maintain their own postings atomically during backfill.
func (s *Store) IndexPendingMeetingManualNotes(ctx context.Context, maxBatches int) (bool, error) {
	if ctx == nil || maxBatches < 1 || maxBatches > 32 {
		return false, meetings.ErrInvalid
	}
	for batch := 0; batch < maxBatches; batch++ {
		if err := ctx.Err(); err != nil {
			return true, err
		}
		done := false
		err := s.meetingUpdate(ctx, func(tx *Tx) error {
			tx.mu.Lock()
			defer tx.mu.Unlock()
			cursor, err := s.meetingManualCursorReader(tx.writer)
			if err != nil {
				return err
			}
			if cursor.Complete {
				done = true
				return nil
			}
			directory, err := s.meetingDirectoryReader(tx.writer)
			if err != nil {
				return err
			}
			if cursor.Order == 0 {
				cursor.Order = 1
			}
			if cursor.Order > directory.Last+1 {
				return ErrCorrupt
			}
			for scanned := 0; scanned < meetingManualBackfillRows && cursor.Order <= directory.Last; {
				raw, found, err := s.readIndexValueReader(tx.writer, meetingListNS, meetingListID(cursor.Order), 64)
				id := string(raw)
				clear(raw)
				if err != nil {
					return err
				}
				if !found {
					cursor.Order++
					cursor.Sequence = 0
					scanned++
					continue
				}
				h, live, err := s.meetingHeaderReader(tx.writer, id)
				if err != nil {
					return err
				}
				if !live || h.Order != cursor.Order || cursor.Sequence > h.LastSequence {
					return ErrCorrupt
				}
				if cursor.Sequence == h.LastSequence {
					// Empty or fully scanned meetings still consume work. Without
					// this charge an archive of empty headers could make one
					// transaction traverse the entire catalog.
					scanned++
				}
				for cursor.Sequence < h.LastSequence && scanned < meetingManualBackfillRows {
					cursor.Sequence++
					scanned++
					raw, found, err := s.readIndexValueReader(tx.writer, meetingOrderNS, meetingOrderID(id, cursor.Sequence), 64)
					key := string(raw)
					clear(raw)
					if err != nil {
						return err
					}
					if !found {
						continue
					}
					row, live, err := s.meetingRowReader(tx.writer, key)
					if err != nil {
						return err
					}
					if !live || row.Record.SessionID != id || row.Sequence != cursor.Sequence {
						return ErrCorrupt
					}
					switch row.Record.Kind {
					case meetings.TranscriptFinal:
					case meetings.UserNote:
						if fenced, err := s.meetingFenceReader(tx.writer, meetingRowFenceNS, key); err != nil {
							return err
						} else if fenced {
							return ErrCorrupt
						}
						reverse, linked, err := s.readIndexValueReader(tx.writer, meetingSourceNS, row.SourceID, 64)
						matches := string(reverse) == key
						clear(reverse)
						if err != nil {
							return err
						}
						if !linked || !matches {
							return ErrCorrupt
						}
						if err := tx.putPosting(meetingManualPostings, id, row.SourceID); err != nil {
							return err
						}
						at, _, err := meetings.RecordTimes(h.Meeting, row.Record)
						if err != nil {
							return ErrCorrupt
						}
						if err := tx.putMeetingManualDatePostings(id, row.SourceID, at); err != nil {
							return err
						}
					default:
						return ErrCorrupt
					}
				}
				if cursor.Sequence == h.LastSequence {
					cursor.Order++
					cursor.Sequence = 0
				}
			}
			cursor.Complete = cursor.Order > directory.Last
			if cursor.Complete {
				cursor.Order, cursor.Sequence = 0, 0
			}
			done = cursor.Complete
			return tx.putIndexValueLocked(meetingManualMetaNS, meetingManualCursorID, mustJSON(cursor))
		})
		if err != nil {
			return true, err
		}
		if done {
			return false, nil
		}
	}
	return s.MeetingManualIndexPending(ctx)
}

func (s *Store) MeetingManualNotes(ctx context.Context, id string, cursor meetings.ManualNoteCursor, limit int) (meetings.ManualNotePage, error) {
	if ctx == nil || !meetingID(id, 64) || limit < 1 || limit > meetings.MaxPageRows || cursor.After == "" && (cursor.Query != "" || cursor.Revision != 0) || cursor.After != "" && (len(cursor.After) != 64 || len(cursor.Query) != 64) {
		return meetings.ManualNotePage{}, meetings.ErrInvalid
	}
	voiceRevision, stable := s.BeginVoicePublicationRead()
	if !stable {
		return meetings.ManualNotePage{}, meetings.ErrManualNoteCursorChanged
	}
	// Backfill changes index coverage without changing the voice-source epoch.
	// Pin continuation cursors to all durable writes so paging cannot skip
	// postings added behind the cursor during backfill.
	revision, stable := s.BeginPublicationRead()
	if !stable || cursor.After != "" && cursor.Revision != revision {
		return meetings.ManualNotePage{}, meetings.ErrManualNoteCursorChanged
	}
	digest := func(after string, rev uint64) string {
		nonce := hex.EncodeToString(s.state.titleCursorNonce[:])
		return s.meetingDigest("manual-query-v1", []byte(nonce+"\x00"+id+"\x00"+after+"\x00"+strconv.FormatUint(rev, 10)))
	}
	if cursor.After != "" && cursor.Query != digest(cursor.After, cursor.Revision) {
		return meetings.ManualNotePage{}, meetings.ErrInvalid
	}
	var suffix []byte
	if cursor.After != "" {
		var err error
		suffix, err = hex.DecodeString(cursor.After)
		if err != nil || hex.EncodeToString(suffix) != cursor.After {
			return meetings.ManualNotePage{}, meetings.ErrInvalid
		}
		defer clear(suffix)
	}
	var out meetings.ManualNotePage
	err := s.view(ctx, func(r bolt.Reader) error {
		h, live, err := s.meetingHeaderReader(r, id)
		if err != nil {
			return err
		}
		if !live {
			fenced, err := s.meetingFenceReader(r, meetingFenceNS, id)
			if err != nil {
				return err
			}
			if fenced {
				return meetings.ErrDeleted
			}
			return meetings.ErrNotFound
		}
		if fenced, err := s.meetingFenceReader(r, meetingFenceNS, id); err != nil {
			return err
		} else if fenced {
			return ErrCorrupt
		}
		backfill, err := s.meetingManualCursorReader(r)
		if err != nil {
			return err
		}
		out.IndexingPending = !backfill.Complete
		prefix := s.postingPrefix(meetingManualPostings, id)
		defer clear(prefix)
		var after []byte
		if len(suffix) > 0 {
			after = append(bytes.Clone(prefix), suffix...)
			defer clear(after)
		}
		entries, more, err := r.Scan(prefix, after, limit, 64<<10)
		if err != nil {
			return mapStorePhysicalError(err)
		}
		defer clearBoltEntries(entries)
		used := 0
		for i, entry := range entries {
			if len(entry.Key) != len(prefix)+32 || len(entry.Value) > 256 {
				return ErrCorrupt
			}
			plain, err := s.open(entry.Key, meetingManualNS, entry.Value)
			if err != nil {
				return ErrCorrupt
			}
			sourceID := string(plain)
			clear(plain)
			expected := s.postingKey(meetingManualPostings, id, sourceID)
			valid := validHash(sourceID) && bytes.Equal(expected, entry.Key)
			clear(expected)
			if !valid {
				return ErrCorrupt
			}
			raw, linked, err := s.readIndexValueReader(r, meetingSourceNS, sourceID, 64)
			key := string(raw)
			clear(raw)
			if err != nil {
				return err
			}
			if !linked || !validHash(key) {
				return ErrCorrupt
			}
			if fenced, err := s.meetingFenceReader(r, meetingRowFenceNS, key); err != nil {
				return err
			} else if fenced {
				return ErrCorrupt
			}
			row, live, err := s.meetingRowReader(r, key)
			if err != nil {
				return err
			}
			if !live || row.SourceID != sourceID || row.Record.SessionID != id || row.Record.Kind != meetings.UserNote || row.Sequence > h.LastSequence {
				return ErrCorrupt
			}
			order, linked, err := s.readIndexValueReader(r, meetingOrderNS, meetingOrderID(id, row.Sequence), 64)
			matches := string(order) == key
			clear(order)
			if err != nil {
				return err
			}
			if !linked || !matches {
				return ErrCorrupt
			}
			o, live, err := s.getObservationReader(r, sourceID)
			if err != nil {
				return err
			}
			if !live || o.AppID() != meetingAppID || o.Domain() != key+".meeting.local" || row.Bytes != len(o.Text()) {
				return ErrCorrupt
			}
			record := row.Record
			record.Note.Text = o.Text()
			if _, _, err := validateMeetingRecord(h, record); err != nil {
				return ErrCorrupt
			}
			stored := meetings.StoredRecord{Sequence: row.Sequence, Record: record, SourceID: sourceID}
			encoded := mustJSON(stored)
			size := len(encoded)
			clear(encoded)
			if used+size > 128<<10 {
				if i == 0 {
					return meetings.ErrLimit
				}
				more = true
				break
			}
			used += size
			out.Records = append(out.Records, stored)
			if more || i+1 < len(entries) {
				after := hex.EncodeToString(entry.Key[len(prefix):])
				out.Next = meetings.ManualNoteCursor{After: after, Query: digest(after, revision), Revision: revision}
			}
		}
		out.More = more
		if !out.More {
			out.Next = meetings.ManualNoteCursor{}
		}
		return nil
	})
	if err != nil {
		return meetings.ManualNotePage{}, err
	}
	if !s.PublishVoiceRead(voiceRevision, func() {}) || cursor.After != "" && !s.PublishRead(revision, func() {}) {
		return meetings.ManualNotePage{}, meetings.ErrManualNoteCursorChanged
	}
	return out, nil
}
