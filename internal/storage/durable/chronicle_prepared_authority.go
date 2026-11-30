package durable

import (
	"context"
	"crypto/sha256"
	"slices"
	"sort"
	"time"

	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

type preparedChronicleSource struct {
	id          string
	fingerprint [32]byte
}
type preparedChronicleEvidence struct {
	owner   *Store
	receipt chronicle.GenerationReceipt
	epochs  chronicleRecoveryEpochs
	sources []preparedChronicleSource
}
type preparedChronicleKey struct{}

// PrepareChronicleEvidence binds each model input to an authenticated current
// acquisition. An unverified old timestamp is replaced by the actual eligible
// visit before inference. The resulting in-memory authority survives later
// visits, but not a deletion, source replacement, reopen, or another store.
func (s *Store) PrepareChronicleEvidence(ctx context.Context, receipt chronicle.GenerationReceipt, evidence []chronicle.Evidence) ([]chronicle.Evidence, any, error) {
	if ctx == nil || len(evidence) == 0 || len(evidence) > chronicle.MaxEvidence {
		return nil, nil, chronicle.ErrGenerationSuperseded
	}
	hourStart, err := time.Parse("hour:20060102T15Z", receipt.HourID)
	if err != nil || !validChronicleHourID(receipt.HourID) {
		return nil, nil, chronicle.ErrGenerationSuperseded
	}
	var initialEpochs chronicleRecoveryEpochs
	err = s.view(ctx, func(r bolt.Reader) error {
		current, err := s.chronicleGenerationReceiptReader(r, receipt.HourID)
		if err != nil {
			return err
		}
		if current != receipt {
			return chronicle.ErrGenerationSuperseded
		}
		journal, pending, err := s.chronicleErasureReader(r)
		if err != nil {
			return err
		}
		if pending && journal.Hours {
			return chronicle.ErrGenerationSuperseded
		}
		epochs, err := s.chronicleRecoveryEpochsReader(r, receipt.HourID)
		if err != nil {
			return err
		}
		initialEpochs = epochs
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	prepared := append([]chronicle.Evidence(nil), evidence...)
	p := &preparedChronicleEvidence{owner: s, receipt: receipt, epochs: initialEpochs}
	for i := range prepared {
		id := prepared[i].SourceID()
		var at time.Time
		var fingerprint [32]byte
		err := s.view(ctx, func(r bolt.Reader) error {
			current, err := s.chronicleGenerationReceiptReader(r, receipt.HourID)
			if err != nil {
				return err
			}
			if current != receipt {
				return chronicle.ErrGenerationSuperseded
			}
			journal, pending, err := s.chronicleErasureReader(r)
			if err != nil {
				return err
			}
			if pending && journal.Hours {
				return chronicle.ErrGenerationSuperseded
			}
			epochs, err := s.chronicleRecoveryEpochsReader(r, receipt.HourID)
			if err != nil {
				return err
			}
			if p.epochs != epochs {
				return chronicle.ErrGenerationSuperseded
			}
			source, _, live, err := s.sourceEvidenceReader(r, id)
			if err != nil {
				return err
			}
			if !live || !prepared[i].MatchesSource(source) {
				return chronicle.ErrGenerationSuperseded
			}
			first, live, err := s.sourceAdmissionReader(r, id)
			if err != nil {
				return err
			}
			if !live {
				return chronicle.ErrGenerationSuperseded
			}
			if !epochs.required() {
				at, live, err = s.chronicleSourceVisitReader(ctx, r, id, first, hourStart, hourStart.Add(time.Hour))
				if err != nil {
					return err
				}
				if !live {
					return chronicle.ErrGenerationSuperseded
				}
				fingerprint, err = s.chronicleSourceFingerprint(r, id)
				return err
			}
			mapping, part, err := s.captureIndexPartReader(r, id)
			if err != nil {
				return err
			}
			if part {
				edition, _, live, err := s.captureLiveReader(r, mapping.EditionID)
				if err != nil {
					return err
				}
				if !live || mapping.Publication != edition.Publication {
					return chronicle.ErrGenerationSuperseded
				}
				at, live, err = s.captureChronicleRecoveryOriginReader(r, mapping.EditionID, edition, epochs)
				if err != nil {
					return err
				}
				if !live {
					return chronicle.ErrGenerationSuperseded
				}
			} else {
				at, live, err = s.chronicleRecoveryOriginReader(r, id, epochs)
				if err != nil {
					return err
				}
				if !live {
					return chronicle.ErrGenerationSuperseded
				}
			}
			fingerprint, err = s.chronicleSourceFingerprint(r, id)
			return err
		})
		if err != nil {
			return nil, nil, err
		}
		prepared[i].At = at
		p.sources = append(p.sources, preparedChronicleSource{id: id, fingerprint: fingerprint})
	}
	sort.Slice(p.sources, func(i, j int) bool { return p.sources[i].id < p.sources[j].id })
	for i := 1; i < len(p.sources); i++ {
		if p.sources[i-1].id == p.sources[i].id {
			return nil, nil, chronicle.ErrGenerationSuperseded
		}
	}
	// Rebased visits can arrive in any order. PackHour and model inputs require
	// chronological order; keep IDs and content bound to their visit.
	sort.SliceStable(prepared, func(i, j int) bool {
		if !prepared[i].At.Equal(prepared[j].At) {
			return prepared[i].At.Before(prepared[j].At)
		}
		return prepared[i].SourceID() < prepared[j].SourceID()
	})
	return prepared, p, nil
}

func (s *Store) chronicleSourceFingerprint(r bolt.Reader, id string) ([32]byte, error) {
	var result [32]byte
	mapping, part, err := s.captureIndexPartReader(r, id)
	if err != nil {
		return result, err
	}
	var key []byte
	if part {
		edition, _, live, err := s.captureLiveReader(r, mapping.EditionID)
		if err != nil {
			return result, err
		}
		if !live || edition.Publication != mapping.Publication {
			return result, chronicle.ErrGenerationSuperseded
		}
		// Capture parts are immutable and at most 32 KiB. The authenticated
		// ciphertext changes on recreation even for a replayed publication;
		// indexing progress and subsequent visits do not rewrite this part.
		key = s.logicalKey(groupRecord, kindIndex, "index:"+captureNS, capturePartKey(edition.Owner, mapping.Index))
	} else {
		// The encrypted order receipt is immutable for an observation's
		// lifetime and changes when the source is deleted and recreated.
		key = s.logicalKey(groupOrder, kindObservation, "", id)
	}
	defer clear(key)
	raw, found, err := r.Get(key)
	if err != nil {
		return result, mapStorePhysicalError(err)
	}
	if !found {
		return result, chronicle.ErrGenerationSuperseded
	}
	result = sha256.Sum256(raw)
	clear(raw)
	return result, nil
}

// PutPreparedChronicle validates source incarnations atomically. The caller
// must be the trusted worker that generated summary from the prepared input;
// the proof cannot attest what an arbitrary in-process caller sent to a model.
func (s *Store) PutPreparedChronicle(ctx context.Context, summary chronicle.Summary, receipt chronicle.GenerationReceipt, authority any) error {
	if ctx == nil {
		return chronicle.ErrGenerationSuperseded
	}
	p, ok := authority.(*preparedChronicleEvidence)
	if !ok || p == nil || p.owner != s || p.receipt != receipt {
		return chronicle.ErrGenerationSuperseded
	}
	return s.putChronicle(context.WithValue(ctx, preparedChronicleKey{}, p), summary, &receipt)
}

func (s *Store) validatePreparedChronicle(r bolt.Reader, summary chronicle.Summary, p *preparedChronicleEvidence, epochs chronicleRecoveryEpochs) error {
	if p == nil || p.owner != s || p.epochs != epochs {
		return chronicle.ErrGenerationSuperseded
	}
	ids := summary.DependencyIDs()
	if len(ids) == 0 || len(ids) > len(p.sources) || !slices.IsSorted(ids) {
		return chronicle.ErrGenerationSuperseded
	}
	for _, id := range ids {
		i := sort.Search(len(p.sources), func(i int) bool { return p.sources[i].id >= id })
		if i == len(p.sources) || id != p.sources[i].id {
			return chronicle.ErrGenerationSuperseded
		}
		fingerprint, err := s.chronicleSourceFingerprint(r, id)
		if err != nil {
			return err
		}
		if fingerprint != p.sources[i].fingerprint {
			return chronicle.ErrGenerationSuperseded
		}
	}
	return nil
}
