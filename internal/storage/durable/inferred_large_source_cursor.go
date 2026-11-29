package durable

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

// This state is authenticated: a completed scan can establish absence only if
// its directory epoch and every previous bounded scan are genuine.
type largeSourceFactCursor struct {
	Entity      string `json:"e"`
	FactEpoch   string `json:"f"`
	SourceEpoch string `json:"s"`
	Page        int    `json:"p"`
	Offset      int    `json:"o"`
	Scan        int    `json:"n"`
	Fingerprint string `json:"h"`
	Hints       []int  `json:"i"` // source-page index + 1; zero means unknown
}

const maxLargeSourceFactCursorBytes = 4096

func (s *Store) largeSourceCursorMAC(payload []byte) []byte {
	mac := hmac.New(sha256.New, s.state.idKey)
	_, _ = mac.Write([]byte("blur.fact-source-continuation.v1\x00"))
	_, _ = mac.Write(s.state.storeID[:])
	_, _ = mac.Write(payload)
	return mac.Sum(nil)
}

func (s *Store) largeSourceFactFingerprint(fact knowledge.Fact) string {
	encoded := mustJSON(fact)
	defer clear(encoded)
	mac := hmac.New(sha256.New, s.state.idKey)
	_, _ = mac.Write([]byte("blur.fact-source-fingerprint.v1\x00"))
	_, _ = mac.Write(s.state.storeID[:])
	_, _ = mac.Write(encoded)
	sum := mac.Sum(nil)
	defer clear(sum)
	return hex.EncodeToString(sum)
}

func (s *Store) encodeLargeSourceFactCursor(cursor largeSourceFactCursor) string {
	payload := mustJSON(cursor)
	defer clear(payload)
	mac := s.largeSourceCursorMAC(payload)
	defer clear(mac)
	return "facts3:" + base64.RawURLEncoding.EncodeToString(payload) + ":" + base64.RawURLEncoding.EncodeToString(mac)
}

func (s *Store) parseLargeSourceFactCursor(raw, entityID string) (largeSourceFactCursor, error) {
	var cursor largeSourceFactCursor
	if len(raw) > maxLargeSourceFactCursorBytes {
		return cursor, enrich.ErrInvalid
	}
	parts := strings.Split(raw, ":")
	if len(parts) != 3 || parts[0] != "facts3" {
		return cursor, enrich.ErrInvalid
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return cursor, enrich.ErrInvalid
	}
	defer clear(payload)
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return cursor, enrich.ErrInvalid
	}
	defer clear(signature)
	want := s.largeSourceCursorMAC(payload)
	defer clear(want)
	if !hmac.Equal(signature, want) || json.Unmarshal(payload, &cursor) != nil || cursor.Entity != entityID || cursor.FactEpoch != "legacy" && !validFactCursorEpoch(cursor.FactEpoch) || cursor.SourceEpoch != "" && !validFactCursorEpoch(cursor.SourceEpoch) || cursor.Page < 0 || cursor.Offset < 0 || cursor.Scan < 0 || len(cursor.Hints) > 64 || !validHash(cursor.Fingerprint) {
		return largeSourceFactCursor{}, enrich.ErrInvalid
	}
	for _, hint := range cursor.Hints {
		if hint < 0 {
			return largeSourceFactCursor{}, enrich.ErrInvalid
		}
	}
	return cursor, nil
}

// scanLargeFactSources reads at most 128 source pages including all hint
// revalidations. A scan that has reached the end at an unchanged source epoch
// can filter unlinked support without guessing across changing snapshots.
func (s *Store) scanLargeFactSources(reader bolt.Reader, record inferredRecord, fact knowledge.Fact, page, offset int, old *largeSourceFactCursor, inline map[string]bool) (largeSourceFactCursor, map[string]bool, bool, error) {
	epoch := record.FactCursorEpoch
	if epoch == "" {
		epoch = "legacy"
	}
	fingerprint := s.largeSourceFactFingerprint(fact)
	cursor := largeSourceFactCursor{Entity: record.Entity.ID, FactEpoch: epoch, SourceEpoch: record.SourceCursorEpoch, Page: page, Offset: offset, Fingerprint: fingerprint, Hints: make([]int, len(fact.Sources))}
	if old != nil && old.SourceEpoch == record.SourceCursorEpoch && old.Fingerprint == fingerprint && len(old.Hints) == len(fact.Sources) && old.Scan <= record.SourcePageCount {
		cursor = *old
		cursor.Hints = append([]int(nil), old.Hints...)
	}
	linked := make(map[string]bool, len(inline)+len(fact.Sources))
	for id := range inline {
		linked[id] = true
	}
	pages := make(map[int]inferredSourcePage)
	reads := 0
	read := func(index int) (inferredSourcePage, error) {
		if page, ok := pages[index]; ok {
			return page, nil
		}
		page, err := s.readInferredSourcePage(reader, record.Entity.ID, index)
		if err == nil {
			pages[index] = page
			reads++
		}
		return page, err
	}
	// Recheck every prior positive in this snapshot. If the stored hint is no
	// longer true, restart rather than trusting a missed directory mutation.
	for i, source := range fact.Sources {
		if source.UserAuthored || linked[source.ID] || cursor.Hints[i] == 0 {
			continue
		}
		index := cursor.Hints[i] - 1
		if index < 0 || index >= record.SourcePageCount {
			return largeSourceFactCursor{}, nil, false, enrich.ErrInvalid
		}
		stored, err := read(index)
		if err != nil {
			return largeSourceFactCursor{}, nil, false, err
		}
		if !slices.Contains(stored.Sources, source.ID) {
			cursor.Scan = 0
			clear(cursor.Hints)
			linked = make(map[string]bool, len(inline))
			for id := range inline {
				linked[id] = true
			}
			break
		}
		linked[source.ID] = true
	}
	allLinked := func() bool {
		for _, source := range fact.Sources {
			if !source.UserAuthored && !linked[source.ID] {
				return false
			}
		}
		return true
	}
	scanStart := cursor.Scan
	for cursor.Scan < record.SourcePageCount && reads < maxFactContinuationSourcePages && !allLinked() {
		index := cursor.Scan
		stored, err := read(index)
		if err != nil {
			// Previously authenticated hints were rechecked above. Preserve only
			// fully scanned pages; an unfinished page must be retried.
			if budget, ok := reader.(*inferredReadBudget); ok && budget.exhausted && cursor.Scan > scanStart {
				return cursor, linked, false, nil
			}
			return largeSourceFactCursor{}, nil, false, err
		}
		for i, source := range fact.Sources {
			if !source.UserAuthored && !linked[source.ID] && slices.Contains(stored.Sources, source.ID) {
				linked[source.ID] = true
				cursor.Hints[i] = index + 1
			}
		}
		cursor.Scan++
	}
	return cursor, linked, allLinked() || cursor.Scan == record.SourcePageCount, nil
}
