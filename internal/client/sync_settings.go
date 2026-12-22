package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golang-gui/goui/theme/modern"
	"github.com/golang-gui/goui/ui"

	"github.com/hazcod/blur/internal/deletion"
	"github.com/hazcod/blur/internal/platform"
	"github.com/hazcod/blur/internal/platform/darwin"
	"github.com/hazcod/blur/internal/replica"
	"github.com/hazcod/blur/internal/storage/durable"
)

// replicaKeySecret names the derived sync key in the OS secret store. It is
// never the device store key.
const replicaKeySecret = "replica-sync-key"

// replicaService wires the replica package to the app: state in
// <data dir>/replica/state.json, the derived key in the OS secret store and
// the sync folder behind a security-scoped bookmark.
type replicaService struct {
	control sync.Mutex
	// lifecycle orders a start against Close: a settings change runs in the
	// background and can arrive after shutdown began.
	lifecycle sync.Mutex
	closed    bool
	state     *replica.StateFile
	runner    *replica.Runner
	secrets   platform.SecretStore
	// notify posts one UI update; set when the Privacy page first renders.
	notify atomic.Pointer[func()]
}

// passDone is the runner's OnPass hook: it invalidates the UI once so the
// "Last backup" line updates without user interaction.
func (s *replicaService) passDone() {
	if f := s.notify.Load(); f != nil {
		(*f)()
	}
}

func (s *replicaService) invalidatePending() {
	if s == nil || s.state == nil {
		return
	}
	if err := s.state.InvalidateOutbox(); err != nil {
		slog.Warn("sync pending erasure failed", "result", "failed")
	}
	s.passDone()
}

// snapshotMode reports whether the UI snapshot run (throwaway store) is
// active; the runner must never start then.
func snapshotMode() bool { return uiSnapshotDir() != "" }

func newReplicaService(directory string, store *durable.Store, deleter *deletion.Service, client *Client, secrets platform.SecretStore) (*replicaService, error) {
	state, err := replica.OpenState(filepath.Join(directory, "replica", "state.json"))
	if err != nil {
		return nil, err
	}
	s := &replicaService{state: state, secrets: secrets}
	fence := func() (func() bool, bool) {
		epoch, stable := client.BeginMemoryRead()
		return func() bool { return client.MemoryReadCurrent(epoch) }, stable
	}
	s.runner = &replica.Runner{
		OnPass:   s.passDone,
		Writer:   &replica.Writer{Store: store, State: state, Resolve: s.resolve, Fence: fence},
		Importer: &replica.Importer{Store: store, Deleter: deleter, State: state, Resolve: s.resolve, Fence: fence, Changing: client.NotifyMemoryChanging, Stable: client.NotifyMemoryStable},
	}
	return s, nil
}

// resolve opens the chosen folder and loads the derived key.
func (s *replicaService) resolve(ctx context.Context) (replica.Target, error) {
	st := s.state.Get()
	if !st.Enabled {
		return replica.Target{}, replica.ErrDisabled
	}
	if st.FolderPath == "" {
		return replica.Target{}, replica.ErrFolderNotReady
	}
	if !st.KeySet || s.secrets == nil {
		return replica.Target{}, replica.ErrNoKey
	}
	key, err := s.secrets.Get(ctx, replicaKeySecret, replica.KeySize+1)
	if err != nil || len(key) != replica.KeySize {
		clear(key)
		return replica.Target{}, replica.ErrNoKey
	}
	dir, release, err := s.openFolder(st)
	if err != nil {
		clear(key)
		return replica.Target{}, err
	}
	if _, err := replica.LoadOrCreateRoot(dir); err != nil {
		release()
		clear(key)
		return replica.Target{}, err
	}
	return replica.Target{Dir: dir, Key: key, Release: release}, nil
}

// openFolder resolves the saved bookmark (or the plain path when there is
// none) and returns a release func that ends security-scoped access.
func (s *replicaService) openFolder(st replica.State) (string, func(), error) {
	if len(st.Bookmark) == 0 {
		return st.FolderPath, func() {}, nil
	}
	path, release, stale, err := darwin.ResolveBookmark(st.Bookmark)
	if err != nil {
		return "", nil, replica.ErrFolderNotReady
	}
	if stale {
		// Re-create from the resolved path while access is active. A failure
		// keeps the old bookmark, which still resolves, and retries next time.
		if fresh, berr := darwin.CreateBookmark(path); berr == nil {
			old := st.Bookmark
			if uerr := s.state.Update(func(cur *replica.State) {
				if bytes.Equal(cur.Bookmark, old) && cur.FolderPath == st.FolderPath {
					cur.Bookmark = fresh
				}
			}); uerr != nil {
				slog.Warn("sync bookmark refresh failed", "result", "failed")
			}
		} else {
			slog.Warn("sync bookmark refresh failed", "result", "failed")
		}
	}
	return path, release, nil
}

func (s *replicaService) start() {
	if s != nil && s.state.Get().Enabled && !snapshotMode() {
		s.startUnlessClosed()
	}
}

// startUnlessClosed starts the schedule, except after Close: the store is
// going away then, and the saved choice takes effect at the next launch.
func (s *replicaService) startUnlessClosed() {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	if !s.closed {
		s.runner.Start(context.Background())
	}
}

// Close flushes pending changes once and stops the schedule. Call before the
// store is closed.
func (s *replicaService) Close() {
	if s == nil {
		return
	}
	s.lifecycle.Lock()
	s.closed = true
	s.lifecycle.Unlock()
	s.notify.Store(nil) // the UI is going away; no more refresh requests
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	_ = s.runner.FlushNow(ctx)
	cancel()
	s.runner.Close()
}

// flushAsync writes pending changes without blocking the caller (capture
// pause). Failures are logged by the writer content-free.
func (s *replicaService) flushAsync() {
	if s == nil || !s.state.Get().Enabled {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = s.runner.FlushNow(ctx)
	}()
}

func (s *replicaService) setEnabled(enabled bool) error {
	s.control.Lock()
	defer s.control.Unlock()
	if err := s.state.Update(func(st *replica.State) { st.Enabled = enabled }); err != nil {
		return err
	}
	if enabled && !snapshotMode() {
		s.startUnlessClosed()
		s.runner.Poke()
	} else if !enabled && s.runner != nil {
		s.runner.Close()
	}
	return nil
}

// Sending complete app captures is separate consent: earlier versions said
// those captures stayed local, so an existing Sync setting cannot imply it.
func (s *replicaService) setCaptureSyncEnabled(enabled bool) error {
	if s == nil || s.state == nil {
		return replica.ErrDisabled
	}
	s.control.Lock()
	defer s.control.Unlock()
	if err := s.state.Update(func(st *replica.State) { st.CaptureSyncEnabled = enabled }); err != nil {
		return err
	}
	if s.runner != nil && s.state.Get().Enabled && !snapshotMode() {
		s.runner.Poke()
	}
	return nil
}

// setFolder stores the chosen folder. A different folder has a different salt
// and a fresh history, so the key and export progress reset.
func (s *replicaService) setFolder(path string, bookmark []byte) error {
	s.control.Lock()
	defer s.control.Unlock()
	previous := s.state.Get()
	changed := previous.FolderPath != path
	deviceID := previous.DeviceID
	if changed {
		var err error
		deviceID, err = replica.NewDeviceID()
		if err != nil {
			return err
		}
	}
	if err := s.state.Update(func(st *replica.State) {
		st.FolderPath, st.Bookmark = path, bookmark
		if changed {
			st.DeviceID = deviceID
			st.CaptureSyncEnabled = false
			st.CaptureLastSeq, st.CaptureCursor, st.CapturePending = 0, "", nil
			st.CaptureImported = nil
			st.Pending = nil
			st.ObservationCursor = nil
			st.KeySet = false
			st.ObsWatermark, st.TombWatermark, st.LastSeq = 0, 0, 0
			st.TombSequence = 0
			st.Imported, st.OtherDevices, st.LastBackupAt = nil, 0, time.Time{}
		}
	}); err != nil {
		return err
	}
	if changed {
		if err := s.state.InvalidateOutbox(); err != nil {
			return err
		}
	}
	if changed && previous.KeySet && s.secrets != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.secrets.Delete(ctx, replicaKeySecret)
		cancel()
	}
	return nil
}

// setPassphrase derives the key from the folder salt and stores it. The
// passphrase itself is never persisted.
func (s *replicaService) setPassphrase(ctx context.Context, passphrase string) error {
	s.control.Lock()
	defer s.control.Unlock()
	st := s.state.Get()
	if st.FolderPath == "" {
		return replica.ErrFolderNotReady
	}
	if s.secrets == nil {
		return replica.ErrNoKey
	}
	// Retire old-key operations before replacing the secret. If a subsequent
	// write fails, sync remains visibly unconfigured rather than publishing
	// with a secret that disagrees with its configuration snapshot.
	if err := s.state.Update(func(st *replica.State) { st.KeySet = false }); err != nil {
		return err
	}
	if err := s.state.InvalidateOutbox(); err != nil {
		return err
	}
	dir, release, err := s.openFolder(st)
	if err != nil {
		return err
	}
	defer release()
	root, err := replica.LoadOrCreateRoot(dir)
	if err != nil {
		return err
	}
	key, err := replica.DeriveKey(passphrase, root.Salt)
	if err != nil {
		return err
	}
	defer clear(key)
	if err := s.secrets.Put(ctx, replicaKeySecret, key); err != nil {
		return err
	}
	return s.state.Update(func(st *replica.State) { st.KeySet = true })
}

// flushReplica writes pending sync changes when capture is paused.
func (c *Client) flushReplica() {
	if c != nil {
		c.replica.flushAsync()
	}
}

// syncSettingsState is the Settings page's draft state for "Sync across Macs".
type syncSettingsState struct {
	passphrase string
	message    string
	busy       bool
}

// syncStatusLine summarizes sync for the Settings page. No content, only times
// and counts.
func syncStatusLine(st replica.State, now time.Time, failed bool) string {
	if st.OutboxInvalid {
		return "Sync is paused while pending data is cleared. Retry sync to finish."
	}
	if !st.Enabled {
		return "Off."
	}
	if st.FolderPath == "" {
		return "On. Choose a folder to start."
	}
	if !st.KeySet {
		return "On. Set a passphrase to start."
	}
	backup := "No backup yet."
	if !st.LastBackupAt.IsZero() {
		backup = "Last backup " + lastBackupWhen(st.LastBackupAt, now) + "."
	}
	line := backup + " " + otherDevicesLabel(st.OtherDevices)
	if failed {
		line += " The last sync did not finish. Blur will retry."
	}
	return line
}

// The day is named so an old backup cannot pass for today's.
func lastBackupWhen(at, now time.Time) string {
	at, now = at.In(time.Local), now.In(time.Local)
	day := func(t time.Time) string { return t.Format("2006-01-02") }
	clock := " at " + at.Format("15:04")
	switch {
	case day(at) == day(now):
		return "today" + clock
	case day(at) == day(now.AddDate(0, 0, -1)):
		return "yesterday" + clock
	case at.Year() == now.Year():
		return "on " + at.Format("2 January") + clock
	}
	return "on " + at.Format("2 January 2006") + clock
}

func otherDevicesLabel(n int) string {
	switch n {
	case 0:
		return "No other devices."
	case 1:
		return "1 other device."
	default:
		return strconv.Itoa(n) + " other devices."
	}
}

// syncActionMessage maps a failure to short, content-free guidance.
func syncActionMessage(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, replica.ErrNoKey):
		return "Set a passphrase first."
	case errors.Is(err, replica.ErrFolderNotReady):
		return "The sync folder is not available yet. Wait for it to finish syncing, then try again."
	case errors.Is(err, replica.ErrAuth):
		return "Another device uses a different passphrase, or a file was altered."
	case errors.Is(err, replica.ErrMemoryChanging):
		return "Memory is being changed. Try again in a moment."
	default:
		return "Sync could not finish. Blur will retry."
	}
}

// syncSettingsViews returns the "Sync across Macs" group, or nothing when this
// build has no replica service.
func (d *desktop) syncSettingsViews() []ui.View {
	if d == nil || d.client == nil || d.client.replica == nil {
		return nil
	}
	return []ui.View{d.syncSettingsView()}
}

func (d *desktop) syncSettingsView() ui.View {
	if d.sync == nil {
		d.sync = &syncSettingsState{}
	}
	service := d.client.replica
	if service.notify.Load() == nil {
		app := d.app
		hook := func() { app.Post(app.RequestUpdate) }
		service.notify.Store(&hook)
	}
	st := service.state.Get()
	rows := []ui.View{
		wrapLabel("Sync across Macs").Style(styleSectionTitle),
		wrapLabel("Blur writes sealed, encrypted change files to a folder that iCloud Drive or another sync service carries, and imports the files your other Macs write. Activity and time recaps stay on each Mac.").Style(styleMeta),
		wrapLabel("Sync sends notes and captured text, which can include an entire short page or window. If you include full app captures, Blur also sends previously saved and future full-document captures from this Mac. Captures sent by another Mac can be imported.").Style(styleMeta),
		wrapLabel("A previous version could send full app captures without displaying this choice. Turning it off stops future sends; files already in the folder remain.").Style(styleMeta),
		wrapLabel(syncStatusLine(st, time.Now(), service.runner.LastPassFailed())).Style(modern.MutedText),
	}
	toggle := primaryButton("Turn on")
	if st.Enabled {
		toggle = secondaryButton("Turn off")
	}
	folderLabel := "Choose folder…"
	if st.FolderPath != "" {
		folderLabel = "Change folder…"
	}
	rows = append(rows, ui.HBox(
		toggle.Enabled(!d.sync.busy).OnClick(func() { d.syncToggle(!st.Enabled) }),
		flatButton(folderLabel).Enabled(!d.sync.busy).OnClick(d.syncChooseFolder),
	).Spacing(8))
	captureAction, captureStatus := "Include full app captures", "Full app captures: Not sent from this Mac"
	if st.CaptureSyncEnabled {
		captureAction, captureStatus = "Stop sending full app captures", "Full app captures: Included when Sync is on"
	}
	rows = append(rows, wrapLabel(captureStatus).Style(styleMeta), secondaryButton(captureAction).Enabled(!d.sync.busy && st.FolderPath != "").OnClick(func() { d.syncCaptureToggle(!st.CaptureSyncEnabled) }))
	if st.FolderPath != "" {
		rows = append(rows, wrapLabel(st.FolderPath).Style(styleMeta))
	}
	passphraseButton := secondaryButton("Set passphrase")
	if st.KeySet {
		rows = append(rows, wrapLabel("Passphrase set").Style(styleMeta))
	}
	rows = append(rows,
		ui.TextInput().Text(d.sync.passphrase).Placeholder("Sync passphrase (same on every Mac)").Obscured(true).Enabled(!d.sync.busy && st.FolderPath != "").OnText(func(value string) {
			d.sync.passphrase = value
			d.app.RequestUpdate()
		}),
		passphraseButton.Enabled(!d.sync.busy && st.FolderPath != "" && d.sync.passphrase != "").OnClick(d.syncSetPassphrase),
		secondaryButton("Import now").Enabled(!d.sync.busy && st.Enabled && st.KeySet).OnClick(d.syncImportNow),
	)
	if d.sync.message != "" {
		rows = append(rows, wrapLabel(d.sync.message).Style(modern.MutedText))
	}
	return surfaceBox(14, 8, hugButtons(rows)...)
}

// syncFinish clears the busy flag and shows a content-free message.
func (d *desktop) syncFinish(err error, done string) {
	d.app.Post(func() {
		d.sync.busy = false
		d.sync.message = done
		if err != nil {
			d.sync.message = syncActionMessage(err)
		}
		d.app.RequestUpdate()
	})
}

// syncApply runs one settings change off the UI thread: it can wait for a sync
// pass, a file write or the Keychain.
func (d *desktop) syncApply(done string, change func() error) {
	d.sync.busy, d.sync.message = true, ""
	d.app.RequestUpdate()
	go func() { d.syncFinish(change(), done) }()
}

func (d *desktop) syncToggle(enable bool) {
	service := d.client.replica
	d.syncApply("", func() error {
		err := service.setEnabled(enable)
		if err != nil {
			slog.Warn("sync toggle failed", "result", "failed")
		}
		return err
	})
}

func (d *desktop) syncCaptureToggle(enable bool) {
	service := d.client.replica
	d.syncApply("", func() error {
		err := service.setCaptureSyncEnabled(enable)
		if err != nil {
			slog.Warn("capture sync toggle failed", "result", "failed")
		}
		return err
	})
}

// syncChooseFolder runs on the UI thread (a button click).
func (d *desktop) syncChooseFolder() {
	service := d.client.replica
	home, _ := os.UserHomeDir()
	requestSyncFolder(d.app, darwin.DefaultFolderStart(home, service.state.Get().FolderPath), d.syncFolderChosen)
}

// syncFolderChosen runs on the UI thread once the picker returns; platform
// pickers may deliver the result from a callback.
func (d *desktop) syncFolderChosen(path string, bookmark []byte, err error) {
	service := d.client.replica
	switch {
	case errors.Is(err, errSyncFolderCancelled):
		return
	case err != nil:
		d.sync.message = "The folder could not be opened. Choose another one."
	default:
		d.syncApply("Folder chosen. Set the passphrase next.", func() error { return service.setFolder(path, bookmark) })
		return
	}
	d.app.RequestUpdate()
}

func (d *desktop) syncSetPassphrase() {
	service := d.client.replica
	passphrase := d.sync.passphrase
	d.sync.passphrase, d.sync.busy, d.sync.message = "", true, "Setting passphrase…"
	d.app.RequestUpdate()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err := service.setPassphrase(ctx, passphrase)
		passphrase = ""
		if err == nil {
			service.runner.Poke()
		}
		d.syncFinish(err, "Passphrase saved.")
	}()
}

func (d *desktop) syncImportNow() {
	service := d.client.replica
	d.sync.busy, d.sync.message = true, "Importing…"
	d.app.RequestUpdate()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		res, err := service.runner.ImportNow(ctx)
		d.syncFinish(err, fmt.Sprintf("Imported %d new items.", res.Observations+res.Tombstones))
	}()
}
