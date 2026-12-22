package replica

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

type conflictCaptureImport struct{ *durable.Store }

func (s *conflictCaptureImport) ApplyReplicaCapturePart(context.Context, capture.CaptureSummary, string, capture.CapturePart) error {
	return durable.ErrCaptureConflict
}

func TestImporterPreservesBothAuthenticationAndApplicationFailures(t *testing.T) {
	ctx, folder, key := context.Background(), testdir.Private(t), testKey(t, "mixed import failures")
	good, corrupt, target := newDevice(t, folder, key), newDevice(t, folder, key), newDevice(t, folder, key)
	for _, source := range []*device{good, corrupt} {
		publishConsentTestCapture(t, source)
		if err := source.state.Update(func(s *State) { s.CaptureSyncEnabled = true }); err != nil {
			t.Fatal(err)
		}
		drainExport(t, source)
	}
	path := filepath.Join(folder, corrupt.state.Get().DeviceID, "captures", captureSegmentName(1))
	sealed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sealed[len(sealed)-1] ^= 1
	if err := os.WriteFile(path, sealed, 0600); err != nil {
		t.Fatal(err)
	}
	target.im.Store = &conflictCaptureImport{Store: target.store}
	result, err := target.im.Run(ctx)
	if !errors.Is(err, ErrAuth) || !errors.Is(err, ErrImportFailed) || result.Rejected != 2 {
		t.Fatalf("mixed failures were not retained: result=%+v err=%v", result, err)
	}
	for _, source := range []*device{good, corrupt} {
		if target.state.Get().CaptureImported[source.state.Get().DeviceID] != 0 {
			t.Fatal("a rejected device advanced its capture cursor")
		}
	}
}

func TestImporterDoesNotMisreportCaptureConflictAsWrongPassphrase(t *testing.T) {
	ctx, folder, key := context.Background(), testdir.Private(t), testKey(t, "capture conflict")
	source, target := newDevice(t, folder, key), newDevice(t, folder, key)
	publishConsentTestCapture(t, source)
	if err := source.state.Update(func(s *State) { s.CaptureSyncEnabled = true }); err != nil {
		t.Fatal(err)
	}
	drainExport(t, source)
	target.im.Store = &conflictCaptureImport{Store: target.store}
	result, err := target.im.Run(ctx)
	if !errors.Is(err, ErrImportFailed) || errors.Is(err, ErrAuth) {
		t.Fatalf("store conflict was reported as authentication failure: result=%+v err=%v", result, err)
	}
	if result.Rejected != 1 || target.state.Get().CaptureImported[source.state.Get().DeviceID] != 0 {
		t.Fatalf("rejected capture advanced its cursor: %+v", result)
	}
}
