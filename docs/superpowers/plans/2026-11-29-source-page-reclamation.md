# Reclaim sparse inferred-source pages

**Goal:** Recover note subjects stranded by more than eight source overflow pages when those pages contain sparse space left by older retirements.

**Design:** Before an oversized subject is skipped, examine a bounded number of authenticated source pages per transaction. Persist a page scan position on the subject. Move a bounded subset of final-page IDs into an earlier page, leaving overlapping legacy duplicates in separate pages. Atomically rewrite both pages, delete the final page when it is empty, update the page count and reset the retirement source offset. An already-empty final page can be deleted directly. The source IDs and reverse receipts do not change. No fact page or fact cursor changes. Source pages have no externally exposed positional cursor. Continue in later bounded steps after cancellation or restart. Fully occupied or duplicate-blocked large layouts still need a more general staged algorithm.

1. Reproduce an older history with nine overflow pages, empty interior pages or compatible nonempty pages, and a current source in the final page. Verify cleanup can recover current facts without changing confirmed claims or receipts; test across reopen.
2. Implement a bounded page scan and atomic page reclamation; ensure per-subject scan progress is validated, cursor positions are reset on movement, and non-note or live sources survive.
3. Exercise no-empty-page and cancellation/reopen cases and erasure concurrently or after migration. Run race tests and inspect physical transaction budgets.
4. Update remaining gaps, review, run appropriate tests, commit/push, and rebuild the existing signed app.
