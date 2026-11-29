# Resumable note-claim retirement

**Goal:** Recover obsolete note claims after interrupted maintenance and from old stores, without rerunning a model or waiting for another note edit.

**Design:** The existing local index controller walks the authenticated Library entity order incrementally, starting on launch and repeating periodically. Each bounded step advances an encrypted directory cursor in one transaction, then visits one subject in a separate transaction. Deleting that subject clears the cursor atomically with its metadata, and restarting resumes the directory scan. Existing per-subject scan offsets and atomic claims/receipt updates remain authoritative. The sweep stops while the store is unavailable, yields between subjects, and is independent of AI settings. Concurrent inserts behind the cursor are found on the next pass. The existing physical-page limits remain explicit; unsupported layouts are skipped, not destructively pruned.

1. Add a red test with an old, unretired note history, close and reopen the store, then run the actual local controller without another model request or note edit. Verify the current fact becomes reachable and confirmed claims and reverse receipts survive. Separately test the local controller scheduling without a model.
2. Implement a bounded storage sweep using the authenticated entity directory and existing retirement transactions. Add cancellation, deletion and concurrent insertion tests as needed; clear a checkpoint that names a deleted subject in the same transaction.
3. Schedule the sweep in the local index controller at startup and at a modest periodic rate, respecting storage availability, cancellation and privacy erasure. Prove it progresses without starving existing indexing.
4. Run focused and race tests and the full suite, review erasure, update gap documentation, commit/push and build the existing signed app.
