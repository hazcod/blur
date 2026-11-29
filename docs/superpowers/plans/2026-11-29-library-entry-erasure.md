# Library Entry Erasure Implementation Plan

**Goal:** Delete an inferred Library entry and suppress all its source receipts without truncation or partial publication, even after interruption.

**Architecture:** Reuse the encrypted store-wide erasure journal and gate. Journal bounded source-receipt and physical-page progress with each committed transaction; resume the same deletion before reopening the store. Once all receipts are suppressed and all pages removed, atomically remove directory metadata and the journal. Keep other entities and original sources intact.

**Tech Stack:** Go, encrypted durable index records, Bolt transactions.

**Spec:** `docs/blur-functional-gap-review.md`, overflow-source deletion defect; `AGENTS.md` memory preservation requirements.

## Steps

- [x] Add real-store regressions with more than 128 sources, shared entities, interruption and reopen; confirm the current implementation fails.
- [x] Extend the authenticated erasure journal with strictly validated entry-deletion progress and safe recovery routing; process bounded source and page batches under the existing gate.
- [x] Verify complete receipts and suppression, preserved sources and other entities, deletion after recovery, malformed journal rejection and gate concurrency. Focused race checks pass; the pre-existing note-revision failure is tracked separately.
- [ ] Build the canonical signed app without launching it; record any remaining Library gaps.
