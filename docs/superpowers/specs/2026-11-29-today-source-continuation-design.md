# Continuing Today source history

Blur must accept another day of source-linked Today evidence without a lifetime
64-date ceiling. A page or transaction may be bounded; accepted history and its
erasure must not depend on a fixed total. Original evidence, user decisions and
encrypted stores must survive upgrades and interruption.

The current encrypted `today-src` value is a sorted array of at most 64 dates.
The same array drives source erasure, legacy note-day resolution, and the
cleanup or replacement of generated chronicle questions. Separately, each
source's encrypted pending-note-work record holds at most 64 day receipts. An
encrypted temporary-store reproduction extending the existing chronicle cleanup
test to 65 dates fails at the 65th write with `storage: invalid`
(`/tmp/blur-today-65-red.log`). This is a reproduced storage boundary, not a
measurement of any user's data. An independent temporary-store test invoking
the work-record queue directly also fails on receipt 65 with a transaction
error (`/tmp/blur-note-work-65-red.log`); the queue's capacity check accounts
for that boundary. The work-only test isolates storage and is not an end-to-end
note-save test.

## Approach and constraints

Raising the array limit moves the failure and can make a deletion or recap
update exceed a transaction budget. Scanning all Today records on every source
operation makes cost depend on unrelated history. Instead, retain the legacy
array as bounded authenticated history and add individually encrypted,
source-scoped reverse links with a bounded root and direct date membership.
The root must support addition and removal without scanning the source's full
history. Preserve the legacy array until its entries are individually removed
or safely migrated; readers and removers must union both representations and
handle duplicate membership safely. Changes to snapshot membership and reverse
links remain atomic. A snapshot can contain 512 sources while Bolt allows 1,024
operations per transaction; naive root-plus-link writes can exceed that budget.
An atomic strategy for dense insertion, replacement and removal remains to be
designed and measured before the format is enabled. If staging is used, define
its publication, concurrent-source validation, crash cleanup and erasure rules.
A schema upgrade must make old readers reject stores containing the
new cleanup responsibilities; preserve pre-upgrade ciphertext and the atomic
metadata migration protocol.

Source deletion must drain both legacy and new links in bounded, restartable
steps, retaining the existing exclusive deletion gate and journal. An atomic
single-source or multi-source fast path must fail and roll back if it cannot
finish, never report success after removing only a prefix. The legacy note-day
lookup can use direct membership checks for the small date window surrounding
the authenticated capture time, while still validating every candidate
snapshot and preserving ambiguity detection.

Chronicle questions can occur on arbitrary linked dates, including historical
copies. Changing or deleting a recap must not leave an old question or old
dependencies observable. A bounded, authenticated, restartable operation must
visit all applicable source dates before publishing the replacement or
completing deletion. It must compose with direct recap deletion, whole-recap
erasure, source erasure and startup migration, with no nested-lock deadlock or
lost journal progress. A replacement can retain the same deterministic
question ID while changing its dependencies; every existing copy must receive
the new dependencies without exposing a partially refreshed set. Fence Today
reads as well as writes and recap operations; a snapshot prepared before the
fence must not reinsert old questions after it is lifted. Fence concurrent
Today writes and recap updates or otherwise validate and restart traversal so
no date added during cleanup is missed. Affected rollup reads also need the
fence. Keep authored answers and unrelated evidence. Source erasure and startup
migration invoke internal operations while holding exclusive locks; they cannot
call public Update or view functions. Journal ownership, startup precedence
between already pending source and recap work, recovery under each owner, and
how background recovery runs while external reads are fenced remain to be
specified and proven before enabling the new source format.

Pending note receipts need their own bounded, durable source/day continuation:
newly saved receipts, exact generation/receipt acknowledgement, run-scoped
failures and capacity retries must remain correct beyond 64 days. Scans remain
bounded and cannot starve other sources; source deletion and note revision
retirement must drain all associated receipts before lifting their gates.
Note revision save currently retires the old source's single work record in
the transaction that validates the expected revision and publishes the new
head. A paged implementation needs an atomic logical retirement fence and
restartable physical cleanup, with defined revision conflicts, concurrent
completion, source erasure, multi-source atomic deletion and queue visibility.
The background presence probe assumes its first physical page contains an item
whenever work exists; preserve that contract or update the probe to follow
continuations without starvation.
Legacy 64-entry work records remain readable and erasable across interruption.
This is a separate storage change from Today reverse links, even though both
currently use the same constant.

## Required evidence

Use temporary encrypted stores and real public operations. Cover at least 130
dates, out-of-order insertion, duplicate membership, removing middle and end
links, reopen, and interrupted/restarted erasure. Include old-format migration,
old/new coexistence, duplicate membership, old-reader rejection, transaction
rollback and corruption. Exercise recap
replacement and deletion with generated questions on more than 64 dates,
including same-ID dependency-only replacement, authored answers, a snapshot
prepared before the fence and written afterward, concurrent reads and snapshot
updates, bulk deletion and source erasure. Crash and reopen under each journal
owner, and test both pending-journal orderings. Exercise legacy day ambiguity
and boundaries after migration.
For pending work, cover more than 64 dates, independent failed receipts,
repeated-save generation, pagination, revision retirement, source deletion,
restart, cancellation, interleaved sources, deleted cursors, all-failed pages,
insertions on both sides of a cursor and no starvation. Verify transaction
limits for first insertion and broad replacement/removal of dense snapshots, not
just small synthetic rows. A passing test for only the new index
does not establish safe recap or deletion behavior.
