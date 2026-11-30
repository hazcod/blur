# Today Source Continuation Implementation Plan

> **For agentic workers:** Implement and independently review the milestones below before enabling the new format. The format is not implemented by this plan.

**Goal:** Accept and erase more than 64 Today dates and pending note receipts for one source without losing existing memory, exposing partially cleaned projections, or making work proportional to unrelated sources.

**Architecture:** Extend the existing encrypted store and source-erasure gate with bounded source-scoped rows and restartable journal modes. A possible row layout uses a keyed source prefix and a keyed source/date suffix; this requires an explicit privacy and collision review before selection. Today reverse links and pending note work are separate migrations, but neither may be enabled until its consumers, retirement, and erasure paths are complete.

**Tech stack:** Go, encrypted durable store, Bolt, authenticated manifest and schema metadata.

**Spec:** `docs/superpowers/specs/2026-11-29-today-source-continuation-design.md`.

## Constraints and review focus

- Preserve existing schema-18 and earlier ciphertext and atomically update metadata. An old reader must reject a store that can contain the new responsibilities. Use the next available schema number after coordinating all in-flight schema changes.
- Individual source deletion, retention, note-document deletion, capture deletion, atomic batch deletion and recap replacement must neither leak a partial cleanup nor silently succeed after erasing a prefix.
- A source can appear in 512-source projections; a complete replacement can remove 512 links and add 512 links. At one write per link this already requires 1,024 writes before the forward projection and manifest. The current hard write ceiling is 1,024. Do not enable the format while this legal operation has no safe path.
- Save and revision operations currently atomically publish source, Today projection and work receipt. Staging only the reverse links breaks this contract; a staged design must publish or abort the whole operation together.
- `today-src` is used for source erasure, legacy note-day resolution and historical generated-question cleanup. No consumer may switch independently from the others.
- The pending-work presence probe assumes its first physical page contains work. A new paged format must maintain that behavior or update the probe to follow bounded continuation pages.
- Cancellation, corruption and a failed durable commit must not turn into successful deletion, an empty queue, or a reset user decision. Preserve task answers and unrelated sources.

## 1. Measure and choose the row and transaction design

**Files:** `internal/storage/durable/today.go`, new source-row module and tests; `internal/storage/physical/bolt/bolt.go` and tests only if a budget extension is selected.

- [ ] Prototype a 34-byte physical row key: two-byte disjoint group/kind, 16 bytes from a domain-separated keyed source digest, and 16 bytes from a separately domain-separated keyed source/date digest. Encrypt the complete source ID and date in the row; bind the full key and namespace as authenticated data. Verify full decrypted identity against the expected key, treating collisions or malformed rows as corruption. Never use a plaintext date in the key.
- [ ] Review the leakage: same-source rows share an opaque prefix and reveal group sizes to someone who can inspect the encrypted database. Compare a keyed linked-page directory that does not introduce this prefix grouping. Select only a design compatible with the product's privacy requirements. A 128-bit truncated digest has a probabilistic collision bound, not a proof of uniqueness.
- [ ] Using real encrypted temporary stores and maximum-sized valid source sets, count all physical reads, writes and bytes for first insertion, no-op updates, 512-source removal, 512-source addition, complete 512-to-512 replacement, retained task receipts and note-save publication. Include manifest, journal and rollback overhead, not just row writes.
- [ ] Choose either a narrowly scoped, explicitly forwarded projection budget with a measured finite limit and the existing byte/cancellation ceilings, or a journal that stages the entire user operation. Prove every admitted maximum-density shape fits or fails and rolls back before intent. A general global budget increase alone is not proof.
- [ ] Exercise direct membership and bounded source-local traversal for at least 130 dates inserted out of order. Verify duplicate addition, middle/end deletion, ciphertext and keyed-address tampering, identity mismatch, rollback, and reopen. Cursor advancement and deletions must commit in the same transaction.

## 2. Schema and source reverse-index rollout

**Files:** schema migration and reader tests; `internal/storage/durable/today.go`, `note_source_day.go`, `source_erasure.go`, `index.go`, and the new source-row module.

- [ ] Upgrade metadata atomically; reject the new schema from an old supported reader without changing the file. Test interrupted migration and historical encrypted payload equality.
- [ ] Read legacy `today-src` and the new row set as a union. Preserve sorted validation for the legacy array and authenticate every new row. Duplicate membership must be idempotent; deleting one date removes both representations. Keep legacy arrays readable until drained or migrated atomically.
- [ ] Update `putTodaySnapshotRemovingSource` and every snapshot write to update forward membership and reverse links in the same logical operation. Before staging, revalidate the prepared snapshot against all current source and question fences. A stale prepared snapshot must not resurrect a deleted source or question after recovery.
- [ ] Make `removeTodaySourceBatch` drain legacy and new links in bounded transactions using the existing gated source-erasure journal. For each link, atomically erase or rewrite the referenced projection and advance the correct cursor. The atomic fast path must abort completely on budget exhaustion; a multi-source batch cannot silently fall back to partially committed single-source deletions.
- [ ] For legacy note-day resolution, derive the finite candidate local dates around the authenticated capture instant and use direct membership lookups in both formats. Read and validate every candidate snapshot and preserve ambiguity detection.
- [ ] Test 130 or more dates, coexistence and duplicates, insertions on both sides of a physical cursor, source deletion at every journal phase, interruption and reopen, multiple sources, stale snapshots, retention and atomic multi-source rollback. Verify no user decision or unrelated link is lost.

## 3. Generated recap question cleanup and replacement

**Files:** `chronicle_followup_cleanup.go`, `chronicle_staged_erasure.go`, `chronicle.go`, `source_erasure.go`, recap bulk/startup migration files and tests.

- [ ] Replace date-array traversal with a restartable cursor that explicitly identifies the legacy-array phase or new physical-row phase. An HMAC row order is not date order: do not reuse the old lexical date cursor. Validate source, date and authenticated row on every step.
- [ ] Extend the single shared erasure journal with distinct ownership and operation modes for recap deletion, recap replacement and dependency refresh; reject incompatible concurrent owners. Persist each cleanup step and cursor together. Define startup recovery before any external read or write and a deterministic handoff for a pre-existing source or recap journal.
- [ ] Under the publication gate, walk every source date when replacing/removing a follow-up. Remove obsolete copies, preserve authored answers and refresh the dependencies of *all* copies when the deterministic question ID is unchanged. Publish the new recap, rollup/catalog updates and the final journal removal only when all prior work is complete. Retain and revalidate the generation and source-admission receipts obtained before staging.
- [ ] Test more than 64 copies, old/new link coexistence, same-ID dependency changes, authored answers, direct/bulk/source deletion, reads and prepared snapshot writes during the fence, and crash/reopen after each owner and phase. Measure the final dense rollup/catalog transaction and rollback-only preflight.

## 4. Pending note receipts and revision retirement

**Files:** `note_work.go`, `note_documents.go`, `note_documents_erasure.go`, `source_erasure.go`, `internal/client/note_processing.go`, `background_work_status.go`, and tests.

- [ ] Introduce one bounded authenticated work row per source and day, preserving timestamp, window, receipt ID, generation and encrypted run-scoped failure hints. Continue reading/erasing legacy records and make legacy/new coexistence and duplicate day resolution explicit. Queue, exact acknowledgment, failure mark and retry must remain atomic with their generation and source-liveness checks.
- [ ] Define a versioned opaque scan cursor spanning legacy and new physical records; accept existing valid legacy cursors. Bound each physical scan and advance over failed or retired rows without starving other sources. Wrap after the end so insertions behind a cursor are eventually visited. Update the presence probe to follow bounded continuations and reschedule if needed; an empty nonterminal eligible page is not an empty queue.
- [ ] Add a journal owner for note-revision work retirement. In one transaction validate the expected revision, fence the old source's work and record a durable cleanup intent together with the new head and new work receipt. Under the shared publication gate, delete old work in bounded steps; startup resumes before exposing the result. Do not tombstone retained note revisions. Specify an explicit result for a committed revision whose cleanup is interrupted, so retries do not silently create duplicate revisions or misreport an unsaved edit.
- [ ] Source/document/retention erasure must drain both formats before releasing their gate. Atomic batch paths must either finish in one transaction or roll back. Stale completions and failure writes must not recreate a retired/deleted receipt.
- [ ] Test at least 130 dates, repeat generations, independent provider/capacity failures, pagination and wrap, interleaved sources, a deleted cursor, all-failed pages, insertions on both sides of a cursor, interrupted retirement, revision conflict, source erasure, cancellation, reopen and no starvation. Include a first page with no eligible rows and another source with runnable work.

## 5. Release gate

- [ ] Run the new regression fixtures, focused package tests and race detector; run the complete repository suite on the integrated exact source tree. Independently review the privacy implications, transaction bounds, journal ownership, and old-reader rejection.
- [ ] Build only the authorized signed `~/Downloads/Blur.app` using `make macos-app-stable`, preserving the user's existing signing identity and memory. Building does not authorize launching or restarting the app.

The current-format safety fixture is `internal/storage/durable/today_capacity_safety_test.go`. It intentionally verifies rollback at the existing boundary and interrupted deletion; replace its rejection assertion when the continuation is enabled, keeping the rollback and recovery checks.
