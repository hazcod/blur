# Reclaim oversized sparse fact pages

**Goal:** Let note claim retirement recover subjects with more than 32 physical fact pages when sparse layouts, rather than live facts, cause the excess.

**Design:** On an oversized subject, scan a bounded window of authenticated fact pages per transaction, retaining a destination and source-scan cursor. Move only a prefix of the next nonempty page into available space on the earliest destination, respecting both the eight-fact and encoded-byte limits. Delete an empty final page. The immutable fact order, facts, sources, corrections, counts and receipts remain unchanged. Persist both positions, recheck the former tail after appends, reset progress when another layout mutation changes the cursor epoch, and rotate the existing fact cursor epoch whenever positions change so a stale continuation fails instead of silently skipping data. Atomic transactions and existing erasure gating protect concurrent edits. Full or byte-full large layouts still need staged claim retirement.

1. Reproduce a sparse old note history with over 32 fact pages and a current claim hidden beyond the initial read budget. Verify recovery and confirmed-source preservation, including reopening during maintenance.
2. Implement bounded order-preserving page packing with physical byte limits, durable scan progress, order-preserving movement and fact-cursor fencing.
3. Test stale cursors, unchanged ordered facts/receipts, byte-full pages, interruption, rollback on corrupt neighbors, duplicate and authored support, and deletion interactions.
4. Update parity gaps; run focused/race and full tests; review the storage and erasure changes; commit/push and build the existing signed app.
