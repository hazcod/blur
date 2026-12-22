package replica

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

func publishConsentTestCapture(t *testing.T, d *device) string {
	t.Helper()
	ctx := context.Background()
	builder, err := capture.NewCaptureBuilder("com.example.editor", "local", fmt.Sprintf("%064x", 123), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	var parts []capture.CapturePart
	sink := func(_ context.Context, batch []capture.CapturePart) error {
		parts = append(parts, batch...)
		return nil
	}
	if err := builder.Write(ctx, strings.Repeat("Private full capture text. ", 500), sink); err != nil {
		t.Fatal(err)
	}
	summary, err := builder.Finish(ctx, capture.CaptureComplete, sink)
	if err != nil {
		t.Fatal(err)
	}
	header := builder.Header()
	if err := d.store.BeginCapture(ctx, header); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AppendCaptureParts(ctx, header, parts); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.PublishCapture(ctx, summary); err != nil {
		t.Fatal(err)
	}
	return summary.ContentID()
}

func TestFullCaptureConsentEnablesSyncAndPersists(t *testing.T) {
	ctx, folder, key := context.Background(), testdir.Private(t), testKey(t, "capture enabled")
	a, b := newDevice(t, folder, key), newDevice(t, folder, key)
	id := publishConsentTestCapture(t, a)
	if err := a.state.Update(func(s *State) { s.CaptureSyncEnabled = true }); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenState(a.state.path)
	if err != nil || !reopened.Get().CaptureSyncEnabled {
		t.Fatalf("capture consent did not persist: %v", err)
	}
	drainExport(t, a)
	res, err := b.im.Run(ctx)
	if err != nil || res.CaptureParts == 0 {
		t.Fatalf("consented capture was not imported: %+v %v", res, err)
	}
	if _, found, err := b.store.GetCapture(ctx, id); err != nil || !found {
		t.Fatalf("consented capture missing: %t %v", found, err)
	}
}

func TestOptedInCaptureExportsInSamePassAsFinalObservationPage(t *testing.T) {
	ctx, folder, key := context.Background(), testdir.Private(t), testKey(t, "capture progress")
	a, b := newDevice(t, folder, key), newDevice(t, folder, key)
	id := publishConsentTestCapture(t, a)
	ordinary := observe(t, a, "New observation sharing the capture pass", time.Now().UTC())
	if err := a.state.Update(func(s *State) { s.CaptureSyncEnabled = true }); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{Writer: a.w}
	if err := runner.FlushNow(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.im.Run(ctx); err != nil || !has(t, b, ordinary) {
		t.Fatalf("observation was not imported: %v", err)
	}
	if _, found, err := b.store.GetCapture(ctx, id); err != nil || !found {
		t.Fatalf("capture waited for another timer: %t %v", found, err)
	}
}

func TestDisablingFullCaptureSyncPausesPendingWithoutBlockingOtherSync(t *testing.T) {
	ctx, folder, key := context.Background(), testdir.Private(t), testKey(t, "pending capture consent")
	a, b := newDevice(t, folder, key), newDevice(t, folder, key)
	id := publishConsentTestCapture(t, a)
	if err := a.state.Update(func(s *State) { s.CaptureSyncEnabled = true }); err != nil {
		t.Fatal(err)
	}
	checks := 0
	a.w.Fence = func() (func() bool, bool) { return func() bool { checks++; return checks == 1 }, true }
	if _, err := a.w.Flush(ctx); !errors.Is(err, ErrMemoryChanging) {
		t.Fatalf("fixture did not stage capture: %v", err)
	}
	if a.state.Get().CapturePending == nil {
		t.Fatal("fixture has no pending capture")
	}
	if err := a.state.Update(func(s *State) { s.CaptureSyncEnabled = false }); err != nil {
		t.Fatal(err)
	}
	a.w.Fence = nil
	ordinary := observe(t, a, "Still sync regular observations", time.Now().UTC())
	drainExport(t, a)
	drainExport(t, a)
	path := filepath.Join(folder, a.state.Get().DeviceID, "captures", captureSegmentName(1))
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("disabled pending capture published: %v", err)
	}
	if a.state.Get().CapturePending == nil {
		t.Fatal("disabled pending capture was lost")
	}
	if _, err := b.im.Run(ctx); err != nil || !has(t, b, ordinary) {
		t.Fatalf("ordinary sync blocked while capture paused: %v", err)
	}
	if err := a.state.Update(func(s *State) { s.CaptureSyncEnabled = true }); err != nil {
		t.Fatal(err)
	}
	drainExport(t, a)
	if _, err := b.im.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := b.store.GetCapture(ctx, id); err != nil || !found {
		t.Fatalf("reenabled pending capture did not arrive: %t %v", found, err)
	}
}

type blockedCaptureExport struct {
	*durable.Store
	started chan struct{}
}

type blockedCaptureValidation struct {
	*durable.Store
	started chan struct{}
}

func (s *blockedCaptureValidation) CurrentReplicaCaptureParts(ctx context.Context, items []durable.ExportedCapturePart) ([]bool, error) {
	close(s.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

func (s *blockedCaptureExport) ExportReplicaCaptureParts(ctx context.Context, device, cursor string, count, maxBytes int) (durable.ReplicaCaptureExportPage, error) {
	close(s.started)
	<-ctx.Done()
	return durable.ReplicaCaptureExportPage{}, ctx.Err()
}

func TestDisablingFullCaptureSyncCancelsInflightExport(t *testing.T) {
	ctx, folder, key := context.Background(), testdir.Private(t), testKey(t, "capture cancellation")
	a := newDevice(t, folder, key)
	publishConsentTestCapture(t, a)
	if err := a.state.Update(func(s *State) { s.CaptureSyncEnabled = true }); err != nil {
		t.Fatal(err)
	}
	blocked := &blockedCaptureExport{Store: a.store, started: make(chan struct{})}
	a.w.Store = blocked
	done := make(chan error, 1)
	go func() { _, err := a.w.Flush(ctx); done <- err }()
	select {
	case <-blocked.started:
	case <-time.After(5 * time.Second):
		t.Fatal("capture export did not start")
	}
	if err := a.state.Update(func(s *State) { s.CaptureSyncEnabled = false }); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) && !errors.Is(err, ErrDisabled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("capture export was not canceled")
	}
	path := filepath.Join(folder, a.state.Get().DeviceID, "captures", captureSegmentName(1))
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("capture published after consent was withdrawn: %v", err)
	}
}

func TestDisablingFullCaptureSyncCancelsStagedExportBeforePublication(t *testing.T) {
	ctx, folder, key := context.Background(), testdir.Private(t), testKey(t, "staged capture cancellation")
	a := newDevice(t, folder, key)
	publishConsentTestCapture(t, a)
	if err := a.state.Update(func(s *State) { s.CaptureSyncEnabled = true }); err != nil {
		t.Fatal(err)
	}
	blocked := &blockedCaptureValidation{Store: a.store, started: make(chan struct{})}
	a.w.Store = blocked
	done := make(chan error, 1)
	go func() { _, err := a.w.Flush(ctx); done <- err }()
	select {
	case <-blocked.started:
	case <-time.After(5 * time.Second):
		t.Fatal("staged capture was not validated")
	}
	if a.state.Get().CapturePending == nil {
		t.Fatal("capture was not staged")
	}
	if err := a.state.Update(func(s *State) { s.CaptureSyncEnabled = false }); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) && !errors.Is(err, ErrDisabled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("staged capture did not stop")
	}
	path := filepath.Join(folder, a.state.Get().DeviceID, "captures", captureSegmentName(1))
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("staged capture published after consent withdrawal: %v", err)
	}
	a.w.Store = a.store
	drainExport(t, a)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("paused capture replayed without consent: %v", err)
	}
}

func TestExistingSyncDoesNotExportFullCapturesWithoutSeparateConsent(t *testing.T) {
	ctx, folder, key := context.Background(), testdir.Private(t), testKey(t, "capture consent")
	a, b := newDevice(t, folder, key), newDevice(t, folder, key)
	id := publishConsentTestCapture(t, a)
	ordinary := observe(t, a, "Ordinary previously consented observation", time.Now().UTC())
	drainExport(t, a)
	// Capture sidecars are considered on a later pass after observation export.
	drainExport(t, a)
	res, err := b.im.Run(ctx)
	if err != nil || !has(t, b, ordinary) {
		t.Fatalf("ordinary sync stopped: %+v %v", res, err)
	}
	if _, found, err := b.store.GetCapture(ctx, id); err != nil || found {
		t.Fatalf("full capture exported without separate consent: found=%t %v", found, err)
	}
	path := filepath.Join(folder, a.state.Get().DeviceID, "captures", captureSegmentName(1))
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("full-capture segment was published: %v", err)
	}
}
