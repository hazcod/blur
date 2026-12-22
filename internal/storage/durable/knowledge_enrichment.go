package durable

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/hazcod/blur/internal/appidentity"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/derive"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/storage"
	"github.com/hazcod/blur/internal/storage/physical/bolt"
)

const (
	inferredEntityNS     = "lib-entity-v1"
	inferredSourceNS     = "lib-source-v1"
	inferredNameNS       = "lib-name-v1"
	inferredMetaNS       = "lib-meta-v1"
	inferredFactPageNS   = "lib-fact-page-v1"
	inferredSourcePageNS = "lib-source-page-v1"
	inferredCheckpointID = "backfill"
	// Physical order prefixes must be distinct: namespace hashes do not provide
	// a scan prefix. kindIndex's order prefix belongs to semantic vectors.
	kindInferredEntity byte = 0x05
	kindInferredSource byte = 0x06
)

type inferredRecord struct {
	Entity             knowledge.Entity `json:"entity"`
	Sources            []string         `json:"sources,omitempty"`
	Muted              []string         `json:"muted,omitempty"`
	FactCount          int              `json:"fact_count,omitempty"`
	FactPageCount      int              `json:"fact_page_count,omitempty"`
	FactPagesVersion   uint32           `json:"fact_pages_version,omitempty"`
	SourceCount        int              `json:"source_count,omitempty"`
	SourcePageCount    int              `json:"source_page_count,omitempty"`
	FactCursorEpoch    string           `json:"fact_cursor_epoch,omitempty"`
	SourceCursorEpoch  string           `json:"source_cursor_epoch,omitempty"`
	FactSnapshotEpoch  string           `json:"fact_snapshot_epoch,omitempty"`
	RetireSourceOffset int              `json:"retire_source_offset,omitempty"`
	ReclaimSourcePage  int              `json:"reclaim_source_page,omitempty"`
	ReclaimFactPage    int              `json:"reclaim_fact_page,omitempty"`
	ReclaimFactScan    int              `json:"reclaim_fact_scan,omitempty"`
	ReclaimFactEpoch   string           `json:"reclaim_fact_epoch,omitempty"`
	RetireFactPage     int              `json:"retire_fact_page,omitempty"`
	RetireFactEpoch    string           `json:"retire_fact_epoch,omitempty"`
	LargeSourcePhase   int              `json:"large_source_phase,omitempty"`
	LargeSourceDirty   bool             `json:"large_source_dirty,omitempty"`
	factWindowPage     int
	factWindowOffset   int
	factWindowMore     bool
	factWindowReads    int
}

const inferredFactPageSize = 8
const inferredSourcePageSize = 64
const inferredFactPageBytes = 48 << 10

type inferredFactPage struct {
	EntityID string           `json:"entity_id"`
	Index    int              `json:"index"`
	Facts    []knowledge.Fact `json:"facts"`
}

type inferredSourcePage struct {
	EntityID string   `json:"entity_id"`
	Index    int      `json:"index"`
	Sources  []string `json:"sources"`
}

type inferredOrder struct {
	ID    string `json:"id"`
	Bytes int    `json:"bytes"`
}

var _ enrich.Repository = (*Store)(nil)

// inferredUpdate keeps domain outcomes out of storage's deliberately opaque
// callback error envelope while retaining atomic rollback on every failure.
func (s *Store) inferredUpdate(ctx context.Context, fn func(*Tx) error) error {
	if ctx == nil {
		return enrich.ErrInvalid
	}
	if !s.state.knowledgeMu.TryRLock() {
		return enrich.ErrUnavailable
	}
	defer s.state.knowledgeMu.RUnlock()
	var outcome error
	err := s.Update(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		err := fn(tx)
		for _, expected := range []error{enrich.ErrInvalid, enrich.ErrSourceGone, enrich.ErrStale, enrich.ErrSuppressed, enrich.ErrCapacity} {
			if errors.Is(err, expected) {
				outcome = expected
				return &storage.StoreError{Code: storage.Invalid}
			}
		}
		return err
	})
	if err != nil && outcome != nil {
		return outcome
	}
	return err
}

func inferredOrderNamespace(kind byte) string {
	if kind == kindInferredEntity {
		return inferredEntityNS
	}
	return inferredSourceNS
}

func (tx *Tx) putInferredOrder(kind byte, id string, size int) error {
	ns := inferredOrderNamespace(kind)
	key := tx.store.logicalKey(groupOrder, kind, ns, id)
	defer clear(key)
	plain := mustJSON(inferredOrder{ID: id, Bytes: size})
	defer clear(plain)
	envelope, err := tx.store.seal(key, ns, plain)
	if err != nil {
		return err
	}
	defer clear(envelope)
	return tx.writeEntryLocked(key, envelope, true)
}

func (s *Store) decodeInferredOrder(kind byte, key, value []byte) (inferredOrder, error) {
	if len(value) > 512 {
		return inferredOrder{}, ErrCorrupt
	}
	ns := inferredOrderNamespace(kind)
	plain, err := s.open(key, ns, value)
	if err != nil {
		return inferredOrder{}, ErrCorrupt
	}
	defer clear(plain)
	var order inferredOrder
	if json.Unmarshal(plain, &order) != nil || order.Bytes < 1 || order.Bytes > enrich.MaxEntityBytes || kind == kindInferredEntity && !enrich.IsEntityID(order.ID) || kind == kindInferredSource && !validHash(order.ID) {
		return inferredOrder{}, ErrCorrupt
	}
	expected := s.logicalKey(groupOrder, kind, ns, order.ID)
	defer clear(expected)
	if !bytes.Equal(key, expected) {
		return inferredOrder{}, ErrCorrupt
	}
	return order, nil
}

func (s *Store) readInferredRecord(reader bolt.Reader, id string) (inferredRecord, bool, error) {
	encoded, found, err := s.readIndexValueReader(reader, inferredEntityNS, id, enrich.MaxEntityBytes)
	if err != nil || !found {
		return inferredRecord{}, found, err
	}
	defer clear(encoded)
	var record inferredRecord
	if json.Unmarshal(encoded, &record) != nil || record.Entity.ID != id || !enrich.IsEntityID(id) || record.Entity.Validate() != nil || len(record.Sources) > knowledge.MaxFacts || !validSourceHashIDs(record.Sources) || len(record.Muted) > knowledge.MaxFacts || !validSourceHashIDs(record.Muted) {
		return inferredRecord{}, false, ErrCorrupt
	}
	if record.FactCount == 0 {
		record.FactCount = len(record.Entity.Facts) // schema-9 inline record
	}
	if record.SourceCount == 0 {
		record.SourceCount = len(record.Sources)
	}
	// Removal can leave empty physical pages. Page counts track stable physical
	// positions and may exceed the number of live facts or source links.
	if record.FactCursorEpoch != "" && !validFactCursorEpoch(record.FactCursorEpoch) || record.SourceCursorEpoch != "" && !validFactCursorEpoch(record.SourceCursorEpoch) || record.FactSnapshotEpoch != "" && !validFactCursorEpoch(record.FactSnapshotEpoch) || record.ReclaimFactEpoch != "" && !validFactCursorEpoch(record.ReclaimFactEpoch) || record.RetireFactEpoch != "" && !validFactCursorEpoch(record.RetireFactEpoch) || record.FactPagesVersion > 1 || record.FactCount < len(record.Entity.Facts) || record.FactCount < 0 || record.FactPageCount < 0 || record.RetireSourceOffset < 0 || record.ReclaimSourcePage < 0 || record.ReclaimFactPage < 0 || record.ReclaimFactScan < 0 || record.RetireFactPage < 0 || record.LargeSourcePhase < 0 || record.LargeSourcePhase > 2 || record.SourceCount < len(record.Sources) || record.SourceCount < 0 || record.SourcePageCount < 0 {
		return inferredRecord{}, false, ErrCorrupt
	}
	return record, true, nil
}

func inferredPageID(entityID string, page int) string {
	return fmt.Sprintf("%s-%08x", entityID, page)
}

func (s *Store) readInferredFactPage(reader bolt.Reader, entityID string, page int) (inferredFactPage, error) {
	encoded, found, err := s.readIndexValueReader(reader, inferredFactPageNS, inferredPageID(entityID, page), inferredFactPageBytes)
	if err != nil || !found {
		if err != nil {
			return inferredFactPage{}, err
		}
		return inferredFactPage{}, ErrCorrupt
	}
	defer clear(encoded)
	var record inferredFactPage
	if json.Unmarshal(encoded, &record) != nil || record.EntityID != entityID || record.Index != page || len(record.Facts) > inferredFactPageSize {
		return inferredFactPage{}, ErrCorrupt
	}
	for _, fact := range record.Facts {
		if !validInferredFact(fact) {
			return inferredFactPage{}, ErrCorrupt
		}
	}
	return record, nil
}

func (s *Store) readInferredSourcePage(reader bolt.Reader, entityID string, page int) (inferredSourcePage, error) {
	encoded, found, err := s.readIndexValueReader(reader, inferredSourcePageNS, inferredPageID(entityID, page), 16<<10)
	if err != nil || !found {
		if err != nil {
			return inferredSourcePage{}, err
		}
		return inferredSourcePage{}, ErrCorrupt
	}
	defer clear(encoded)
	var record inferredSourcePage
	if json.Unmarshal(encoded, &record) != nil || record.EntityID != entityID || record.Index != page || len(record.Sources) > inferredSourcePageSize {
		return inferredSourcePage{}, ErrCorrupt
	}
	// Older writers appended source IDs in arrival order. Normalize those
	// authenticated pages before validating uniqueness and hash format.
	sort.Strings(record.Sources)
	if !validSourceHashIDs(record.Sources) {
		return inferredSourcePage{}, ErrCorrupt
	}
	return record, nil
}

func validInferredFact(fact knowledge.Fact) bool {
	return knowledge.Entity{ID: "auto-" + strings.Repeat("a", 64), Kind: knowledge.Topic, Name: "fact page", State: knowledge.Proposed, Facts: []knowledge.Fact{fact}}.Validate() == nil
}

// Filter only the read view. Immutable superseded note revisions remain saved
// for source inspection and task proof, but no longer support current memory.
func (s *Store) currentInferredRecord(reader bolt.Reader, record *inferredRecord) error {
	allSources := append([]string(nil), record.Sources...)
	for pageIndex := 0; pageIndex < record.SourcePageCount; pageIndex++ {
		page, err := s.readInferredSourcePage(reader, record.Entity.ID, pageIndex)
		if err != nil {
			return err
		}
		allSources = append(allSources, page.Sources...)
	}
	current := make(map[string]bool, len(allSources))
	for _, id := range allSources {
		live, err := s.isCurrentNoteSourceReader(reader, id)
		if err != nil {
			return err
		}
		current[id] = live
	}
	facts := make([]knowledge.Fact, 0, knowledge.MaxFacts)
	appendCurrent := func(fact knowledge.Fact) {
		sources := make([]knowledge.Source, 0, len(fact.Sources))
		for _, source := range fact.Sources {
			if source.UserAuthored || current[source.ID] {
				sources = append(sources, source)
			}
		}
		if len(sources) > 0 {
			fact.Sources = sources
			facts = append(facts, fact)
		}
	}
	for _, fact := range record.Entity.Facts {
		appendCurrent(fact)
	}
	// An obsolete note revision must not consume a slot in the current view.
	// Use the same per-entity physical read budget as the initial window and
	// retain the actual cursor whenever further pages remain unexamined.
	pageOffset := 0
	if record.FactPagesVersion == 0 {
		pageOffset = 1
	}
	for record.factWindowMore && len(facts) < knowledge.MaxFacts && record.factWindowReads < maxFactPageReads {
		pageIndex := record.factWindowPage - pageOffset
		if pageIndex < 0 || pageIndex >= record.FactPageCount {
			return ErrCorrupt
		}
		page, err := s.readInferredFactPage(reader, record.Entity.ID, pageIndex)
		if err != nil {
			return err
		}
		record.factWindowReads++
		position := record.factWindowOffset
		if position > len(page.Facts) {
			return ErrCorrupt
		}
		for position < len(page.Facts) && len(facts) < knowledge.MaxFacts {
			appendCurrent(page.Facts[position])
			position++
		}
		record.factWindowPage, record.factWindowOffset = pageIndex+pageOffset, position
		if position == len(page.Facts) {
			record.factWindowPage++
			record.factWindowOffset = 0
		}
		record.factWindowMore = record.factWindowPage < record.FactPageCount+pageOffset
	}
	record.Entity.Facts = facts
	sources := make([]string, 0, min(len(allSources), knowledge.MaxFacts))
	for _, id := range allSources {
		if current[id] {
			if len(sources) < knowledge.MaxFacts {
				sources = append(sources, id)
			}
		}
	}
	record.Sources = sources
	record.Entity.ActivitySourceIDs = append([]string(nil), sources...)
	record.Entity.ActivityHasMore = record.SourceCount > len(sources)
	return nil
}

func decorateInferredEntity(record inferredRecord) knowledge.Entity {
	entity := record.Entity
	entity.FactsHasMore = record.factWindowMore
	if entity.FactsHasMore {
		entity.FactsNext = inferredFactCursor(record, record.factWindowPage, record.factWindowOffset)
	}
	entity.ActivityHasMore = record.SourceCount > len(record.Sources)
	return entity
}

// Dense source directories need their own bounded continuation. Inspect page
// occupancy when the worst case is too large, so sparse historical directories
// can still expose their current facts in the initial view.
func (s *Store) deferLargeSourceInferredRecord(reader bolt.Reader, record *inferredRecord) (bool, error) {
	// Each link can require two current-revision reads and a related-entity
	// read. Reserve room for fact pages and the other transaction operations.
	const initialSourceReadBudget = 768
	perPage := 1 + 3*inferredSourcePageSize
	if record.SourcePageCount <= initialSourceReadBudget/perPage &&
		3*len(record.Sources)+record.SourcePageCount*perPage <= initialSourceReadBudget {
		return false, nil
	}
	// The probe and the later currentness pass each read every source page.
	// Link checks require at most two note reads and one relationship read.
	deferSubject := record.SourcePageCount > initialSourceReadBudget/2
	if !deferSubject {
		cost := 2*record.SourcePageCount + 3*len(record.Sources)
		for index := 0; index < record.SourcePageCount && cost <= initialSourceReadBudget; index++ {
			page, err := s.readInferredSourcePage(reader, record.Entity.ID, index)
			if err != nil {
				return false, err
			}
			cost += 3 * len(page.Sources)
		}
		deferSubject = cost > initialSourceReadBudget
	}
	if !deferSubject {
		return false, nil
	}
	deferUnloadedInferredRecord(record)
	return true, nil
}

// A name can still identify a subject when bounded reads cannot hydrate its
// facts. Expose a cursor from the beginning, not unchecked derived claims.
func maskUnverifiedInferredRecord(record *inferredRecord) {
	record.Entity.Facts = nil
	record.Entity.OpenLoops = nil
	record.Entity.RelatedIDs = nil
	record.Entity.ActivitySourceIDs = nil
	record.Sources = nil
}

func deferUnloadedInferredRecord(record *inferredRecord) {
	maskUnverifiedInferredRecord(record)
	record.factWindowPage, record.factWindowOffset = 0, 0
	record.factWindowMore = record.FactCount > 0
}

func (s *Store) loadInferredFactWindow(reader bolt.Reader, record *inferredRecord) error {
	pageOffset := 0
	if record.FactPagesVersion != 1 {
		pageOffset = 1 // Legacy inline facts occupy physical cursor page zero.
		if len(record.Entity.Facts) == knowledge.MaxFacts {
			record.factWindowPage = 1
			record.factWindowMore = record.FactPageCount > 0
			return nil
		}
	}
	for pageIndex := 0; pageIndex < record.FactPageCount && len(record.Entity.Facts) < knowledge.MaxFacts; pageIndex++ {
		// Sparse pages can otherwise exceed both the transaction and the
		// aggregate per-subject budgets, even when they contain few facts.
		if record.factWindowReads == maxFactPageReads {
			record.factWindowPage = pageIndex + pageOffset
			record.factWindowMore = true
			return nil
		}
		page, err := s.readInferredFactPage(reader, record.Entity.ID, pageIndex)
		if err != nil {
			return err
		}
		record.factWindowReads++
		for index, fact := range page.Facts {
			record.Entity.Facts = append(record.Entity.Facts, fact)
			if len(record.Entity.Facts) == knowledge.MaxFacts {
				record.factWindowPage, record.factWindowOffset = pageIndex+pageOffset, index+1
				if record.factWindowOffset == len(page.Facts) {
					record.factWindowPage++
					record.factWindowOffset = 0
				}
				record.factWindowMore = record.factWindowPage < record.FactPageCount+pageOffset
				return nil
			}
		}
	}
	return nil
}

func (s *Store) readEnrichmentProgress(reader bolt.Reader, sourceID string) (enrich.Progress, bool, error) {
	encoded, found, err := s.readIndexValueReader(reader, inferredSourceNS, sourceID, enrich.MaxProgressBytes)
	if err != nil || !found {
		return enrich.Progress{}, found, err
	}
	defer clear(encoded)
	var progress enrich.Progress
	if json.Unmarshal(encoded, &progress) != nil || progress.SourceID != sourceID || !enrich.ValidProgress(progress) {
		return enrich.Progress{}, false, ErrCorrupt
	}
	return progress, true, nil
}

func (s *Store) GetEnrichmentProgress(ctx context.Context, sourceID string) (enrich.Progress, bool, error) {
	if ctx == nil || !validHash(sourceID) {
		return enrich.Progress{}, false, enrich.ErrInvalid
	}
	var progress enrich.Progress
	var found bool
	err := s.view(ctx, func(reader bolt.Reader) error {
		var err error
		progress, found, err = s.readEnrichmentProgress(reader, sourceID)
		return err
	})
	return progress, found, err
}

func (tx *Tx) putEnrichmentProgress(progress enrich.Progress) error {
	if !enrich.ValidProgress(progress) {
		return enrich.ErrInvalid
	}
	encoded := mustJSON(progress)
	defer clear(encoded)
	if len(encoded) > enrich.MaxProgressBytes {
		return enrich.ErrCapacity
	}
	if err := tx.putIndexValueLocked(inferredSourceNS, progress.SourceID, encoded); err != nil {
		return err
	}
	return tx.putInferredOrder(kindInferredSource, progress.SourceID, len(encoded))
}

func (s *Store) inferredNameIDs(reader bolt.Reader, name string) ([]string, error) {
	encoded, found, err := s.readIndexValueReader(reader, inferredNameNS, s.knowledgeAliasKey(name), 12<<10)
	if err != nil || !found {
		return nil, err
	}
	defer clear(encoded)
	var ids []string
	if json.Unmarshal(encoded, &ids) != nil || len(ids) > enrich.MaxNameEntries {
		return nil, ErrCorrupt
	}
	for i, id := range ids {
		if !enrich.IsEntityID(id) || i > 0 && ids[i-1] >= id {
			return nil, ErrCorrupt
		}
	}
	return ids, nil
}

func (tx *Tx) putInferredRecord(record inferredRecord, existed bool) error {
	return tx.putInferredRecordWithMigration(record, existed, true)
}

// An in-place confirmation must not move a legacy fact window behind an
// ordinary cursor. It still updates the snapshot revision atomically.
func (tx *Tx) putInferredRecordWithMigration(record inferredRecord, existed, migrate bool) error {
	// Every subject write fences readers collecting facts across transactions.
	// Metadata-only writes may also invalidate a snapshot, conservatively.
	var snapshot [16]byte
	if _, err := rand.Read(snapshot[:]); err != nil {
		return err
	}
	record.FactSnapshotEpoch = hex.EncodeToString(snapshot[:])
	if !existed && record.FactCursorEpoch == "" {
		if err := rotateInferredFactCursor(&record); err != nil {
			return err
		}
	}
	entity := record.Entity
	entity.RelatedIDs = nil // Connections are a view of live shared provenance.
	entity.ActivitySourceIDs = append([]string(nil), record.Sources...)
	record.Entity = entity
	if migrate && record.FactPagesVersion == 0 && record.FactPageCount <= maxAtomicLegacyOverflowPages {
		if err := tx.migrateInlineInferredFacts(&record, existed); err != nil {
			return err
		}
	}
	if record.FactCount == 0 && len(entity.Facts) > 0 {
		record.FactCount = len(entity.Facts)
	}
	if record.SourceCount == 0 && len(record.Sources) > 0 {
		record.SourceCount = len(record.Sources)
	}
	if entity.Validate() != nil || len(record.Sources) > knowledge.MaxFacts || len(record.Muted) > knowledge.MaxFacts {
		return enrich.ErrCapacity
	}
	encoded := mustJSON(record)
	defer clear(encoded)
	if len(encoded) > enrich.MaxEntityBytes {
		return enrich.ErrCapacity
	}
	if !existed {
		if err := tx.initializeEmptyLibraryNameIndex(); err != nil {
			return err
		}
		ids, err := tx.store.inferredNameIDs(tx.writer, entity.Name)
		if err != nil {
			return err
		}
		if len(ids) >= enrich.MaxNameEntries {
			return enrich.ErrCapacity
		}
		ids = append(ids, entity.ID)
		sort.Strings(ids)
		if err := tx.putIndexValueLocked(inferredNameNS, tx.store.knowledgeAliasKey(entity.Name), mustJSON(ids)); err != nil {
			return err
		}
		if err := tx.putNewEntityNamePostings(entity); err != nil {
			return err
		}
	}
	if err := tx.putIndexValueLocked(inferredEntityNS, entity.ID, encoded); err != nil {
		return err
	}
	return tx.putInferredOrder(kindInferredEntity, entity.ID, len(encoded))
}

func (tx *Tx) appendInferredFact(record *inferredRecord, fact knowledge.Fact) error {
	if record.FactPagesVersion == 0 && len(record.Entity.Facts) < knowledge.MaxFacts && record.FactPageCount == 0 {
		record.Entity.Facts = append(record.Entity.Facts, fact)
		record.FactCount++
		return nil
	}
	pageIndex := record.FactPageCount - 1
	page := inferredFactPage{EntityID: record.Entity.ID, Index: 0, Facts: []knowledge.Fact{}}
	if pageIndex >= 0 {
		var err error
		page, err = tx.store.readInferredFactPage(tx.writer, record.Entity.ID, pageIndex)
		if err != nil {
			return err
		}
	}
	if pageIndex < 0 || len(page.Facts) >= inferredFactPageSize {
		pageIndex = record.FactPageCount
		page = inferredFactPage{EntityID: record.Entity.ID, Index: pageIndex, Facts: []knowledge.Fact{}}
		record.FactPageCount++
	}
	page.Facts = append(page.Facts, fact)
	encoded := mustJSON(page)
	if len(encoded) > inferredFactPageBytes {
		clear(encoded)
		if len(page.Facts) == 1 {
			return enrich.ErrCapacity
		}
		// A page can fill by bytes before it fills by count. Keep the old
		// page intact and append to a new page rather than losing the fact.
		pageIndex = record.FactPageCount
		page = inferredFactPage{EntityID: record.Entity.ID, Index: pageIndex, Facts: []knowledge.Fact{fact}}
		encoded = mustJSON(page)
		if len(encoded) > inferredFactPageBytes {
			clear(encoded)
			return enrich.ErrCapacity
		}
		record.FactPageCount++
	}
	defer clear(encoded)
	if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(record.Entity.ID, pageIndex), encoded); err != nil {
		return err
	}
	record.FactCount++
	return nil
}

func (tx *Tx) inferredFactExists(record inferredRecord, factID string) (bool, error) {
	for _, fact := range record.Entity.Facts {
		if fact.ID == factID {
			return true, nil
		}
	}
	for pageIndex := 0; pageIndex < record.FactPageCount; pageIndex++ {
		page, err := tx.store.readInferredFactPage(tx.writer, record.Entity.ID, pageIndex)
		if err != nil {
			return false, err
		}
		for _, fact := range page.Facts {
			if fact.ID == factID {
				return true, nil
			}
		}
	}
	return false, nil
}

func (tx *Tx) appendInferredSource(record *inferredRecord, sourceID string) error {
	if slices.Contains(record.Sources, sourceID) {
		return nil
	}
	for pageIndex := 0; pageIndex < record.SourcePageCount; pageIndex++ {
		page, err := tx.store.readInferredSourcePage(tx.writer, record.Entity.ID, pageIndex)
		if err != nil {
			return err
		}
		if slices.Contains(page.Sources, sourceID) {
			return nil
		}
	}
	if err := rotateInferredSourceCursor(record); err != nil {
		return err
	}
	if record.SourceCount < knowledge.MaxFacts {
		record.Sources = append(record.Sources, sourceID)
		sort.Strings(record.Sources)
		record.SourceCount++
		return nil
	}
	pageIndex := record.SourcePageCount - 1
	page := inferredSourcePage{EntityID: record.Entity.ID, Index: 0, Sources: []string{}}
	if pageIndex >= 0 {
		var err error
		page, err = tx.store.readInferredSourcePage(tx.writer, record.Entity.ID, pageIndex)
		if err != nil {
			return err
		}
	}
	if pageIndex < 0 || len(page.Sources) >= inferredSourcePageSize {
		pageIndex = record.SourcePageCount
		page = inferredSourcePage{EntityID: record.Entity.ID, Index: pageIndex, Sources: []string{}}
		record.SourcePageCount++
	}
	page.Sources = append(page.Sources, sourceID)
	sort.Strings(page.Sources)
	encoded := mustJSON(page)
	defer clear(encoded)
	if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(record.Entity.ID, pageIndex), encoded); err != nil {
		return err
	}
	record.SourceCount++
	return nil
}

func validFactCursorEpoch(epoch string) bool {
	if len(epoch) != 32 {
		return false
	}
	decoded, err := hex.DecodeString(epoch)
	return err == nil && hex.EncodeToString(decoded) == epoch
}

func rotateInferredFactCursor(record *inferredRecord) error {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	record.FactCursorEpoch = hex.EncodeToString(random[:])
	return nil
}

func rotateInferredSourceCursor(record *inferredRecord) error {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	record.SourceCursorEpoch = hex.EncodeToString(random[:])
	return nil
}

func inferredFactCursor(record inferredRecord, page, offset int) string {
	epoch := record.FactCursorEpoch
	if epoch == "" {
		epoch = "legacy"
	}
	return fmt.Sprintf("facts2:%s:%s:%d:%d", record.Entity.ID, epoch, page, offset)
}

func parseInferredFactCursor(cursor, entityID string) (string, int, int, error) {
	if cursor == "" {
		return "", 0, 0, nil
	}
	if len(cursor) > 256 {
		return "", 0, 0, enrich.ErrInvalid
	}
	parts := strings.Split(cursor, ":")
	if len(parts) != 5 || parts[0] != "facts2" || parts[1] != entityID || parts[2] != "legacy" && !validFactCursorEpoch(parts[2]) {
		return "", 0, 0, enrich.ErrInvalid
	}
	page, pageErr := strconv.Atoi(parts[3])
	offset, offsetErr := strconv.Atoi(parts[4])
	if pageErr != nil || offsetErr != nil || page < 0 || offset < 0 || strconv.Itoa(page) != parts[3] || strconv.Itoa(offset) != parts[4] {
		return "", 0, 0, enrich.ErrInvalid
	}
	return parts[2], page, offset, nil
}

// A sparse continuation may return no facts while still advancing its cursor.
// This keeps one read transaction bounded regardless of the layout's age.
const (
	maxFactContinuationPageReads   = 128
	maxFactContinuationSourcePages = 128
	// Each source may require two reads (revision lookup and document head).
	maxFactContinuationSourceChecks = 256
)

// Small physical budgets may require the authenticated directory cursor even
// for fewer than 128 pages. Reserve enough room for the worst-case page and
// note-currentness reads instead of repeatedly restarting an oversized load.
func boundedFactSourceScan(reader bolt.Reader, pages, sources int) bool {
	if pages > maxFactContinuationSourcePages {
		return true
	}
	budget, ok := reader.(*inferredReadBudget)
	if !ok {
		return false
	}
	if pages > budget.maxOps-budget.ops-2*sources {
		return true
	}
	maxBytes := budget.maxBytes
	if maxBytes == 0 {
		maxBytes = bolt.MaxTransactionBytes
	}
	remaining := maxBytes - budget.bytes - bolt.MaxValueBytes - bolt.MaxKeyBytes - 2*sources*(bolt.MaxKeyBytes+2048)
	return remaining < 0 || pages > remaining/((16<<10)+bolt.MaxKeyBytes+1024)
}

func (s *Store) ListInferredFactsPage(ctx context.Context, entityID string, request knowledge.FactPageRequest) (knowledge.FactPage, error) {
	page, _, _, err := s.listInferredFactsPage(ctx, entityID, request, "", false, 0, 0)
	return page, err
}

func (s *Store) ListInferredFactSnapshot(ctx context.Context, entityID string, request enrich.FactSnapshotRequest) (enrich.FactSnapshotPage, error) {
	if request.Revision == "" && request.After != "" || request.Revision != "" && request.Revision != "legacy" && !validFactCursorEpoch(request.Revision) || request.MaxReadOps < 0 || request.MaxReadBytes < 0 || (request.MaxReadOps == 0) != (request.MaxReadBytes == 0) || request.MaxReadOps > bolt.MaxTransactionOps || request.MaxReadBytes > bolt.MaxTransactionBytes {
		return enrich.FactSnapshotPage{}, enrich.ErrInvalid
	}
	page, revision, rejected, err := s.listInferredFactsPage(ctx, entityID, knowledge.FactPageRequest{After: request.After, Limit: request.Limit}, request.Revision, true, request.MaxReadOps, request.MaxReadBytes)
	if err != nil {
		return enrich.FactSnapshotPage{}, err
	}
	return enrich.FactSnapshotPage{FactPage: page, Revision: revision, RejectionStateKnown: true, HasUserRejections: rejected}, nil
}

func (s *Store) listInferredFactsPage(ctx context.Context, entityID string, request knowledge.FactPageRequest, expectedRevision string, snapshot bool, maxReadOps, maxReadBytes int) (knowledge.FactPage, string, bool, error) {
	if ctx == nil || !enrich.IsEntityID(entityID) || request.Limit < 1 || request.Limit > knowledge.MaxFacts {
		return knowledge.FactPage{}, "", false, enrich.ErrInvalid
	}
	var epoch string
	var pageIndex, position int
	var scanCursor *largeSourceFactCursor
	var err error
	if !strings.HasPrefix(request.After, "facts3:") {
		epoch, pageIndex, position, err = parseInferredFactCursor(request.After, entityID)
		if err != nil {
			return knowledge.FactPage{}, "", false, err
		}
	}
	page := knowledge.FactPage{Facts: []knowledge.Fact{}}
	revision := ""
	rejected := false
	var budget *inferredReadBudget
	var resumeNext, resumeSourceNext string
	err = s.view(ctx, func(reader bolt.Reader) error {
		if maxReadOps > 0 {
			budget = &inferredReadBudget{reader: reader, maxOps: maxReadOps, maxBytes: maxReadBytes}
			reader = budget
		}
		record, found, err := s.readInferredRecord(reader, entityID)
		if err != nil {
			return err
		}
		if !found {
			return enrich.ErrInvalid
		}
		rejected = len(record.Muted) > 0
		if snapshot {
			revision = record.FactSnapshotEpoch
			if revision == "" {
				revision = "legacy"
			}
			if expectedRevision != "" && expectedRevision != revision {
				return enrich.ErrStale
			}
		}
		if strings.HasPrefix(request.After, "facts3:") {
			parsed, err := s.parseLargeSourceFactCursor(request.After, entityID)
			if err != nil {
				return err
			}
			scanCursor = &parsed
			epoch, pageIndex, position = parsed.FactEpoch, parsed.Page, parsed.Offset
		}
		currentEpoch := record.FactCursorEpoch
		if currentEpoch == "" {
			currentEpoch = "legacy"
		}
		if request.After != "" && epoch != currentEpoch {
			return enrich.ErrStale
		}
		lastPage := record.FactPageCount
		if record.FactPagesVersion == 0 {
			lastPage++
		}
		if pageIndex > lastPage || pageIndex == lastPage && position != 0 {
			return enrich.ErrInvalid
		}
		// Source links are the authority for this subject. A missing note-source
		// mapping by itself only means the ID may be a non-note capture; it does
		// not establish that an orphaned fact still belongs to the subject.
		linkedSources := make(map[string]bool, len(record.Sources))
		for _, id := range record.Sources {
			linkedSources[id] = true
		}
		sourceDirectoryLoaded := record.SourcePageCount == 0
		loadLinkedSources := func() error {
			if sourceDirectoryLoaded {
				return nil
			}
			if record.SourcePageCount > maxFactContinuationSourcePages {
				return enrich.ErrCapacity
			}
			for index := 0; index < record.SourcePageCount; index++ {
				stored, err := s.readInferredSourcePage(reader, entityID, index)
				if err != nil {
					return err
				}
				for _, id := range stored.Sources {
					linkedSources[id] = true
				}
			}
			sourceDirectoryLoaded = true
			return nil
		}
		currentSources := make(map[string]bool)
		progressed := false
		// Only checkpoint after a whole fact or physical page was processed.
		// In particular, a budget exhausted halfway through a fact must retry
		// that fact instead of publishing incomplete source validation.
		checkpoint := func() { resumeNext = inferredFactCursor(record, pageIndex, position) }
	readPages:
		for pagesRead := 0; len(page.Facts) < request.Limit && pagesRead < maxFactContinuationPageReads; pagesRead++ {
			var facts []knowledge.Fact
			if record.FactPagesVersion == 0 && pageIndex == 0 {
				facts = record.Entity.Facts
			} else {
				overflowIndex := pageIndex
				if record.FactPagesVersion == 0 {
					overflowIndex--
				}
				if overflowIndex < 0 || overflowIndex >= record.FactPageCount {
					break
				}
				stored, err := s.readInferredFactPage(reader, entityID, overflowIndex)
				if err != nil {
					return err
				}
				facts = stored.Facts
			}
			if position > len(facts) {
				return enrich.ErrInvalid
			}
			for position < len(facts) && len(page.Facts) < request.Limit {
				fact := facts[position]
				largeResolved := false
				needsDirectory := false
				for _, source := range fact.Sources {
					if !source.UserAuthored && !linkedSources[source.ID] && !sourceDirectoryLoaded {
						needsDirectory = true
					}
				}
				if needsDirectory && boundedFactSourceScan(reader, record.SourcePageCount, len(fact.Sources)) {
					if progressed {
						break readPages
					}
					next, linked, complete, err := s.scanLargeFactSources(reader, record, fact, pageIndex, position, scanCursor, linkedSources)
					if err != nil {
						return err
					}
					if !complete {
						page.HasMore = true
						page.Next = s.encodeLargeSourceFactCursor(next)
						return nil
					}
					// The complete directory scan may still be followed by note
					// currentness reads. Keep its authenticated checkpoint until
					// the whole fact has passed those checks.
					resumeSourceNext = s.encodeLargeSourceFactCursor(next)
					linkedSources, sourceDirectoryLoaded, largeResolved = linked, true, true
				}
				for _, source := range fact.Sources {
					if !source.UserAuthored && !linkedSources[source.ID] && !sourceDirectoryLoaded {
						if err := loadLinkedSources(); err != nil {
							if errors.Is(err, enrich.ErrCapacity) && progressed {
								break readPages
							}
							return err
						}
					}
				}
				newSources := 0
				for _, source := range fact.Sources {
					if !source.UserAuthored && linkedSources[source.ID] {
						if _, checked := currentSources[source.ID]; !checked {
							newSources++
						}
					}
				}
				if len(currentSources)+newSources > maxFactContinuationSourceChecks {
					break readPages
				}
				liveSources := make([]knowledge.Source, 0, len(fact.Sources))
				for _, source := range fact.Sources {
					if source.UserAuthored {
						liveSources = append(liveSources, source)
						continue
					}
					if !linkedSources[source.ID] {
						continue
					}
					live, checked := currentSources[source.ID]
					if !checked {
						var err error
						live, err = s.isCurrentNoteSourceReader(reader, source.ID)
						if err != nil {
							return err
						}
						currentSources[source.ID] = live
					}
					if live {
						liveSources = append(liveSources, source)
					}
				}
				if len(liveSources) > 0 {
					fact.Sources = liveSources
					page.Facts = append(page.Facts, fact)
				}
				position++
				progressed = true
				checkpoint()
				if largeResolved {
					if position == len(facts) {
						pageIndex++
						position = 0
					}
					break readPages
				}
			}
			if position < len(facts) {
				break
			}
			pageIndex++
			position = 0
			progressed = true
			checkpoint()
			if record.FactPagesVersion == 1 && pageIndex >= record.FactPageCount || record.FactPagesVersion == 0 && pageIndex > record.FactPageCount {
				break
			}
		}
		page.HasMore = record.FactPagesVersion == 1 && pageIndex < record.FactPageCount || record.FactPagesVersion == 0 && pageIndex <= record.FactPageCount
		if page.HasMore {
			page.Next = inferredFactCursor(record, pageIndex, position)
		}
		return nil
	})
	if budget != nil && budget.exhausted {
		if ctx.Err() != nil {
			return knowledge.FactPage{}, "", false, ctx.Err()
		}
		// A large source-directory scan can checkpoint within a single fact
		// using its authenticated cursor, before any fact is admitted.
		if err == nil && page.HasMore && page.Next != "" && page.Next != request.After {
			return page, revision, rejected, nil
		}
		if len(page.Facts) == 0 && resumeSourceNext != "" && resumeSourceNext != request.After {
			page.Next, page.HasMore = resumeSourceNext, true
			return page, revision, rejected, nil
		}
		if resumeNext != "" && resumeNext != request.After {
			page.Next, page.HasMore = resumeNext, true
			return page, revision, rejected, nil
		}
		return knowledge.FactPage{}, "", false, enrich.ErrCapacity
	}
	return page, revision, rejected, err
}

func (tx *Tx) deleteInferredIndex(ns, id string) error {
	key := tx.store.logicalKey(groupRecord, kindIndex, "index:"+ns, id)
	defer clear(key)
	return tx.deleteEntryLocked(key)
}

func (tx *Tx) deleteInferredRecord(record inferredRecord) error {
	for page := 0; page < record.FactPageCount; page++ {
		if err := tx.deleteInferredIndex(inferredFactPageNS, inferredPageID(record.Entity.ID, page)); err != nil {
			return err
		}
	}
	for page := 0; page < record.SourcePageCount; page++ {
		if err := tx.deleteInferredIndex(inferredSourcePageNS, inferredPageID(record.Entity.ID, page)); err != nil {
			return err
		}
	}
	return tx.deleteInferredRecordMetadata(record)
}

func (tx *Tx) deleteInferredRecordMetadata(record inferredRecord) error {
	cursor, err := tx.store.readNoteRetirementCursor(tx.writer)
	if err != nil {
		if !errors.Is(err, ErrCorrupt) {
			return err
		}
		// This cursor is disposable maintenance state; it must never prevent
		// a requested erasure, even if its authenticated payload is damaged.
		if err := tx.deleteInferredIndex(inferredMetaNS, noteRetirementCursorID); err != nil {
			return err
		}
		cursor = ""
	}
	if cursor == record.Entity.ID {
		if err := tx.deleteInferredIndex(inferredMetaNS, noteRetirementCursorID); err != nil {
			return err
		}
	}
	if err := tx.deleteNamePostings(record.Entity); err != nil {
		return err
	}
	ids, err := tx.store.inferredNameIDs(tx.writer, record.Entity.Name)
	if err != nil {
		return err
	}
	updated := removeString(ids, record.Entity.ID)
	if len(updated) == len(ids) {
		return ErrCorrupt
	}
	if len(updated) == 0 {
		err = tx.deleteInferredIndex(inferredNameNS, tx.store.knowledgeAliasKey(record.Entity.Name))
	} else {
		err = tx.putIndexValueLocked(inferredNameNS, tx.store.knowledgeAliasKey(record.Entity.Name), mustJSON(updated))
	}
	if err != nil {
		return err
	}
	if err := tx.deleteInferredIndex(inferredEntityNS, record.Entity.ID); err != nil {
		return err
	}
	key := tx.store.logicalKey(groupOrder, kindInferredEntity, inferredEntityNS, record.Entity.ID)
	defer clear(key)
	return tx.deleteEntryLocked(key)
}

// ApplyEnrichment publishes only validated proposals from one exact immutable
// source span, with a compare-and-swap cursor. Progress and claims commit together.
func (s *Store) ApplyEnrichment(ctx context.Context, chunk enrich.Chunk) error {
	var reset *enrichmentGenerationReset
	apply := func() error { return s.applyEnrichmentAfterReset(ctx, chunk, reset) }
	err := apply()
	if errors.Is(err, ErrTransactionBudget) {
		// A model change may touch 64 independently full shared entities. Retire
		// their obsolete claims one at a time rather than retrying the same
		// over-budget atomic reset forever. The final commit still compares the
		// exact old generation/cursor and publishes the span atomically.
		var repairErr error
		reset, repairErr = s.retireEnrichmentGenerationClaims(ctx, chunk, nil)
		if repairErr != nil {
			return repairErr
		}
		if reset != nil {
			err = apply()
		}
	}
	if err == nil {
		// Publishing already committed. Opportunistic maintenance must never
		// turn that success into an error that invites a duplicate retry.
		_, _ = s.retireSupersededNoteClaims(ctx, chunk, false)
		return nil
	}
	if !errors.Is(err, enrich.ErrCapacity) {
		return err
	}
	// The first attempt validates the exact source, span, and model cursor
	// before a capacity failure. Retire only obsolete inferred note claims,
	// in separate bounded transactions, then retry the original atomic commit.
	// Interrupted maintenance leaves valid reverse receipts and no new claims.
	retired, repairErr := s.retireSupersededNoteClaims(ctx, chunk, true)
	if repairErr != nil {
		return repairErr
	}
	if retired {
		err = apply()
	}
	if errors.Is(err, enrich.ErrCapacity) && chunk.CompactionVersion != 0 && len(chunk.Proposals) > 0 {
		// A bounded Library directory must not strand accepted source text.
		// Keep its coverage gap explicit while atomically saving compaction.
		chunk.Proposals, chunk.ClaimsLimited = nil, true
		return apply()
	}
	return err
}

func (s *Store) applyEnrichmentAfterReset(ctx context.Context, chunk enrich.Chunk, reset *enrichmentGenerationReset) error {
	if ctx == nil || !validHash(chunk.SourceID) || !validHash(chunk.ModelKey) || !enrich.ValidCompaction(chunk.CompactionVersion, chunk.Compaction) || chunk.Declined && chunk.CompactionVersion != 0 || chunk.ClaimsLimited && chunk.CompactionVersion == 0 || chunk.FailureCode != "" && (!chunk.Declined || chunk.FailureCode != enrich.FailureInvalidOutput) {
		return enrich.ErrInvalid
	}
	return s.inferredUpdate(ctx, func(tx *Tx) error {
		source, _, found, err := s.sourceEvidenceReader(tx.writer, chunk.SourceID)
		if err != nil {
			return err
		}
		if !found {
			return enrich.ErrSourceGone
		}
		current, err := s.isCurrentNoteSourceReader(tx.writer, chunk.SourceID)
		if err != nil || !current {
			if err != nil {
				return err
			}
			return enrich.ErrSourceGone
		}
		text := source.Text()
		progress, exists, err := s.readEnrichmentProgress(tx.writer, chunk.SourceID)
		if err != nil {
			return err
		}
		if reset != nil && !exists {
			return enrich.ErrStale
		}
		if progress.Suppressed && chunk.CompactionVersion == 0 && chunk.SpanBytes == 0 {
			return enrich.ErrSuppressed
		}
		if progress.Suppressed {
			chunk.Proposals = nil
		}
		retrying := exists && progress.ModelKey == chunk.ModelKey && progress.Declined && progress.FailureCode == enrich.FailureInvalidOutput && chunk.RetryInvalid
		if chunk.RetryInvalid && !retrying {
			return enrich.ErrStale
		}
		size := chunk.SpanBytes
		if size == 0 {
			size = enrich.ChunkBytes
		}
		end, next, complete, err := enrich.NextSizedChunk(text, chunk.Start, size)
		if err != nil || chunk.End != end || chunk.Next != next || chunk.Complete != complete {
			return enrich.ErrStale
		}
		if exists && progress.ModelKey == chunk.ModelKey {
			if progress.Declined && !retrying {
				if chunk.Declined && chunk.FailureCode == progress.FailureCode && chunk.Start == progress.Next && len(chunk.Proposals) == 0 {
					return nil // exact terminal-outcome retry; source/span checked above
				}
				return enrich.ErrStale
			}
			if !chunk.Declined && progress.Next == chunk.Next && progress.Complete == chunk.Complete && chunk.Start < progress.Next {
				return nil
			} // committed retry
			if progress.Next != chunk.Start || progress.Complete {
				return enrich.ErrStale
			}
		} else if chunk.Start != 0 {
			return enrich.ErrStale
		}
		span := strings.TrimSpace(text[chunk.Start:chunk.End])
		if chunk.Declined || source.AppID() == appidentity.BundleID || span == "" {
			if len(chunk.Proposals) > 0 {
				return enrich.ErrInvalid
			}
			if chunk.Declined && (source.AppID() == appidentity.BundleID || span == "") {
				return enrich.ErrInvalid // no model request was necessary for this span
			}
		} else if derive.ValidateSuggestions([]derive.Evidence{{SourceID: chunk.SourceID, Text: span}}, chunk.Proposals) != nil {
			return enrich.ErrInvalid
		}
		if exists && progress.ModelKey != chunk.ModelKey {
			if reset != nil && !sameEnrichmentResetProgress(progress, reset.progress) {
				return enrich.ErrStale
			}
			if !chunk.PreserveClaims && !progress.Suppressed {
				if reset == nil {
					retained, err := tx.pruneInferredClaims(progress, true)
					if err != nil {
						return err
					}
					progress.Entities = retained
				}
			}
			progress.Compaction, progress.CompactionVersion = "", 0
			if !chunk.PreserveClaims && !progress.Suppressed {
				progress.ClaimsLimited = false
			}
			progress.CompactionParts = 0
		}
		if chunk.CompactionVersion != 0 {
			if err := tx.putSourceCompaction(&progress, chunk); err != nil {
				return err
			}
			// Progress is a bounded receipt, never a duplicate summary payload.
			// The independent block is authoritative and remains pageable.
			progress.Compaction, progress.CompactionVersion = "", chunk.CompactionVersion
		}
		progress.ClaimsLimited = progress.ClaimsLimited || chunk.ClaimsLimited
		progress.SourceID, progress.ModelKey, progress.Next, progress.Complete = chunk.SourceID, chunk.ModelKey, next, complete
		progress.OutputRevision = chunk.OutputRevision
		progress.Declined = chunk.Declined
		progress.FailureCode = chunk.FailureCode
		if chunk.Declined {
			progress.Next, progress.Complete = chunk.Start, false
		}
		for _, proposal := range chunk.Proposals {
			domain := source.Domain()
			// A revision's unique evidence domain is not a new real-world
			// context. All user-authored note documents share the local scope.
			if source.AppID() == "sh.blur.notes" {
				domain = "local"
			}
			id := enrich.EntityID(proposal.Kind, proposal.Name, source.AppID(), domain)
			record, found, err := s.readInferredRecord(tx.writer, id)
			if err != nil {
				return err
			}
			if !found {
				record.Entity = knowledge.Entity{ID: id, Kind: proposal.Kind, Name: proposal.Name, State: knowledge.Proposed, Inference: &knowledge.Inference{AppID: source.AppID(), Domain: domain}}
			}
			muted := s.knowledgeAliasKey("fact:" + proposal.Fact)
			if slices.Contains(record.Muted, muted) {
				continue
			}
			factID := enrich.FactID(chunk.SourceID, proposal.Fact)
			duplicate, err := tx.inferredFactExists(record, factID)
			if err != nil {
				return err
			}
			if !duplicate {
				fact := knowledge.Fact{ID: factID, Text: proposal.Fact, State: knowledge.Proposed, Sources: []knowledge.Source{{ID: chunk.SourceID}}}
				if err := tx.appendInferredFact(&record, fact); err != nil {
					return err
				}
			}
			if err := tx.appendInferredSource(&record, chunk.SourceID); err != nil {
				return err
			}
			if !slices.Contains(progress.Entities, id) {
				progress.Entities = append(progress.Entities, id)
				sort.Strings(progress.Entities)
			}
			if len(progress.Entities) > enrich.MaxSourceEntities {
				return enrich.ErrCapacity
			}
			if err := tx.putInferredRecord(record, found); err != nil {
				return err
			}
		}
		return tx.putEnrichmentProgress(progress)
	})
}

func (s *Store) ListInferredKnowledge(ctx context.Context, request enrich.PageRequest) (knowledge.Page, error) {
	if ctx == nil || request.Limit < 1 || request.Limit > knowledge.MaxPageSize || request.After != "" && !enrich.IsEntityID(request.After) {
		return knowledge.Page{}, enrich.ErrInvalid
	}
	var after []byte
	if request.After != "" {
		var err error
		after, err = s.cursorKey(groupOrder, kindInferredEntity, inferredEntityNS, request.After)
		if err != nil {
			return knowledge.Page{}, err
		}
		defer clear(after)
	}
	page := knowledge.Page{Entities: []knowledge.Entity{}}
	err := s.view(ctx, func(reader bolt.Reader) error {
		budget := &inferredReadBudget{reader: reader, maxOps: bolt.MaxTransactionOps}
		entries, more, err := budget.Scan([]byte{groupOrder, kindInferredEntity}, after, request.Limit, 256<<10)
		if err != nil {
			return mapStorePhysicalError(err)
		}
		defer clearBoltEntries(entries)
		page.HasMore = more
		used := 0
		boundary := func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if page.Next == "" {
				return enrich.ErrCapacity
			}
			page.HasMore = true
			return nil
		}
		for _, entry := range entries {
			order, err := s.decodeInferredOrder(kindInferredEntity, entry.Key, entry.Value)
			if err != nil {
				return err
			}
			record, found, err := s.readInferredRecord(budget, order.ID)
			if err != nil {
				if budget.exhausted {
					return boundary()
				}
				return err
			}
			if !found {
				return ErrCorrupt
			}
			deferred, err := s.deferLargeSourceInferredRecord(budget, &record)
			if err != nil {
				if budget.exhausted {
					return boundary()
				}
				return err
			}
			if !deferred {
				if err := s.loadInferredFactWindow(budget, &record); err != nil {
					if budget.exhausted {
						return boundary()
					}
					return err
				}
				if err := s.currentInferredRecord(budget, &record); err != nil {
					if budget.exhausted {
						return boundary()
					}
					return err
				}
			}
			if len(record.Entity.Facts) > 0 || record.factWindowMore {
				if len(record.Entity.Facts) == 0 {
					maskUnverifiedInferredRecord(&record)
				}
				entity := decorateInferredEntity(record)
				encoded := mustJSON(entity)
				size := len(encoded) + 1 // Array separator; reserve envelope space below.
				clear(encoded)
				if size > knowledge.MaxPageBytes-1024-used {
					return boundary()
				}
				page.Entities = append(page.Entities, entity)
				used += size
			}
			page.Next = order.ID
		}
		return nil
	})
	if err != nil {
		return knowledge.Page{}, err
	}
	if !page.HasMore {
		page.Next = ""
	}
	return page, nil
}

func (s *Store) connectInferred(reader bolt.Reader, record *inferredRecord) error {
	seen := map[string]bool{}
	for _, sourceID := range record.Sources {
		progress, found, err := s.readEnrichmentProgress(reader, sourceID)
		if err != nil {
			return err
		}
		if !found {
			return ErrCorrupt
		}
		for _, id := range progress.Entities {
			if id != record.Entity.ID {
				seen[id] = true
			}
		}
	}
	for id := range seen {
		record.Entity.RelatedIDs = append(record.Entity.RelatedIDs, id)
	}
	sort.Strings(record.Entity.RelatedIDs)
	return nil
}

// GetInferredRejectionState reads only the authenticated subject header; it
// does not scan fact pages or expose the contents of a user decision.
func (s *Store) GetInferredRejectionState(ctx context.Context, id string) (rejected, found bool, err error) {
	if ctx == nil || !enrich.IsEntityID(id) {
		return false, false, enrich.ErrInvalid
	}
	err = s.view(ctx, func(reader bolt.Reader) error {
		record, ok, err := s.readInferredRecord(reader, id)
		if err != nil {
			return err
		}
		found = ok
		if ok {
			rejected = len(record.Muted) > 0
		}
		return nil
	})
	return rejected, found, err
}

func (s *Store) GetInferredKnowledge(ctx context.Context, id string) (knowledge.Entity, bool, error) {
	if ctx == nil || !enrich.IsEntityID(id) {
		return knowledge.Entity{}, false, enrich.ErrInvalid
	}
	var record inferredRecord
	var found bool
	err := s.view(ctx, func(reader bolt.Reader) error {
		var err error
		record, found, err = s.readInferredRecord(reader, id)
		if err != nil || !found {
			return err
		}
		deferred, err := s.deferLargeSourceInferredRecord(reader, &record)
		if err != nil {
			return err
		}
		if deferred {
			if !record.factWindowMore {
				record, found = inferredRecord{}, false
			}
			return nil
		}
		if err := s.loadInferredFactWindow(reader, &record); err != nil {
			return err
		}
		if err := s.currentInferredRecord(reader, &record); err != nil {
			return err
		}
		if len(record.Entity.Facts) == 0 && !record.factWindowMore {
			record, found = inferredRecord{}, false
			return nil
		}
		if len(record.Entity.Facts) == 0 {
			maskUnverifiedInferredRecord(&record)
			return nil // Later pages have not been checked yet.
		}
		return s.connectInferred(reader, &record)
	})
	return decorateInferredEntity(record), found, err
}

func (s *Store) FindInferredKnowledge(ctx context.Context, name string) ([]knowledge.Entity, error) {
	if ctx == nil || len(name) > knowledge.MaxTextBytes || strings.TrimSpace(name) == "" {
		return nil, enrich.ErrInvalid
	}
	entities := []knowledge.Entity{}
	// Reserve the bounded posting scan in addition to the original entity and
	// source checks. Adding an index must not shrink supported read fanout.
	err := s.viewWithReadLimit(ctx, nameLookupReadLimit, func(reader bolt.Reader) error {
		budget := &inferredReadBudget{reader: reader, maxOps: nameLookupReadLimit}
		capacity := func(err error) error {
			if cancel := ctx.Err(); cancel != nil {
				return cancel
			}
			if budget.exhausted {
				return enrich.ErrCapacity
			}
			return err
		}
		lookup, err := s.newNameLookup(budget)
		if err != nil {
			return capacity(err)
		}
		ids, more, err := lookup.exact(name)
		if err != nil {
			return capacity(err)
		}
		if more {
			return enrich.ErrCapacity
		}
		used := 0
		for _, id := range ids {
			record, found, err := s.readInferredRecord(budget, id)
			if err != nil {
				return capacity(err)
			}
			if !found {
				return ErrCorrupt
			}
			deferred, err := s.deferLargeSourceInferredRecord(budget, &record)
			if err != nil {
				return capacity(err)
			}
			if !deferred {
				if err := s.loadInferredFactWindow(budget, &record); err != nil {
					return capacity(err)
				}
				if err := s.currentInferredRecord(budget, &record); err != nil {
					return capacity(err)
				}
			}
			if len(record.Entity.Facts) == 0 && !record.factWindowMore {
				continue
			}
			if len(record.Entity.Facts) == 0 {
				maskUnverifiedInferredRecord(&record)
			}
			entity := decorateInferredEntity(record)
			encoded := mustJSON(entity)
			size := len(encoded) + 1
			clear(encoded)
			if size > knowledge.MaxPageBytes-1024-used {
				return enrich.ErrCapacity
			}
			used += size
			entities = append(entities, entity)
		}
		return nil
	})
	return entities, err
}

const maxInferredKnowledgeNameBatch = 16

// FindInferredKnowledgeByNames resolves several exact subject-name/alias keys
// under one consistent encrypted-store read snapshot. Results follow the
// caller's query priority, then the durable sorted ID order for each name. The
// boolean reports incomplete coverage, including unread subject fact pages.
func (s *Store) FindInferredKnowledgeByNames(ctx context.Context, names []string, limit int) ([]knowledge.Entity, bool, error) {
	return s.FindInferredKnowledgeByNamesInScope(ctx, names, limit, nil, nil)
}

// Apply app/domain filters before admitting an entity to the result limit.
// Other contexts sharing a folded name cannot crowd out a requested correction.
func (s *Store) FindInferredKnowledgeByNamesInScope(ctx context.Context, names []string, limit int, appIDs, domains []string) ([]knowledge.Entity, bool, error) {
	entities, candidateMore, factsMore, err := s.findInferredKnowledgeByNamesDetailedInScope(ctx, names, limit, appIDs, domains, false)
	return entities, candidateMore || factsMore, err
}

// FindInferredKnowledgeByNamesDetailedInScope distinguishes omitted subjects
// from an admitted subject whose facts still need a bounded continuation.
func (s *Store) FindInferredKnowledgeByNamesDetailedInScope(ctx context.Context, names []string, limit int, appIDs, domains []string) ([]knowledge.Entity, bool, bool, error) {
	return s.findInferredKnowledgeByNamesDetailedInScope(ctx, names, limit, appIDs, domains, true)
}

func (s *Store) findInferredKnowledgeByNamesDetailedInScope(ctx context.Context, names []string, limit int, appIDs, domains []string, strict bool) ([]knowledge.Entity, bool, bool, error) {
	if ctx == nil || len(names) == 0 || len(names) > maxInferredKnowledgeNameBatch || limit < 1 || limit > maxInferredKnowledgeNameBatch {
		return nil, false, false, enrich.ErrInvalid
	}
	queries := make([]string, 0, len(names))
	querySeen := make(map[string]bool, len(names))
	for _, name := range names {
		normalized := knowledge.NormalizeExact(name)
		if normalized == "" || len(normalized) > knowledge.MaxTextBytes {
			return nil, false, false, enrich.ErrInvalid
		}
		if !querySeen[normalized] {
			querySeen[normalized] = true
			queries = append(queries, name)
		}
	}
	entities := make([]knowledge.Entity, 0, limit)
	seen := make(map[string]bool, limit)
	used, hasMore, factsMore := 0, false, false
	err := s.viewWithReadLimit(ctx, nameLookupReadLimit, func(reader bolt.Reader) error {
		budget := &inferredReadBudget{reader: reader, maxOps: nameLookupReadLimit}
		lookup, err := s.newNameLookup(budget)
		if err != nil {
			if budget.exhausted {
				hasMore = true
				return nil
			}
			return err
		}
		if strict && lookup.foldedToo {
			exists, err := libraryEntitiesExist(budget)
			if err != nil {
				if budget.exhausted {
					hasMore = true
					return nil
				}
				return err
			}
			hasMore = hasMore || exists
		}
		// consider admits one candidate; done reports that the limit is reached.
		consider := func(id string) (done bool, err error) {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if seen[id] {
				return false, nil
			}
			seen[id] = true
			record, found, err := s.readInferredRecord(budget, id)
			if err != nil {
				if budget.exhausted {
					hasMore = true
					return true, nil
				}
				return false, err
			}
			if !found {
				return false, ErrCorrupt
			}
			app, domain := "", ""
			if record.Entity.Inference != nil {
				app, domain = record.Entity.Inference.AppID, record.Entity.Inference.Domain
			}
			if len(appIDs) > 0 && !slices.Contains(appIDs, app) || len(domains) > 0 && !slices.Contains(domains, domain) {
				return false, nil
			}
			deferred, err := s.deferLargeSourceInferredRecord(budget, &record)
			if err != nil {
				if budget.exhausted {
					hasMore = true
					return true, nil
				}
				return false, err
			}
			if !deferred {
				if err := s.loadInferredFactWindow(budget, &record); err != nil {
					if budget.exhausted {
						hasMore = true
						return true, nil
					}
					return false, err
				}
				if err := s.currentInferredRecord(budget, &record); err != nil {
					if budget.exhausted {
						hasMore = true
						return true, nil
					}
					return false, err
				}
			}
			// Later pages may contain current evidence or a correction even
			// when this bounded window is empty after note filtering.
			factsMore = factsMore || record.factWindowMore
			if len(record.Entity.Facts) == 0 && !record.factWindowMore && (!strict || len(record.Muted) <= 0) {
				return false, nil
			}
			if len(record.Entity.Facts) == 0 {
				maskUnverifiedInferredRecord(&record)
			}
			if len(entities) == limit {
				hasMore = true
				return true, nil
			}
			entity := decorateInferredEntity(record)
			encoded := mustJSON(entity)
			size := len(encoded) + 1
			clear(encoded)
			if size > knowledge.MaxPageBytes-1024-used {
				hasMore = true
				return true, nil
			}
			used += size
			entities = append(entities, entity)
			return false, nil
		}
		for _, name := range queries {
			ids, more, err := lookup.exact(name)
			if err != nil {
				if budget.exhausted {
					hasMore = true
					return nil
				}
				return err
			}
			hasMore = hasMore || more
			for _, id := range ids {
				if done, err := consider(id); err != nil || done {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, false, false, err
	}
	return entities, hasMore, factsMore, nil
}

func (tx *Tx) suppressInferredSources(sources []string) error {
	for _, sourceID := range sources {
		progress, found, err := tx.store.readEnrichmentProgress(tx.writer, sourceID)
		if err != nil {
			return err
		}
		if !found {
			return ErrCorrupt
		}
		progress.Suppressed = true
		if err := tx.putEnrichmentProgress(progress); err != nil {
			return err
		}
	}
	return nil
}

func correctedInferredFact(fact knowledge.Fact, text string, sources []string) (knowledge.Fact, error) {
	supersedes := slices.Clone(fact.Supersedes)
	for _, id := range sources {
		if !slices.Contains(supersedes, id) {
			supersedes = append(supersedes, id)
		}
	}
	if len(supersedes) > 64 { // knowledge.Fact's authenticated provenance bound
		return knowledge.Fact{}, enrich.ErrCapacity
	}
	return knowledge.Fact{ID: fact.ID, Text: text, State: knowledge.Confirmed, Sources: []knowledge.Source{{UserAuthored: true}}, Supersedes: supersedes}, nil
}

func (s *Store) changeInferredFact(ctx context.Context, id, factID, text string, dismiss bool) error {
	if ctx == nil || !enrich.IsEntityID(id) || !validOpaqueID(factID) || !dismiss && !enrich.ValidCorrection(text) {
		return enrich.ErrInvalid
	}
	return s.inferredUpdate(ctx, func(tx *Tx) error {
		record, found, err := s.readInferredRecord(tx.writer, id)
		if err != nil {
			return err
		}
		if !found {
			return enrich.ErrInvalid
		}
		for i, fact := range record.Entity.Facts {
			if fact.ID != factID {
				continue
			}
			var sources []string
			for _, source := range fact.Sources {
				if source.ID != "" {
					sources = append(sources, source.ID)
				}
			}
			if err := tx.suppressInferredSources(sources); err != nil {
				return err
			}
			muted := s.knowledgeAliasKey("fact:" + fact.Text)
			if !slices.Contains(record.Muted, muted) {
				record.Muted = append(record.Muted, muted)
				sort.Strings(record.Muted)
			}
			if dismiss {
				if err := rotateInferredFactCursor(&record); err != nil {
					return err
				}
				record.Entity.Facts = append(record.Entity.Facts[:i], record.Entity.Facts[i+1:]...)
				record.FactCount--
			} else {
				corrected, err := correctedInferredFact(fact, text, sources)
				if err != nil {
					return err
				}
				record.Entity.Facts[i] = corrected
			}
			return tx.putInferredRecord(record, true)
		}
		for pageIndex := 0; pageIndex < record.FactPageCount; pageIndex++ {
			page, err := s.readInferredFactPage(tx.writer, id, pageIndex)
			if err != nil {
				return err
			}
			for i, fact := range page.Facts {
				if fact.ID != factID {
					continue
				}
				var sources []string
				for _, source := range fact.Sources {
					if source.ID != "" {
						sources = append(sources, source.ID)
					}
				}
				if err := tx.suppressInferredSources(sources); err != nil {
					return err
				}
				muted := s.knowledgeAliasKey("fact:" + fact.Text)
				if !slices.Contains(record.Muted, muted) {
					if len(record.Muted) >= knowledge.MaxFacts {
						return enrich.ErrCapacity
					}
					record.Muted = append(record.Muted, muted)
					sort.Strings(record.Muted)
				}
				if dismiss {
					if err := rotateInferredFactCursor(&record); err != nil {
						return err
					}
					page.Facts = append(page.Facts[:i], page.Facts[i+1:]...)
					record.FactCount--
				} else {
					corrected, err := correctedInferredFact(fact, text, sources)
					if err != nil {
						return err
					}
					page.Facts[i] = corrected
				}
				encoded := mustJSON(page)
				defer clear(encoded)
				if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, pageIndex), encoded); err != nil {
					return err
				}
				return tx.putInferredRecord(record, true)
			}
		}
		return enrich.ErrInvalid
	})
}

func (s *Store) CorrectInferredFact(ctx context.Context, id, factID, text string) error {
	return s.changeInferredFact(ctx, id, factID, text, false)
}
func (s *Store) DismissInferredFact(ctx context.Context, id, factID string) error {
	return s.changeInferredFact(ctx, id, factID, "", true)
}

func (s *Store) DeleteInferredKnowledge(ctx context.Context, id string) error {
	return s.deleteInferredKnowledgeStaged(ctx, id, nil)
}

func (tx *Tx) removeInferredClaims(progress enrich.Progress) error {
	_, err := tx.pruneInferredClaims(progress, false)
	return err
}

// Regeneration can replace proposals, but an explicit confirmation survives.
// Source erasure always passes false and removes every source-backed claim.
// Retained entity IDs stay in the source receipt for later bounded erasure.
func (tx *Tx) pruneInferredClaims(progress enrich.Progress, preserveConfirmed bool) ([]string, error) {
	var retained []string
	for _, id := range progress.Entities {
		record, found, err := tx.store.readInferredRecord(tx.writer, id)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, ErrCorrupt
		}
		originalSourceCount := record.SourceCount
		facts := record.Entity.Facts[:0]
		removedFact := false
		keepSource := false
		for _, fact := range record.Entity.Facts {
			remove := false
			for _, source := range fact.Sources {
				if source.ID == progress.SourceID {
					remove = true
				}
			}
			fact.Supersedes = removeString(fact.Supersedes, progress.SourceID)
			if remove && preserveConfirmed && fact.State == knowledge.Confirmed {
				remove, keepSource = false, true
			}
			if !remove {
				facts = append(facts, fact)
			} else {
				removedFact = true
				record.FactCount--
			}
		}
		clear(record.Entity.Facts[len(facts):])
		record.Entity.Facts = facts
		for pageIndex := 0; pageIndex < record.FactPageCount; pageIndex++ {
			page, err := tx.store.readInferredFactPage(tx.writer, id, pageIndex)
			if err != nil {
				return nil, err
			}
			kept := page.Facts[:0]
			for _, fact := range page.Facts {
				remove := false
				for _, source := range fact.Sources {
					if source.ID == progress.SourceID {
						remove = true
					}
				}
				fact.Supersedes = removeString(fact.Supersedes, progress.SourceID)
				if remove && preserveConfirmed && fact.State == knowledge.Confirmed {
					remove, keepSource = false, true
				}
				if remove {
					removedFact = true
					record.FactCount--
				} else {
					kept = append(kept, fact)
				}
			}
			page.Facts = kept
			encoded := mustJSON(page)
			if err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(id, pageIndex), encoded); err != nil {
				clear(encoded)
				return nil, err
			}
			clear(encoded)
		}
		if keepSource {
			retained = append(retained, id)
		} else {
			if slices.Contains(record.Sources, progress.SourceID) {
				record.SourceCount--
			}
			record.Sources = removeString(record.Sources, progress.SourceID)
			for pageIndex := 0; pageIndex < record.SourcePageCount; pageIndex++ {
				page, err := tx.store.readInferredSourcePage(tx.writer, id, pageIndex)
				if err != nil {
					return nil, err
				}
				before := len(page.Sources)
				page.Sources = removeString(page.Sources, progress.SourceID)
				record.SourceCount -= before - len(page.Sources)
				encoded := mustJSON(page)
				if err := tx.putIndexValueLocked(inferredSourcePageNS, inferredPageID(id, pageIndex), encoded); err != nil {
					clear(encoded)
					return nil, err
				}
				clear(encoded)
			}
		}
		if len(facts) == 0 && record.FactCount == 0 && record.SourceCount == 0 {
			if err := tx.deleteInferredRecord(record); err != nil {
				return nil, err
			}
		} else {
			if record.SourceCount != originalSourceCount {
				if err := rotateInferredSourceCursor(&record); err != nil {
					return nil, err
				}
			}
			if removedFact {
				if err := rotateInferredFactCursor(&record); err != nil {
					return nil, err
				}
			}
			if record.SourceCount == 0 {
				record.Entity.Inference = nil
			}
			if err := tx.putInferredRecord(record, true); err != nil {
				return nil, err
			}
		}
	}
	return retained, nil
}

// Called inside the same source-deletion transaction, before deleting primary
// evidence. Reverse provenance bounds this work independently of Library size.
func (tx *Tx) removeEnrichmentSource(sourceID string) error {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	progress, found, err := tx.store.readEnrichmentProgress(tx.writer, sourceID)
	if err != nil {
		return err
	}
	if found {
		// Compaction can span arbitrarily many bounded records. Force the
		// public deletion coordinator onto its resumable, gated path.
		if progress.CompactionSlots > 0 {
			return ErrTransactionBudget
		}
		if err := tx.removeInferredClaims(progress); err != nil {
			return err
		}
		if err := tx.deleteInferredIndex(inferredSourceNS, sourceID); err != nil {
			return err
		}
		key := tx.store.logicalKey(groupOrder, kindInferredSource, inferredSourceNS, sourceID)
		err := tx.deleteEntryLocked(key)
		clear(key)
		if err != nil {
			return err
		}
	}
	checkpoint, exists, err := tx.store.readEnrichmentCheckpoint(tx.writer)
	if err != nil {
		return err
	}
	if exists && (checkpoint.After == sourceID || found && progress.Declined && progress.ModelKey == checkpoint.ModelKey && checkpoint.CoverageLimited) {
		checkpoint.After = ""
		checkpoint.Complete = false
		checkpoint.CoverageLimited = false // recomputed from live receipts on repair
		checkpoint.CaptureAfter = ""
		checkpoint.CaptureComplete = false
		return tx.putIndexValueLocked(inferredMetaNS, inferredCheckpointID, mustJSON(checkpoint))
	}
	return nil
}

func (s *Store) readEnrichmentCheckpoint(reader bolt.Reader) (enrich.Checkpoint, bool, error) {
	encoded, found, err := s.readIndexValueReader(reader, inferredMetaNS, inferredCheckpointID, 512)
	if err != nil || !found {
		return enrich.Checkpoint{}, found, err
	}
	defer clear(encoded)
	var checkpoint enrich.Checkpoint
	if json.Unmarshal(encoded, &checkpoint) != nil || !validHash(checkpoint.ModelKey) || checkpoint.After != "" && !validHash(checkpoint.After) || !storage.ValidCaptureEvidenceCursor(checkpoint.CaptureAfter) {
		return enrich.Checkpoint{}, false, ErrCorrupt
	}
	return checkpoint, true, nil
}
func (s *Store) GetEnrichmentCheckpoint(ctx context.Context) (enrich.Checkpoint, bool, error) {
	var checkpoint enrich.Checkpoint
	var found bool
	err := s.view(ctx, func(reader bolt.Reader) error {
		var err error
		checkpoint, found, err = s.readEnrichmentCheckpoint(reader)
		return err
	})
	return checkpoint, found, err
}
func (s *Store) PutEnrichmentCheckpoint(ctx context.Context, checkpoint enrich.Checkpoint) error {
	if ctx == nil || !validHash(checkpoint.ModelKey) || checkpoint.After != "" && !validHash(checkpoint.After) || !storage.ValidCaptureEvidenceCursor(checkpoint.CaptureAfter) {
		return enrich.ErrInvalid
	}
	return s.inferredUpdate(ctx, func(tx *Tx) error {
		if checkpoint.After != "" {
			key := s.logicalKey(groupRecord, kindObservation, "", checkpoint.After)
			found, err := tx.writer.Has(key)
			clear(key)
			if err != nil {
				return mapStorePhysicalError(err)
			}
			if !found {
				checkpoint.After = ""
				checkpoint.Complete = false
			}
		}
		return tx.putIndexValueLocked(inferredMetaNS, inferredCheckpointID, mustJSON(checkpoint))
	})
}

// Caller holds knowledgeMu exclusively. One entity/source per transaction keeps
// erasure bounded even with a large Library and retained user corrections.
func (s *Store) deleteAllInferredKnowledge(ctx context.Context) error {
	for _, kind := range []byte{kindInferredEntity, kindInferredSource} {
		for {
			var order inferredOrder
			found := false
			err := s.view(ctx, func(reader bolt.Reader) error {
				entries, _, err := reader.Scan([]byte{groupOrder, kind}, nil, 1, 1024)
				if err != nil {
					return mapStorePhysicalError(err)
				}
				defer clearBoltEntries(entries)
				if len(entries) == 0 {
					return nil
				}
				order, err = s.decodeInferredOrder(kind, entries[0].Key, entries[0].Value)
				found = err == nil
				return err
			})
			if err != nil {
				return err
			}
			if !found {
				break
			}
			err = s.Update(ctx, func(tx *Tx) error {
				tx.mu.Lock()
				defer tx.mu.Unlock()
				if kind == kindInferredEntity {
					record, exists, err := s.readInferredRecord(tx.writer, order.ID)
					if err != nil {
						return err
					}
					if !exists {
						return ErrCorrupt
					}
					return tx.deleteInferredRecord(record)
				}
				progress, exists, err := s.readEnrichmentProgress(tx.writer, order.ID)
				if err != nil {
					return err
				}
				if !exists {
					return ErrCorrupt
				}
				if progress.CompactionSlots > 0 {
					return tx.eraseOneSourceCompaction(&progress)
				}
				if err := tx.deleteInferredIndex(inferredSourceNS, order.ID); err != nil {
					return err
				}
				key := s.logicalKey(groupOrder, kind, inferredSourceNS, order.ID)
				defer clear(key)
				return tx.deleteEntryLocked(key)
			})
			if err != nil {
				return err
			}
		}
	}
	return s.Update(ctx, func(tx *Tx) error {
		tx.mu.Lock()
		defer tx.mu.Unlock()
		_, found, err := s.readEnrichmentCheckpoint(tx.writer)
		if err != nil || !found {
			return err
		}
		return tx.deleteInferredIndex(inferredMetaNS, inferredCheckpointID)
	})
}
