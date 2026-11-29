package durable

import (
	"bytes"
	"context"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/hazcod/blur/internal/meetings"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

const (
	kindMeetingTitle       byte = 0x0e
	meetingTitleNS              = "voice-title-v1"
	meetingTitleMetaNS          = "voice-title-meta-v1"
	meetingTitleCursorID        = "backfill"
	meetingTitleScan            = 128
	meetingTitleProbeTerms      = 8
	meetingTitleProbeRows       = 24
)

var meetingTitlePostings = namePostingKind{kindMeetingTitle, meetingTitleNS}
var _ meetings.TitleSearcher = (*Store)(nil)

type meetingTitleCursor struct {
	After    uint64 `json:"after,omitempty"`
	Complete bool   `json:"complete"`
}

func (s *Store) meetingTitleCursorReader(r bolt.Reader) (meetingTitleCursor, error) {
	var cursor meetingTitleCursor
	data, found, err := s.readIndexValueReader(r, meetingTitleMetaNS, meetingTitleCursorID, 128)
	defer clear(data)
	if err != nil || !found {
		return cursor, err
	}
	if decodeCanonicalJSON(data, &cursor) != nil || cursor.After >= 1<<48 {
		return meetingTitleCursor{}, ErrCorrupt
	}
	return cursor, nil
}

func (tx *Tx) putMeetingTitlePostings(m meetings.Meeting) error {
	for _, word := range meetings.TitleWords(m.Title) {
		if err := tx.putPosting(meetingTitlePostings, word, m.ID); err != nil {
			return err
		}
	}
	return nil
}

func (tx *Tx) deleteMeetingTitlePostings(m meetings.Meeting) error {
	for _, word := range meetings.TitleWords(m.Title) {
		if err := tx.deletePosting(meetingTitlePostings, word, m.ID); err != nil {
			return err
		}
	}
	return nil
}

// MeetingTitleIndexPending never blocks store opening. New empty stores can
// mark the index complete atomically with their first meeting creation.
func (s *Store) MeetingTitleIndexPending(ctx context.Context) (bool, error) {
	if ctx == nil {
		return false, meetings.ErrInvalid
	}
	var pending bool
	err := s.view(ctx, func(r bolt.Reader) error {
		cursor, err := s.meetingTitleCursorReader(r)
		if err != nil || cursor.Complete {
			return err
		}
		directory, err := s.meetingDirectoryReader(r)
		if err != nil {
			return err
		}
		if cursor.After > directory.Last {
			return ErrCorrupt
		}
		pending = directory.Live != 0
		return nil
	})
	return pending, err
}

// IndexPendingMeetingTitles advances one bounded ordinal range per transaction.
// Existing and newly renamed meetings remain searchable after completion; new
// writes maintain the same postings while this cursor advances.
func (s *Store) IndexPendingMeetingTitles(ctx context.Context, maxBatches int) (bool, error) {
	if ctx == nil || maxBatches < 1 || maxBatches > 32 {
		return false, meetings.ErrInvalid
	}
	for round := 0; round < maxBatches; round++ {
		if err := ctx.Err(); err != nil {
			return true, err
		}
		done := false
		err := s.meetingUpdate(ctx, func(tx *Tx) error {
			tx.mu.Lock()
			defer tx.mu.Unlock()
			cursor, err := s.meetingTitleCursorReader(tx.writer)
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
			if cursor.After > directory.Last {
				return ErrCorrupt
			}
			for n := 0; n < meetingScanRows && cursor.After < directory.Last; n++ {
				cursor.After++
				raw, found, err := s.readIndexValueReader(tx.writer, meetingListNS, meetingListID(cursor.After), 64)
				id := string(raw)
				clear(raw)
				if err != nil {
					return err
				}
				if !found {
					continue
				}
				header, live, err := s.meetingHeaderReader(tx.writer, id)
				if err != nil {
					return err
				}
				if !live || header.Order != cursor.After {
					return ErrCorrupt
				}
				if err := tx.putMeetingTitlePostings(header.Meeting); err != nil {
					return err
				}
				break
			}
			cursor.Complete = cursor.After == directory.Last
			done = cursor.Complete
			return tx.putIndexValueLocked(meetingTitleMetaNS, meetingTitleCursorID, mustJSON(cursor))
		})
		if err != nil {
			return true, err
		}
		if done {
			return false, nil
		}
	}
	return s.MeetingTitleIndexPending(ctx)
}

// SearchMeetingTitles searches one bounded candidate page. The cursor pins the
// selected token and the opaque keyed suffix, so further pages can continue
// without exposing names or treating an incomplete prefix as exhaustive.
func (s *Store) SearchMeetingTitles(ctx context.Context, terms []string, cursor meetings.TitleCursor, limit int) (meetings.TitleSearchPage, error) {
	if ctx == nil || len(terms) == 0 || len(terms) > meetings.MaxMeetingTitleBytes || limit < 1 || limit > meetings.MaxPageRows {
		return meetings.TitleSearchPage{}, meetings.ErrInvalid
	}
	terms = append([]string(nil), terms...)
	slices.Sort(terms)
	terms = slices.Compact(terms)
	if len(terms) > meetings.MaxMeetingTitleBytes {
		return meetings.TitleSearchPage{}, nil
	}
	for _, term := range terms {
		if !utf8.ValidString(term) {
			return meetings.TitleSearchPage{}, meetings.ErrInvalid
		}
		if len(term) > meetings.MaxMeetingTitleBytes {
			return meetings.TitleSearchPage{}, nil
		}
		words := meetings.TitleWords(term)
		if len(words) != 1 || words[0] != term {
			return meetings.TitleSearchPage{}, nil
		}
	}
	if cursor.Term == "" && (cursor.After != "" || cursor.Query != "" || cursor.Revision != 0) || cursor.Term != "" && (!slices.Contains(terms, cursor.Term) || len(cursor.After) != 64 || len(cursor.Query) != 64) {
		return meetings.TitleSearchPage{}, meetings.ErrInvalid
	}
	if s == nil || s.state == nil {
		return meetings.TitleSearchPage{}, &storage.StoreError{Code: storage.Closed}
	}
	revision, stable := s.BeginVoicePublicationRead()
	if !stable || cursor.Term != "" && cursor.Revision != revision {
		return meetings.TitleSearchPage{}, meetings.ErrTitleCursorChanged
	}
	var suffix []byte
	if cursor.After != "" {
		var err error
		suffix, err = hex.DecodeString(cursor.After)
		if err != nil || hex.EncodeToString(suffix) != cursor.After {
			clear(suffix)
			return meetings.TitleSearchPage{}, meetings.ErrInvalid
		}
		defer clear(suffix)
	}
	var out meetings.TitleSearchPage
	err := s.view(ctx, func(r bolt.Reader) error {
		queryTerms := strings.Join(terms, "\x00")
		cursorDigest := func(term, after string, revision uint64) string {
			nonce := hex.EncodeToString(s.state.titleCursorNonce[:])
			return s.meetingDigest("title-query-v1", []byte(nonce+"\x00"+queryTerms+"\x00"+term+"\x00"+after+"\x00"+strconv.FormatUint(revision, 10)))
		}
		if cursor.Term != "" && cursor.Query != cursorDigest(cursor.Term, cursor.After, cursor.Revision) {
			return meetings.ErrInvalid
		}
		index, err := s.meetingTitleCursorReader(r)
		if err != nil {
			return err
		}
		if !index.Complete {
			d, err := s.meetingDirectoryReader(r)
			if err != nil {
				return err
			}
			if index.After > d.Last {
				return ErrCorrupt
			}
			if d.Live > 0 {
				out.IndexingPending = true
				return nil
			}
		}
		base := cursor.Term
		if base == "" {
			bestCount, bestMore := 0, true
			for _, term := range terms[:min(len(terms), meetingTitleProbeTerms)] {
				prefix := s.postingPrefix(meetingTitlePostings, term)
				entries, more, err := r.Scan(prefix, nil, meetingTitleProbeRows, 64<<10)
				clear(prefix)
				if err != nil {
					return mapStorePhysicalError(err)
				}
				count := len(entries)
				clearBoltEntries(entries)
				if count == 0 && !more {
					return nil
				}
				if base == "" || bestMore && !more || bestMore == more && count < bestCount {
					base, bestCount, bestMore = term, count, more
				}
			}
		}
		prefix := s.postingPrefix(meetingTitlePostings, base)
		defer clear(prefix)
		var after []byte
		if len(suffix) > 0 {
			after = append(bytes.Clone(prefix), suffix...)
			defer clear(after)
		}
		entries, more, err := r.Scan(prefix, after, meetingTitleScan, 64<<10)
		if err != nil {
			return mapStorePhysicalError(err)
		}
		defer clearBoltEntries(entries)
		for i, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if len(entry.Key) != len(prefix)+32 || len(entry.Value) > 256 {
				return ErrCorrupt
			}
			plain, err := s.open(entry.Key, meetingTitleNS, entry.Value)
			if err != nil {
				return ErrCorrupt
			}
			id := string(plain)
			clear(plain)
			expected := s.postingKey(meetingTitlePostings, base, id)
			valid := meetingID(id, 64) && bytes.Equal(expected, entry.Key)
			clear(expected)
			if !valid {
				return ErrCorrupt
			}
			header, live, err := s.meetingHeaderReader(r, id)
			if err != nil {
				return err
			}
			if !live {
				return ErrCorrupt
			}
			words := meetings.TitleWords(header.Meeting.Title)
			if !slices.Contains(words, base) {
				return ErrCorrupt
			}
			if slices.ContainsFunc(terms, func(term string) bool { return !slices.Contains(words, term) }) {
				continue
			}
			out.Meetings = append(out.Meetings, header.Meeting)
			if len(out.Meetings) == limit {
				out.More = more || i+1 < len(entries)
				if out.More {
					after := hex.EncodeToString(entry.Key[len(prefix):])
					out.Next = meetings.TitleCursor{Term: base, After: after, Query: cursorDigest(base, after, revision), Revision: revision}
				}
				return nil
			}
		}
		out.More = more
		if more && len(entries) > 0 {
			after := hex.EncodeToString(entries[len(entries)-1].Key[len(prefix):])
			out.Next = meetings.TitleCursor{Term: base, After: after, Query: cursorDigest(base, after, revision), Revision: revision}
		}
		return nil
	})
	if err != nil {
		return meetings.TitleSearchPage{}, err
	}
	if !s.PublishVoiceRead(revision, func() {}) {
		return meetings.TitleSearchPage{}, meetings.ErrTitleCursorChanged
	}
	return out, nil
}
