# Current Library Fact Pages: Open Repair Plan

**Goal:** Preserve access to current inferred facts across obsolete note revisions with truthful, bounded continuation.

Current-fact reads now scan beyond obsolete note facts within a fixed page budget. The broader fact-window and retirement work remains open; the following requirements still need to be met together.

- Preserve correction and supersession authority even when a correcting fact lies beyond an initial bounded window.
- Use mutation-safe continuation (or explicitly revision-fenced cursors); deleting or compacting a page must not silently skip facts.
- Account for aggregate work across batched name and entity lookups, not just each individual scan.
- Preserve activity source and relationship completeness, with actionable continuation wherever a bounded read omits data.
- Expose usable fact continuation through MCP. Desktop fact-page reads now use the memory mutation epoch before starting and publishing, so queued pages cannot restore erased evidence.
- Complete bounded, restart-safe retirement for arbitrarily large subjects and verify erasure and provenance across reopen. The common paged case now has bounded cleanup; subject deletion is separately journaled in bounded steps, including overflow receipts and recovery.

Separately, the authenticated inferred-source overflow-page reader accepts previously written unsorted IDs after normalization, still rejects duplicates and malformed IDs, and the writer persists sorted IDs. This compatibility fix does not repair fact traversal or retirement.

The physical fact continuation now tracks the actual stored position rather than
visible-fact counts, and is fenced against compaction and subject recreation.
Unfenced older cursors require a refresh. Small legacy inline layouts migrate
atomically without overwriting overflow pages; larger layouts remain in place.
Legacy initial overflow and all continuation reads have page-scan bounds; a
continuation may therefore contain no facts while still advancing.

Initial reads now examine at most 17 physical pages for both legacy and
version-1 layouts, using remaining page budget to replace filtered obsolete
facts with current facts. A current 129th note revision is reachable, but a
subject whose first current fact is still farther away needs continuation;
name-based lookup can still omit it while reporting limited coverage. Aggregate List and batched name reads have
transaction-wide operation and byte budgets; they return a completed prefix and
continuation or a coverage limit rather than exhausting Bolt. Output byte limits
are applied to the decorated entities. These budgets are conservative: a single
exceptionally large subject can still report capacity.

Continuation pages filter unlinked and superseded note sources within a bounded
source-check budget. Large source directories use authenticated, source-epoch
fenced continuation scans, checking positive links again before emitting facts;
up to 128 source pages are read per request. Correctness of cross-request
negative membership depends on all writers rotating the source epoch (older
storage writers must not be run against this store). Dense directories first
return an explicitly unchecked subject with no unverified facts; the desktop
and MCP expose continuation and signal incomplete content searches and counts.
A name may therefore represent an unchecked candidate until a current fact is
found. Desktop advances at most four empty pages per action, with more available
through another action. Later corrections remain a source of authority
uncertainty when pages are unread.
Legacy layouts with more than 32 overflow pages can still hit inline metadata
capacity and require a restart-safe staged migration. Sparse continuations may
need several explicit loads before reaching a fact. Ordinary topic Ask can
still fail on exact-index budget exhaustion. Direct entity summaries abstain when they cannot establish correction
authority; their budget fallback admits only verified current, scoped support.

Exact-name and name-part lookups now report limited coverage when an admitted
subject has unread fact pages, including when note-currentness filtering removes
its entire initial window. Ordinary Ask and outstanding-work answers propagate
that coverage signal; an empty answer no longer asserts complete recall. The
signal can distinguish an obsolete matching subject with unread pages from an
absent name, when its bounded scan cannot reach a current fact. It is not
a replacement for finding current facts or honoring later corrections.

For note subjects with at most 32 fact pages and 8 source pages, successful
inference opportunistically retires obsolete, unconfirmed sources in batches
of up to 32 per bounded transaction. The coordinator performs a capped sequence
of transactions and records a restart-safe source offset. An existing history
of 251 revisions is recoverable after one update in the tested case. Confirmed,
shared and superseding claims are preserved, and source receipts change
atomically with their claims.

After retirement, eligible version-1 fact pages are packed atomically in
existing order, with older continuation cursors fenced. This keeps the current
fact reachable through at least 300 consecutive note revisions in the tested
case. Oversized fact layouts now also retire eligible proposed facts from provably
older note revisions one page at a time, retaining their links and receipts.
Sparse layouts pack incrementally in order, with cursor fencing and restart-safe
progress. Both operations can take multiple background passes. Many live facts,
or obsolete facts protected by confirmations, shared support or correction
edges, can still exhaust the initial scan budget and require staged traversal.
Subjects whose only obsolete claims are shared still require a staged,
edge-aware retirement sweep. Legacy duplicate source links are left
intact until their counts can be repaired safely.

For oversized source directories, a bounded, restart-safe scan reclaims empty
pages and moves tail links into available space in earlier pages. It preserves
source links, duplicate multiplicity and fact cursors, though packing can change
the activity preview order. For source directories of up to 128 pages, bounded retirement can also remove
uniquely linked, unprotected obsolete note sources and their reverse receipts,
one source at a time. Separate persisted packing and retirement phases resume
after restart. Concurrent source changes can defer a moved link until the next
periodic pass. Larger full directories and duplicate-blocked links still
require staged cleanup.

A local background sweep resumes the directory after restart without a model
and revisits subjects periodically, including those whose earlier cleanup was
interrupted. It does bounded work per subject per pass; large Libraries may need
multiple passes, and oversized subjects still require staged cleanup. An
interrupted scan can defer part of a subject until the next periodic pass. A
corrupt Library directory entry can halt the sweep until repaired. Byte-full
fact pages can spill to a new page. Empty source pages below the reclamation
threshold remain valid.
