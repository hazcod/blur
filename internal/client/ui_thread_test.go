package client

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/golang-gui/goui/ui"

	"github.com/hazcod/blur/internal/platform/darwin"
	"github.com/hazcod/blur/internal/preferences"
	"github.com/hazcod/blur/internal/replica"
)

// returnsAtOnce runs a UI handler whose dependency is blocked; release lets it
// finish when it did wait, so the test can report instead of hanging.
func returnsAtOnce(t *testing.T, handler func(), release func()) {
	t.Helper()
	returned := make(chan struct{})
	go func() { handler(); close(returned) }()
	select {
	case <-returned:
	case <-time.After(time.Second):
		release()
		<-returned
		t.Fatal("handler blocked the UI thread")
	}
}

func TestAddAppMenuEnumeratesRunningAppsAtMostEveryTwoSeconds(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	calls := 0
	d := &desktop{
		appsClock:     func() time.Time { return now },
		enumerateApps: func() []darwin.Application { calls++; return nil },
	}
	draft := ""
	for range 20 {
		d.addAppMenu(&draft)
		now = now.Add(50 * time.Millisecond)
	}
	if calls != 1 {
		t.Fatalf("enumerated %d times within the window", calls)
	}
	now = now.Add(2 * time.Second)
	d.addAppMenu(&draft)
	if calls != 2 {
		t.Fatalf("enumerated %d times after the window", calls)
	}
}

func TestRestoreQuickHistoryReadsOffTheUIThread(t *testing.T) {
	app := &meetingOperationTestApp{posted: make(chan func(), 2)}
	release := make(chan struct{})
	d := &desktop{app: app, client: &Client{}, loadQuestions: func(context.Context, int) []string {
		<-release
		return []string{"older", "newer"}
	}}
	d.quickHistory.Record("stale")
	returnsAtOnce(t, d.restoreQuickHistory, func() { close(release) })
	if len(d.quickHistory.entries) != 0 {
		t.Fatalf("history not reset at once: %v", d.quickHistory.entries)
	}
	d.quickHistory.Record("asked meanwhile")
	close(release)
	app.finish(t)
	if want := []string{"older", "newer", "asked meanwhile"}; !slices.Equal(d.quickHistory.entries, want) {
		t.Fatalf("entries = %v", d.quickHistory.entries)
	}
}

func TestRestoreQuickHistoryDropsSupersededReads(t *testing.T) {
	for name, supersede := range map[string]func(*desktop){
		"restore":      (*desktop).restoreQuickHistory,
		"invalidation": (*desktop).invalidateMemoryViews,
	} {
		t.Run(name, func(t *testing.T) {
			app := &meetingOperationTestApp{posted: make(chan func(), 2)}
			release, first := make(chan struct{}), make(chan struct{}, 1)
			first <- struct{}{}
			d := &desktop{app: app, client: &Client{}}
			d.loadQuestions = func(context.Context, int) []string {
				select {
				case <-first:
					<-release
					return []string{"deleted"}
				default:
					return []string{"current"}
				}
			}
			d.restoreQuickHistory()
			for deadline := time.Now().Add(time.Second); len(first) > 0; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					close(release)
					t.Fatal("the loader never ran")
				}
			}
			want := []string(nil)
			supersede(d)
			if name == "restore" {
				app.finish(t)
				want = []string{"current"}
			}
			close(release)
			app.finish(t)
			if !slices.Equal(d.quickHistory.entries, want) {
				t.Fatalf("entries = %v", d.quickHistory.entries)
			}
		})
	}
}

// buttonsEnabled reads the declared Enabled flag of every button in a view tree.
func buttonsEnabled(view ui.View) []bool {
	var out []bool
	seen := map[uintptr]bool{}
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Interface:
			walk(v.Elem())
		case reflect.Pointer:
			if !v.IsNil() && !seen[v.Pointer()] {
				seen[v.Pointer()] = true
				walk(v.Elem())
			}
		case reflect.Slice:
			for i := range v.Len() {
				walk(v.Index(i))
			}
		case reflect.Struct:
			if v.Type() == reflect.TypeOf(ui.ButtonView{}) {
				out = append(out, v.FieldByName("ViewBase").FieldByName("viewBase").FieldByName("enabled").Bool())
			}
			for i := range v.NumField() {
				walk(v.Field(i))
			}
		}
	}
	walk(reflect.ValueOf(view))
	return out
}

func TestSyncSettingsChangesDoNotBlockUI(t *testing.T) {
	folder := filepath.Join("chosen", "folder")
	for _, tc := range []struct {
		name    string
		run     func(*desktop)
		message string
		applied func(replica.State) bool
	}{
		{"turn off", func(d *desktop) { d.syncToggle(false) }, "", func(st replica.State) bool { return !st.Enabled }},
		{"captures", func(d *desktop) { d.syncCaptureToggle(true) }, "", func(st replica.State) bool { return st.CaptureSyncEnabled }},
		{"folder", func(d *desktop) { d.syncFolderChosen(folder, nil, nil) }, "Folder chosen. Set the passphrase next.", func(st replica.State) bool { return st.FolderPath == folder }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c, _, _, _ := syncRecoveryFixture(t)
			if err := s.state.Update(func(st *replica.State) { st.FolderPath = "old" }); err != nil {
				t.Fatal(err)
			}
			app := &meetingOperationTestApp{posted: make(chan func(), 2)}
			d := &desktop{app: app, client: c, sync: &syncSettingsState{}}
			if !slices.Contains(buttonsEnabled(d.syncSettingsView()), true) {
				t.Fatal("idle sync controls are disabled")
			}
			s.control.Lock() // stands in for a pass, file write or Keychain call
			returnsAtOnce(t, func() { tc.run(d) }, s.control.Unlock)
			if !d.sync.busy || slices.Contains(buttonsEnabled(d.syncSettingsView()), true) {
				t.Fatal("pending change left the sync controls enabled")
			}
			s.control.Unlock()
			app.finish(t)
			if d.sync.busy || d.sync.message != tc.message || !tc.applied(s.state.Get()) {
				t.Fatalf("after release: busy=%v message=%q state=%+v", d.sync.busy, d.sync.message, s.state.Get())
			}
		})
	}
}

func TestQuickAskShortcutSaveDoesNotBlockUI(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "saved", true: "save failed"}[fail], func(t *testing.T) {
			c, store, path := logSettingsClient(t)
			entered, release := make(chan struct{}), make(chan struct{})
			unlocked := make(chan struct{})
			go func() {
				_ = store.WithConfig(context.Background(), func(preferences.Config) error { close(entered); <-release; return nil })
				close(unlocked)
			}()
			<-entered
			if fail {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			app := &meetingOperationTestApp{posted: make(chan func(), 2)}
			var registered []string
			previous := preferences.DefaultConfig()
			next := "" // off, always a valid choice
			d := &desktop{app: app, client: c, preferences: previous, registerHotkey: func(spec string, _ func()) error {
				if spec == "taken" {
					return errors.New("taken")
				}
				registered = append(registered, spec)
				return nil
			}}
			returnsAtOnce(t, func() { d.setQuickAskHotkey(next) }, func() { close(release) })
			if !d.loading || d.preferences.QuickAskHotkey != previous.QuickAskHotkey {
				t.Fatal("shortcut applied before it was saved")
			}
			close(release)
			<-unlocked
			app.finish(t)
			want, wantRegistered := next, []string{next}
			if fail {
				want, wantRegistered = previous.QuickAskHotkey, []string{next, previous.QuickAskHotkey}
			}
			if d.loading || d.preferences.QuickAskHotkey != want || !slices.Equal(registered, wantRegistered) || (d.quickUI.hotkeyStatus != "") != fail {
				t.Fatalf("shortcut=%q registered=%q status=%q", d.preferences.QuickAskHotkey, registered, d.quickUI.hotkeyStatus)
			}
		})
	}
}

func TestMeetingChangesPublishOncePerBurstAndNeverWhenIdle(t *testing.T) {
	const interval = 30 * time.Millisecond
	done, changes := make(chan struct{}), make(chan struct{}, 1)
	published, resume := make(chan struct{}, 8), make(chan struct{})
	returned := make(chan struct{})
	go func() {
		coalesceMeetingChanges(done, changes, interval, func() { published <- struct{}{}; <-resume })
		close(returned)
	}()
	quiet := func() {
		t.Helper()
		select {
		case <-published:
			t.Fatal("published without a new change")
		case <-time.After(4 * interval):
		}
	}
	await := func() {
		t.Helper()
		select {
		case <-published:
		case <-time.After(2 * time.Second):
			t.Fatal("change was not published")
		}
	}
	quiet()
	for range 5 {
		changes <- struct{}{}
	}
	await()
	changes <- struct{}{} // arrives while publishing
	resume <- struct{}{}
	await()
	resume <- struct{}{}
	quiet()
	close(done)
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("did not stop")
	}
}

// A sync change runs in the background, so it can land after the app began to
// shut down. The choice is still saved for the next launch, but it must not
// start a pass over a store that is being closed.
func TestSyncTurnedOnAfterShutdownDoesNotStartSyncing(t *testing.T) {
	s, _, _, _, _ := syncRecoveryFixture(t)
	if err := s.setEnabled(true); err != nil {
		t.Fatal(err)
	}
	if !s.runner.Running() {
		t.Fatal("turning sync on did not start it")
	}
	if err := s.setEnabled(false); err != nil {
		t.Fatal(err)
	}
	if s.runner.Running() {
		t.Fatal("turning sync off left it running")
	}
	s.Close()
	if err := s.setEnabled(true); err != nil {
		t.Fatal(err)
	}
	if s.runner.Running() {
		t.Fatal("sync was started after shutdown")
	}
	if !s.state.Get().Enabled {
		t.Fatal("the choice was not saved for the next launch")
	}
}
