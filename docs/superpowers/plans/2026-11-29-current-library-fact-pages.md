# Current Library Fact Pages: Open Repair Plan

**Goal:** Preserve access to current inferred facts across obsolete note revisions with truthful, bounded continuation.

A proposed traversal was withdrawn after review. The current Library fact-window and retirement bug remains open; the following requirements must be met together before shipping a replacement.

- Preserve correction and supersession authority even when a correcting fact lies beyond an initial bounded window.
- Use mutation-safe continuation (or explicitly revision-fenced cursors); deleting or compacting a page must not silently skip facts.
- Account for aggregate work across batched name and entity lookups, not just each individual scan.
- Preserve activity source and relationship completeness, with actionable continuation wherever a bounded read omits data.
- Expose usable fact continuation through MCP. Desktop fact-page reads now use the memory mutation epoch before starting and publishing, so queued pages cannot restore erased evidence.
- Design bounded, restart-safe retirement of obsolete claims and verify erasure and provenance across reopen. The older retirement regression still fails. Subject deletion is separately journaled in bounded steps, including overflow receipts and recovery.

Separately, the authenticated inferred-source overflow-page reader accepts previously written unsorted IDs after normalization, still rejects duplicates and malformed IDs, and the writer persists sorted IDs. This compatibility fix does not repair fact traversal or retirement.

The physical fact continuation now tracks the actual stored position rather than
visible-fact counts, and is fenced against compaction and subject recreation.
Unfenced older cursors require a refresh. Small legacy inline layouts migrate
atomically without overwriting overflow pages; larger layouts remain in place.
Legacy initial overflow and all continuation reads have page-scan bounds; a
continuation may therefore contain no facts while still advancing.

This does **not** solve current-fact recall. In particular, a legacy subject with
no current fact in its bounded initial window is still hidden even when a later
page contains one. Publishing an empty shell is unsafe because it can re-expose
superseded or dismissed subjects. Continuation pages now filter unlinked and superseded note sources within a
bounded source-check budget. A continuation whose source is not linked inline explicitly reports capacity
when its subject has more than 128 source-overflow pages; the source directory
still needs a bounded, resumable membership lookup. Correction/supersession authority must still remain complete when
later pages are not scanned. Version-1 sparse initial reads remain unbounded.
Legacy layouts with more than 32 overflow pages can still hit the inline metadata
capacity and require a restart-safe staged migration. Sparse continuations may
need several explicit loads before reaching a fact. Do not describe this repair
as completing the note-revision or Ask coverage work.

Exact-name and name-part lookups now report limited coverage when an admitted
subject has unread fact pages, including when note-currentness filtering removes
its entire initial window. Ordinary Ask and outstanding-work answers propagate
that coverage signal; an empty answer no longer asserts complete recall. The
signal can distinguish an obsolete matching subject with unread pages from an
absent name, even though it does not return that subject or its facts. It is not
a replacement for finding current facts or honoring later corrections.
