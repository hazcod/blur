package durable

import (
	"context"

	"github.com/hazcod/blur/internal/meetings"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// MeetingForSource resolves one authenticated live record through the existing
// reverse edge. App IDs and opaque domains alone never grant session membership.
func (s *Store) MeetingForSource(ctx context.Context, sourceID string) (meetings.Meeting, bool, error) {
	meeting, _, found, err := s.meetingRecordForSource(ctx, sourceID)
	return meeting, found, err
}

// MeetingRecordKindForSource reports whether a live meeting source is a spoken
// transcript segment or a user-authored note. It applies the same
// authentication as MeetingForSource.
func (s *Store) MeetingRecordKindForSource(ctx context.Context, sourceID string) (meetings.RecordKind, bool, error) {
	_, record, found, err := s.meetingRecordForSource(ctx, sourceID)
	return record.Record.Kind, found, err
}

func (s *Store) MeetingRecordForSource(ctx context.Context, sourceID string) (meetings.Meeting, meetings.StoredRecord, bool, error) {
	return s.meetingRecordForSource(ctx, sourceID)
}

var _ meetings.SourceRecordReader = (*Store)(nil)

func (s *Store) meetingRecordForSource(ctx context.Context, sourceID string) (meetings.Meeting, meetings.StoredRecord, bool, error) {
	if ctx == nil || !validHash(sourceID) {
		return meetings.Meeting{}, meetings.StoredRecord{}, false, meetings.ErrInvalid
	}
	var result meetings.Meeting
	var resultRecord meetings.StoredRecord
	found := false
	err := s.view(ctx, func(reader bolt.Reader) error {
		var err error
		result, resultRecord, found, err = s.meetingRecordForSourceReader(reader, sourceID)
		return err
	})
	if err != nil {
		return meetings.Meeting{}, meetings.StoredRecord{}, false, err
	}
	return result, resultRecord, found, nil
}

// meetingRecordForSourceReader also accepts a budget-accounting reader, so a
// scoped exact search authenticates membership within its own read budget and
// the same physical snapshot as the index postings.
func (s *Store) meetingRecordForSourceReader(reader bolt.Reader, sourceID string) (meetings.Meeting, meetings.StoredRecord, bool, error) {
	var result meetings.Meeting
	var resultRecord meetings.StoredRecord
	found := false
	o, live, err := s.getObservationReader(reader, sourceID)
	if err != nil || !live {
		return result, resultRecord, false, err
	}
	if o.AppID() != meetingAppID {
		return result, resultRecord, false, nil
	}
	raw, linked, err := s.readIndexValueReader(reader, meetingSourceNS, sourceID, 64)
	key := string(raw)
	clear(raw)
	if err != nil || !linked {
		return result, resultRecord, false, err
	}
	if !validHash(key) {
		return result, resultRecord, false, ErrCorrupt
	}
	if fenced, err := s.meetingFenceReader(reader, meetingRowFenceNS, key); err != nil {
		return result, resultRecord, false, err
	} else if fenced {
		return result, resultRecord, false, nil
	}
	row, live, err := s.meetingRowReader(reader, key)
	if err != nil {
		return result, resultRecord, false, err
	}
	if !live || row.SourceID != sourceID || o.Domain() != key+".meeting.local" || row.Bytes != len(o.Text()) {
		return result, resultRecord, false, ErrCorrupt
	}
	if fenced, err := s.meetingFenceReader(reader, meetingFenceNS, row.Record.SessionID); err != nil {
		return result, resultRecord, false, err
	} else if fenced {
		return result, resultRecord, false, nil
	}
	h, live, err := s.meetingHeaderReader(reader, row.Record.SessionID)
	if err != nil || !live {
		return result, resultRecord, false, err
	}
	if row.Sequence > h.LastSequence {
		return result, resultRecord, false, ErrCorrupt
	}
	order, linked, err := s.readIndexValueReader(reader, meetingOrderNS, meetingOrderID(h.Meeting.ID, row.Sequence), 64)
	matches := string(order) == key
	clear(order)
	if err != nil {
		return result, resultRecord, false, err
	}
	if !linked || !matches {
		return result, resultRecord, false, ErrCorrupt
	}
	record := row.Record
	switch record.Kind {
	case meetings.TranscriptFinal:
		record.Event.Text = o.Text()
	case meetings.UserNote:
		record.Note.Text = o.Text()
	default:
		return result, resultRecord, false, ErrCorrupt
	}
	if _, _, err := validateMeetingRecord(h, record); err != nil {
		return result, resultRecord, false, ErrCorrupt
	}
	result, resultRecord, found = h.Meeting, meetings.StoredRecord{Sequence: row.Sequence, Record: record, SourceID: sourceID}, true
	return result, resultRecord, found, nil
}
