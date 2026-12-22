package durable

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestReplicaPartSkipsCoveredFamilyAndRetention(t *testing.T) {
	for _, mode := range []string{"family", "retention"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, err := OpenDurable(durableTestPath(t), durableTestKey(t, 0x81), CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			header, parts, summary := makeStoredCapture(t, strings.Repeat("replica source ", 5000), time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC))
			cutoff := header.CapturedAt().Add(time.Hour)
			if mode == "family" {
				err = s.RecordTombstone(ctx, Tombstone{SourceID: header.FamilyID(), At: cutoff})
			} else {
				_, err = s.DeleteCapturesBefore(ctx, &cutoff, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := s.ApplyReplicaCapturePart(ctx, summary, strings.Repeat("a", 64), parts[0]); err != nil {
				t.Fatalf("covered part should be skipped: %v", err)
			}
			if _, found, err := s.GetCapture(ctx, summary.ContentID()); err != nil || found {
				t.Fatalf("deleted capture exists: %v %v", found, err)
			}
		})
	}
}
