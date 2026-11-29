# Retire obsolete facts in oversized histories

**Goal:** Recover current note claims when more than 32 full fact pages prevent ordinary retirement and sparse-page packing.

**Design:** In a bounded transaction, scan one physical fact page and retire only single-source, proposed, non-authored obsolete note facts that do not themselves carry supersession edges. Retain source links, reverse receipts, confirmed facts, shared facts, authored facts, and correction edges until the existing global retirement pass can safely assess them. Require a live authenticated document head with a strictly newer revision and a matching unsuppressed receipt. Persist the next page, fence positional cursors on removal, and allow existing sparse-page reclamation to pack the resulting holes. A full source directory and fact-page packing both get bounded opportunities to progress; circular scanning revisits facts moved behind the scan. Review confirmed that retaining links and receipts preserves correction and erasure paths. Full source directories above 128 pages still require staged source retirement.

1. Reproduce a full, oversized fact history with current evidence beyond the read window and confirmed, shared, and correcting facts; verify recovery after reopen without losing their receipts or evidence.
2. Test bounded work, cursor fencing, missing and suppressed receipts, mutation and erasure interactions, and rollback.
3. Implement the bounded page pass and document remaining cases. Run focused race tests and review before committing, pushing, and rebuilding.
