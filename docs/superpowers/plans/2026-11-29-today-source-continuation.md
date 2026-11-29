# Today Source Continuation Implementation Plan

> **For agentic workers:** Use superpowers:executing-plans and verify each change against the spec before enabling the new on-disk format.

**Goal:** Remove lifetime limits on source-linked Today dates and pending note work without losing erasure or recap authority.

**Architecture:** Introduce encrypted bounded source/date links only after all consumers can continue safely. Journal large recap cleanup and source/work erasure; retain and validate legacy formats until drained. Separate pending-work pagination from Today reverse indexing.

**Tech Stack:** Go, encrypted durable store, Bolt transactions and existing source/chronicle journals.

**Spec:** `docs/superpowers/specs/2026-11-29-today-source-continuation-design.md`

## Global constraints

- Work from the root checkout; preserve existing user memory and signing identity.
- No transaction may silently remove only a prefix or expose a partially replaced recap.
- Schema changes must reject older readers and use the existing atomic migration.
- Every continuation and its effects must commit together and survive reopen.

## Review focus

- New dates added during recap cleanup cannot escape its fence.
- Same-ID recap replacements refresh dependencies on every copy without exposing mixed versions; prepared snapshots cannot revive stale questions.
- Nested source, note and bulk-chronicle erasure cannot deadlock or overwrite journals.
- Dense 512-source snapshot changes must fit an atomic publication protocol under Bolt's 1,024-operation limit.
- Old arrays, absent snapshots and malformed encrypted links cannot hide derivatives.
- User answers, unrelated sources and task decisions survive cleanup and replacement.
- Revision retirement, repeated note saves, failed receipts and restart cannot expose stale work or starve later work.

## Current progress

Individual recap deletion now has a schema-15, gated recovery journal that removes one Today question copy or source link per transaction. Its rollback-only final-transaction preflight uses a persisted IANA zone and includes the manifest flush. Bulk recap erasure now hands dense hours to that journal under the bulk epoch, filters its generated Today questions, and resumes both journals. Schema 17 adds source-owned continuation for staged source, capture part/range, note and meeting erasure. Source rollback, restart and schema-16 pending-journal migration are covered in encrypted-store tests. This is only part of task 2: startup derivation migration and recap replacement/refresh still need safe continuation protocols. Schema 16 fences hourly jobs submitted before erasure, but does not fence evidence acquired before submission or suppress new post-erasure re-derivation. The original 64-date Today and pending-note-work limits remain.

## Pre-submission generation gap

A synthetic encrypted-store reproduction (`go test -overlay /tmp/blur-stale-recap-overlay.json ./internal/chronicle -run '^TestSyntheticPreviouslyAcquiredEvidenceCanRecreateDeletedRecap$' -count=1 -v`) acquires an hour of evidence, deletes its existing recap, then submits the old hour. The worker obtains its generation receipt at submission and republishes the recap. A second encrypted-store reproduction (`go test -overlay /tmp/blur-stale-recovery-overlay.json ./internal/client -run ^TestSyntheticRecoveryCanRecreateRecapDeletedAfterEvidenceRead$ -count=1 -v`) deletes the recap after `CaptureHourEvidence` returns to closed-hour recovery and confirms that the worker republishes it. Recovered-hour evidence now carries a pre-read fence that workers preserve through submission; real tests cover both closed-hour and delayed-capture recovery. The live in-memory feed can still submit a previously copied hour after deletion and remains unfenced at acquisition. Fixing this requires binding the erasure receipt to evidence acquisition and preserving it through live capture, delayed capture indexing, closed-hour recovery and explicit scheduling. A third synthetic encrypted-store reproduction (`go test -overlay /tmp/blur-fresh-recovery-overlay.json ./internal/client -run ^TestSyntheticRecoveryCanRecreatePreviouslyDeletedRecap$ -count=1 -v`) deletes the recap before recovery starts; recovery reads the retained source and regenerates it. Freshly acquired post-erasure evidence therefore needs a deliberate suppression/regeneration policy; a mere earlier receipt does not address it.

## Source-owned recap continuation: additional evidence and design constraints

An encrypted-store regression installs a historical recap with 290 synthetic source links. Before the change, ordinary atomic source deletion succeeded, while the already-staged source-erasure path failed with `ErrTransactionBudget` in phase 5. The staged path now completes. This fixture models a legacy stored shape directly; it does not show that current recap generation produces that many sources.

The continuation must belong to the existing source journal, never start a nested global journal. First drain the source's rollup obligations, then persist the selected recap hour, effective source owner, date cursor, dependency position and fixed zone. Remove one question copy or dependency edge per transaction, advancing its cursor atomically. The selected recap must remain authoritative after the owner's reverse-link root has been removed; finishing the child clears only its state and leaves the parent in phase 5 for the next source-linked recap.

Phase 5 also runs through virtual child journals for capture parts and search ranges. Carry the recap cursor through those callers and validate it against the effective nested source, not only the top-level source. Keep source, capture, note, meeting and inferred-entry intents distinguishable. Source recovery precedes normal publication on reopen; older readers must reject the new journal format. A schema upgrade must also resume older pending source journals.

A rollback-only preflight alone cannot guarantee progress here because the source intent has already committed before phase 5. The implementation bounds rollup work to one candidate per transaction; tests cover two 256-source historical rollups, but do not prove every possible full directory combination. This adds transactions even for small staged deletions. A synthetic two-input staged deletion took 30 committed steps and 407–450 ms across three runs on this machine, including other source-erasure phases; that is not a before/after benchmark. Gate duration under real workloads and a safe fast path remain to be evaluated. Bound the remaining recap catalog and rollup invalidation/dirtying work independently, or prove all valid final transactions fit; do not leave a half-unlinked source behind an unrecoverable gate. Exercise interruptions around selection, every cursor stage, removal of the owner's link, finalization and reopening, including nested capture parts/ranges and note/meeting parents. Retain unrelated evidence and separately authored answers.

## Tasks

1. **Pin the boundary and authority.** In `internal/storage/durable/today_test.go` and `chronicle_followup_cleanup_test.go`, add real encrypted 130-date regressions for storage, reopen, source erasure, recap replacement/deletion and preserved answers. Include a replacement that keeps its question ID but changes its dependencies. First reproduce the current 65th-date rejection. Add interruption, concurrent reads/writes and stale prepared-snapshot cases using the existing erasure fixtures; do not ship a new link format until recap operations are safe.
2. **Make recap cleanup resumable.** Trace `chronicle.go`, `chronicle_erasure.go`, `chronicle_source_links.go`, `chronicle_dependency_migration.go` and `source_erasure.go`. Specify journal ownership, lock-safe internal recovery, startup precedence, affected reads and publication fence before implementation. Test multiple cleanup quanta using at most 64 legacy links; verify rollback, cancellation, restart, both pending-journal orderings, stale prepared snapshots, concurrent reads/writes, dependency-only replacement and unrelated answer preservation. The public 130-date tests remain red until Task 3.
3. **Add reverse-date continuation.** First design and prove a dense 512-source atomic write protocol within Bolt's operation limit. Introduce a versioned source/date root and links in a focused durable file, and adapt `today.go` plus `note_source_day.go`. Preserve old arrays, union and deduplicate mixed-format membership, direct lookup and bounded source erasure; explicitly reject incomplete atomic removal. Upgrade `OpenSchemaVersion` and its migration path, then prove old-reader rejection and old ciphertext preservation. Run all Task 1 tests, including dense first insert, broad replacement/removal and interruption.
4. **Page pending note receipts.** Design an atomic revision-retirement fence and restartable physical cleanup before replacing the per-source total bound in `note_work.go`. Adapt queue, acknowledgement, failure, retry, `PendingNoteWorkEligible`, the first-page presence probe, note retirement and source erasure, including atomic multi-source deletion. Add 130-day real-store, interleaved source, empty/failed page, deleted cursor, concurrent insertion/completion, same-day generation, failure fairness, revision, reopen and interrupted cleanup regressions. Test old-format conversion and mixed-format recovery.
5. **Integrate and verify.** Run focused storage/client race tests, relevant full package tests, and a fresh whole-repository suite; independently review the storage migration and erasure paths. Record exact results and remaining limits in `docs/blur-functional-gap-review.md`. Build using `make macos-app-stable`, verify the exact identity and signed `~/Downloads/Blur.app`, then commit and push under the user's standing instruction. Do not launch or restart the app.

## Evidence acquisition fence: implementation steps

The two viable approaches are (1) pass a prepared receipt through each scheduler API, or (2) attach the existing transient generation receipt to the recovered hour. Choose (2): both startup recovery and delayed capture recovery already forward that value, and no storage schema or extra scheduling state is needed. `CaptureHourEvidence` reads the hour and global epochs before fetching evidence; `Worker.Schedule` and `Process` preserve that bound receipt instead of obtaining a newer one. The worker validates its hour and requires the same repository capability; its existing checks reject changed epochs before inference and atomically before publication. Hours assembled by other callers retain the existing submission fence and require separate work. No receipt is persisted or passed to the model.

1. Add a real encrypted-store test that reads an hour, deletes the recap before scheduling, and expects no generation; repeat for bulk and unrelated deletion, both synchronous and queued where useful. Verify the test fails against the current behavior.
2. Add the transient receipt to recovered hours and teach workers to retain and validate it. Exercise both client recovery paths, error propagation, preemption, wrong-hour receipt and repositories lacking fencing.
3. Run focused race checks and a fresh full repository suite, review, rebuild the existing signed app, commit and push. The separate fresh-post-deletion recovery issue requires durable suppression authority and remains open until that policy is implemented and tested.

## Buffered live-hour fence

Capture callbacks must remain nonblocking. The feed worker obtains the existing hour receipt before retaining the first queued item for a new in-memory hour, without holding the feed mutex over the storage read. It carries that receipt with the hour through rollover and scheduling; purge or worker replacement during receipt acquisition invalidates the queued item. Preserve a copied receipt in `CurrentHour`, and leave unrelated-hour work admissible. Exercise single and bulk erasure, unrelated deletion, and a deliberately blocked receipt while purge runs.

This guards an hour once the feed has started buffering it. It does not yet bind the earlier capture callback or queue admission to the storage epoch: direct erasure can still happen after an item is enqueued or a capture part is read but before the feed obtains its first receipt. Source-driven purge can prevent the client-routed form, but does not replace a durable acquisition receipt. A same-hour item accepted after an unfenced deletion still shares the stale hour receipt and is discarded with that hour; retaining it safely requires proving the item was acquired after deletion. The later-recovery suppression gap also remains open. A rejected per-item receipt refresh incorrectly treated previously queued evidence as new and raced the hour-boundary timer.
