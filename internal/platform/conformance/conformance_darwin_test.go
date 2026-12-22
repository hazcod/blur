//go:build darwin

package conformance_test

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ebitengine/purego"

	"github.com/hazcod/blur/internal/platform"
	"github.com/hazcod/blur/internal/platform/darwin"
)

// The adapter asks the program's main thread for the frontmost app and waits
// for the answer. In the app, AppKit serves that thread. A test program has
// nothing on it: where tests may read other apps, as on the CI runner, the
// probe returned only if the test happened to be running on the main thread
// itself, and otherwise waited until the whole test run timed out.
//
// These tests therefore keep the main thread to themselves and make the
// adapter's probe from it.
func init() {
	// init functions run on the main thread; this keeps the main goroutine on it.
	runtime.LockOSThread()
}

var mainThreadCalls = make(chan func())

func TestMain(m *testing.M) {
	exit := make(chan int, 1)
	go func() { exit <- m.Run() }()
	for {
		select {
		case call := <-mainThreadCalls:
			call()
		case code := <-exit:
			os.Exit(code)
		}
	}
}

// onMainThread runs call on the main thread and waits for it. The call must
// not end the test: it runs outside the test's goroutine.
func onMainThread(call func()) {
	done := make(chan struct{})
	mainThreadCalls <- func() {
		defer close(done)
		call()
	}
	<-done
}

// The adapter's calls must be made on the main thread by arrangement, not by
// the luck of where the test happens to be running.
func TestAdapterCallsRunOnTheMainThread(t *testing.T) {
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	var isMainThread func() int32
	purego.RegisterLibFunc(&isMainThread, lib, "pthread_main_np")
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if isMainThread() == 1 {
		t.Fatal("a test is running on the main thread, which is kept for the adapter's calls")
	}
	var routed int32
	onMainThread(func() { routed = isMainThread() })
	if routed != 1 {
		t.Fatal("onMainThread ran its call on another thread")
	}
}

func TestDarwinAdapterReportsEvidenceAndUsesPassiveActivationWait(t *testing.T) {
	adapter := darwin.New()
	defer func(close func() error) { _ = close() }(adapter.Close)
	report, err := adapter.Capability(context.Background())
	if err != nil || report.ID != "capture" || report.Evidence != "axui_element" || report.Validate() != nil {
		t.Fatalf("invalid capability report: %+v err=%v", report, err)
	}
	var probe platform.CaptureProbe
	onMainThread(func() { probe, err = adapter.Probe(context.Background()) })
	if err != nil {
		var unavailable *platform.UnavailableError
		if !errors.As(err, &unavailable) || unavailable.Report != report {
			t.Fatalf("probe error = %v, want current unavailable report", err)
		}
	} else if probe.AppID == "" || !strings.HasPrefix(probe.TargetID, "darwin:") || probe.Domain != "" {
		t.Fatalf("probe exposed invalid or excess metadata: %+v", probe)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	event, err := adapter.Next(ctx)
	if err == nil {
		if event.Kind != "frontmost_app_changed" || event.TargetID != "" {
			t.Fatalf("unexpected activation event: %+v", event)
		}
	} else if !errors.Is(err, context.DeadlineExceeded) {
		var unavailable *platform.UnavailableError
		if !errors.As(err, &unavailable) || unavailable.Report != report {
			t.Fatalf("Next error = %v, want blocking event wait or current capability error", err)
		}
	}
}
