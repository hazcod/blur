package durable

import (
	"encoding/json"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
	"time"

	"github.com/hazcod/blur/internal/chronicle"
)

// Called under the publication transaction lock, before appending the visit.
func (tx *Tx) captureChronicleOriginEligibleLocked(at time.Time, receipt chronicle.AcquisitionReceipt) (bool, error) {
	if tx.importedObservation {
		return false, nil
	}
	hour := observationTimelineHourID(at)
	if !validCaptureTime(receipt.NotBefore) || at.Before(receipt.NotBefore) || observationTimelineHourID(receipt.NotBefore) != hour || receipt.Generation.HourID != hour || receipt.Generation.Store != tx.store.state.storeID {
		return false, nil
	}
	journal, pending, err := tx.store.chronicleErasureReader(tx.writer)
	if err != nil {
		return false, err
	}
	if pending && journal.Hours {
		return false, nil
	}
	current, err := tx.store.chronicleGenerationReceiptReader(tx.writer, hour)
	if err != nil || current != receipt.Generation {
		return false, err
	}
	epochs, err := tx.store.chronicleRecoveryEpochsReader(tx.writer, hour)
	if err != nil {
		return false, err
	}
	return epochs.global == receipt.ExplicitGlobal && epochs.hour == receipt.ExplicitHour, nil
}

const captureChronicleOriginNS = "capture-chronicle-origin"

type captureChronicleOriginHour struct {
	CaptureID   string `json:"capture_id"`
	Publication string `json:"publication"`
	At          int64  `json:"at"`
	Global      uint64 `json:"global"`
	Hour        uint64 `json:"hour"`
}

func (s *Store) captureChronicleOriginHourReader(r bolt.Reader, id, hour string) (captureChronicleOriginHour, bool, error) {
	var record captureChronicleOriginHour
	encoded, found, err := s.readIndexValueReader(r, captureChronicleOriginNS, id+":"+hour, 1024)
	if err != nil || !found {
		return record, found, err
	}
	defer clear(encoded)
	if decodeCanonicalJSON(encoded, &record) != nil || !validHash(record.CaptureID) || !validHash(record.Publication) || !validCaptureTime(time.Unix(0, record.At).UTC()) || observationTimelineHourID(time.Unix(0, record.At).UTC()) != hour {
		return record, false, ErrCorrupt
	}
	return record, true, nil
}

func (tx *Tx) putCaptureChronicleOriginLocked(id, publication string, header capture.CaptureHeader, origin captureVisitOrigin) error {
	at := header.CapturedAt().UTC()
	hour := observationTimelineHourID(at)
	prior, found, err := tx.store.captureChronicleOriginHourReader(tx.writer, id, hour)
	if err != nil {
		return err
	}
	if found {
		if prior.Publication != publication || prior.Global > origin.Global || prior.Hour > origin.Hour {
			return ErrCorrupt
		}
		if prior.Global == origin.Global && prior.Hour == origin.Hour && prior.At >= at.UnixNano() {
			return nil
		}
	}
	record := captureChronicleOriginHour{CaptureID: header.CaptureID(), Publication: publication, At: at.UnixNano(), Global: origin.Global, Hour: origin.Hour}
	encoded, err := json.Marshal(record)
	if err != nil {
		return ErrCorrupt
	}
	defer clear(encoded)
	return tx.putIndexValueLocked(captureChronicleOriginNS, id+":"+hour, encoded)
}

// Validate the projection against the exact publication, visit receipt and
// source-owned visit row. Later unverified visits cannot promote their time.
func (s *Store) captureChronicleRecoveryOriginReader(r bolt.Reader, id string, edition captureEditionRecord, epochs chronicleRecoveryEpochs) (time.Time, bool, error) {
	origin, found, err := s.captureChronicleOriginHourReader(r, id, epochs.hourID)
	if err != nil || !found {
		return time.Time{}, false, err
	}
	if origin.Publication != edition.Publication {
		return time.Time{}, false, ErrCorrupt
	}
	if origin.Global != epochs.global || origin.Hour != epochs.hour {
		return time.Time{}, false, nil
	}
	receipt, found, err := s.captureReceiptReader(r, origin.CaptureID)
	if err != nil {
		return time.Time{}, false, err
	}
	if !found || receipt.EditionID != id || receipt.At != origin.At || receipt.Index < 0 || receipt.Index >= edition.Visits {
		return time.Time{}, false, ErrCorrupt
	}
	page, found, err := s.captureVisitReader(r, id, receipt.Index/captureVisitRows)
	if err != nil {
		return time.Time{}, false, err
	}
	slot := int(receipt.Index % captureVisitRows)
	if !found || slot >= len(page.Rows) {
		return time.Time{}, false, ErrCorrupt
	}
	row := page.Rows[slot]
	if row.CaptureID != origin.CaptureID || row.At != origin.At || row.Origin == nil || row.Origin.Global != origin.Global || row.Origin.Hour != origin.Hour {
		return time.Time{}, false, ErrCorrupt
	}
	return time.Unix(0, origin.At).UTC(), true, nil
}
