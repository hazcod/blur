package durable

// reclaimSparseInferredFactPage packs facts in order using a bounded number of
// page reads per transaction. Between the destination and scan cursor, every
// page has been observed empty. Layout changes by other writers invalidate that
// observation via the fact cursor epoch. Appends only affect the tail, which
// is checked again before a scan finishes.
func (tx *Tx) reclaimSparseInferredFactPage(record inferredRecord) (changed bool, start int, more bool, err error) {
	if record.ReclaimFactEpoch != record.FactCursorEpoch || record.ReclaimFactPage >= record.FactPageCount {
		record.ReclaimFactPage, record.ReclaimFactScan = 0, 0
		record.ReclaimFactEpoch = record.FactCursorEpoch
	}
	start = record.ReclaimFactPage
	dest := record.ReclaimFactPage
	scan := max(record.ReclaimFactScan, dest+1)
	page, err := tx.store.readInferredFactPage(tx.writer, record.Entity.ID, dest)
	if err != nil {
		return false, start, false, err
	}
	save := func(more bool) (bool, int, bool, error) {
		record.ReclaimFactPage, record.ReclaimFactScan = dest, scan
		if err := tx.putInferredRecord(record, true); err != nil {
			return false, start, false, err
		}
		return false, start, more, nil
	}
	if len(page.Facts) >= inferredFactPageSize {
		dest++
		scan = max(scan, dest+1)
		return save(dest < record.FactPageCount)
	}
	end := min(scan+maxRetirementSourcePages, record.FactPageCount)
	for scan < end {
		next, err := tx.store.readInferredFactPage(tx.writer, record.Entity.ID, scan)
		if err != nil {
			return false, start, false, err
		}
		if len(next.Facts) == 0 {
			scan++
			continue
		}
		moved := 0
		for moved < len(next.Facts) && len(page.Facts) < inferredFactPageSize {
			page.Facts = append(page.Facts, next.Facts[moved])
			encoded := mustJSON(page)
			size := len(encoded)
			clear(encoded)
			if size > inferredFactPageBytes {
				page.Facts = page.Facts[:len(page.Facts)-1]
				break
			}
			moved++
		}
		if moved == 0 {
			// The next fact does not fit by byte size; leave this page in
			// place and fill the next one without skipping the fact.
			dest++
			scan = max(scan, dest+1)
			return save(true)
		}
		next.Facts = next.Facts[moved:]
		for _, updated := range []inferredFactPage{page, next} {
			encoded := mustJSON(updated)
			err := tx.putIndexValueLocked(inferredFactPageNS, inferredPageID(record.Entity.ID, updated.Index), encoded)
			clear(encoded)
			if err != nil {
				return false, start, false, err
			}
		}
		if len(next.Facts) == 0 && scan < record.FactPageCount-1 {
			scan++
		}
		record.ReclaimFactPage, record.ReclaimFactScan = dest, scan
		priorEpoch := record.FactCursorEpoch
		if err := rotateInferredFactCursor(&record); err != nil {
			return false, start, false, err
		}
		// The retirement scan is circular. Keep its place across our own
		// packing; it will revisit any facts moved behind it on the next pass.
		if record.RetireFactEpoch == priorEpoch {
			record.RetireFactEpoch = record.FactCursorEpoch
		}
		record.ReclaimFactEpoch = record.FactCursorEpoch
		if err := tx.putInferredRecord(record, true); err != nil {
			return false, start, false, err
		}
		return true, start, true, nil
	}
	if scan < record.FactPageCount {
		return save(true)
	}
	// An append can populate the previously scanned tail without changing the
	// cursor epoch. Revisit it before deciding the remaining pages are empty.
	last := record.FactPageCount - 1
	if last > dest {
		tail, err := tx.store.readInferredFactPage(tx.writer, record.Entity.ID, last)
		if err != nil {
			return false, start, false, err
		}
		if len(tail.Facts) != 0 {
			scan = last
			return save(true)
		}
		if err := tx.deleteInferredIndex(inferredFactPageNS, inferredPageID(record.Entity.ID, last)); err != nil {
			return false, start, false, err
		}
		record.FactPageCount--
		record.ReclaimFactPage, record.ReclaimFactScan = dest, min(scan, record.FactPageCount)
		priorEpoch := record.FactCursorEpoch
		if err := rotateInferredFactCursor(&record); err != nil {
			return false, start, false, err
		}
		if record.RetireFactEpoch == priorEpoch {
			record.RetireFactEpoch = record.FactCursorEpoch
		}
		record.ReclaimFactEpoch = record.FactCursorEpoch
		if err := tx.putInferredRecord(record, true); err != nil {
			return false, start, false, err
		}
		return true, start, record.FactPageCount > maxRetirementFactPages, nil
	}
	// A full pass found no reclaimable pages. Start afresh next time.
	dest, scan = 0, 0
	return save(false)
}
