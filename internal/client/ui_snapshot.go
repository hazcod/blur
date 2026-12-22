package client

import (
	"context"
	"crypto/rand"
	"image"
	"image/png"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hazcod/blur/internal/platform"
)

// uiSnapshotEnv names a developer-only mode: when set to a directory the app
// photographs its own windows into it, then quits. It is inert when unset.
const uiSnapshotEnv = "BLUR_UI_SNAPSHOT_DIR"

const uiSnapshotSettle = 700 * time.Millisecond

// uiSnapshotDir returns the requested output directory, or "" when the mode is
// off or unsupported on this OS.
func uiSnapshotDir() string {
	if !uiSnapshotSupported {
		return ""
	}
	return os.Getenv(uiSnapshotEnv)
}

// memorySecretStore keeps snapshot-mode keys in process memory so the mode
// never reads or writes the user's Keychain.
type memorySecretStore struct {
	mu     sync.Mutex
	values map[string][]byte
}

func (m *memorySecretStore) Capability(context.Context) (platform.CapabilityReport, error) {
	return platform.CapabilityReport{}, nil
}

func (m *memorySecretStore) Get(_ context.Context, key string, maxBytes int) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.values[key]
	if !ok {
		return nil, &platform.SecretStoreError{State: platform.SecretNotFound}
	}
	if maxBytes < 0 || len(v) > maxBytes {
		return nil, platform.ErrReadLimit
	}
	return append([]byte(nil), v...), nil
}

func (m *memorySecretStore) Put(_ context.Context, key string, v []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		m.values = map[string][]byte{}
	}
	m.values[key] = append([]byte(nil), v...)
	return nil
}

func (m *memorySecretStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, key)
	return nil
}

// openUISnapshotApp opens an empty throwaway store in a fresh temporary
// directory with an in-memory key. The real data directory, its instance lock,
// and the Keychain are never touched; the directory is removed on Close.
func openUISnapshotApp(ctx context.Context) (*LocalApp, error) {
	directory, err := os.MkdirTemp("", "blur-ui-snapshot-")
	if err != nil {
		return nil, ErrNotConfigured
	}
	app, err := openLocalAppAt(ctx, filepath.Join(directory, "Blur"), &memorySecretStore{}, rand.Reader, uiSnapshotNotifications)
	if err != nil {
		_ = os.RemoveAll(directory)
		return nil, err
	}
	release := app.releaseLock
	app.releaseLock = func() {
		if release != nil {
			release()
		}
		_ = os.RemoveAll(directory)
	}
	app.Client.uiSample = &uiSnapshotSample{seed: func(ctx context.Context) error { return app.seedUISnapshotSample(ctx, time.Now()) }}
	return app, nil
}

// startUISnapshotIfRequested schedules the snapshot run on the GUI thread. It
// does nothing unless BLUR_UI_SNAPSHOT_DIR is set.
func (d *desktop) startUISnapshotIfRequested() {
	dir := uiSnapshotDir()
	if d == nil || d.app == nil || dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		slog.Error("ui snapshot directory unavailable", "result", "failed")
		return
	}
	// Snapshot mode never captures the user's screen or shows menu items.
	d.preferences.CaptureEnabled = false
	d.preferences.MenuBarItemEnabled = false
	d.dashboardOpen = true
	d.quickUI.snapshotRun = true
	d.runUISnapshotSteps(dir, d.uiSnapshotSteps())
}

// inSnapshotRun is true while this process only photographs itself.
func (d *desktop) inSnapshotRun() bool { return d.quickUI.snapshotRun || snapshotMode() }

// uiSnapshotStep prepares one view and names its picture. A step without a
// name only prepares.
type uiSnapshotStep struct {
	name, window string
	prepare      func()
	busy         func() bool // still loading; nil for views that load nothing
	loaded       func()      // stages what needs the loads to be over
	skip         func() bool
	settle       time.Duration
	limit        time.Duration // longest wait for busy to clear
}

// uiSnapshotSteps lists a whole run: the empty store first, then the same app
// with invented sample content. Building the list changes nothing.
func (d *desktop) uiSnapshotSteps() []uiSnapshotStep {
	var steps []uiSnapshotStep
	for _, page := range desktopPages() {
		steps = append(steps, d.uiSnapshotPageStep(page, func() {
			if page == "Settings" {
				d.settingsGroup = settingsGroupCapture
			}
			d.activateSidebarPage(page)
		}))
	}
	steps = append(steps, uiSnapshotStep{name: "quick-panel", window: "quick", settle: uiSnapshotSettle, prepare: func() { d.openQuickPanel() }})
	steps = append(steps, d.uiSnapshotQuickSteps()...)
	for _, group := range uiSnapshotSettingsGroups() {
		// The path every link into a Settings group takes.
		steps = append(steps, d.uiSnapshotPageStep(group.file, func() { d.openSettings(group.name) }))
	}
	return append(steps, d.uiSnapshotSampleSteps()...)
}

func (d *desktop) uiSnapshotPageStep(name string, prepare func()) uiSnapshotStep {
	return uiSnapshotStep{name: name, window: "main", prepare: prepare, busy: d.uiSnapshotBusy, settle: uiSnapshotSettle, limit: uiSnapshotLoadLimit}
}

// uiSnapshotBusy reports whether any load a page starts is still running.
func (d *desktop) uiSnapshotBusy() bool {
	return d.loading || d.askLoading || d.todayLoading || d.todayRefreshPending || d.hourlyLoading ||
		d.memoryUI.loading || d.memoryUI.entryLoading || d.libraryLoading || d.tasksLoading || d.profileUI.loading ||
		d.powerChecking || d.setupChecks.voiceChecking || d.setupChecks.notificationChecking || d.modelDiscovery.checking
}

// Settings group snapshots (Capture is already covered by the plain Settings
// page step).
type uiSnapshotSettingsGroup struct{ file, name string }

func uiSnapshotSettingsGroups() []uiSnapshotSettingsGroup {
	return []uiSnapshotSettingsGroup{
		{"Settings-ai", settingsGroupAI},
		{"Settings-quick-ask", settingsGroupQuickAsk},
		{"Settings-connections", settingsGroupConnections},
		{"Settings-memory", settingsGroupMemory},
		{"Settings-privacy", settingsGroupPrivacy},
	}
}

const (
	uiSnapshotPoll      = 100 * time.Millisecond
	uiSnapshotLoadLimit = 5 * time.Second
	uiSnapshotSeedLimit = 30 * time.Second
)

// uiSnapshotWait calls done once busy reports false, or with true when it
// still reports busy after limit.
func uiSnapshotWait(after func(time.Duration, func()), busy func() bool, limit time.Duration, done func(timedOut bool)) {
	var waited time.Duration
	var check func()
	check = func() {
		switch {
		case busy == nil || !busy():
			done(false)
		case waited >= limit:
			done(true)
		default:
			waited += uiSnapshotPoll
			after(uiSnapshotPoll, check)
		}
	}
	check()
}

// runUISnapshotSteps prepares each view, waits for it to load and settle,
// snapshots its window, and quits after the last step. Every callback runs on
// the GUI thread.
func (d *desktop) runUISnapshotSteps(dir string, steps []uiSnapshotStep) {
	after := func(delay time.Duration, fn func()) { d.app.TimeoutFunc(delay, fn) }
	var run func(i int)
	run = func(i int) {
		if i >= len(steps) {
			d.app.Quit()
			return
		}
		step := steps[i]
		next := func() { run(i + 1) }
		if step.skip != nil && step.skip() {
			slog.Warn("ui snapshot skipped", "view", step.name)
			next()
			return
		}
		step.prepare()
		after(step.settle, func() {
			uiSnapshotWait(after, step.busy, step.limit, func(timedOut bool) {
				if timedOut {
					slog.Warn("ui snapshot still loading", "view", step.name)
				}
				photograph := func() {
					if step.name == "" {
						next()
						return
					}
					d.captureSnapshotStep(dir, step.name, step.window, next)
				}
				if step.loaded == nil {
					photograph()
					return
				}
				step.loaded()
				d.app.RequestUpdate()
				after(uiSnapshotSettle, photograph)
			})
		})
	}
	after(uiSnapshotSettle, func() { run(0) })
}

// captureSnapshotStep shows the window through GoUI's normal show path (so its
// content has been laid out and painted), forces a paint, waits about two
// frames and captures. A uniform image gets one retry after another update
// turn and a 300 ms wait; a still-uniform image is kept and logged.
func (d *desktop) captureSnapshotStep(dir, name, windowID string, next func()) {
	window := d.app.FindWindow(windowID)
	if window == nil {
		slog.Warn("ui snapshot failed", "view", name, "result", "failed")
		next()
		return
	}
	if windowID == "main" {
		// Never let the quick panel occlude a page capture.
		if quick := d.app.FindWindow("quick"); quick != nil {
			_ = quick.PlatformWindow().Hide()
		}
	}
	_ = window.Show()
	if windowID == "quick" && d.quickUI.snapshotRun {
		_ = orderWindowFrontQuietly(window.PlatformWindow().NativeHandle())
	}
	path := filepath.Join(dir, name+".png")
	capture := func() error {
		handle := window.PlatformWindow().NativeHandle()
		displayWindowNow(handle)
		return snapshotWindowToFile(handle, path)
	}
	finish := func(err error) {
		if err != nil {
			slog.Warn("ui snapshot failed", "view", name, "result", "failed")
		} else {
			slog.Info("ui snapshot written", "view", name, "result", "ok")
		}
		next()
	}
	d.app.RequestUpdate()
	d.app.TimeoutFunc(2*uiSnapshotFrame, func() {
		err := capture()
		if err != nil || !snapshotFileIsUniform(path) {
			finish(err)
			return
		}
		d.app.RequestUpdate()
		d.app.TimeoutFunc(uiSnapshotRetryWait, func() {
			err := capture()
			if err == nil && snapshotFileIsUniform(path) {
				slog.Warn("ui snapshot blank", "view", name)
			}
			finish(err)
		})
	})
}

const (
	uiSnapshotFrame     = 30 * time.Millisecond
	uiSnapshotRetryWait = 300 * time.Millisecond
)

func snapshotFileIsUniform(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func(close func() error) { _ = close() }(file.Close)
	img, err := png.Decode(file)
	return err == nil && isUniformImage(img)
}

// isUniformImage reports whether a 5x5 grid of samples are all one colour,
// which is what a window that never painted looks like.
func isUniformImage(img image.Image) bool {
	if img == nil {
		return false
	}
	bounds := img.Bounds()
	if bounds.Empty() {
		return false
	}
	var first [4]uint32
	for row := 0; row < 5; row++ {
		for col := 0; col < 5; col++ {
			x := bounds.Min.X + (bounds.Dx()-1)*col/4
			y := bounds.Min.Y + (bounds.Dy()-1)*row/4
			r, g, b, a := img.At(x, y).RGBA()
			sample := [4]uint32{r, g, b, a}
			if row == 0 && col == 0 {
				first = sample
			} else if sample != first {
				return false
			}
		}
	}
	return true
}
