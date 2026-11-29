# Search deferred Library facts

**Goal:** Find matches in fact continuations, including subjects deferred because their source directories are dense, while keeping work bounded, respecting corrections, and reporting unchecked coverage.

A first client-side scan was rejected in review. Source-currentness alone does not establish correction authority: a later user correction can supersede a fact that matched earlier in the scan. Fact cursors do not currently promise an immutable snapshot of all fact contents across calls, so collecting pages alone cannot safely establish that no later correction exists. Also, inserting a fact found later into an ordinary entity's `facts` while retaining its original `facts_next` makes the continuation repeat that fact.

Before shipping this search path:

1. Design and test a persisted revision fence covering every relevant in-place correction, insertion, removal and source-link mutation, including transactions between scan pages. Do not trust an old writer that does not maintain the fence.
2. Scan current facts under that revision fence, applying supersession and legacy correction rules before presenting a match. If the scan or correction authority is incomplete, retain the existing explicit incomplete-search result rather than returning an unsupported match.
3. Represent matching previews separately from the entity's ordered fact window and its continuation. Preserve deletion publication fences, bounded work and cancellation across Library and MCP.
4. Cover multi-term matches, invalid/stale cursors, corrections during scanning, erased sources, repeated cursors, global/per-subject work budgets, and preview/continuation behavior. Review, run tests, commit, push and rebuild the canonical signed app.
