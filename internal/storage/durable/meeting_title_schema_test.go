package durable

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/meetings"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestMeetingTitleSchemaTenUpgradePreservesHistoryAndRollsBack(t *testing.T) {
	path, key := durableTestPath(t), durableTestKey(t, 0x91)
	fixture := writeProcessingSchemaVersion(t, path, key, 10)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	payloads := processingSchemaPayloads(t, path)
	opened, err := openDurableWithHook(path, key, OpenExisting, func() error { return context.Canceled })
	if opened != nil {
		_ = opened.Close()
		t.Fatal("interrupted upgrade opened memory")
	}
	if !errors.Is(err, ErrMigration) {
		t.Fatalf("interrupted schema-10 upgrade: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed migration changed memory bytes")
	}
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	assertProcessingSchemaHistory(t, s, fixture)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(processingSchemaPayloads(t, path), payloads) {
		t.Fatal("schema-10 upgrade rewrote historical payloads")
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	assertProcessingSchemaHistory(t, s, fixture)
}

func TestMeetingTitleSchemaRejectsOlderReaderBeforeMutation(t *testing.T) {
	path, key := durableTestPath(t), durableTestKey(t, 0x92)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	state, err := newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{state: state}
	if err := old.readIdentityWithSchemaLimit(context.Background(), 10); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatalf("older reader admitted title index schema: %v", err)
	}
	if state.schemaVer != 0 || state.storeID != ([16]byte{}) {
		t.Fatal("old reader adopted the identity")
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("older reader changed memory bytes")
	}
}

func TestMeetingTitleSchemaTenKeepsVoiceHistoryThroughBackfill(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x96)
	writeSchemaVersionFixture(t, path, key, 10)
	state, err := newStoreState(key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.db, err = bolt.OpenExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{state: state}
	if err := old.readIdentityWithSchemaLimit(ctx, 10); err != nil {
		t.Fatal(err)
	}
	m := titleFixtureMeeting("legacy-voice", "Quasar migration")
	if err := old.PutMeeting(ctx, m, 0); err != nil {
		t.Fatal(err)
	}
	r := meetings.Record{Key: m.ID + "/transcript/microphone/one", Kind: meetings.TranscriptFinal, SessionID: m.ID, Event: meetings.Event{Kind: meetings.Final, SessionID: m.ID, TrackID: "microphone", SegmentID: "one", Revision: 1, End: time.Second, Text: "The deadline is Friday."}}
	receipt, err := old.Append(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.meetingUpdate(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		if err := tx.deleteMeetingTitlePostings(m); err != nil {
			return err
		}
		return tx.deleteIndexValueLocked(meetingTitleMetaNS, meetingTitleCursorID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	before := processingSchemaPayloads(t, path)
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	if saved, found, err := s.GetMeeting(ctx, m.ID); err != nil || !found || saved.RecordCount != 1 || saved.Title != m.Title {
		t.Fatal("meeting lost on upgrade", saved, found, err)
	}
	page, err := s.MeetingRecords(ctx, m.ID, meetings.PageRequest{})
	if err != nil || len(page.Records) != 1 || page.Records[0].SourceID != receipt.SourceID || page.Records[0].Record.Event.Text != r.Event.Text {
		t.Fatal("voice source lost on upgrade", page, err)
	}
	if pending, err := s.MeetingTitleIndexPending(ctx); err != nil || !pending {
		t.Fatal("old title was not scheduled for indexing", pending, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(processingSchemaPayloads(t, path), before) {
		t.Fatal("voice schema upgrade rewrote historical ciphertext")
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	if more, err := s.IndexPendingMeetingTitles(ctx, 32); err != nil || more {
		t.Fatal("voice title backfill", more, err)
	}
	got := allMeetingTitleIDs(t, s, "quasar")
	if len(got) != 1 || got[0] != m.ID {
		t.Fatal("legacy title was not recovered", got)
	}
	page, err = s.MeetingRecords(ctx, m.ID, meetings.PageRequest{})
	if err != nil || len(page.Records) != 1 || page.Records[0].SourceID != receipt.SourceID {
		t.Fatal("backfill altered voice history", page, err)
	}
}
