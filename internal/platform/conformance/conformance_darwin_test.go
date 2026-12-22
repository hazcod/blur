//go:build darwin

package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	"github.com/hazcod/blur/internal/platform"
	"github.com/hazcod/blur/internal/platform/darwin"
)

// The adapter asks the program's main thread for the frontmost app and waits
// for the answer. In the app that thread runs AppKit's run loop, which answers.
// A test program's main thread runs nothing of the kind. Where tests may read
// other apps, as on the CI runner, the adapter's question was answered only if
// the test happened to be running on the main thread itself; otherwise it
// waited until the whole test run timed out.
//
// So this test program is arranged like the app: its main thread runs the run
// loop for as long as the tests run, and the tests run on other threads.
func init() {
	// init functions run on the main thread; this keeps the main goroutine on it.
	runtime.LockOSThread()
}

func TestMain(m *testing.M) {
	turn, err := runLoopTurn()
	if err != nil {
		fmt.Fprintln(os.Stderr, "main run loop unavailable:", err)
		os.Exit(1)
	}
	exit := make(chan int, 1)
	go func() { exit <- m.Run() }()
	for {
		select {
		case code := <-exit:
			os.Exit(code)
		default:
			turn()
		}
	}
}

// runLoopTurn returns a function that lets the calling thread's run loop work
// for a moment: it answers what has been sent to the thread and comes back.
func runLoopTurn() (func(), error) {
	cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	var newString func(allocator uintptr, text string, encoding uint32) uintptr
	var runInMode func(mode uintptr, seconds float64, returnAfterSourceHandled bool) int32
	purego.RegisterLibFunc(&newString, cf, "CFStringCreateWithCString")
	purego.RegisterLibFunc(&runInMode, cf, "CFRunLoopRunInMode")
	const utf8 = 0x08000100 // kCFStringEncodingUTF8
	mode := newString(0, "kCFRunLoopDefaultMode", utf8)
	if mode == 0 {
		return nil, errors.New("default run loop mode unavailable")
	}
	// kCFRunLoopRunFinished: nothing has been sent to this thread yet, so the
	// loop has nothing to wait on and returns at once.
	const finished = 1
	return func() {
		if runInMode(mode, 0.01, false) == finished {
			time.Sleep(time.Millisecond)
		}
	}, nil
}

// threadCheck is an object whose one method notes whether it ran on the main
// thread.
var threadCheck struct {
	once      sync.Once
	err       error
	isMain    func() int32
	target    objc.ID
	selector  objc.SEL
	ranOnMain atomic.Int32
}

func loadThreadCheck() {
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		threadCheck.err = err
		return
	}
	purego.RegisterLibFunc(&threadCheck.isMain, lib, "pthread_main_np")
	// Foundation is what teaches an object to take a call on the main thread.
	if _, err := purego.Dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", purego.RTLD_NOW|purego.RTLD_GLOBAL); err != nil {
		threadCheck.err = err
		return
	}
	threadCheck.selector = objc.RegisterName("blurNoteThread:")
	class, err := objc.RegisterClass("BlurConformanceThreadCheck", objc.GetClass("NSObject"), nil, nil, []objc.MethodDef{{
		Cmd: threadCheck.selector,
		Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) {
			threadCheck.ranOnMain.Store(threadCheck.isMain())
		},
	}})
	if err != nil || class == 0 {
		threadCheck.err = errors.Join(errors.New("thread check class unavailable"), err)
		return
	}
	threadCheck.target = objc.Send[objc.ID](objc.Send[objc.ID](objc.ID(class), objc.RegisterName("alloc")), objc.RegisterName("init"))
	if threadCheck.target == 0 {
		threadCheck.err = errors.New("thread check object unavailable")
	}
}

// The main thread must answer what the tests' threads send to it, as it does
// in the app. This sends it the call the adapter makes to learn the frontmost
// app, with a method that only notes where it ran. It needs no permission, so
// it shows on any Mac what the runner's permission showed there.
func TestTheMainThreadAnswersCallsFromOtherThreads(t *testing.T) {
	threadCheck.once.Do(loadThreadCheck)
	if threadCheck.err != nil {
		t.Fatal(threadCheck.err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if threadCheck.isMain() == 1 {
		t.Fatal("a test is running on the main thread, which has to stay free to answer calls")
	}
	threadCheck.ranOnMain.Store(-1)
	answered := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		objc.Send[objc.ID](threadCheck.target, objc.RegisterName("performSelectorOnMainThread:withObject:waitUntilDone:"), threadCheck.selector, objc.ID(0), true)
		close(answered)
	}()
	select {
	case <-answered:
	case <-time.After(10 * time.Second):
		t.Fatal("the main thread did not answer a call from another thread: the adapter's probe would wait for good")
	}
	if threadCheck.ranOnMain.Load() != 1 {
		t.Fatal("the call was not answered on the main thread")
	}
}

func TestDarwinAdapterReportsEvidenceAndUsesPassiveActivationWait(t *testing.T) {
	adapter := darwin.New()
	defer func(close func() error) { _ = close() }(adapter.Close)
	report, err := adapter.Capability(context.Background())
	if err != nil || report.ID != "capture" || report.Evidence != "axui_element" || report.Validate() != nil {
		t.Fatalf("invalid capability report: %+v err=%v", report, err)
	}
	probe, err := adapter.Probe(context.Background())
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
