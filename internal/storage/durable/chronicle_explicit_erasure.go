package durable

import (
	"encoding/json"
	"math"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// These counters record only explicit recap deletion. Generation epochs also
// advance for source cleanup and cannot establish user deletion intent.
const chronicleExplicitErasureNS = "chronicle-explicit-v1"

// Schema-17 and older stores cannot reconstruct historical explicit intent.
// This authenticated metadata is written atomically with their upgrade.
var chronicleLegacyUnknownKey = []byte{0x00, 'c', 'h', 'l', 1}

func (s *Store) chronicleExplicitErasureEpochReader(r bolt.Reader, id string) (uint64, error) {
	if id != "all" && !validChronicleHourID(id) {
		return 0, ErrCorrupt
	}
	data, found, err := s.readIndexValueReader(r, chronicleExplicitErasureNS, id, 32)
	if err != nil || !found {
		return 0, err
	}
	defer clear(data)
	var epoch uint64
	if json.Unmarshal(data, &epoch) != nil || epoch == 0 {
		return 0, ErrCorrupt
	}
	return epoch, nil
}

func (tx *Tx) advanceChronicleExplicitErasure(id string) error {
	epoch, err := tx.store.chronicleExplicitErasureEpochReader(tx.writer, id)
	if err != nil {
		return err
	}
	if epoch == math.MaxUint64 {
		return ErrCorrupt
	}
	return tx.putReservedIndexRecord(chronicleExplicitErasureNS, id, mustJSON(epoch+1))
}

func (tx *Tx) markChronicleLegacyUnknownLocked() error {
	envelope, err := tx.store.seal(chronicleLegacyUnknownKey, "chronicle-legacy", []byte{1})
	if err != nil {
		return err
	}
	defer clear(envelope)
	return tx.writeEntryLocked(chronicleLegacyUnknownKey, envelope, false)
}

func (s *Store) chronicleLegacyUnknownReader(r bolt.Reader) (bool, error) {
	envelope, found, err := r.Get(chronicleLegacyUnknownKey)
	if err != nil {
		return false, mapStorePhysicalError(err)
	}
	if !found {
		return false, nil
	}
	defer clear(envelope)
	plain, err := s.open(chronicleLegacyUnknownKey, "chronicle-legacy", envelope)
	if err != nil {
		return false, ErrCorrupt
	}
	defer clear(plain)
	if len(plain) != 1 || plain[0] != 1 {
		return false, ErrCorrupt
	}
	return true, nil
}
