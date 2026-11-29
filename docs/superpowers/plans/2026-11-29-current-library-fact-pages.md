# Current Library Fact Pages: Open Repair Plan

**Goal:** Preserve access to current inferred facts across obsolete note revisions with truthful, bounded continuation.

A proposed traversal was withdrawn after review. The current Library fact-window and retirement bug remains open; the following requirements must be met together before shipping a replacement.

- Preserve correction and supersession authority even when a correcting fact lies beyond an initial bounded window.
- Use mutation-safe continuation (or explicitly revision-fenced cursors); deleting or compacting a page must not silently skip facts.
- Account for aggregate work across batched name and entity lookups, not just each individual scan.
- Preserve activity source and relationship completeness, with actionable continuation wherever a bounded read omits data.
- Expose usable fact continuation through MCP. Desktop fact-page reads now use the memory mutation epoch before starting and publishing, so queued pages cannot restore erased evidence.
- Design bounded, restart-safe retirement of obsolete claims and verify erasure and provenance across reopen. The older retirement regression still fails. Deleting a 129-source inferred subject currently removes only inline-source reverse receipts and leaves the overflow receipt pointing at the deleted subject without suppression; repair subject deletion with bounded, restart-safe progress as well.

Separately, the authenticated inferred-source overflow-page reader accepts previously written unsorted IDs after normalization, still rejects duplicates and malformed IDs, and the writer persists sorted IDs. This compatibility fix does not repair fact traversal or retirement.
