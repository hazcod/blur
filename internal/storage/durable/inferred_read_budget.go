package durable

import (
	"errors"

	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

var errInferredReadBoundary = errors.New("inferred memory read boundary")

// inferredReadBudget stops before Bolt's hard transaction limit, allowing a
// caller to return the subjects it has already read with an honest continuation.
// A Get reserves the largest possible stored value: Bolt charges an encrypted
// value before a domain-specific decoder can reject an oversized one.
type inferredReadBudget struct {
	reader                       bolt.Reader
	ops, bytes, maxOps, maxBytes int
	exhausted                    bool
}

func (r *inferredReadBudget) reserve(ops, bytes int) error {
	maxBytes := r.maxBytes
	if maxBytes == 0 {
		maxBytes = bolt.MaxTransactionBytes
	}
	if ops > r.maxOps-r.ops || bytes > maxBytes-r.bytes {
		r.exhausted = true
		return errInferredReadBoundary
	}
	return nil
}

func (r *inferredReadBudget) Get(key []byte) ([]byte, bool, error) {
	if err := r.reserve(1, len(key)+bolt.MaxValueBytes); err != nil {
		return nil, false, err
	}
	value, found, err := r.reader.Get(key)
	if err != nil {
		return nil, false, err
	}
	r.ops++
	r.bytes += len(key) + len(value)
	return value, found, nil
}

func (r *inferredReadBudget) Has(key []byte) (bool, error) {
	if err := r.reserve(1, len(key)); err != nil {
		return false, err
	}
	found, err := r.reader.Has(key)
	if err != nil {
		return false, err
	}
	r.ops++
	r.bytes += len(key)
	return found, nil
}

func (r *inferredReadBudget) Scan(prefix, after []byte, limit, maxBytes int) ([]bolt.Entry, bool, error) {
	if err := r.reserve(limit+1, maxBytes+bolt.MaxKeyBytes); err != nil {
		return nil, false, err
	}
	entries, more, err := r.reader.Scan(prefix, after, limit, maxBytes)
	if err != nil {
		return nil, false, err
	}
	for _, entry := range entries {
		r.bytes += len(entry.Key) + len(entry.Value)
	}
	r.ops += len(entries)
	if more {
		r.ops++
		r.bytes += bolt.MaxKeyBytes
	}
	return entries, more, nil
}
