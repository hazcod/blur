# Retire obsolete links from large source directories

**Goal:** Allow note histories with 9–128 full source pages to retire provably obsolete links and reverse receipts without waiting for sparse-page packing.

**Design:** After a no-progress source packing step, reuse the existing atomic source-retirement scan when the fact layout is within its existing 32-page bound and the source directory has at most 128 pages. Check a bounded batch of candidates, but retire at most one source per transaction. Require a live newer note head, a unique link, an unsuppressed matching receipt, and no confirmed, non-proposed, shared, authored, or superseding protection. Preserve all other receipt state. Continue to leave larger directories for staged work. Run source packing and source retirement as separate persisted phases, starting each scan at zero. If retirement changes the directory, schedule another packing pass. Concurrent appends or deletions can move links behind the current scan; a later periodic pass revisits them. Preserve the circular source offset through individual packing moves.

1. Test full source directories, duplicates, protected evidence, restart, and source erasure.
2. Implement bounded scanning and atomic cleanup; verify transaction budgets and cursor progress.
3. Run focused race tests and review before documenting, committing, pushing, and building.
