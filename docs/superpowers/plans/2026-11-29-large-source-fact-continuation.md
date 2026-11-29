# Continue facts across large source directories

**Goal:** Let fact paging traverse a subject with more than 128 source pages while keeping every emitted source grounded in its current directory and note revision.

**Design:** Fence all inferred source-link mutations with a persisted random source epoch. Add a bounded, authenticated continuation state for one fact: its position and fingerprint, both directory epochs, the next source-page position, and source-page hints. Each request validates the signed state and rechecks positive hints against the current directory, then scans within a transaction-wide page budget. A signed partial scan at the same source epoch can establish absence only after traversing the full directory; normal filtering can then keep any remaining supported or user-authored part of the fact. Source or fact changes restart or invalidate the scan. Preserve existing facts2 cursors and bounded empty-page behavior. Per-call work remains bounded; desktop can advance a small number of empty continuation pages per action, retaining cancellation and erasure fencing.

1. Reproduce linked and unlinked facts beyond the 128-page directory limit, including shared support and an advancing empty cursor.
2. Implement and audit source-epoch updates across every source-link writer, signed bounded continuation state, mutation and erasure handling, and backward compatibility.
3. Test cursor tampering, corrections, append/removal/packing during a scan, missing links, reboot, concurrent reads, and UI progress; review and run focused/race tests before commit, push, and signed build.
