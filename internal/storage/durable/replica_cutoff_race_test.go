package durable

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestReplicaPartCannotStageAfterEditionDeletion(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x75), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	header, parts, summary := makeStoredCapture(t, strings.Repeat("replica preflight race ", 5000), time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC))
	err = s.applyReplicaCapturePart(ctx, summary, strings.Repeat("a", 64), parts[0], func() error {
		cutoff := header.CapturedAt().Add(time.Hour)
		if err := s.RecordTombstone(ctx, Tombstone{SourceID: summary.ContentID(), At: cutoff}); err != nil {
			return err
		}
		_, err := s.DeleteSourceRecordBeforeWithPrepare(ctx, summary.ContentID(), cutoff, true, nil)
		return err
	})
	if !errors.Is(err, ErrSourceDeleted) {
		t.Fatalf("expected source deletion, got %v", err)
	}
	if err := s.AppendCaptureParts(ctx, header, nil); !errors.Is(err, ErrCaptureConflict) {
		t.Fatalf("deleted source was staged after deletion: %v", err)
	}
}

func TestReplicaStageRejectsAppendAfterEditionDeletion(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x76), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	header, parts, summary := makeStoredCapture(t, strings.Repeat("replica append race ", 5000), time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC))
	stageCtx := context.WithValue(ctx, replicaCaptureEditionKey{}, summary.ContentID())
	if err := s.BeginCapture(stageCtx, header); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTombstone(ctx, Tombstone{SourceID: summary.ContentID(), At: header.CapturedAt().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendCaptureParts(stageCtx, header, parts[:1]); !errors.Is(err, ErrSourceDeleted) {
		t.Fatalf("append ignored deletion: %v", err)
	}
}
