package client

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/preferences"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

type nativePolicyStore struct{ writes, visits, segments int }

type nativeOriginPolicyStore struct {
	nativePolicyStore
	receipt chronicle.AcquisitionReceipt
}

func (s *nativeOriginPolicyStore) TryChronicleAcquisition(time.Time) (chronicle.AcquisitionReceipt, bool) {
	return s.receipt, true
}
func (s *nativeOriginPolicyStore) PutObservationAtWithChronicleOrigin(_ context.Context, _ capture.SanitizedObservation, _ time.Time, receipt chronicle.AcquisitionReceipt) (bool, error) {
	s.writes++
	return receipt == s.receipt, nil
}
func (s *nativeOriginPolicyStore) RecordObservationSightingWithChronicleOrigin(_ context.Context, _ capture.SanitizedObservation, _ time.Time, receipt chronicle.AcquisitionReceipt) (bool, error) {
	s.visits++
	return receipt == s.receipt, nil
}

func (*nativePolicyStore) EncryptedAtRest() bool { return true }
func (s *nativePolicyStore) PutObservation(context.Context, capture.SanitizedObservation) error {
	s.writes++
	return nil
}

func TestNativeCaptureOriginKeepsPolicyGateAndReceipt(t *testing.T) {
	ctx := context.Background()
	prefs, err := preferences.NewStore(filepath.Join(testdir.Private(t), "preferences.json"))
	if err != nil {
		t.Fatal(err)
	}
	config := preferences.DefaultConfig()
	config.CaptureEnabled = true
	if err := prefs.Save(ctx, config); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	spy := &nativeOriginPolicyStore{receipt: chronicle.AcquisitionReceipt{NotBefore: at}}
	sink := &nativeCaptureCommitSink{store: spy, preferences: prefs}
	o, _ := capture.SanitizeObservation("editor.app", "example.com", "Synthetic visible page content", 1024)
	receipt, available := sink.TryChronicleAcquisition(at)
	if !available || receipt != spy.receipt {
		t.Fatal("receipt was not forwarded")
	}
	if ok, err := sink.PutObservationAtWithChronicleOrigin(ctx, o, at, receipt); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := sink.RecordObservationSightingWithChronicleOrigin(ctx, o, at, receipt); err != nil || !ok {
		t.Fatal(ok, err)
	}
	config.CaptureEnabled = false
	if err := prefs.Save(ctx, config); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.PutObservationAtWithChronicleOrigin(ctx, o, at, receipt); err == nil {
		t.Fatal("disabled capture reached provenance writer")
	}
	if _, err := sink.RecordObservationSightingWithChronicleOrigin(ctx, o, at, receipt); err == nil {
		t.Fatal("disabled sighting reached provenance writer")
	}
	if spy.writes != 1 || spy.visits != 1 {
		t.Fatalf("policy allowed extra writes: %d %d", spy.writes, spy.visits)
	}
}
func (s *nativePolicyStore) PutObservationAt(context.Context, capture.SanitizedObservation, time.Time) error {
	s.writes++
	return nil
}
func (s *nativePolicyStore) RecordObservationSighting(context.Context, capture.SanitizedObservation, time.Time) error {
	s.visits++
	return nil
}
func (s *nativePolicyStore) PutActivitySegment(context.Context, activity.Segment) error {
	s.segments++
	return nil
}

func TestNativeCaptureCommitRechecksLatestPreferencesForEveryWrite(t *testing.T) {
	for _, mode := range []string{"disabled", "app", "domain", "default-disabled", "unknown-domain"} {
		t.Run(mode, func(t *testing.T) {
			prefs, err := preferences.NewStore(filepath.Join(testdir.Private(t), "preferences.json"))
			if err != nil {
				t.Fatal(err)
			}
			config := preferences.DefaultConfig()
			config.CaptureEnabled = true
			if err := prefs.Save(context.Background(), config); err != nil {
				t.Fatal(err)
			}
			spy := &nativePolicyStore{}
			sink := &nativeCaptureCommitSink{store: spy, preferences: prefs}
			domain := "example.test"
			if mode == "unknown-domain" {
				domain = ""
			}
			observation, err := capture.SanitizeObservation("com.kagi.kagimacos", domain, "Synthetic visible text", 1024)
			if err != nil {
				t.Fatal(err)
			}
			if err := sink.PutObservation(context.Background(), observation); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "disabled":
				config.CaptureEnabled = false
			case "app":
				config.ExcludedApps = []string{"com.kagi.kagimacos"}
			case "domain":
				config.ExcludedDomains = []string{"example.test"}
			case "default-disabled":
				config.CaptureDefaultDisabled = true
			case "unknown-domain":
				config.ExcludedDomains = []string{"private.test"}
			}
			if err := prefs.Save(context.Background(), config); err != nil {
				t.Fatal(err)
			}
			for _, write := range []func() error{
				func() error { return sink.PutObservation(context.Background(), observation) },
				func() error { return sink.PutObservationAt(context.Background(), observation, time.Now()) },
				func() error { return sink.RecordObservationSighting(context.Background(), observation, time.Now()) },
				func() error {
					_, err := sink.PutObservationAtWithChronicleOrigin(context.Background(), observation, time.Now(), chronicle.AcquisitionReceipt{})
					return err
				},
				func() error {
					_, err := sink.RecordObservationSightingWithChronicleOrigin(context.Background(), observation, time.Now(), chronicle.AcquisitionReceipt{})
					return err
				},
			} {
				var rejected *capture.CaptureError
				if err := write(); !errors.As(err, &rejected) || rejected.Code != capture.Excluded {
					t.Fatal("latest policy not enforced", err)
				}
			}
			if spy.writes != 1 || spy.visits != 0 {
				t.Fatal("policy-rejected capture reached storage")
			}
			if err := sink.PutActivitySegment(context.Background(), activity.Segment{AppID: observation.AppID(), Domain: domain}); err == nil || spy.segments != 0 {
				t.Fatal("policy-rejected pending segment reached storage")
			}
		})
	}
}

type blockingNativePolicyStore struct {
	nativePolicyStore
	entered chan struct{}
	release chan struct{}
}

func (s *blockingNativePolicyStore) PutObservationAt(ctx context.Context, _ capture.SanitizedObservation, _ time.Time) error {
	close(s.entered)
	select {
	case <-s.release:
		s.writes++
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func TestNativeCaptureCommitLinearizesPreferenceSaveWithWrite(t *testing.T) {
	ctx := context.Background()
	prefs, err := preferences.NewStore(filepath.Join(testdir.Private(t), "preferences.json"))
	if err != nil {
		t.Fatal(err)
	}
	config := preferences.DefaultConfig()
	config.CaptureEnabled = true
	if err := prefs.Save(ctx, config); err != nil {
		t.Fatal(err)
	}
	spy := &blockingNativePolicyStore{entered: make(chan struct{}), release: make(chan struct{})}
	sink := &nativeCaptureCommitSink{store: spy, preferences: prefs}
	observation, err := capture.SanitizeObservation("dev.herdr.app", "", "Synthetic", 1024)
	if err != nil {
		t.Fatal(err)
	}
	writeDone := make(chan error, 1)
	go func() { writeDone <- sink.PutObservationAt(ctx, observation, time.Now()) }()
	<-spy.entered
	config.ExcludedApps = []string{"dev.herdr.app"}
	saveDone := make(chan error, 1)
	go func() { saveDone <- prefs.Save(ctx, config) }()
	select {
	case err := <-saveDone:
		t.Fatal("preference Save passed in-flight commit", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(spy.release)
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	if err := <-saveDone; err != nil {
		t.Fatal(err)
	}
	if err := sink.PutObservation(ctx, observation); err == nil || spy.writes != 1 {
		t.Fatal("old admission survived successful preference Save")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := sink.PutObservation(canceled, observation); !errors.Is(err, context.Canceled) {
		t.Fatal("commit lost cancellation", err)
	}
}

func TestNativeVisualAcquisitionLinearizesPreferenceSaveAndHonorsCancellation(t *testing.T) {
	prefs, err := preferences.NewStore(filepath.Join(testdir.Private(t), "preferences.json"))
	if err != nil {
		t.Fatal(err)
	}
	config := preferences.DefaultConfig()
	config.CaptureEnabled = true
	if err := prefs.Save(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	admit := nativeCaptureVisualAdmission(prefs)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	released := make(chan error, 1)
	go func() {
		released <- admit(ctx, "dev.herdr.app", "", func(readCtx context.Context) error { close(entered); <-readCtx.Done(); return readCtx.Err() })
	}()
	<-entered
	config.CaptureEnabled = false
	saveDone := make(chan error, 1)
	go func() { saveDone <- prefs.Save(context.Background(), config) }()
	select {
	case err := <-saveDone:
		t.Fatal("Save overtook admitted pixel acquisition", err)
	case <-time.After(20 * time.Millisecond):
	}
	// Cancellation is independent of the preference lock, so pause can abort OCR
	// immediately rather than waiting for the policy write that is queued behind it.
	cancel()
	if err := <-released; !errors.Is(err, context.Canceled) {
		t.Fatal("visual acquisition ignored cancellation", err)
	}
	if err := <-saveDone; err != nil {
		t.Fatal(err)
	}
	reads := 0
	err = admit(context.Background(), "dev.herdr.app", "", func(context.Context) error { reads++; return nil })
	var rejected *capture.CaptureError
	if !errors.As(err, &rejected) || rejected.Code != capture.Excluded || reads != 0 {
		t.Fatal("old preference allowed pixel acquisition after Save", err)
	}
}

type nativeClockedOriginPolicyStore struct {
	nativeOriginPolicyStore
	at    time.Time
	calls int
}

func (s *nativeClockedOriginPolicyStore) TryChronicleAcquisitionNow() (time.Time, chronicle.AcquisitionReceipt, bool) {
	s.calls++
	return s.at, s.receipt, true
}
func TestNativeCaptureDoesNotBypassWrappedAcquisition(t *testing.T) {
	at := time.Now().UTC()
	spy := &nativeClockedOriginPolicyStore{nativeOriginPolicyStore: nativeOriginPolicyStore{receipt: chronicle.AcquisitionReceipt{NotBefore: at}}, at: at}
	sink := &nativeCaptureCommitSink{store: spy}
	_, receipt, ok := sink.TryChronicleAcquisitionNow()
	if !ok || receipt != spy.receipt || spy.calls != 0 {
		t.Fatalf("wrapper was bypassed: %+v %v calls=%d", receipt, ok, spy.calls)
	}
}
func TestNativeCaptureForwardsDirectStoreSnapshotClock(t *testing.T) {
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	sink := &nativeCaptureCommitSink{store: store}
	at, receipt, ok := sink.TryChronicleAcquisitionNow()
	if !ok || at.IsZero() || receipt.NotBefore.After(at) {
		t.Fatalf("direct store clock unavailable: %v %+v %v", at, receipt, ok)
	}
}

func TestNativePendingActivityCommitRechecksCapturePolicy(t *testing.T) {
	ctx := context.Background()
	prefs, err := preferences.NewStore(filepath.Join(testdir.Private(t), "preferences.json"))
	if err != nil {
		t.Fatal(err)
	}
	config := preferences.DefaultConfig()
	config.CaptureEnabled = true
	if err := prefs.Save(ctx, config); err != nil {
		t.Fatal(err)
	}
	store, err := durable.OpenDurable(filepath.Join(testdir.Private(t), "memory.db"), securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(store.Close)
	sink := &nativeCaptureCommitSink{store: store, preferences: prefs}
	if sink.AtomicPendingActivityOwner() != sink {
		t.Fatal("durable sink did not advertise atomic outbox commit")
	}
	at := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	segment := activity.Segment{ID: "policy-pending", WallStart: at, WallEnd: at.Add(time.Second), Duration: int64(time.Second), AppID: "reader.app"}
	if err := sink.StageActivitySegment(ctx, segment); err != nil {
		t.Fatal(err)
	}
	config.CaptureEnabled = false
	if err := prefs.Save(ctx, config); err != nil {
		t.Fatal(err)
	}
	if err := sink.PutPendingActivitySegment(ctx, segment); err == nil {
		t.Fatal("disabled capture accepted pending activity")
	}
	if rows, err := store.GetActivitySegments(ctx, []string{segment.ID}); err != nil || len(rows) != 0 {
		t.Fatalf("rejected activity published: %v %v", rows, err)
	}
	if err := sink.DiscardPendingActivityIfMatch(ctx, segment); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.PeekPendingActivity(ctx); err != nil || found {
		t.Fatalf("rejected row not discarded: %v %v", found, err)
	}
}
