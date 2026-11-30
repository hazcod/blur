package durable

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"sort"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
	"github.com/hazcod/blur/internal/storage/recordcodec"
)

const (
	captureHourNS            = "capture-hour"
	captureHourSourceNS      = "capture-hour-src"
	maxSourcesPerCaptureHour = 64
)

// CaptureHourEvidence recovers legacy sources and indexed capture parts from
// encrypted time directories for exactly one UTC hour. Revisit evidence uses
// actual authenticated visit times, independently of saved-first provenance.
func (s *Store) CaptureHourEvidence(ctx context.Context, start time.Time) (chronicle.Hour, error) {
	return s.captureHourEvidence(ctx, start, nil, nil)
}

func (s *Store) captureHourEvidence(ctx context.Context, start time.Time, afterSnapshot, afterScan func()) (chronicle.Hour, error) {
	if ctx == nil || start.IsZero() || start.Location() != time.UTC || !start.Equal(start.Truncate(time.Hour)) {
		return chronicle.Hour{}, &storage.StoreError{Code: storage.Invalid}
	}
	// Claim the erasure fence before reading evidence. A deletion between the
	// two reads (or before scheduling) then supersedes this entire hour.
	receipt, err := s.BeginChronicleGeneration(ctx, observationTimelineHourID(start))
	if err != nil {
		return chronicle.Hour{}, err
	}
	request := storage.ObservationWindowRequest{Start: start, End: start.Add(time.Hour), Limit: chronicle.MaxEvidence, MaxBytes: storage.MaxObservationPageBytes}
	var origin chronicleRecoveryEpochs
	err = s.view(ctx, func(r bolt.Reader) error {
		var err error
		origin, err = s.chronicleRecoveryEpochsReader(r, observationTimelineHourID(start))
		return err
	})
	if err != nil {
		return chronicle.Hour{}, err
	}
	if afterSnapshot != nil {
		afterSnapshot()
	}
	var page storage.SourceEvidenceWindow
	if origin.required() {
		// Filter observations and document visits before either group competes
		// for bounded ranking; unverified sources remain searchable normally.
		var legacy storage.ObservationWindow
		var documents []sourceWindowItem
		var pending bool
		for attempt := 0; ; attempt++ {
			s.state.publicationMu.RLock()
			version := s.state.publicationEpoch
			s.state.publicationMu.RUnlock()
			var readErr error
			legacy, readErr = s.listObservationWindowForChronicle(ctx, request, &origin)
			if readErr == nil {
				documents, pending, _, readErr = s.captureWindowItemsForChronicle(ctx, request, "", -1, &origin)
			}
			if afterScan != nil {
				afterScan()
			}
			s.state.publicationMu.RLock()
			unchanged := version == s.state.publicationEpoch
			s.state.publicationMu.RUnlock()
			if err := ctx.Err(); err != nil {
				return chronicle.Hour{}, err
			}
			if unchanged {
				if readErr != nil {
					return chronicle.Hour{}, readErr
				}
				break
			}
			current, err := s.BeginChronicleGeneration(ctx, observationTimelineHourID(start))
			if err != nil {
				return chronicle.Hour{}, err
			}
			if current != receipt {
				return chronicle.Hour{}, chronicle.ErrGenerationSuperseded
			}
			if attempt >= 2 {
				return chronicle.Hour{Start: start, End: start.Add(time.Hour), Generation: &receipt}, chronicle.ErrEvidenceChanged
			}
		}
		items := make([]sourceWindowItem, 0, len(legacy.Observations)+len(documents))
		for i, observation := range legacy.Observations {
			evidence, err := capture.ObservationEvidence(observation)
			if err != nil {
				return chronicle.Hour{}, ErrCorrupt
			}
			items = append(items, sourceWindowItem{evidence, legacy.CapturedAt[i], evidence.SourceID(), -1})
		}
		items = append(items, documents...)
		sort.Slice(items, func(i, j int) bool {
			if !items[i].at.Equal(items[j].at) {
				return items[i].at.After(items[j].at)
			}
			if items[i].group != items[j].group {
				return items[i].group > items[j].group
			}
			return items[i].part < items[j].part
		})
		for _, item := range items {
			size := len(item.source.Text()) + len(item.source.AppID()) + len(item.source.Domain())
			if len(page.Sources) >= request.Limit || size > request.MaxBytes-page.Bytes {
				break
			}
			page.Sources = append(page.Sources, item.source)
			page.CapturedAt = append(page.CapturedAt, item.at)
			page.Bytes += size
		}
		page.Pending = pending
		// Unverified inputs may exist even when every selected item fit.
		page.HasMore = true
	} else {
		page, err = s.ListSourceEvidenceWindow(ctx, request)
		if err != nil {
			return chronicle.Hour{}, err
		}
	}
	// The scan spans bounded transactions. Reject a deletion committed after
	// the initial snapshot, including one that changed which policy applies.
	current, err := s.BeginChronicleGeneration(ctx, observationTimelineHourID(start))
	if err != nil {
		return chronicle.Hour{}, err
	}
	if current != receipt {
		return chronicle.Hour{}, chronicle.ErrGenerationSuperseded
	}
	hour := chronicle.Hour{Start: start, End: start.Add(time.Hour), SourceLimitReached: page.HasMore || page.Pending, Generation: &receipt}
	for i, source := range page.Sources {
		score := min(9, 1+len(source.Text())/128)
		evidence, err := chronicle.NewSourceEvidence(source, page.CapturedAt[i], uint8(score))
		if err != nil {
			return chronicle.Hour{}, ErrCorrupt
		}
		hour.Evidence = append(hour.Evidence, evidence)
	}
	sort.Slice(hour.Evidence, func(i, j int) bool {
		if !hour.Evidence[i].At.Equal(hour.Evidence[j].At) {
			return hour.Evidence[i].At.Before(hour.Evidence[j].At)
		}
		return hour.Evidence[i].SourceID() < hour.Evidence[j].SourceID()
	})
	return hour, nil
}

func (tx *Tx) indexCaptureHourLocked(sourceID string, capturedAt time.Time) error {
	if tx == nil || !validHash(sourceID) || capturedAt.IsZero() {
		return &storage.StoreError{Code: storage.Invalid}
	}
	hourID := "hour:" + capturedAt.UTC().Format("20060102T15Z")
	encoded, found, err := tx.readIndexValueLocked(captureHourNS, hourID, 8192)
	if err != nil {
		return err
	}
	var ids []string
	if found {
		if json.Unmarshal(encoded, &ids) != nil || len(ids) > maxSourcesPerCaptureHour || !validSourceHashIDs(ids) {
			clear(encoded)
			return ErrCorrupt
		}
		clear(encoded)
	}
	index := sort.SearchStrings(ids, sourceID)
	if index < len(ids) && ids[index] == sourceID {
		return ErrCorrupt
	}
	if len(ids) >= maxSourcesPerCaptureHour {
		return nil
	}
	ids = append(ids, "")
	copy(ids[index+1:], ids[index:])
	ids[index] = sourceID
	if err := tx.putIndexValueLocked(captureHourNS, hourID, mustJSON(ids)); err != nil {
		return err
	}
	return tx.putIndexValueLocked(captureHourSourceNS, sourceID, []byte(hourID))
}

func (tx *Tx) putIndexValueLocked(namespace, id string, value []byte) error {
	if len(value) > recordcodec.MaxPlaintextBytes-5 {
		return &storage.StoreError{Code: storage.Invalid}
	}
	plain := make([]byte, 5+len(value))
	plain[0] = valueVersion
	binary.BigEndian.PutUint32(plain[1:5], uint32(len(value)))
	copy(plain[5:], value)
	defer clear(plain)
	return tx.putRecordLocked(kindIndex, "index:"+namespace, id, plain, true)
}

func (tx *Tx) removeCaptureHourSource(sourceID string) error {
	encoded, found, err := tx.readIndexValue(captureHourSourceNS, sourceID, 64)
	if err != nil || !found {
		return err
	}
	hourID := string(encoded)
	clear(encoded)
	if !validChronicleHourID(hourID) {
		return ErrCorrupt
	}
	ids, found, err := tx.readIndexValue(captureHourNS, hourID, 8192)
	if err != nil || !found {
		return ErrCorrupt
	}
	defer clear(ids)
	var sources []string
	if json.Unmarshal(ids, &sources) != nil || !validSourceHashIDs(sources) {
		return ErrCorrupt
	}
	index := sort.SearchStrings(sources, sourceID)
	if index >= len(sources) || sources[index] != sourceID {
		return ErrCorrupt
	}
	sources = append(sources[:index], sources[index+1:]...)
	if len(sources) == 0 {
		if err := tx.deleteKnowledgeRecord(captureHourNS, hourID); err != nil {
			return err
		}
	} else if err := tx.putIndexRecord(captureHourNS, hourID, mustJSON(sources)); err != nil {
		return err
	}
	return tx.deleteKnowledgeRecord(captureHourSourceNS, sourceID)
}

func (tx *Tx) readIndexValueLocked(namespace, id string, maxBytes int) ([]byte, bool, error) {
	if tx == nil || !validNamespace(namespace) || !validOpaqueID(id) || maxBytes < 1 {
		return nil, false, &storage.StoreError{Code: storage.Invalid}
	}
	key := tx.store.logicalKey(groupRecord, kindIndex, "index:"+namespace, id)
	defer clear(key)
	stored, found, err := tx.writer.Get(key)
	if err != nil {
		return nil, false, mapStorePhysicalError(err)
	}
	if !found {
		return nil, false, nil
	}
	if len(stored) > maxBytes+1024 {
		clear(stored)
		return nil, false, ErrCorrupt
	}
	plain, err := tx.store.open(key, "index:"+namespace, stored)
	clear(stored)
	if err != nil {
		return nil, false, ErrCorrupt
	}
	defer clear(plain)
	if len(plain) < 5 || plain[0] != valueVersion || int(binary.BigEndian.Uint32(plain[1:5])) != len(plain)-5 || len(plain)-5 > maxBytes {
		return nil, false, ErrCorrupt
	}
	return append([]byte(nil), plain[5:]...), true, nil
}

func validSourceHashIDs(ids []string) bool {
	for i, id := range ids {
		if !validHash(id) || i > 0 && ids[i-1] >= id {
			return false
		}
	}
	return true
}
