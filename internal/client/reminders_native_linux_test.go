//go:build linux

package client

import (
	"context"
	"crypto/rand"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Closing the app has to stop the reminder scheduler it started. One left
// running keeps reading the clock for as long as the process lives.
func TestClosingTheAppStopsItsReminderScheduler(t *testing.T) {
	before := reminderSchedulersRunning()
	app, err := openLocalAppAt(context.Background(), filepath.Join(t.TempDir(), "Blur"), &bootstrapSecrets{values: make(map[string][]byte)}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	started := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if reminderSchedulersRunning() == before+1 {
			started = true
			break
		}
	}
	if !started {
		_ = app.Close()
		t.Fatalf("reminder schedulers running = %d after opening the app, want %d", reminderSchedulersRunning(), before+1)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	if after := reminderSchedulersRunning(); after != before {
		t.Fatalf("reminder schedulers running = %d after closing the app, want %d", after, before)
	}
}

// reminderSchedulersRunning counts the goroutines that are inside the Linux
// reminder scheduler loop.
func reminderSchedulersRunning() int {
	stacks := make([]byte, 1<<20)
	for {
		n := runtime.Stack(stacks, true)
		if n < len(stacks) {
			return strings.Count(string(stacks[:n]), "platform/linux.(*Notifications).run(")
		}
		stacks = make([]byte, 2*len(stacks))
	}
}
