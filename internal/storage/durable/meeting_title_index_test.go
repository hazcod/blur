package durable

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/meetings"
)

func titleFixtureMeeting(id, title string) meetings.Meeting {
	m := fixtureMeeting(id)
	m.Title = title
	return m
}

func allMeetingTitleIDs(t *testing.T, s *Store, terms ...string) []string {
	t.Helper()
	var cursor meetings.TitleCursor
	var ids []string
	seen := map[string]bool{}
	for {
		page, err := s.SearchMeetingTitles(context.Background(), terms, cursor, 17)
		if err != nil || page.IndexingPending {
			t.Fatalf("title search: %+v %v", page, err)
		}
		for _, m := range page.Meetings {
			if seen[m.ID] {
				t.Fatalf("duplicate meeting %q across pages", m.ID)
			}
			seen[m.ID] = true
			ids = append(ids, m.ID)
		}
		if !page.More {
			return ids
		}
		if page.Next == cursor || page.Next.Term == "" || page.Next.After == "" {
			t.Fatalf("non-advancing title cursor: %+v", page)
		}
		cursor = page.Next
	}
}

func TestMeetingTitleIndexCursorExpiresOnReopen(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x92)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for i := 0; i < 3; i++ {
		if err := s.PutMeeting(ctx, titleFixtureMeeting(fmt.Sprintf("reopen-%d", i), "Shared recording"), 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.SearchMeetingTitles(ctx, []string{"shared"}, meetings.TitleCursor{}, 1)
	if err != nil || !page.More || page.Next.Revision != 0 {
		t.Fatalf("expected cursor at initial revision: %+v, %v", page, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SearchMeetingTitles(ctx, []string{"shared"}, page.Next, 1); !errors.Is(err, meetings.ErrInvalid) {
		t.Fatalf("cursor accepted after reopening store: %v", err)
	}
	if got := allMeetingTitleIDs(t, s, "shared"); len(got) != 3 {
		t.Fatalf("fresh query after reopening lost titles: %v", got)
	}
}

func TestMeetingTitleIndexSelectiveLookupAndPagination(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x93)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	for i := 0; i < 160; i++ {
		m := titleFixtureMeeting(fmt.Sprintf("meeting-%03d", i), fmt.Sprintf("Shared planning item %03d", i))
		if i == 3 {
			m.Title = "Shared Quásar migration"
		}
		if err := s.PutMeeting(ctx, m, 0); err != nil {
			t.Fatal(i, err)
		}
	}
	if pending, err := s.MeetingTitleIndexPending(ctx); err != nil || pending {
		t.Fatal("fresh titles scheduled backfill", pending, err)
	}
	got := allMeetingTitleIDs(t, s, "shared", "quasar")
	if len(got) != 1 || got[0] != "meeting-003" {
		t.Fatalf("rare title drowned in common token: %v", got)
	}
	got = allMeetingTitleIDs(t, s, "shared")
	if len(got) != 160 {
		t.Fatalf("paging lost meeting titles: %d", len(got))
	}
	first, err := s.SearchMeetingTitles(ctx, []string{"shared"}, meetings.TitleCursor{}, 2)
	if err != nil || !first.More {
		t.Fatal("fixture did not produce a title cursor", first, err)
	}
	if _, err := s.SearchMeetingTitles(ctx, []string{"shared", "planning"}, first.Next, 2); err == nil {
		t.Fatal("cursor accepted a different query containing the same base token")
	}
	pair, err := s.SearchMeetingTitles(ctx, []string{"shared", "planning"}, meetings.TitleCursor{}, 2)
	if err != nil || !pair.More {
		t.Fatal("fixture did not produce a multi-term cursor", pair, err)
	}
	forged := pair.Next
	if forged.Term == "shared" {
		forged.Term = "planning"
	} else {
		forged.Term = "shared"
	}
	if _, err := s.SearchMeetingTitles(ctx, []string{"shared", "planning"}, forged, 2); err == nil {
		t.Fatal("cursor accepted a changed base token")
	}
	forged = pair.Next
	if forged.After[0] == '0' {
		forged.After = "1" + forged.After[1:]
	} else {
		forged.After = "0" + forged.After[1:]
	}
	if _, err := s.SearchMeetingTitles(ctx, []string{"shared", "planning"}, forged, 2); err == nil {
		t.Fatal("cursor accepted a changed continuation position")
	}
	if err := s.PutMeeting(ctx, titleFixtureMeeting("new-after-cursor", "Shared new meeting"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SearchMeetingTitles(ctx, []string{"shared"}, first.Next, 2); !errors.Is(err, meetings.ErrTitleCursorChanged) {
		t.Fatalf("cursor accepted a concurrent meeting change: %v", err)
	}
	if _, err := s.SearchMeetingTitles(ctx, []string{"shared"}, meetings.TitleCursor{Term: "other", After: strings.Repeat("a", 64)}, 2); err == nil {
		t.Fatal("cross-query cursor accepted")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("Quásar")) || bytes.Contains(data, []byte("migration")) {
		t.Fatal("title index left plaintext on disk")
	}
}

func TestMeetingTitleIndexBackfillResumesAcrossRenameAndDeletion(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x94)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	rows := []meetings.Meeting{
		titleFixtureMeeting("first", "Old quasar planning"),
		titleFixtureMeeting("deleted", "Deleted orchid planning"),
		titleFixtureMeeting("third", "Résumé launch"),
	}
	for _, m := range rows {
		if err := s.PutMeeting(ctx, m, 0); err != nil {
			t.Fatal(err)
		}
	}
	// Restore the schema-10 layout: headers remain, but title postings and
	// the new cursor have not been created yet.
	if err := s.meetingUpdate(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		for _, m := range rows {
			if err := tx.deleteMeetingTitlePostings(m); err != nil {
				return err
			}
		}
		return tx.deleteIndexValueLocked(meetingTitleMetaNS, meetingTitleCursorID)
	}); err != nil {
		t.Fatal(err)
	}
	if pending, err := s.MeetingTitleIndexPending(ctx); err != nil || !pending {
		t.Fatal("legacy title index not pending", pending, err)
	}
	page, err := s.SearchMeetingTitles(ctx, []string{"quasar"}, meetings.TitleCursor{}, 5)
	if err != nil || !page.IndexingPending || len(page.Meetings) != 0 {
		t.Fatal("incomplete index claimed coverage", page, err)
	}
	epoch, stable := s.BeginVoicePublicationRead()
	if !stable {
		t.Fatal("could not capture voice read authority")
	}
	if more, err := s.IndexPendingMeetingTitles(ctx, 1); err != nil || !more {
		t.Fatal("first bounded batch", more, err)
	}
	if !s.PublishVoiceRead(epoch, func() {}) {
		t.Fatal("title maintenance invalidated unchanged voice evidence")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	renamed := rows[0]
	renamed.Title, renamed.Revision = "New cobalt planning", 2
	if err := s.PutMeeting(ctx, renamed, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMeeting(ctx, rows[1].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.PutMeeting(ctx, titleFixtureMeeting("new", "New quasar review"), 0); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 16; i++ {
		more, err := s.IndexPendingMeetingTitles(ctx, 32)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
	}
	if pending, err := s.MeetingTitleIndexPending(ctx); err != nil || pending {
		t.Fatal("title backfill did not finish", pending, err)
	}
	for _, tc := range []struct {
		terms []string
		want  string
	}{
		{[]string{"quasar"}, "new"}, {[]string{"cobalt"}, "first"}, {[]string{"resume"}, "third"},
	} {
		got := allMeetingTitleIDs(t, s, tc.terms...)
		if len(got) != 1 || got[0] != tc.want {
			t.Fatalf("%v = %v, want %s", tc.terms, got, tc.want)
		}
	}
	if got := allMeetingTitleIDs(t, s, "orchid"); len(got) != 0 {
		t.Fatalf("deleted title survived: %v", got)
	}
	if err := s.DeleteMeeting(ctx, renamed.ID); err != nil {
		t.Fatal(err)
	}
	if got := allMeetingTitleIDs(t, s, "cobalt"); len(got) != 0 {
		t.Fatalf("erased renamed title survived: %v", got)
	}
}

func TestMeetingTitleIndexLongRenameAndErasureFitTransaction(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x95), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	words := func(start rune) string {
		var all []string
		for i := 0; i < 120; i++ {
			all = append(all, string(start+rune(i)))
		}
		return strings.Join(all, " ")
	}
	m := titleFixtureMeeting("long-title", words('一'))
	if err := s.PutMeeting(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	m.Title, m.Revision = words('丁'+300), 2
	if err := s.PutMeeting(ctx, m, 1); err != nil {
		t.Fatal(err)
	}
	record := meetings.Record{Key: m.ID + "/transcript/microphone/one", Kind: meetings.TranscriptFinal, SessionID: m.ID, Event: meetings.Event{Kind: meetings.Final, SessionID: m.ID, TrackID: "microphone", SegmentID: "one", Revision: 1, End: time.Second, Text: "One recorded source."}}
	receipt, err := s.Append(ctx, record)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteObservationRecord(ctx, receipt.SourceID); err != nil {
		t.Fatal(err)
	}
	if n := countPostings(t, s, kindMeetingTitle); n != 0 {
		t.Fatalf("last-source erasure left %d title postings", n)
	}
	other := titleFixtureMeeting("long-title-delete", m.Title)
	if err := s.PutMeeting(ctx, other, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMeeting(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if n := countPostings(t, s, kindMeetingTitle); n != 0 {
		t.Fatalf("meeting erasure left %d title postings", n)
	}
}

func TestMeetingTitleIndexContinuesPastEmptyCandidatePage(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x97), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	for i := 0; i < 160; i++ {
		if err := s.PutMeeting(ctx, titleFixtureMeeting(fmt.Sprintf("alpha-%03d", i), "Alpha listing"), 0); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 30; i++ {
		if err := s.PutMeeting(ctx, titleFixtureMeeting(fmt.Sprintf("bravo-%03d", i), "Bravo listing"), 0); err != nil {
			t.Fatal(err)
		}
	}
	// Choose a valid ID whose keyed alpha posting sorts near the end, without
	// exposing any plaintext order on disk.
	var bestID string
	var best []byte
	for i := 0; i < 2048; i++ {
		id := fmt.Sprintf("target-%04d", i)
		key := s.postingKey(meetingTitlePostings, "alpha", id)
		suffix := key[len(key)-32:]
		if best == nil || bytes.Compare(suffix, best) > 0 {
			bestID = id
			best = bytes.Clone(suffix)
		}
		clear(key)
	}
	if err := s.PutMeeting(ctx, titleFixtureMeeting(bestID, "Alpha bravo"), 0); err != nil {
		t.Fatal(err)
	}
	first, err := s.SearchMeetingTitles(ctx, []string{"alpha", "bravo"}, meetings.TitleCursor{}, 17)
	if err != nil || len(first.Meetings) != 0 || !first.More || first.Next.After == "" {
		t.Fatalf("candidate prefix did not disclose continuation: %+v %v", first, err)
	}
	second, err := s.SearchMeetingTitles(ctx, []string{"alpha", "bravo"}, first.Next, 17)
	if err != nil || len(second.Meetings) != 1 || second.Meetings[0].ID != bestID || second.More {
		t.Fatalf("later intersection was lost: %+v %v", second, err)
	}
}

func TestMeetingTitleIndexRejectsStaleAuthenticatedPosting(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x98), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	m := titleFixtureMeeting("stale-title", "Cobalt planning")
	if err := s.PutMeeting(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.meetingUpdate(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		return tx.putPosting(meetingTitlePostings, "quasar", m.ID)
	}); err != nil {
		t.Fatal(err)
	}
	page, err := s.SearchMeetingTitles(ctx, []string{"quasar"}, meetings.TitleCursor{}, 5)
	if !errors.Is(err, ErrCorrupt) || len(page.Meetings) != 0 {
		t.Fatalf("stale title posting became evidence: %+v %v", page, err)
	}
}
