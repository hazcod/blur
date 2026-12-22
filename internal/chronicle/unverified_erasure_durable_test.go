package chronicle_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/power"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

func TestUnverifiedHourCannotAcquireFreshFenceAfterErasure(t *testing.T) {
	for _, mode := range []string{"hour", "all", "unrelated"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
			if err != nil {
				t.Fatal(err)
			}
			defer func(close func() error) { _ = close() }(s.Close)
			start := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
			o, err := capture.SanitizeObservation("editor.app", "", "Retained pre-deletion content.", 1024)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.PutObservationAt(ctx, o, start.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			hour := chronicle.Hour{Start: start, End: start.Add(time.Hour), Evidence: []chronicle.Evidence{{Observation: o, At: start.Add(time.Minute), Salience: 10}}}
			switch mode {
			case "hour":
				err = s.DeleteChronicle(ctx, "hour:20261106T10Z")
			case "all":
				err = s.DeleteAllChronicles(ctx)
			case "unrelated":
				err = s.DeleteChronicle(ctx, "hour:20261106T11Z")
			}
			if err != nil {
				t.Fatal(err)
			}
			g := &acquiredEvidenceGenerator{}
			w := chronicle.NewWorker(s, durablePolicy{}, g, chronicle.WorkerConfig{Enabled: true, Provider: power.LocalProvider})
			defer w.Close()
			err = w.Process(ctx, hour)
			if mode == "unrelated" {
				if err != nil {
					t.Fatal("unrelated deletion blocked the hour", err)
				}
			} else {
				if !errors.Is(err, chronicle.ErrGenerationSuperseded) {
					t.Fatal("unverified hour obtained a new fence", err)
				}
				if g.calls.Load() != 0 {
					t.Fatal("unverified deleted hour reached the model")
				}
				if _, found, err := s.GetChronicle(ctx, "hour:20261106T10Z"); err != nil || found {
					t.Fatal("deleted recap restored", found, err)
				}
			}
		})
	}
}
