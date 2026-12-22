package replica

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/deletion"
	"github.com/hazcod/blur/internal/securestore"
	"github.com/hazcod/blur/internal/storage/durable"
	"github.com/hazcod/blur/internal/testdir"
)

func TestMultipartImportContinuesAfterStoreAndStateReopen(t *testing.T) {
	ctx := context.Background()
	folder, key := testdir.Private(t), testKey(t, "restart multipart")
	source, target := newDevice(t, folder, key), newDevice(t, folder, key)
	path := filepath.Join(testdir.Private(t), "memory.db")
	store, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	del, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.im.Store, target.im.Deleter = store, del
	at := time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC)
	builder, err := capture.NewCaptureBuilder("com.example.test", "restart", fmt.Sprintf("%064x", 73), at)
	if err != nil {
		t.Fatal(err)
	}
	var parts []capture.CapturePart
	sink := func(_ context.Context, batch []capture.CapturePart) error {
		parts = append(parts, batch...)
		return nil
	}
	input := strings.Repeat("synthetic replica note content ", 4000)
	for len(input) > 0 {
		n := min(len(input), 4096)
		if err := builder.Write(ctx, input[:n], sink); err != nil {
			t.Fatal(err)
		}
		input = input[n:]
	}
	summary, err := builder.Finish(ctx, capture.CaptureComplete, sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) < 2 {
		t.Fatal("fixture requires multipart capture")
	}
	summaryBytes, err := capture.MarshalAuthenticatedCaptureSummary(summary)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(summaryBytes)
	publication := strings.Repeat("a", 64)
	deviceID, ok := ParseDeviceID(source.state.Get().DeviceID)
	if !ok {
		t.Fatal("invalid source device")
	}
	dir := filepath.Join(folder, source.state.Get().DeviceID, "captures")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writePart := func(index int) {
		t.Helper()
		partBytes, err := capture.MarshalAuthenticatedCapturePart(parts[index])
		if err != nil {
			t.Fatal(err)
		}
		defer clear(partBytes)
		records := []Record{
			{Kind: KindCaptureManifest, At: at, EditionID: summary.ContentID(), Publication: publication, Summary: summaryBytes},
			{Kind: KindCapturePart, At: at, EditionID: summary.ContentID(), Publication: publication, Part: partBytes},
		}
		seq := uint64(index + 1)
		data, err := SealCaptureSegment(key, deviceID, seq, records, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer clear(data)
		if err := os.WriteFile(filepath.Join(dir, captureSegmentName(seq)), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writePart(0)
	res, err := target.im.Run(ctx)
	if err != nil || res.CaptureParts != 1 || target.state.Get().CaptureImported[source.state.Get().DeviceID] != 1 {
		t.Fatalf("first part import: %+v %v", res, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	del, err = deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.im.Store, target.im.Deleter = store, del
	target.im.State, err = OpenState(target.state.path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(parts); i++ {
		writePart(i)
	}
	res, err = target.im.Run(ctx)
	if err != nil {
		t.Fatalf("resumed import: %+v %v", res, err)
	}
	edition, found, err := store.GetCapture(ctx, summary.ContentID())
	if err != nil || !found || edition.Publication != publication {
		t.Fatalf("resumed capture: found=%v publication=%q err=%v", found, edition.Publication, err)
	}
}

func TestMultipartImportRepairsPreviouslyLostStage(t *testing.T) {
	ctx := context.Background()
	folder, key := testdir.Private(t), testKey(t, "restart multipart")
	source, target := newDevice(t, folder, key), newDevice(t, folder, key)
	path := filepath.Join(testdir.Private(t), "memory.db")
	store, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	del, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.im.Store, target.im.Deleter = store, del
	at := time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC)
	builder, err := capture.NewCaptureBuilder("com.example.test", "restart", fmt.Sprintf("%064x", 73), at)
	if err != nil {
		t.Fatal(err)
	}
	var parts []capture.CapturePart
	sink := func(_ context.Context, batch []capture.CapturePart) error {
		parts = append(parts, batch...)
		return nil
	}
	input := strings.Repeat("synthetic replica note content ", 4000)
	for len(input) > 0 {
		n := min(len(input), 4096)
		if err := builder.Write(ctx, input[:n], sink); err != nil {
			t.Fatal(err)
		}
		input = input[n:]
	}
	summary, err := builder.Finish(ctx, capture.CaptureComplete, sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) < 2 {
		t.Fatal("fixture requires multipart capture")
	}
	summaryBytes, err := capture.MarshalAuthenticatedCaptureSummary(summary)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(summaryBytes)
	publication := strings.Repeat("a", 64)
	deviceID, ok := ParseDeviceID(source.state.Get().DeviceID)
	if !ok {
		t.Fatal("invalid source device")
	}
	dir := filepath.Join(folder, source.state.Get().DeviceID, "captures")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writePart := func(index int) {
		t.Helper()
		partBytes, err := capture.MarshalAuthenticatedCapturePart(parts[index])
		if err != nil {
			t.Fatal(err)
		}
		defer clear(partBytes)
		records := []Record{
			{Kind: KindCaptureManifest, At: at, EditionID: summary.ContentID(), Publication: publication, Summary: summaryBytes},
			{Kind: KindCapturePart, At: at, EditionID: summary.ContentID(), Publication: publication, Part: partBytes},
		}
		seq := uint64(index + 1)
		data, err := SealCaptureSegment(key, deviceID, seq, records, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer clear(data)
		if err := os.WriteFile(filepath.Join(dir, captureSegmentName(seq)), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writePart(0)
	res, err := target.im.Run(ctx)
	if err != nil || res.CaptureParts != 1 || target.state.Get().CaptureImported[source.state.Get().DeviceID] != 1 {
		t.Fatalf("first part import: %+v %v", res, err)
	}
	if err := store.DiscardCaptureStage(ctx, builder.Header().CaptureID()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	del, err = deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.im.Store, target.im.Deleter = store, del
	target.im.State, err = OpenState(target.state.path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(parts); i++ {
		writePart(i)
	}
	res, err = target.im.Run(ctx)
	if err != nil {
		t.Fatalf("resumed import: %+v %v", res, err)
	}
	edition, found, err := store.GetCapture(ctx, summary.ContentID())
	if err != nil || !found || edition.Publication != publication {
		t.Fatalf("resumed capture: found=%v publication=%q err=%v", found, edition.Publication, err)
	}
}

func TestMultipartRepairFailsClosedWhenPrefixMissing(t *testing.T) {
	ctx := context.Background()
	folder, key := testdir.Private(t), testKey(t, "restart multipart")
	source, target := newDevice(t, folder, key), newDevice(t, folder, key)
	path := filepath.Join(testdir.Private(t), "memory.db")
	store, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	del, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.im.Store, target.im.Deleter = store, del
	at := time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC)
	builder, err := capture.NewCaptureBuilder("com.example.test", "restart", fmt.Sprintf("%064x", 73), at)
	if err != nil {
		t.Fatal(err)
	}
	var parts []capture.CapturePart
	sink := func(_ context.Context, batch []capture.CapturePart) error {
		parts = append(parts, batch...)
		return nil
	}
	input := strings.Repeat("synthetic replica note content ", 4000)
	for len(input) > 0 {
		n := min(len(input), 4096)
		if err := builder.Write(ctx, input[:n], sink); err != nil {
			t.Fatal(err)
		}
		input = input[n:]
	}
	summary, err := builder.Finish(ctx, capture.CaptureComplete, sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) < 2 {
		t.Fatal("fixture requires multipart capture")
	}
	summaryBytes, err := capture.MarshalAuthenticatedCaptureSummary(summary)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(summaryBytes)
	publication := strings.Repeat("a", 64)
	deviceID, ok := ParseDeviceID(source.state.Get().DeviceID)
	if !ok {
		t.Fatal("invalid source device")
	}
	dir := filepath.Join(folder, source.state.Get().DeviceID, "captures")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writePart := func(index int) {
		t.Helper()
		partBytes, err := capture.MarshalAuthenticatedCapturePart(parts[index])
		if err != nil {
			t.Fatal(err)
		}
		defer clear(partBytes)
		records := []Record{
			{Kind: KindCaptureManifest, At: at, EditionID: summary.ContentID(), Publication: publication, Summary: summaryBytes},
			{Kind: KindCapturePart, At: at, EditionID: summary.ContentID(), Publication: publication, Part: partBytes},
		}
		seq := uint64(index + 1)
		data, err := SealCaptureSegment(key, deviceID, seq, records, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer clear(data)
		if err := os.WriteFile(filepath.Join(dir, captureSegmentName(seq)), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writePart(0)
	res, err := target.im.Run(ctx)
	if err != nil || res.CaptureParts != 1 || target.state.Get().CaptureImported[source.state.Get().DeviceID] != 1 {
		t.Fatalf("first part import: %+v %v", res, err)
	}
	if err := store.DiscardCaptureStage(ctx, builder.Header().CaptureID()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	del, err = deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.im.Store, target.im.Deleter = store, del
	target.im.State, err = OpenState(target.state.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, captureSegmentName(1))); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(parts); i++ {
		writePart(i)
	}
	res, err = target.im.Run(ctx)
	if err == nil || res.Rejected != 1 {
		t.Fatalf("missing prefix accepted: %+v %v", res, err)
	}
	if got := target.im.State.Get().CaptureImported[source.state.Get().DeviceID]; got != 1 {
		t.Fatalf("cursor rolled back or advanced: %d", got)
	}
	if _, found, err := store.GetCapture(ctx, summary.ContentID()); err != nil || found {
		t.Fatalf("unexpected capture after missing prefix: found=%v err=%v", found, err)
	}
}

func TestMultipartRepairRejectsTamperedAcknowledgedPrefix(t *testing.T) {
	ctx := context.Background()
	folder, key := testdir.Private(t), testKey(t, "restart multipart")
	source, target := newDevice(t, folder, key), newDevice(t, folder, key)
	path := filepath.Join(testdir.Private(t), "memory.db")
	store, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	del, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.im.Store, target.im.Deleter = store, del
	at := time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC)
	builder, err := capture.NewCaptureBuilder("com.example.test", "restart", fmt.Sprintf("%064x", 73), at)
	if err != nil {
		t.Fatal(err)
	}
	var parts []capture.CapturePart
	sink := func(_ context.Context, batch []capture.CapturePart) error {
		parts = append(parts, batch...)
		return nil
	}
	input := strings.Repeat("synthetic replica note content ", 4000)
	for len(input) > 0 {
		n := min(len(input), 4096)
		if err := builder.Write(ctx, input[:n], sink); err != nil {
			t.Fatal(err)
		}
		input = input[n:]
	}
	summary, err := builder.Finish(ctx, capture.CaptureComplete, sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) < 2 {
		t.Fatal("fixture requires multipart capture")
	}
	summaryBytes, err := capture.MarshalAuthenticatedCaptureSummary(summary)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(summaryBytes)
	publication := strings.Repeat("a", 64)
	deviceID, ok := ParseDeviceID(source.state.Get().DeviceID)
	if !ok {
		t.Fatal("invalid source device")
	}
	dir := filepath.Join(folder, source.state.Get().DeviceID, "captures")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writePart := func(index int) {
		t.Helper()
		partBytes, err := capture.MarshalAuthenticatedCapturePart(parts[index])
		if err != nil {
			t.Fatal(err)
		}
		defer clear(partBytes)
		records := []Record{
			{Kind: KindCaptureManifest, At: at, EditionID: summary.ContentID(), Publication: publication, Summary: summaryBytes},
			{Kind: KindCapturePart, At: at, EditionID: summary.ContentID(), Publication: publication, Part: partBytes},
		}
		seq := uint64(index + 1)
		data, err := SealCaptureSegment(key, deviceID, seq, records, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer clear(data)
		if err := os.WriteFile(filepath.Join(dir, captureSegmentName(seq)), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writePart(0)
	res, err := target.im.Run(ctx)
	if err != nil || res.CaptureParts != 1 || target.state.Get().CaptureImported[source.state.Get().DeviceID] != 1 {
		t.Fatalf("first part import: %+v %v", res, err)
	}
	if err := store.DiscardCaptureStage(ctx, builder.Header().CaptureID()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	del, err = deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.im.Store, target.im.Deleter = store, del
	target.im.State, err = OpenState(target.state.path)
	if err != nil {
		t.Fatal(err)
	}
	sidecarPath := filepath.Join(dir, captureSegmentName(1))
	data, err := os.ReadFile(sidecarPath)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err := os.WriteFile(sidecarPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(parts); i++ {
		writePart(i)
	}
	res, err = target.im.Run(ctx)
	if err == nil || res.Rejected != 1 {
		t.Fatalf("missing prefix accepted: %+v %v", res, err)
	}
	if got := target.im.State.Get().CaptureImported[source.state.Get().DeviceID]; got != 1 {
		t.Fatalf("cursor rolled back or advanced: %d", got)
	}
	if _, found, err := store.GetCapture(ctx, summary.ContentID()); err != nil || found {
		t.Fatalf("unexpected capture after missing prefix: found=%v err=%v", found, err)
	}
}

func TestMultipartRepairRejectsOtherDevicePrefix(t *testing.T) {
	ctx := context.Background()
	folder, key := testdir.Private(t), testKey(t, "restart multipart")
	source, target := newDevice(t, folder, key), newDevice(t, folder, key)
	path := filepath.Join(testdir.Private(t), "memory.db")
	store, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	del, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.im.Store, target.im.Deleter = store, del
	at := time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC)
	builder, err := capture.NewCaptureBuilder("com.example.test", "restart", fmt.Sprintf("%064x", 73), at)
	if err != nil {
		t.Fatal(err)
	}
	var parts []capture.CapturePart
	sink := func(_ context.Context, batch []capture.CapturePart) error {
		parts = append(parts, batch...)
		return nil
	}
	input := strings.Repeat("synthetic replica note content ", 4000)
	for len(input) > 0 {
		n := min(len(input), 4096)
		if err := builder.Write(ctx, input[:n], sink); err != nil {
			t.Fatal(err)
		}
		input = input[n:]
	}
	summary, err := builder.Finish(ctx, capture.CaptureComplete, sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) < 2 {
		t.Fatal("fixture requires multipart capture")
	}
	summaryBytes, err := capture.MarshalAuthenticatedCaptureSummary(summary)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(summaryBytes)
	publication := strings.Repeat("a", 64)
	deviceID, ok := ParseDeviceID(source.state.Get().DeviceID)
	if !ok {
		t.Fatal("invalid source device")
	}
	dir := filepath.Join(folder, source.state.Get().DeviceID, "captures")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writePart := func(index int) {
		t.Helper()
		partBytes, err := capture.MarshalAuthenticatedCapturePart(parts[index])
		if err != nil {
			t.Fatal(err)
		}
		defer clear(partBytes)
		records := []Record{
			{Kind: KindCaptureManifest, At: at, EditionID: summary.ContentID(), Publication: publication, Summary: summaryBytes},
			{Kind: KindCapturePart, At: at, EditionID: summary.ContentID(), Publication: publication, Part: partBytes},
		}
		seq := uint64(index + 1)
		data, err := SealCaptureSegment(key, deviceID, seq, records, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer clear(data)
		if err := os.WriteFile(filepath.Join(dir, captureSegmentName(seq)), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writePart(0)
	res, err := target.im.Run(ctx)
	if err != nil || res.CaptureParts != 1 || target.state.Get().CaptureImported[source.state.Get().DeviceID] != 1 {
		t.Fatalf("first part import: %+v %v", res, err)
	}
	if err := store.DiscardCaptureStage(ctx, builder.Header().CaptureID()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	del, err = deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.im.Store, target.im.Deleter = store, del
	target.im.State, err = OpenState(target.state.path)
	if err != nil {
		t.Fatal(err)
	}
	other := newDevice(t, folder, key)
	otherID, _ := ParseDeviceID(other.state.Get().DeviceID)
	partBytes, err := capture.MarshalAuthenticatedCapturePart(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	defer clear(partBytes)
	data, err := SealCaptureSegment(key, otherID, 1, []Record{
		{Kind: KindCaptureManifest, At: at, EditionID: summary.ContentID(), Publication: publication, Summary: summaryBytes},
		{Kind: KindCapturePart, At: at, EditionID: summary.ContentID(), Publication: publication, Part: partBytes},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, captureSegmentName(1)), data, 0600); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(parts); i++ {
		writePart(i)
	}
	res, err = target.im.Run(ctx)
	if err == nil || res.Rejected != 1 {
		t.Fatalf("missing prefix accepted: %+v %v", res, err)
	}
	if got := target.im.State.Get().CaptureImported[source.state.Get().DeviceID]; got != 1 {
		t.Fatalf("cursor rolled back or advanced: %d", got)
	}
	if _, found, err := store.GetCapture(ctx, summary.ContentID()); err != nil || found {
		t.Fatalf("unexpected capture after missing prefix: found=%v err=%v", found, err)
	}
}

func TestMultipartRepairLargePrefixStaysWithinBudget(t *testing.T) {
	ctx := context.Background()
	folder, key := testdir.Private(t), testKey(t, "restart multipart")
	source, target := newDevice(t, folder, key), newDevice(t, folder, key)
	path := filepath.Join(testdir.Private(t), "memory.db")
	store, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	del, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.im.Store, target.im.Deleter = store, del
	at := time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC)
	builder, err := capture.NewCaptureBuilder("com.example.test", "restart", fmt.Sprintf("%064x", 73), at)
	if err != nil {
		t.Fatal(err)
	}
	var parts []capture.CapturePart
	sink := func(_ context.Context, batch []capture.CapturePart) error {
		parts = append(parts, batch...)
		return nil
	}
	input := strings.Repeat("synthetic replica note content ", 140000)
	for len(input) > 0 {
		n := min(len(input), 4096)
		if err := builder.Write(ctx, input[:n], sink); err != nil {
			t.Fatal(err)
		}
		input = input[n:]
	}
	summary, err := builder.Finish(ctx, capture.CaptureComplete, sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) < 2 {
		t.Fatal("fixture requires multipart capture")
	}
	summaryBytes, err := capture.MarshalAuthenticatedCaptureSummary(summary)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(summaryBytes)
	publication := strings.Repeat("a", 64)
	deviceID, ok := ParseDeviceID(source.state.Get().DeviceID)
	if !ok {
		t.Fatal("invalid source device")
	}
	dir := filepath.Join(folder, source.state.Get().DeviceID, "captures")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writePart := func(index int) {
		t.Helper()
		partBytes, err := capture.MarshalAuthenticatedCapturePart(parts[index])
		if err != nil {
			t.Fatal(err)
		}
		defer clear(partBytes)
		records := []Record{
			{Kind: KindCaptureManifest, At: at, EditionID: summary.ContentID(), Publication: publication, Summary: summaryBytes},
			{Kind: KindCapturePart, At: at, EditionID: summary.ContentID(), Publication: publication, Part: partBytes},
		}
		seq := uint64(index + 1)
		data, err := SealCaptureSegment(key, deviceID, seq, records, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer clear(data)
		if err := os.WriteFile(filepath.Join(dir, captureSegmentName(seq)), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 110; i++ {
		writePart(i)
	}
	res, err := target.im.Run(ctx)
	if err != nil || res.CaptureParts != 110 || target.state.Get().CaptureImported[source.state.Get().DeviceID] != 110 {
		t.Fatalf("first part import: %+v %v", res, err)
	}
	if err := store.DiscardCaptureStage(ctx, builder.Header().CaptureID()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	del, err = deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.im.Store, target.im.Deleter = store, del
	target.im.State, err = OpenState(target.state.path)
	if err != nil {
		t.Fatal(err)
	}

	for i := 110; i < len(parts); i++ {
		writePart(i)
	}
	res, err = target.im.Run(ctx)
	if err == nil || res.Rejected != 1 {
		t.Fatalf("missing prefix accepted: %+v %v", res, err)
	}
	if got := target.im.State.Get().CaptureImported[source.state.Get().DeviceID]; got != 110 {
		t.Fatalf("cursor rolled back or advanced: %d", got)
	}
	if _, found, err := store.GetCapture(ctx, summary.ContentID()); err != nil || found {
		t.Fatalf("unexpected capture after missing prefix: found=%v err=%v", found, err)
	}
}

type replayDeletionStore struct {
	*durable.Store
	cutoff    time.Time
	triggered bool
}

func (s *replayDeletionStore) ApplyReplicaCapturePart(ctx context.Context, summary capture.CaptureSummary, publication string, part capture.CapturePart) error {
	if part.Index() == 0 {
		s.triggered = true
		if err := s.RecordTombstone(ctx, durable.Tombstone{SourceID: summary.ContentID(), At: s.cutoff}); err != nil {
			return err
		}
	}
	return s.Store.ApplyReplicaCapturePart(ctx, summary, publication, part)
}

func TestMultipartRepairDeletionDuringReplayDoesNotResurrect(t *testing.T) {
	ctx := context.Background()
	folder, key := testdir.Private(t), testKey(t, "restart multipart")
	source, target := newDevice(t, folder, key), newDevice(t, folder, key)
	path := filepath.Join(testdir.Private(t), "memory.db")
	store, err := durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	del, err := deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	target.im.Store, target.im.Deleter = store, del
	at := time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC)
	builder, err := capture.NewCaptureBuilder("com.example.test", "restart", fmt.Sprintf("%064x", 73), at)
	if err != nil {
		t.Fatal(err)
	}
	var parts []capture.CapturePart
	sink := func(_ context.Context, batch []capture.CapturePart) error {
		parts = append(parts, batch...)
		return nil
	}
	input := strings.Repeat("synthetic replica note content ", 4000)
	for len(input) > 0 {
		n := min(len(input), 4096)
		if err := builder.Write(ctx, input[:n], sink); err != nil {
			t.Fatal(err)
		}
		input = input[n:]
	}
	summary, err := builder.Finish(ctx, capture.CaptureComplete, sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) < 2 {
		t.Fatal("fixture requires multipart capture")
	}
	summaryBytes, err := capture.MarshalAuthenticatedCaptureSummary(summary)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(summaryBytes)
	publication := strings.Repeat("a", 64)
	deviceID, ok := ParseDeviceID(source.state.Get().DeviceID)
	if !ok {
		t.Fatal("invalid source device")
	}
	dir := filepath.Join(folder, source.state.Get().DeviceID, "captures")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writePart := func(index int) {
		t.Helper()
		partBytes, err := capture.MarshalAuthenticatedCapturePart(parts[index])
		if err != nil {
			t.Fatal(err)
		}
		defer clear(partBytes)
		records := []Record{
			{Kind: KindCaptureManifest, At: at, EditionID: summary.ContentID(), Publication: publication, Summary: summaryBytes},
			{Kind: KindCapturePart, At: at, EditionID: summary.ContentID(), Publication: publication, Part: partBytes},
		}
		seq := uint64(index + 1)
		data, err := SealCaptureSegment(key, deviceID, seq, records, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer clear(data)
		if err := os.WriteFile(filepath.Join(dir, captureSegmentName(seq)), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writePart(0)
	res, err := target.im.Run(ctx)
	if err != nil || res.CaptureParts != 1 || target.state.Get().CaptureImported[source.state.Get().DeviceID] != 1 {
		t.Fatalf("first part import: %+v %v", res, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = durable.OpenDurable(path, securestore.OfflineFixtureKey(), durable.OpenExisting)
	if err != nil {
		t.Fatal(err)
	}
	del, err = deletion.NewService(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	interceptor := &replayDeletionStore{Store: store, cutoff: at.Add(time.Hour)}
	target.im.Store, target.im.Deleter = interceptor, del
	target.im.State, err = OpenState(target.state.path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(parts); i++ {
		writePart(i)
	}
	res, err = target.im.Run(ctx)
	if err != nil {
		t.Fatalf("resumed import: %+v %v", res, err)
	}
	edition, found, err := store.GetCapture(ctx, summary.ContentID())
	if err != nil || found {
		t.Fatalf("deleted capture resurrected: found=%v publication=%q err=%v", found, edition.Publication, err)
	}
	if !interceptor.triggered {
		t.Fatal("replay deletion hook did not run")
	}
}
