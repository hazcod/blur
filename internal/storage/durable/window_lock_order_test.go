package durable

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/testdir"
)

func TestWindowScansDoNotDeadlockWithWriterAndClose(t *testing.T) {
	if os.Getenv("BLUR_WINDOW_LOCK_CHILD") == "1" {
		testWindowScanLockOrder(t, os.Getenv("BLUR_WINDOW_LOCK_KIND"))
		return
	}
	for _, kind := range []string{"observations", "sources", "sources_cursor", "observations_erasure", "sources_erasure"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 17*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWindowScansDoNotDeadlockWithWriterAndClose$", "-test.timeout=15s")
			command.Env = append(os.Environ(), "BLUR_WINDOW_LOCK_CHILD=1", "BLUR_WINDOW_LOCK_KIND="+kind)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("window scan failed or deadlocked: %v\n%s", err, output)
			}
		})
	}
}

func TestWindowScanCancellationWhilePublicationBusy(t *testing.T) {
	for _, kind := range []string{"observations", "sources"} {
		for _, before := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: "_while_waiting", true: "_already_cancelled"}[before], func(t *testing.T) {
				s := openReplicaTestStore(t)
				at := time.Now().UTC().Truncate(time.Hour)
				request := storage.ObservationWindowRequest{Start: at, End: at.Add(time.Hour), Limit: 1, MaxBytes: storage.MaxObservationPageBytes}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				s.state.publicationMu.Lock()
				if before {
					cancel()
				}
				started, done := make(chan struct{}), make(chan error, 1)
				go func() {
					close(started)
					var err error
					if kind == "sources" {
						_, err = s.ListSourceEvidenceWindow(ctx, request)
					} else {
						_, err = s.ListObservationWindow(ctx, request)
					}
					done <- err
				}()
				<-started
				if !before {
					time.Sleep(20 * time.Millisecond)
					cancel()
				}
				select {
				case err := <-done:
					s.state.publicationMu.Unlock()
					if !errors.Is(err, context.Canceled) {
						t.Fatal("scan did not report cancellation", err)
					}
				case <-time.After(time.Second):
					s.state.publicationMu.Unlock()
					t.Fatalf("cancelled scan waited for publication lock (it ended with %v)", <-done)
				}
			})
		}
	}
}

type windowAdmissionSignalContext struct {
	context.Context
	entered chan struct{}
	checks  atomic.Int32
}

func (c *windowAdmissionSignalContext) Done() <-chan struct{} {
	// The second check occurs after a failed publication-lock attempt and
	// after the lifetime lease has been released for the admission wait.
	if c.checks.Add(1) == 2 {
		close(c.entered)
	}
	return c.Context.Done()
}

func TestWindowAdmissionDoesNotHoldLifetimeWhileWaitingForPublication(t *testing.T) {
	for _, kind := range []string{"observations", "sources"} {
		t.Run(kind, func(t *testing.T) {
			s := openReplicaTestStore(t)
			at := time.Now().UTC().Truncate(time.Hour)
			request := storage.ObservationWindowRequest{Start: at, End: at.Add(time.Hour), Limit: 1, MaxBytes: storage.MaxObservationPageBytes}
			ctx := &windowAdmissionSignalContext{Context: context.Background(), entered: make(chan struct{})}
			s.state.publicationMu.Lock()
			done := make(chan error, 1)
			go func() {
				var err error
				if kind == "sources" {
					_, err = s.ListSourceEvidenceWindow(ctx, request)
				} else {
					_, err = s.ListObservationWindow(ctx, request)
				}
				done <- err
			}()
			<-ctx.entered
			closed := make(chan error, 1)
			go func() { closed <- s.Close() }()
			select {
			case err := <-closed:
				if err != nil {
					s.state.publicationMu.Unlock()
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				s.state.publicationMu.Unlock()
				t.Fatalf("waiting window prevented close (it ended with %v)", <-closed)
			}
			select {
			case err := <-done:
				var closedErr *storage.StoreError
				if !errors.As(err, &closedErr) || closedErr.Code != storage.Closed {
					s.state.publicationMu.Unlock()
					t.Fatal("waiting window did not observe close", err)
				}
			case <-time.After(time.Second):
				s.state.publicationMu.Unlock()
				t.Fatalf("window did not observe close (it ended with %v)", <-done)
			}
			s.state.publicationMu.Unlock()
		})
	}
}

func testWindowScanLockOrder(t *testing.T, kind string) {
	s, err := OpenDurable(testdir.Private(t)+"/memory.db", securestore.OfflineFixtureKey(), CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Hour)
	request := storage.ObservationWindowRequest{Start: at, End: at.Add(time.Hour), Limit: 1, MaxBytes: storage.MaxObservationPageBytes}
	observation, err := capture.SanitizeObservation("editor.app", "example.test", "A source for the active window scan", 512)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutObservationAt(context.Background(), observation, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(kind, "sources") {
		summary := publishIndexedFixture(t, s, "A multipart source for the active window scan", at.Add(2*time.Minute))
		drainCaptureIndex(t, s)
		if kind == "sources_cursor" {
			ids, _, err := s.ListCaptureSourceIDs(context.Background(), summary.ContentID(), -1, 1)
			if err != nil || len(ids) != 1 {
				t.Fatal("missing multipart cursor", err)
			}
			request.BeforeCapturedAt, request.BeforeSourceID = at.Add(2*time.Minute), ids[0]
		}
	}
	scanCtx := &publicationFenceTestContext{Context: context.Background(), entered: make(chan struct{}), release: make(chan struct{})}
	scanDone := make(chan error, 1)
	go func() {
		var err error
		if strings.HasPrefix(kind, "sources") {
			_, err = s.ListSourceEvidenceWindow(scanCtx, request)
		} else {
			_, err = s.ListObservationWindow(scanCtx, request)
		}
		scanDone <- err
	}()
	<-scanCtx.entered
	if strings.HasSuffix(kind, "_erasure") {
		deleteDone := make(chan error, 1)
		go func() { deleteDone <- s.deleteSourceStaged(context.Background(), observation.ContentID(), nil) }()
		deadline := time.Now().Add(time.Second)
		for !s.state.deletionPending.Load() {
			if time.Now().After(deadline) {
				t.Fatal("source erasure did not begin")
			}
			time.Sleep(time.Millisecond)
		}
		close(scanCtx.release)
		if err := <-scanDone; !errors.Is(err, ErrDeletionPending) {
			t.Fatalf("window continued across erasure: %v", err)
		}
		if err := <-deleteDone; err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		return
	}
	writeDone := make(chan error, 1)
	writeEntered := make(chan struct{})
	go func() {
		// Update acquires this same lifetime lease before updateLocked.
		// Expose the boundary to deterministically queue Close after it.
		s.state.mu.RLock()
		close(writeEntered)
		err := s.updateLocked(context.Background(), func(*Tx) error { return nil })
		s.state.mu.RUnlock()
		writeDone <- err
	}()
	<-writeEntered
	deadline := time.Now().Add(time.Second)
	closeDone := make(chan error, 1)
	go func() { closeDone <- s.Close() }()
	for s.state.mu.TryRLock() {
		s.state.mu.RUnlock()
		if time.Now().After(deadline) {
			t.Fatal("close did not queue for lifetime lock")
		}
		time.Sleep(time.Millisecond)
	}
	close(scanCtx.release)
	if err := <-scanDone; err != nil {
		t.Fatal(err)
	}
	if err := <-writeDone; err != nil {
		var closed *storage.StoreError
		if !errors.As(err, &closed) || closed.Code != storage.Closed {
			t.Fatal(err)
		}
	}
	if err := <-closeDone; err != nil {
		t.Fatal(err)
	}
}
