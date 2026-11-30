package replica

import (
	"context"
	"crypto/sha256"
	"errors"
	"path/filepath"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/storage/durable"
)

// captureRepairIdentity holds only in-memory identifiers derived from the
// authenticated failed segment. It is never written to the unencrypted state.
type captureRepairIdentity struct {
	edition, publication, captureID string
	summary                         [32]byte
}

type captureRepairBounds struct {
	identity                captureRepairIdentity
	summary                 capture.CaptureSummary
	first, last, start, end int64
}

func captureRepairBoundary(items []durable.ExportedCapturePart) (captureRepairBounds, error) {
	var result captureRepairBounds
	if len(items) == 0 {
		return result, ErrFormat
	}
	for i, item := range items {
		summary, err := capture.RestoreAuthenticatedCaptureSummary(item.Summary)
		if err != nil {
			return result, ErrFormat
		}
		part, err := capture.RestoreAuthenticatedCapturePart(item.Part)
		if err != nil {
			return result, ErrFormat
		}
		identity := captureRepairIdentity{item.EditionID, item.Publication, part.CaptureID(), sha256.Sum256(item.Summary)}
		if summary.ContentID() != item.EditionID || summary.Header().CaptureID() != part.CaptureID() {
			return result, ErrFormat
		}
		if i == 0 {
			result.identity, result.first, result.start = identity, part.Index(), part.Offset()
			result.summary = summary
		}
		if identity != result.identity {
			return result, ErrFormat
		}
		result.last, result.end = part.Index(), part.Offset()+int64(len(part.Text()))
	}
	return result, nil
}

func readCaptureRepairBounds(key []byte, device string, file segmentFile) (captureRepairBounds, error) {
	var empty captureRepairBounds
	data, err := readBoundedFile(file.path, MaxSegmentPlaintext+headerSize+64)
	if err != nil {
		return empty, err
	}
	defer clear(data)
	header, records, err := OpenCaptureSegment(key, data)
	if err != nil {
		return empty, err
	}
	defer clearRecords(records)
	if FormatDeviceID(header.DeviceID) != device || header.Seq != file.seq {
		return empty, ErrFormat
	}
	items, err := captureItems(records)
	if err != nil {
		return empty, err
	}
	defer func() {
		for i := range items {
			clear(items[i].Summary)
			clear(items[i].Part)
		}
	}()
	return captureRepairBoundary(items)
}

// repairCapturePrefix handles the common legacy case where a single device's
// contiguous earlier capture segments were acknowledged before a restart
// discarded their stage. It never rolls back an imported cursor and spends at
// most the remainder of this pass's ordinary segment budget. Missing,
// interleaved, cross-device, or longer histories fail closed for later repair.
func (im *Importer) repairCapturePrefix(ctx context.Context, key []byte, device string, failed segmentFile, sink captureImportSink, budget *int) (int, error) {
	if budget == nil || *budget < 3 {
		return 0, ErrImportFailed
	}
	*budget--
	current, err := readCaptureRepairBounds(key, device, failed)
	if err != nil {
		return 0, err
	}
	if current.first <= 0 || failed.seq <= 1 {
		return 0, ErrImportFailed
	}
	start := failed.seq
	prev := current
	for prev.first > 0 {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		// Reserve one operation for the failed segment and one replay per scan.
		scanned := failed.seq - start
		if start <= 1 || *budget < int(scanned)+3 {
			return 0, ErrImportFailed
		}
		start--
		previousFile := segmentFile{seq: start, path: filepath.Join(filepath.Dir(failed.path), captureSegmentName(start))}
		*budget--
		previous, err := readCaptureRepairBounds(key, device, previousFile)
		if err != nil {
			return 0, err
		}
		if previous.identity != current.identity || previous.last+1 != prev.first || previous.end != prev.start {
			return 0, ErrImportFailed
		}
		prev = previous
	}
	for seq := start; seq < failed.seq; seq++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		prior := segmentFile{seq: seq, path: filepath.Join(filepath.Dir(failed.path), captureSegmentName(seq))}
		*budget--
		if _, err := im.importCaptureSegmentMatching(ctx, key, device, prior, sink, &current.identity); err != nil {
			return 0, err
		}
	}
	*budget--
	parts, err := im.importCaptureSegmentMatching(ctx, key, device, failed, sink, &current.identity)
	if errors.Is(err, durable.ErrCaptureConflict) {
		return 0, ErrImportFailed
	}
	return parts, err
}
