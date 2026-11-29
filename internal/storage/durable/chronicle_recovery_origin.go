package durable

import (
	"time"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// Only authenticated explicit deletion counters trigger this partial policy.
// Pre-schema-18 deletion intent is unknown and is not inferred from a zero.
type chronicleRecoveryEpochs struct {
	hourID       string
	global, hour uint64
}

func (e chronicleRecoveryEpochs) required() bool { return e.global != 0 || e.hour != 0 }

func (s *Store) chronicleRecoveryEpochsReader(r bolt.Reader, hour string) (chronicleRecoveryEpochs, error) {
	e := chronicleRecoveryEpochs{hourID: hour}
	var err error
	e.global, err = s.chronicleExplicitErasureEpochReader(r, "all")
	if err != nil {
		return e, err
	}
	e.hour, err = s.chronicleExplicitErasureEpochReader(r, hour)
	return e, err
}

func (s *Store) chronicleRecoveryOriginReader(r bolt.Reader, id string, epochs chronicleRecoveryEpochs) (time.Time, bool, error) {
	encoded, found, err := s.readIndexValueReader(r, observationSightingNS, sightingHourKey(id, epochs.hourID), maxSightingHourBytes)
	if err != nil || !found {
		return time.Time{}, false, err
	}
	node, err := decodeSightingHour(encoded, epochs.hourID)
	clear(encoded)
	if err != nil {
		return time.Time{}, false, err
	}
	if node.Origin == nil || node.Origin.Global != epochs.global || node.Origin.Hour != epochs.hour {
		return time.Time{}, false, nil
	}
	return time.Unix(0, node.Origin.At).UTC(), true, nil
}
