package durable

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

func TestReplicaMissingContinuationDoesNotCreateEmptyStage(t *testing.T) {
	ctx := context.Background()
	s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x82), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(s.Close)
	header, parts, summary := makeStoredCapture(t, strings.Repeat("multipart synthetic capture ", 5000), time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC))
	if len(parts) < 2 {
		t.Fatal("fixture is not multipart")
	}
	publication := strings.Repeat("a", 64)
	if err := s.ApplyReplicaCapturePart(ctx, summary, publication, parts[1]); !errors.Is(err, ErrCaptureConflict) {
		t.Fatalf("missing prefix was not rejected: %v", err)
	}
	if err := s.view(ctx, func(r bolt.Reader) error {
		_, _, found, err := s.captureStageReader(r, header.CaptureID())
		if err != nil {
			return err
		}
		if found {
			t.Error("missing prefix created an orphan stage")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, part := range parts {
		if err := s.ApplyReplicaCapturePart(ctx, summary, publication, part); err != nil {
			t.Fatalf("valid continuation failed: %v", err)
		}
	}
	if _, found, err := s.GetCapture(ctx, summary.ContentID()); err != nil || !found {
		t.Fatalf("complete capture missing: found=%v err=%v", found, err)
	}
}
