package durable

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestPendingNoteWorkCommitsReopensAndErasesWithSource(t *testing.T) {
	t.Setenv("TZ", "Europe/Brussels")
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x7f)
	s, err := OpenDurable(path, key, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	text := "Private sample note pending model interpretation."
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", text, notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNoteForProcessing(ctx, source, at); err != nil {
		t.Fatal(err)
	}
	page, err := s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 1 || page.Items[0].SourceID != source.ContentID() || page.Items[0].Date != "2026-11-22" || !page.Items[0].At.Equal(at) {
		t.Fatalf("note and processing intent were not saved together: %+v %v", page, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(onDisk), text) || strings.Contains(string(onDisk), source.ContentID()) {
		t.Fatal("note or work identifier appeared in plaintext storage")
	}
	s, err = OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	page, err = s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 1 || page.Items[0].SourceID != source.ContentID() {
		t.Fatalf("work did not survive reopening: %+v %v", page, err)
	}
	if err := s.DeleteObservationRecord(ctx, source.ContentID()); err != nil {
		t.Fatal(err)
	}
	if err := s.AcknowledgeNoteWork(ctx, page.Items[0]); err != nil {
		t.Fatal(err)
	}
	page, err = s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("source erasure left pending work: %+v %v", page, err)
	}
}

func TestNoteWorkSchemaUpgradesThirteenAndRejectsOlderReaders(t *testing.T) {
	ctx := context.Background()
	path, key := durableTestPath(t), durableTestKey(t, 0x81)
	fixture := writeProcessingSchemaVersion(t, path, key, 13)
	beforeUpgrade, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	payloads := processingSchemaPayloads(t, path)
	interrupted, err := openDurableWithHook(path, key, OpenExisting, func() error { return context.Canceled })
	if interrupted != nil || !errors.Is(err, ErrMigration) {
		t.Fatalf("interrupted upgrade was admitted: %v", err)
	}
	afterInterrupted, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(beforeUpgrade, afterInterrupted) {
		t.Fatal("interrupted upgrade changed existing memory")
	}
	s, err := OpenDurable(path, key, OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	if s.state.schemaVer != 14 {
		t.Fatalf("schema was not upgraded: %d", s.state.schemaVer)
	}
	assertProcessingSchemaHistory(t, s, fixture)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(processingSchemaPayloads(t, path), payloads) {
		t.Fatal("schema upgrade rewrote historical encrypted payloads")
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
	older := &Store{state: state}
	if err := older.readIdentityWithSchemaLimit(ctx, 13); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatalf("schema-13 reader admitted note work: %v", err)
	}
	if err := older.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("older reader changed upgraded memory")
	}
}

func TestPendingNoteWorkCoalescesDaysAndAcknowledgesExactReceipt(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x80), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "A repeated note.", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, when := range []time.Time{at, at.Add(time.Minute), at.Add(24 * time.Hour)} {
		if err := s.SaveNoteForProcessing(ctx, source, when); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 2 || page.Items[0].Date != "2026-11-20" || !page.Items[0].At.Equal(at) || page.Items[1].Date != "2026-11-21" {
		t.Fatalf("wrong coalesced work: %+v %v", page, err)
	}
	stale := page.Items[0]
	stale.At = stale.At.Add(time.Minute)
	if err := s.AcknowledgeNoteWork(ctx, stale); err != nil {
		t.Fatal(err)
	}
	remaining, err := s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(remaining.Items) != 2 {
		t.Fatalf("stale acknowledgement removed work: %+v %v", remaining, err)
	}
	if err := s.AcknowledgeNoteWork(ctx, page.Items[0]); err != nil {
		t.Fatal(err)
	}
	remaining, err = s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(remaining.Items) != 1 || remaining.Items[0].Date != "2026-11-21" {
		t.Fatalf("acknowledgement lost another day: %+v %v", remaining, err)
	}
	if err := s.AcknowledgeNoteWork(ctx, page.Items[1]); err != nil {
		t.Fatal(err)
	}
	remaining, err = s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(remaining.Items) != 0 {
		t.Fatalf("acknowledged work remained: %+v %v", remaining, err)
	}
}

func TestNoteRevisionRetiresOldWorkAndErasesNewWork(t *testing.T) {
	t.Setenv("TZ", "UTC")
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x82), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	first, err := s.CreateNoteDocumentForProcessing(ctx, "First revision", at)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 1 || page.Items[0].SourceID != first.SourceID {
		t.Fatalf("first revision was not queued: %+v %v", page, err)
	}
	second, err := s.UpdateNoteDocumentForProcessing(ctx, first.ID, first.Revision, "Second revision", at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AcknowledgeNoteWork(ctx, page.Items[0]); err != nil {
		t.Fatal(err)
	}
	page, err = s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 1 || page.Items[0].SourceID != second.SourceID {
		t.Fatalf("revision work was lost or old work remained: %+v %v", page, err)
	}
	if err := s.DeleteNoteDocument(ctx, second.ID, second.Revision); err != nil {
		t.Fatal(err)
	}
	page, err = s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("document erasure left work: %+v %v", page, err)
	}
}

func TestRetentionErasesPendingNoteWork(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x83), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	source, err := capture.SanitizeObservation("sh.blur.notes", "local", "Note that has expired.", notes.MaxNoteBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveNoteForProcessing(ctx, source, at); err != nil {
		t.Fatal(err)
	}
	deleted, err := s.DeleteObservationRecordBefore(ctx, source.ContentID(), at.Add(time.Hour), false, nil)
	if err != nil || !deleted {
		t.Fatalf("retention did not delete source: deleted=%t err=%v", deleted, err)
	}
	page, err := s.PendingNoteWork(ctx, "", 1)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("retention left source-linked work: %+v %v", page, err)
	}
}
