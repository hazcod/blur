# Observable Goldfish feature parity

This checklist is based on Goldfish 0.1.70's installed app manual and static
binary strings, with Blur's implementation status maintained through 2026-12-22 on `main`. It tracks
observable feature areas rather than asserting internal source-code parity.
The stripped Goldfish binaries do not expose enough information to reconstruct
every ranking rule, model prompt, or runtime edge case.

The installed Goldfish is now 0.1.79. Its store is encrypted and the app was
closed, so nothing below was compared against that version; only its tool list
was read. See [the installed version check](goldfish-local-architecture.md#installed-version-check-2026-12-21).
The state of recall and what is still missing are in
[Recall and Ask status](#recall-and-ask-status-2026-12-22) at the end.

Live basic acceptance on 2026-11-22 used disposable local content in the
canonical installed app. TextEdit capture was found in Search and opened with
its complete saved text and filename. A system-audio recording produced seven
saved transcript passages, a recap, a matching indexed Voice note, and a
voice-specific Ask answer whose citation opened that recording. Pause froze
the clock and excluded the spoken paused marker; the resumed marker was saved.
The user performed Stop. Task creation, completion, reopening and macOS reminder
scheduling were observed. Microphone capture, notification delivery, browser
capture and comparative recording quality remain unverified.

That live run also exposed an ordinary note-save failure and a slow Find route.
The note failure was reproduced with encrypted fixtures: durable saves used
`Local` while Today used the canonical machine zone. Both now share the resolver,
including compatible legacy snapshots. Explicit source-finding commands now
use indexed Search while factual/contextual requests retain Ask. The installed
app's Find request took 14,021 ms in its diagnostic stages, including 8,065 ms
ranking task titles; the voice-specific answer took 1,797 ms. Rebuilt-app checks
of these fixes are pending. Thirteen near-duplicate Terminal captures ranked
above the matching voice hit; ranking/dedup quality remains open. These results
establish specific flows, not Goldfish parity or universal app coverage.

Accepted text now has queue-driven, resumable source compaction with independent
encrypted span summaries and retained originals. Successful work checkpoints
across restart; Library extraction capacity does not strand compaction. A
deterministic-provider encrypted test covers 1,048,651 bytes across 33 capture
parts and 289 blocks; this measures persistence and traversal, not model quality.

Text recall tests now cover ten separately logged agents, distant passages in
one log, mixed source distributions, exact identifiers among newer lookalikes,
date-scoped Library claims and comparison follow-ups. Actual clipped context
controls subject coverage and citations. Search and relationship questions keep
their conjunctions. The [functional gap review](blur-functional-gap-review.md)
records remaining defects and scale constraints, and the
[dynamic test record](dynamic-memory-scenarios.md) separates executions from
unique user needs. No current million-case or full-parity claim is made.

Short commands and status lines now qualify for capture with any non-whitespace
Unicode code point after sanitization; the former 32-character gate is removed.
Encrypted Terminal persistence/reopen/recall and signed multi-batch browser tests
cover the change. Cross-part exact indexing also preserves words and technical
identifiers across physical boundaries, citing original ranges through native
Ask/Search and MCP. Sync uses exact-revision receipts and immutable retry
segments. A newer capture sidecar transports multipart publications alongside
the legacy observation format; its basic two-device round trip and deletion
have automated coverage. Broader recovery, erasure and mixed-version acceptance
remain open. See the functional review for current verification and activation
status.

| Area | Goldfish evidence | Blur status |
| --- | --- | --- |
| Background desktop capture | App manual and daemon capture strings | Implemented for macOS. Any non-empty sanitized text qualifies on native, browser and local write paths, including short commands and single-code-point text; blank text is excluded for every app. Privacy, sensitive-field and authorization gates remain authoritative. Repeated sightings of identical content update a per-source sighting count and last-seen time (legacy sources derive both from their sighting chain once), exposed on `get_snapshots`, `get_working_memory` and `read_session`. Each capture also records a focused-element breadcrumb (role, name, up to three ancestor names; never the element's value, nothing for secure fields, redacted and bounded, dropped rather than failing a capture) exposed on the same three reads; the live Accessibility path is unverified until native acceptance. Remaining: learned boilerplate stripping / normalized body text, native acceptance and cross-app coverage validation. |
| Search and assistant recall | MCP search, recent activity, working memory, chronicles, Wiki and full snapshots | A recall scenario harness (`internal/client/scenario_recall_test.go` and `scenario_everyday_recall_test.go`, 74 natural-language scenarios × no-model and fake-generator modes over a realistic multi-app, multi-day corpus of work and everyday content; 15 scenarios until 2026-12-21) drives the real Ask pipeline and the MCP reads. Native Ask now routes recency ("what was I just working on", one widening to 6 h), day parts ("yesterday afternoon"), conversation recaps with a person, speaker questions ("what did Dima say about…"), pronoun follow-ups anchored to previously cited sources, and stored-location questions ("where is … stored again?"), all model-free; whole-page requests answer extractively without a model. `get_working_memory`, `get_recent_activity`, `search_memory`, `get_snapshots`, `read_session`, `get_chronicle` (hour/day/week/month/year) are exposed over MCP. Captures now carry the window title (redacted, ≤ 256 bytes, indexed with weight 2 and shown as `window_title` on reads), and tokens fold diacritics and trailing possessives so "résumé"/"resume" and "Dima's"/"Dima" match; existing stores re-index in the background and report `indexing_pending` until done. Lookups now add majority-term matches ranked entity-first (messaging-app boost for speech-verb questions, matched terms, term rarity, recency), demote sign-in chrome before truncation unless the question is about a login page, and pack multi-day recaps chronologically with one item per day first; partial matches are flagged and the no-model answer says "closest matches". All 128 recall harness runs pass (30 until 2026-12-21). The native Search page and MCP `search_memory` now share one ranked core: all-terms matches first, then majority-term "closest matches" flagged as relaxed, ranked by matched terms, term rarity, term closeness and recency; day/week/month/year rollups and hour recaps that match the query appear as summary rows (`chronicle:day:…`, at most 5, with source samples); rows carry 240-byte match-centred excerpts, window titles, sighting counts and matched terms; `search_memory` returns up to 30 rows (default 20) inside 16 KiB by shortening excerpts before dropping rows, and its description tells hosts to open `get_snapshots` before quoting; the optional meaning step runs only when the exact core is empty or the query is natural language and can only append. The search harness (9 queries across both surfaces) passes. Accent folding covers index, queries, planner, passage selection and meeting recall. Inferred Library names now have a keyed, encrypted folded-name posting index: ASCII questions find accented and decomposed stored names, contexts remain separate, old entries backfill through the model-free indexing worker, and Ask reports pending coverage. App/domain scope is applied before the eligible-result cap so unrelated same-name contexts cannot hide a requested correction; omitted contexts are reported. Recognized Find/Search/Look up/Pull up commands and stored-record location questions keep lookup intent after source deletion and abstain without a model; explicit general mode stays separate. Clear event-time questions now use content date cues instead of capture-date windows; observation clauses retain independent capture scope and provenance. Date continuations preserve numeric/month topic names, including through app refinements and answer shortening. Numbered topic pairs now rank local phrase support before broad token/app/recency boosts across Ask, Search and MCP; unverified relationships are closest matches, and incomplete candidate support is reported. Bare/entity lookup and mixed quoted qualifiers retain the cues. General event extraction and semantic ID resolution remain open. Dynamic stateful journey testing now mutates real encrypted memory and action histories; see [coverage boundaries](dynamic-memory-scenarios.md). Remaining: no vector index over Library pages (raw captures stay lexical, as in Goldfish, but Goldfish adds Wiki vectors); lowercase-name entity detection. Old published capture tokens now migrate through a bounded, restart-safe cursor and per-part proof removal/rebuild. Original payload ciphertext, publication/source identities and visit provenance remain intact; cited parts stay readable and deletable between every work quantum, and pending coverage is reported. |
| Original evidence | Full snapshot retrieval after excerpt search | `get_snapshots` reads verified local sources in UTF-8-safe pages, with multipart provenance |
| Time and activity | Timeline, time reports, chronicle at hour/day/week/month/year levels | Stored, source-linked day and ISO-week rollups are generated from hour recaps, months from days and years from months, by the local background provider only (dirty-tracked, regenerated on input change, cleared and fenced when a cited or input source is erased, never served without source IDs); native recap questions prefer them for whole days, weeks, months and years; `get_chronicle` accepts `level` and `period`; `get_recent_activity`, `get_working_memory`, `read_session` and `get_time_report` (tracked foreground time by app/domain, not rules) are exposed. Month/year recap questions prefer stored calendar parents and retain a disclosed bounded fallback (eight distributed windows, at most eight raw originals, scopes up to 400 days). All four levels use an encrypted historical queue with restart-safe bounded backfill and zone rebasing; compatible version-2 discovery revisits completed day/week history. Higher levels wait for discovery/clean children and receive reserved generation opportunities under hot day changes, within six total model calls. All overlapping calendar ancestors invalidate atomically, including fractional-offset New Year boundaries. Input receipts now bind source/child identity, coverage limits survive Ask/Search/MCP, erased rollup generations are epoch-fenced, and fractional-midnight hours are excluded. Exact tracked time supports up to 400 local dates through bounded metadata reads across native Ask, Time and MCP; unknown engine gaps and Blur are excluded, durations are accumulated before rounding, and queued results retain committed-read guards. New source reverse links use bounded source/year leaves with an adaptive fixed-ceiling directory; old arrays stay readable. Input erasure clears public recap fields immediately while encrypted reverse obligations drain in bounded batches. Persisted recap-erasure intent and a closing epoch fence publication across interruptions; model-free storage maintenance finishes pending erasure even without an AI worker. MCP and native Search preserve per-summary coverage limits, and native Ask labels calendar periods and supporting-source counts. Native recap cards now page current saved originals, with bounded previews, one full expansion, provenance-bound continuation and queued-publication fences against durable writes and deletion. Month/year native Search and MCP now use bounded complete scope queries, including optional meaning retrieval, with durable committed-write fences and preserved visit dates. Remaining: rule-based project time, a time-rules UI, live native acceptance. |
| Entity memory | Wiki, aliases, facts, relations, memory map | `search_wiki`, `get_wiki_page` and `list_wiki` expose bounded Library entries with aliases, source-linked facts and open loops; automatic enrichment proposes entities in the background when a local model is configured. Remaining: graph relations/memory map, lowercase-name entity detection in the planner, dated-fact supersession is modelled but not written by any job. |
| Commitments and follow-through | Promises, follow-ups, blockers, To Do, closure evidence | `list_tasks` and `get_promises` expose explicit tasks, reminders and Library open loops with provenance and a note that closure needs source evidence; tasks and reminders can be created from natural language without a model ("add a task: …", "remind me tomorrow at 9 …"). Remaining: inferred promises from captured prose with confidence and due dates, blockers, closure-evidence lifecycle. |
| Conversational workspace | Aquarium threads, inbox, queues, notifications, follow-up prompts | Blur has the Ask/quick panel with a session conversation and pronoun follow-ups; Ask questions (text, time, plan kind, cited sources) persist in the encrypted store (500 newest, deletion-fenced) and reload at startup. Aquarium-style threads, inbox, queues and notification follow-ups remain gaps. |
| Writing assistance | Inline rewrite, edit mode, learned writing rules | Blur's current parity is incomplete; inspect implementation before claiming support |
| Voice | Dictation, spoken briefs, voice interactions | Blur has on-device voice notes/transcription and recap; spoken briefs and broader dictation workflows remain gaps |
| Privacy controls | Pause, never-capture categories, ignore list, masking | Blur has capture/privacy controls; the policy model and settings experience differ and require a separate audit |
| Proactive work | Reminders, scheduled prompts, morning/evening briefs, contextual nudges | Blur has reminders, hourly recaps and background work; prompt rules, nudges and brief parity are incomplete |
| Time tracking | Rules, assignment, reports | `get_time_report` returns tracked foreground time per app and browser domain with per-day splits and top segments, framed as screen time, not a timesheet; classification rules exist in `internal/activity` but have no editing UI and the report does not apply them. |
| Import and integrations | ChatGPT/Claude memory import, MCP integrations | Blur supports MCP and selected imports; source coverage and workflow parity need a separate audit |

## Immediate implementation sequence

1. Preserve search excerpts as navigation hints and fetch cited full evidence for
   exact answers. (`get_snapshots` implemented.)
2. Add persisted higher-level time summaries so day/week questions can use a
   compact stored recap directly. Persisted day/week/month/year summaries and
   bounded historical generation and exact long-range app/website time totals
   are implemented; unverified topic/project totals remain explicit gaps. `get_working_memory` exposes recent captures.
3. Expose Library entity and explicit task reads with source IDs and current
   state, then teach Ask/MCP routing to combine them with raw captures. (`search_wiki`, `get_wiki_page`, and `list_tasks` implemented.)
4. Audit the remaining user-facing areas above against Blur's app and tests;
   close the important workflow gaps before claiming parity.

Goldfish's static operating instructions specifically say to fetch before
answering memory questions, choose the time/entity/task tool for the question,
batch independent reads, and open original sources for exact claims. Blur's
source reads honor the authenticity and pagination part of that design now.
The checklist intentionally remains open; this is not a 100% parity claim.

Range-only large-document capture additionally verifies a second streamed
content digest before issuing a complete receipt, rejecting same-length edits
that retain the original character count. Native mutation and job tests cover
bounded progress, Unicode, timeouts, cancellation, unavailable reads, secure
transitions and visible-only partial ranges. These tests use simulated external
AX providers and do not close the live cross-app acceptance gap.

Recognized Dutch personal recall/search and generic task-collection questions
now use local planning and Interact's read route, including unpunctuated reads.
Event/observation dates, app/date continuations, numbered subjects, explicit save
authority and source deletion have native encrypted-store regressions and
runtime journey coverage. This is bounded request grammar; general Dutch and
multilingual semantics, Dutch creation and generated-answer acceptance remain
open.

## Recall and Ask status (2026-12-22)

Blur has to answer the way people type: lowercase names, plurals, "my
doctor's appointment", Dutch, and questions about family and errands next to
questions about work. The scenario corpus gained everyday content (chats with
family, a school letter, an energy bill, a hotel booking, a recipe, a shopping
list, a parcel, a doctor's appointment) and lookalikes (Jen and Jens, Mark and
a mail "marked as read", a wedding and a calendar showing "Wed 4 Nov"). Every
scenario runs twice: with no model, and with a stand-in generator that returns
what it was given.

| Harness | What it drives | Result |
| --- | --- | --- |
| `TestRecallScenario` | 74 questions through the real Ask pipeline, in both modes | 148 of 148 pass |
| `TestEntryRoutingScenario` | 61 lines typed into the quick panel with no model: question, note, task or reminder, in English and Dutch | 61 of 61 pass |
| `TestSearchScenario` | 14 queries on the native Search page and MCP `search_memory` | 14 of 14 pass |
| `TestRecallScenarioMCPReadTools` | 4 MCP reads over the same corpus | 4 of 4 pass |

What a question does now, all without a model:

- **Finds the source by its words.** A word is also matched in its other
  spellings ("invoices" finds "invoice", "picks" finds "pick up"). The words as
  typed are searched first; another spelling is used only when no source holds
  every typed word, and never when that spelling is a different word ("jen" does
  not find Jens, "cans" does not find "can"). Generic words ("need", "thing",
  "date") and Dutch function words do not count as topic words. A name in a chat
  window's title decides whose conversation is meant, and a contact listed in
  another chat's sidebar does not count as a match.
- **Understands when.** Weekends, a clock time on a named day, "which apps did I
  use today", recaps of several days shared between those days. A question that
  asks when ("when is the retest", "what's the retest date") leads with the
  source whose matching lines name a day or a time. A question about an app
  that was not used today ("what did I work on in the terminal") shows the last
  day it was used, within 14 days, and says which day.
- **Shows the lines that answer.** A quoted passage is the matching lines with
  the speaker or heading above them, at most 768 bytes, under a header that says
  where and when: `Mail · Your energy bill for October · Thu 12 Nov, 07:45`. Notes
  and voice notes are labelled as such. A question that only names a document
  ("what does the school letter say", "what's on my shopping list") shows the
  document from below its heading.
- **Says what it did not find.** When memory holds nothing and no model is set
  up, the answer says so in plain words and where a model can be turned on, and
  cites nothing. The notice under an answer distinguishes "shows the matching
  lines, not all of its text" from evidence that is missing. An empty search
  that could only look for the typed words says "No saved memory contains these
  words, though something may still be there. Try a word you remember seeing,
  the app, or the day."
- **Routes a typed line.** The quick panel tells a question from a note, a task
  and a reminder in English and Dutch. A reminder reads a trailing day ("turn
  the heating on tomorrow" keeps its "on"), a delay said as a phrase ("in half
  an hour", "over een kwartier") and a commitment with a time ("I need to call
  mama in half an hour", "vergeet niet om 18:00 ..."). "Add a task to book the
  dentist", "zet melk op mijn takenlijst" and an untimed "vergeet niet ..." make
  a task.
- **Reads a named day both ways.** "what about dinner on saturday", or "dinner
  saturday" on the Search page, first means what was on screen last Saturday
  about dinner. When nothing from that day matches, the words are looked for
  in all of memory (every word as text, then the topic alone), and the answer
  or the page opens with "Nothing saved on Saturday 14 November matches.
  Showing matches from any time instead". A model's answer gets the same
  opening. MCP `search_memory` carries it in `outside_time_scope`. A period
  that has a match is honoured. Before, Ask answered such a question with the
  unrelated pages of that day. A question that says I, we or you ("what did we
  decide about the retest on Friday") is about what happened in that period
  and stays in it: an older page is not an answer to it.
- **Does not pass off unrelated pages as matches.** With no model, a question
  whose words match nothing in the app or period it named is still shown the
  latest pages from there, but under "I found no match for your words. These
  are the latest saved passages from the time or app you named".
- **Searches memory for any question when no model is set up.** Before, a
  question the planner took for general knowledge ("anything about the retest
  in slack", "need the plumber appointment time please") was refused with
  "This question needs an answer model". Now the words are looked up and the
  matching passages are shown, or the answer says nothing was found and that a
  model is needed for questions beyond memory. A request to write, explain or
  translate something still asks for a model.
- **Takes "anything about ..." and a named app as questions about memory.**
  "is there anything about the orfit retest" and "is er iets over de retest"
  are looked up in memory, with or without a model. A question that only names
  one of the person's apps ("retest scope from dima in slack") is answered from
  memory when a saved source matches every word; otherwise, with a model, it
  stays a general question ("export every channel in slack as csv") and
  nothing saved is sent.
- **Answers while capture is writing.** See
  [Answering while memory is being written](goldfish-local-architecture.md#answering-while-memory-is-being-written-2026-12-21).

### Remaining gaps

These were observed and are not fixed. None of them is hidden by a passing
scenario.

- **No side-by-side run against Goldfish 0.1.79.** Its store is encrypted and
  the app was closed, so the two were never asked the same question. What
  could be read from the installed app is compared in "Capture and querying
  against Goldfish 0.1.79" below.
- **Different words than the source.** "what do I need to buy" does not find a
  note titled "Shopping list", and a Dutch question does not find English
  content ("hoeveel is mijn energiefactuur" against "energy bill"). Both need
  search by meaning. In Blur that is the selected model rewording the question
  and ranking candidates, so it only exists with a model selected, and it was
  not part of these runs. The embedding index in the code is not started by
  the app.
- **A typed word that exists hides its other spellings.** When "invoice" is in
  memory, a source that only says "invoices" is not added to the answer.
- **Recaps quote whole windows.** A recap of a day or of an app that has no
  stored hour or day summary to draw on shows each capture with its menus and
  sidebars. Only lookups are cut to the matching lines. A passage found by meaning can start in the middle of a line, and a
  chat passage can end with the input box's "Type a message".
- **When-ranking reads English and Dutch only**, and only the lines that would
  be quoted. A date that stands further from the matching line is not seen.
- **A recap that also names a topic ignores the topic.** "what happened with
  the invoice last week" recaps last week and does not narrow it to the
  invoice.
- **A misremembered day in a question about yourself is not corrected.** "what
  did I read about the audit yesterday" stays in yesterday even when the page
  was read the day before. Only a question without I, we or you is widened to
  any time.
- **With a model, a long question with no cue is still general knowledge.**
  "need the wifi password for the office" has no "my", no app, no day and no
  question word, so a model answers it without memory being searched. Without
  a model the same question does search memory.
- **The app fallback looks back 14 days.** An app last used before that gets
  "Nothing saved from … today or in the 14 days before".
- **Quick panel wording.** "Don't forget to put milk on the list" is saved as a
  note, because "on" is read as a timing word. "Add a task to my todo list" with
  nothing to add creates a task titled "to my todo list". A bare instruction
  such as "put the bins out" is a note. With a model selected, "put X on my
  tasks" is left to the model. Other languages than English and Dutch are not
  routed without a model.
- **Dense background writes.** A bulk re-index, a long correction or an erasure
  can outlast the three reads an answer gets; the answer is then withheld.
- **Looked at in pictures only.** The interface was reviewed three times in
  snapshot mode, which photographs every page of a throwaway copy: once empty
  and once with invented content and no model. The third review found two
  leftovers, both corrected: a question that found nothing answered only that
  capture was paused, and a search row named its app twice when the window
  title ended in the app's name. The running app with real memory was not
  opened. Microphone capture, notification delivery and browser capture remain
  unverified, as above.

## Capture and querying against Goldfish 0.1.79 (2026-12-22)

The question was whether Blur captures and answers at Goldfish's level yet.
Overall it does not. It is level or ahead in some parts and behind in others;
the differences that matter most are listed at the end of this section.

**What the comparison rests on.** Goldfish 0.1.79 encrypts its store and was
not running, and it was not started for this. Nothing below was observed by
asking both apps the same question. The Goldfish column comes from reading the
installed app: the tools its MCP server announces and their parameters, the
names of its switches and tables, and its own descriptions of them. A feature
that is present there may be switched off or behave differently in use. The
Blur column comes from Blur's code and tests. No Goldfish wording is copied.

### Capture

| Area | Goldfish 0.1.79 | Blur | Standing |
| --- | --- | --- | --- |
| Text of the window in front | Accessibility text including visible ranges, about 200,000 bytes a snapshot, trees walked to depth 80 (200 at most) | Accessibility tree walk, 256 KiB and 2,048 elements a round to depth 32 (64 at most), continued in further rounds; a screen-text reader when Accessibility returns nothing | Level. Blur's shallower depth limit is a risk in deeply nested apps and has not been measured on real windows |
| Long pages | One bounded snapshot | Saved in 32 KiB parts with no total limit, and marked when the page's structure cut the read short | Blur ahead |
| What is kept with the text | App, window title, full address, focused element, people on a call | App, window title, the site's host only, focused element | Level since this pass. Before it, the path every Mac capture takes stored no title and no focused element (see below). Keeping the host instead of the address is deliberate |
| What was typed and sent | A separate record of typing and of messages judged to have been sent | Nothing | Goldfish ahead |
| Clipboard | Read periodically | Not read | Goldfish ahead |
| Terminals and coding agents | Notes which coding agent a terminal shows; reads terminal multiplexer panes (a switch, off by default) | A terminal is captured like any other window | Goldfish ahead |
| Calls and meetings | Notices calls in four apps, records, matches speakers, transcribes on the device or online | Voice notes started by hand: microphone and system audio as two tracks, transcribed on the device | Goldfish ahead |
| Bringing in older material | Exports from AI assistants, a note app and a meeting-notes app, and Markdown | Nothing | Goldfish ahead |
| Cleaning | Learns the text each app repeats on every screen and keeps a cleaned copy | Leaves out elements by their role (menus, toolbars) | Goldfish ahead |
| Secrets | Secure fields are not read | Secure fields are not read; passwords, access tokens, API keys, card security codes and the like are removed before anything is stored | Blur ahead |
| Private windows and excluded sites | Private windows by their title; a built-in list of adult sites | Private windows by their title, and a browser window whose title cannot be read is not captured; the person's own lists of apps and sites | Level. Blur has no built-in list |
| Storage | Encrypted since this version, compressed | Encrypted with a key the system keychain holds; not compressed | Level |

### Querying and question parsing

| Area | Goldfish 0.1.79 | Blur | Standing |
| --- | --- | --- | --- |
| Keyword search | Every word first, then some of them; forgiving of near misses | Every word first, then at least half of them; exact words, plus English and Dutch plural and verb forms and joined or split spellings in Ask; no tolerance for typing errors | Close. Goldfish is more forgiving |
| Search by meaning | A small embedding model that ships with the app, with a vector index; needs no chat model; used for queries of about 32 characters or more | Only with an answer model selected: the model rewords the question and ranks at most 16 passages. The embedding index in Blur's code is not started by the app | Goldfish ahead. The largest recall gap |
| One search over everything | One call merges keyword, meaning, wiki and summary results | Keyword results with period summaries; the Library has its own tools | Goldfish ahead |
| Understanding the question | A model with tools decides what to look up | A fixed planner reads time, app, site, people and intent in English and partly in Dutch, with no model. A selected model sees only what the planner retrieved | Blur ahead without a model. Goldfish ahead on freely worded questions |
| Counting and comparing ("how often", "which day most") | Its assistant can run read-only analytical queries over memory | Time per app and per day; other counting questions are not answered | Goldfish ahead |
| Filters for other programs (MCP) | App, site, two kinds of date range (when a capture was first saved, and when it was last on screen), order, and a note when the filters exclude everything | `app`, `domain`, one date range (`from`, `to`), `sort`, and `hint` | Level since this pass, except that Blur has one kind of date range |
| Reading a source in full (MCP) | Up to 20 sources sharing about 36,000 characters, optionally around a phrase | Up to 3 sources of 4,096 bytes each, by offset | Goldfish ahead. Blur's smaller budget is deliberate |
| Tools for other programs (MCP) | 17 | 13 | Goldfish ahead. `get_work_context`, `get_attention_context`, `get_memory_facts`, `get_nudge_history`, `get_wiki_article` and `list_time_rules` have no Blur equivalent; `list_tasks` and `get_chronicles` have no Goldfish one |
| Keeping answers tied to sources | Its model is told that captured text is data, and coverage is checked | Every citation is checked, an answer that fails is replaced by quoted passages, what was left out is said, and all of it works with no model | Blur ahead |
| Near-identical results | Can be folded together (a switch, off by default) | The same content seen again is one source; near-identical content is not folded | Level by default |

### What this pass closed

- **Window title and focused element on every Mac capture.** Since
  2026-11-16 the Mac saves captures in parts so that long pages are kept
  whole, and that path stored the app and the site but no window title and no
  focused element. Only the fallback for windows that cannot be read in parts
  stored them. So on a real Mac a word that appeared only in a window title
  found nothing, the line above a quoted passage could not name the window,
  and `window_title` was empty for other programs. Captures now carry both
  (store schema 24). Captures saved before this build keep no title; there is
  nothing to recover it from. The title is the one the window had when its
  text was first saved, and it is not refreshed when the same text is seen
  again. Reading a title from a real window goes through the reader the
  fallback path already used; it was not exercised against real windows in
  this pass, because that needs the running app.

  Upgrade note: this build moves the store to schema 24 the first time it
  opens it, without rewriting anything, and an older build then refuses that
  store. A synced Mac on an older build stops importing captures at the first
  one that has a title until it is upgraded; nothing is lost. Upgrade all
  synced Macs together.
- **Filters for other programs.** `search_memory` takes an app, a site, a date
  range and an order next to the words, applies them strictly, and says so
  when they exclude everything while the words alone would have matched.

### Still open, largest first

1. **Search by meaning without a chat model.** Blur finds different wording
   only when an answer model is selected. The index and its background worker
   exist in the code and are tested, but nothing starts them, and the provider
   they were written for needs a separate local model server. A small
   embedding model shipped with the app is the route Goldfish takes.
2. **Typed and sent text, and the clipboard.** Blur records neither. Both are
   a decision about what Blur should watch before they are work to do.
3. **Counting and comparing questions.** "How many times did I open the
   contract last week" is not answered.
4. **Terminals and coding agents.** No marking of agent sessions and no
   handling of terminal panes, so a day of agent output weighs like a day of
   the person's own reading.
5. **Calls.** No noticing that a call started, and no telling speakers apart
   beyond microphone versus system audio.
6. **Repeated chrome.** Sidebars and input boxes that survive the role filter
   are stored and can be quoted.
7. **Imports.** Nothing brings in chat or note exports.
8. **Other programs.** Six tools without an equivalent, and a smaller budget
   for reading sources in full.
9. **Capture depth is unmeasured.** Whether depth 32 loses text in deeply
   nested apps needs a run on real windows, which was not done.

## Background work and responsiveness (2026-12-22)

Blur works in the background: it saves what is on screen, prepares search,
writes recaps, fills the Library, suggests notes, transcribes voice notes,
prunes old memory and syncs. This section records what of that a person can
see, what the window costs while it runs, and what is still missing.

### What is shown, and where

- **In the rail of the main window, one muted line above the capture light,**
  and only when there is something to say. In order of importance: "Capture
  can't save right now" (with a Review link to Settings → Capture), "Search
  can't update right now", "Background work needs attention" (Review opens
  Settings → AI), "Finishing a deletion…", "Preparing search…", "Preparing note
  suggestions…", "Writing recaps…", "Updating Library…" or "Summarizing saved
  sources…". The line appears after the work has lasted two looks one second
  apart, stays for at least three, and never flickers between two states. It
  is read from memory, never from the store.
- **While a question runs,** the Ask page and the quick panel say what is
  happening. With no model selected that is "Searching your saved memory…" and
  "Searching memories… Esc to stop"; a model is only named when one is asked.
  A large page shows "Reading and understanding the full page: N of M parts".
- **Under results and answers:** "Some saved content was still being indexed
  when this search ran. Search again shortly for full coverage." when the index
  is behind (`indexing_pending` in MCP).
- **Settings → AI, "Background work":** Library, recaps and note suggestions
  with their state (off, idle, working, waiting, held back by the power
  setting, unavailable) and why. When only recaps are on, the row for the
  summaries they need is labelled "Source summaries for recaps", not "Automatic
  Library".
- **Settings → Connections:** the sync line dates the last backup ("today at
  10:42", "yesterday at 18:05", "on 19 December at 15:04") and says when the
  last sync did not finish.
- **A note that waits for suggestions** says so only when suggestions can
  actually be made.

Tests that hold this: `TestActivityLineForSaysOnlyTheMostImportantThing`,
`TestActivityLineWaitsForSustainedWorkAndHoldsIt`,
`TestActivityPollingRunsOnlyWithTheWindowAndUpdatesOnlyTheLine`,
`TestRailShowsActivityOnlyWhenThereIsSomethingToSay`,
`TestRailSaysWhenSearchIsBeingPrepared` (index loop to rail, end to end),
`TestExactIndexActivityFollowsBatchesAndFailures`,
`TestExactIndexActivityReportsUnfinishedDeletion`,
`TestPendingAskWithoutAModelSaysItIsSearching` (both Ask surfaces, mounted),
`TestAskPageDoesNotClaimAModelWhenNoneIsAsked`,
`TestNoteProcessingStatusReportsRetainedWorkOnlyWhenItCanRun`,
`TestSyncStatusLineDatesAndFailedPass`,
`TestRunnerRemembersWhetherTheLastPassFailed`,
`TestBackgroundWorkLabelsSummariesThatOnlyServeRecaps` and
`TestBackgroundWorkPollingUpdatesOnlyItsSubtreeAndStopsOutsideSettings`.

### Staying out of the way

- No background job opens a window, takes focus or posts a notification. A
  window opens from the menu, the shortcut, a click on Blur, a click on a
  reminder, a voice note the person starts, or when their own quick note could
  not be saved. The only notifications are reminders. This was read in the
  code; no test asserts it.
- The rail line and the background-work panel redraw only themselves, and they
  poll only while the main window is open (the panel only on its Settings
  page). The voice meter does not tick while idle, paused or hidden
  (`TestVoiceMeterDoesNotTickWhenIdlePausedOrHidden`), and the voice-note loop
  no longer wakes four times a second when nothing changed
  (`TestMeetingChangesPublishOncePerBurstAndNeverWhenIdle`).
- The quick panel closes on Escape and when it loses focus, and Escape first
  stops what is running (`TestQuickPanelDismissesAfterLosingFocusOnlyWhenVisible`,
  `TestEscapeCancelsPendingInterpretationBeforeClosing`).

### Speed

Measured headless on this Mac with scratch tests that are not in the
repository, with no model, on the scenario corpus (about 70 sources) and with
2,000 and 10,000 more captures built from a vocabulary of 30,000 words with
everyday topic words at realistic rates. Twelve questions and six searches,
three runs each. The answer, search and page rows were measured again on the
final tree, after the last changes to Ask; one run differs from the next by a
few milliseconds (an earlier run gave 2.8 ms for the median search and 17 ms
for the first page at 10,000 captures).

| What | 70 sources | + 2,000 | + 10,000 |
| --- | --- | --- | --- |
| Answer, median | 0.8 ms | 1.3 ms | 1.3 ms |
| Answer, slowest | 5.2 ms | 4.5 ms | 6.2 ms |
| Search page, median | 0.7 ms | 2.4 ms | 4.6 ms |
| Search page, slowest | 2.2 ms | 3.6 ms | 7.2 ms |
| First page of saved memory | 8.9 ms | 10.1 ms | 12 ms |
| Today | 9.0 ms | 9.0 ms | 9.7 ms |
| Saving one capture | | 14 ms | 17 ms |
| Indexing one capture | | 2.6 ms | 2.2 ms |

Typing in the quick panel decides on every keystroke whether the line is a
question, a note, a task or a reminder: 8 µs for a typed line, 0.5 ms for 20 KB
of pasted text. Building and laying out a page for one redraw takes 20 to 122 µs
on the Go side (rail 45 µs, an answer with ten sources 122 µs). The rail's poll
costs under a microsecond.

One real slowdown was found and fixed. Every read of a saved page re-ran the
whole privacy check over it, at about 7 MB a second, so each answer paid for
all the text it touched, several times: "what did I do today" took 153 ms on 70
sources, and a search with 50 results 165 ms at 10,000 captures. Text whose
check was already proven in this run of the app is now remembered by its
content hash (the hash is verified first, and the title is still checked every
time). The same question takes 2.5 ms. Before the fix the 10,000-capture run
gave a median answer of 7.7 ms with a slowest of 87 ms, and a median search of
74 ms.

Work that could freeze the window was moved off the interface thread: turning
sync off (it waits for a running pass), choosing the sync folder, the capture
sync switch, saving the quick-ask shortcut, and reloading question history
after memory changed. The list of running apps in Settings → Capture is read at
most every two seconds instead of twice per redraw. Held by
`TestSyncSettingsChangesDoNotBlockUI`,
`TestQuickAskShortcutSaveDoesNotBlockUI`,
`TestRestoreQuickHistoryReadsOffTheUIThread`,
`TestRestoreQuickHistoryDropsSupersededReads`,
`TestAddAppMenuEnumeratesRunningAppsAtMostEveryTwoSeconds` and
`TestSyncTurnedOnAfterShutdownDoesNotStartSyncing`.

### Remaining gaps

- **Not seen on screen.** The rail line, the new status texts and the search
  note were mounted in headless tests and read as text. Their look (spacing,
  wrapping in the 208-point rail, the Review link) was not checked, and the
  timings above do not include native drawing. This needs the app to be run.
- **The first read after launch still pays the privacy check.** The memory of
  checked text lasts for one run of the app. A 1 MB page costs about 150 ms the
  first time it is read after a launch; an ordinary page of a few kilobytes
  under a millisecond.
- **The menu bar says nothing about background work.** It shows whether capture
  is on; the activity line exists only in the main window.
- **Some failures are only logged.** A failed pruning run, a failed reminder
  check, a failed read of the hour so far and a failed recovery of a closed
  hour leave no trace in the interface. Pruning shows the time of its last
  success only.
- **A timed pause reads "Paused".** The rail does not say until when.
- **Startup still reads on the interface thread:** preferences, the power
  setting, the retention policy and, when the Claude integration is on, one
  Keychain item. Not measured; the Keychain read can wait for the system.
- **Timers run with every window closed:** the index loop looks for work once a
  second, reminders once a minute, recap recovery every five minutes, sync
  every ten. Their idle cost was not measured.
- **Scale beyond 10,000 captures, and very long pages in bulk, were not
  measured.** Indexing takes about 2 ms a capture here, so a backlog of 10,000
  takes about 22 seconds; the rail says "Preparing search…" meanwhile.
- **Goldfish's own indicators were not observed.** It was closed, so what it
  shows while it works could not be compared.
