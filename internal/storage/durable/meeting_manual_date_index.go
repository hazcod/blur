package durable

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"

	"github.com/hazcod/blur/internal/meetings"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

const (
	kindMeetingManualDate           byte = 0x10
	meetingManualDateNS                  = "voice-manual-date-v1"
	meetingManualDateReverseNS           = "voice-manual-date-rev-v1"
	meetingManualDateMaxBucketReads      = 32
)

var meetingManualDatePostings = namePostingKind{kindMeetingManualDate, meetingManualDateNS}
var _ meetings.ManualNoteTimeReader = (*Store)(nil)

// Hierarchical UTC buckets allow a day, month or year to be selected without
// exposing the date or recording identity in a physical key. The encrypted
// reverse value permits deletion even after a whole-meeting header is removed.
func meetingManualDateForms(id string, at time.Time) [3]string {
	at = at.UTC()
	return [3]string{id + "\x00y:" + at.Format("2006"), id + "\x00m:" + at.Format("2006-01"), id + "\x00d:" + at.Format("2006-01-02")}
}

func (tx *Tx) putMeetingManualDatePostings(id, sourceID string, at time.Time) error {
	if !meetingID(id, 64) || !validHash(sourceID) || !validCaptureTime(at) {
		return ErrCorrupt
	}
	day := at.UTC().Format("2006-01-02")
	old, found, err := tx.readIndexValueLocked(meetingManualDateReverseNS, sourceID, 16)
	matches := string(old) == day
	clear(old)
	if err != nil {
		return err
	}
	if found && !matches {
		return ErrCorrupt
	}
	for _, form := range meetingManualDateForms(id, at) {
		if err := tx.putPosting(meetingManualDatePostings, form, sourceID); err != nil {
			return err
		}
	}
	return tx.putIndexValueLocked(meetingManualDateReverseNS, sourceID, []byte(day))
}

func (tx *Tx) deleteMeetingManualDatePostings(id, sourceID string) error {
	raw, found, err := tx.readIndexValueLocked(meetingManualDateReverseNS, sourceID, 16)
	day := string(raw)
	clear(raw)
	if err != nil || !found {
		return err
	}
	at, err := time.Parse("2006-01-02", day)
	if err != nil || at.Format("2006-01-02") != day {
		return ErrCorrupt
	}
	for _, form := range meetingManualDateForms(id, at) {
		if err := tx.deletePosting(meetingManualDatePostings, form, sourceID); err != nil {
			return err
		}
	}
	return tx.deleteIndexValueLocked(meetingManualDateReverseNS, sourceID)
}

// meetingManualDateCover partitions all UTC days touched by [start,end) into
// disjoint whole-year, whole-month and whole-day buckets. Boundary-day records
// are filtered by their exact authenticated timestamps after lookup.
func meetingManualDateCover(id string, start, end time.Time) []string {
	start, end = start.UTC(), end.UTC()
	day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	last := end.Add(-time.Nanosecond)
	last = time.Date(last.Year(), last.Month(), last.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
	var forms []string
	for day.Before(last) {
		yearEnd := day.AddDate(1, 0, 0)
		monthEnd := day.AddDate(0, 1, 0)
		switch {
		case day.Month() == time.January && day.Day() == 1 && !yearEnd.After(last):
			forms = append(forms, id+"\x00y:"+day.Format("2006"))
			day = yearEnd
		case day.Day() == 1 && !monthEnd.After(last):
			forms = append(forms, id+"\x00m:"+day.Format("2006-01"))
			day = monthEnd
		default:
			forms = append(forms, id+"\x00d:"+day.Format("2006-01-02"))
			day = day.AddDate(0, 0, 1)
		}
	}
	return forms
}

func (s *Store) meetingManualDateRecord(r bolt.Reader, h meetingHeader, id, form string, entry bolt.Entry) (meetings.StoredRecord, time.Time, int, error) {
	prefix := s.postingPrefix(meetingManualDatePostings, form)
	defer clear(prefix)
	if len(entry.Key) != len(prefix)+32 || len(entry.Value) > 256 {
		return meetings.StoredRecord{}, time.Time{}, 0, ErrCorrupt
	}
	plain, err := s.open(entry.Key, meetingManualDateNS, entry.Value)
	if err != nil {
		return meetings.StoredRecord{}, time.Time{}, 0, ErrCorrupt
	}
	sourceID := string(plain)
	clear(plain)
	expected := s.postingKey(meetingManualDatePostings, form, sourceID)
	valid := validHash(sourceID) && bytes.Equal(expected, entry.Key)
	clear(expected)
	if !valid {
		return meetings.StoredRecord{}, time.Time{}, 0, ErrCorrupt
	}
	raw, linked, err := s.readIndexValueReader(r, meetingSourceNS, sourceID, 64)
	key := string(raw)
	clear(raw)
	if err != nil {
		return meetings.StoredRecord{}, time.Time{}, 0, err
	}
	if !linked || !validHash(key) {
		return meetings.StoredRecord{}, time.Time{}, 0, ErrCorrupt
	}
	if fenced, err := s.meetingFenceReader(r, meetingRowFenceNS, key); err != nil {
		return meetings.StoredRecord{}, time.Time{}, 0, err
	} else if fenced {
		return meetings.StoredRecord{}, time.Time{}, 0, ErrCorrupt
	}
	row, live, err := s.meetingRowReader(r, key)
	if err != nil {
		return meetings.StoredRecord{}, time.Time{}, 0, err
	}
	if !live || row.SourceID != sourceID || row.Record.SessionID != id || row.Record.Kind != meetings.UserNote || row.Sequence > h.LastSequence {
		return meetings.StoredRecord{}, time.Time{}, 0, ErrCorrupt
	}
	order, linked, err := s.readIndexValueReader(r, meetingOrderNS, meetingOrderID(id, row.Sequence), 64)
	matches := string(order) == key
	clear(order)
	if err != nil {
		return meetings.StoredRecord{}, time.Time{}, 0, err
	}
	if !linked || !matches {
		return meetings.StoredRecord{}, time.Time{}, 0, ErrCorrupt
	}
	o, live, err := s.getObservationReader(r, sourceID)
	if err != nil {
		return meetings.StoredRecord{}, time.Time{}, 0, err
	}
	if !live || o.AppID() != meetingAppID || o.Domain() != key+".meeting.local" || row.Bytes != len(o.Text()) {
		return meetings.StoredRecord{}, time.Time{}, 0, ErrCorrupt
	}
	record := row.Record
	record.Note.Text = o.Text()
	if _, _, err := validateMeetingRecord(h, record); err != nil {
		return meetings.StoredRecord{}, time.Time{}, 0, ErrCorrupt
	}
	at, _, err := meetings.RecordTimes(h.Meeting, record)
	if err != nil {
		return meetings.StoredRecord{}, time.Time{}, 0, ErrCorrupt
	}
	forms := meetingManualDateForms(id, at)
	if form != forms[0] && form != forms[1] && form != forms[2] {
		return meetings.StoredRecord{}, time.Time{}, 0, ErrCorrupt
	}
	reverse, linked, err := s.readIndexValueReader(r, meetingManualDateReverseNS, sourceID, 16)
	matches = string(reverse) == at.UTC().Format("2006-01-02")
	clear(reverse)
	if err != nil {
		return meetings.StoredRecord{}, time.Time{}, 0, err
	}
	if !linked || !matches {
		return meetings.StoredRecord{}, time.Time{}, 0, ErrCorrupt
	}
	stored := meetings.StoredRecord{Sequence: row.Sequence, Record: record, SourceID: sourceID}
	encoded := mustJSON(stored)
	size := len(encoded)
	clear(encoded)
	return stored, at, size, nil
}

func (s *Store) MeetingManualNotesInScope(ctx context.Context, id string, start, end time.Time, cursor meetings.ManualNoteTimeCursor, limit int) (meetings.ManualNoteTimePage, error) {
	if ctx == nil || !meetingID(id, 64) || !validCaptureTime(start) || !validCaptureTime(end) || !end.After(start) || limit < 1 || limit > meetings.MaxPageRows || cursor.Bucket < 0 {
		return meetings.ManualNoteTimePage{}, meetings.ErrInvalid
	}
	fresh := cursor == (meetings.ManualNoteTimeCursor{})
	if !fresh && (len(cursor.Query) != 64 || cursor.After != "" && len(cursor.After) != 64) {
		return meetings.ManualNoteTimePage{}, meetings.ErrInvalid
	}
	voiceRevision, stable := s.BeginVoicePublicationRead()
	if !stable {
		return meetings.ManualNoteTimePage{}, meetings.ErrManualNoteCursorChanged
	}
	revision, stable := s.BeginPublicationRead()
	if !stable || !fresh && cursor.Revision != revision {
		return meetings.ManualNoteTimePage{}, meetings.ErrManualNoteCursorChanged
	}
	forms := meetingManualDateCover(id, start, end)
	if len(forms) == 0 || cursor.Bucket >= len(forms) {
		return meetings.ManualNoteTimePage{}, meetings.ErrInvalid
	}
	digest := func(bucket int, after string, rev uint64) string {
		nonce := hex.EncodeToString(s.state.titleCursorNonce[:])
		payload := fmt.Sprintf("%s\x00%s\x00%d\x00%d\x00%d\x00%s\x00%s", nonce, id, start.UnixNano(), end.UnixNano(), bucket, after, strconv.FormatUint(rev, 10))
		return s.meetingDigest("manual-date-query-v1", []byte(payload))
	}
	if !fresh && cursor.Query != digest(cursor.Bucket, cursor.After, cursor.Revision) {
		return meetings.ManualNoteTimePage{}, meetings.ErrInvalid
	}
	var suffix []byte
	if cursor.After != "" {
		var err error
		suffix, err = hex.DecodeString(cursor.After)
		if err != nil || hex.EncodeToString(suffix) != cursor.After {
			return meetings.ManualNoteTimePage{}, meetings.ErrInvalid
		}
		defer clear(suffix)
	}
	var out meetings.ManualNoteTimePage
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
		index, afterHex, used := cursor.Bucket, cursor.After, 0
		for scanned := 0; index < len(forms) && scanned < meetingManualDateMaxBucketReads; scanned++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			form := forms[index]
			prefix := s.postingPrefix(meetingManualDatePostings, form)
			var after []byte
			if afterHex != "" {
				decoded, err := hex.DecodeString(afterHex)
				if err != nil {
					clear(prefix)
					return meetings.ErrInvalid
				}
				after = append(bytes.Clone(prefix), decoded...)
				clear(decoded)
			}
			entries, more, err := r.Scan(prefix, after, limit-len(out.Records), 64<<10)
			clear(after)
			if err != nil {
				clear(prefix)
				return mapStorePhysicalError(err)
			}
			stopped := false
			for _, entry := range entries {
				row, at, size, err := s.meetingManualDateRecord(r, h, id, form, entry)
				if err != nil {
					clearBoltEntries(entries)
					clear(prefix)
					return err
				}
				inScope := !at.Before(start) && at.Before(end)
				if inScope && used+size > 128<<10 {
					if len(out.Records) == 0 {
						clearBoltEntries(entries)
						clear(prefix)
						return meetings.ErrLimit
					}
					stopped = true
					break
				}
				afterHex = hex.EncodeToString(entry.Key[len(prefix):])
				if inScope {
					used += size
					out.Records = append(out.Records, row)
				}
			}
			clearBoltEntries(entries)
			clear(prefix)
			if stopped || more {
				break
			}
			index++
			afterHex = ""
			if len(out.Records) == limit {
				break
			}
		}
		out.More = index < len(forms)
		if out.More {
			out.Next = meetings.ManualNoteTimeCursor{Bucket: index, After: afterHex, Query: digest(index, afterHex, revision), Revision: revision}
		}
		return nil
	})
	if err != nil {
		return meetings.ManualNoteTimePage{}, err
	}
	if !s.PublishVoiceRead(voiceRevision, func() {}) || !fresh && !s.PublishRead(revision, func() {}) {
		return meetings.ManualNoteTimePage{}, meetings.ErrManualNoteCursorChanged
	}
	return out, nil
}
