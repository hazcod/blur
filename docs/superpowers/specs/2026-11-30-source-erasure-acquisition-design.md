# Source erasure and in-flight acquisition

An encrypted temporary-store regression (`/tmp/blur-source-erasure-race-overlay.json`)
reproduced a source being saved again when deletion completed during its read.
The native macOS sink now opts into a store-instance acquisition fence checked
atomically with observation, sighting and multipart writes. Focused tests cover
normal, direct and bulk deletion, fresh revisits, and the native adapter. Bulk
deletion also gates new fenced reads for the duration of enumeration; concurrent
bulk operations and cancellation are covered. Other adapters that do not opt in
remain outside this protection. This is separate from recap authority.

A second regression (`/tmp/blur-postcommit-erasure-overlay.json`) deletes the
source after its write commits but before its notification and shows that the
old source is still emitted. A fence checked only inside the write transaction
does not fix this ordering. Activity and feed admission need a shared ordering
with deletion's live-memory purge, or their own validated acquisition identity;
a standalone pre-callback check is still vulnerable to an intervening delete.
Any lock-based solution must avoid reentrant callbacks, maintain lock order with
store and preference operations, and not make the capture event loop wait on a
slow deletion. In particular, the client's current memory/feed purge precedes
entry into the deletion service; a guard acquired only by that service is too
late unless purge is repeated inside it. An RWMutex try-lock loop needs explicit
writer intent to prevent deletion starvation. Caller-supplied callbacks may
reenter deletion, and activity flushing can block on storage; neither is safe
to execute indiscriminately under a read lock. Pending in-memory activity also
needs erasure ordering. Cleanup failure while the erasure gate is held needs a
durable or app-lifetime retry that does not stall unrelated capture; the
existing startup cleanup alone can leave private stage parts until reopen.

A third synthetic regression (`/tmp/blur-pending-recapture-overlay.json`)
retains an unstaged activity interval, directly deletes its source, then saves
the same source again. The old interval is accepted for staging because source
membership alone no longer distinguishes it from the fresh acquisition. The
original acquisition identity must survive pending activity batches and
retries, and the store must validate it atomically with staging. For native
work read from the durable pending journal, publication now atomically checks
and consumes the exact still-pending row. This does not cover batches still in
memory before staging or adapters that do not opt in.
The client memory epoch can order short controlled feed and activity admissions
against client-coordinated deletions, but direct store deletions do not purge
client state. Arbitrary notification callbacks cannot safely run under that
epoch lock because they may reenter deletion.

A candidate repair is a process- and store-instance-bound capture generation,
acquired without blocking before any native content read and checked under the
same publication lock and transaction as every native source or sighting write.
On a mismatch, discard the whole acquired result, including feed and activity
notifications; an expected deletion race must not report a permanent storage
failure. A newly acquired post-deletion visit remains permitted. One global
counter conservatively discards unrelated in-flight captures too, which avoids
needing the source identity before reading; measure and report that tradeoff.

Advance the generation after successful deletion commit, while still holding
the same publication lock. Bumping it before commit permits a capture to sample
the new value while deletion is still pending. An active staged-erasure gate
must prevent acquisition throughout the whole gated interval, with a race-safe
check at both edges. Counters must not silently wrap or transfer between store
instances. Do not rely on wall-clock timestamps to establish ordering.

Audit all deletion intents, not only the reproduced call: atomic direct and
batch deletion and the conditional atomic path reach `deleteObservationRecord`;
new staged source journals, capture-family/retention journals, tombstones and
bulk deletion need their own transaction-visible fencing before enumeration.
A bulk operation can miss a source absent from an earlier page if it fences only
the individual IDs it happens to enumerate. Preserve existing conditional
cutoff semantics for newer captures and avoid treating a failed, uncommitted
deletion as proof of success. An instance-local fence must be invalid after
reopening and cannot replace durable replication or deletion authority.

Multipart requires the same pre-open fence throughout begin, append and publish.
Stopping publication is insufficient to prove deletion erased all content:
private stage parts may already contain the deleted text. Coordinate capture
cancellation and bounded stage cleanup with individual deletion if the erasure
contract requires those in-flight copies gone when deletion returns. Otherwise
explicitly report deferred cleanup; never claim full source erasure from a
publication fence alone. Startup currently resumes source erasure and drains
pending capture stages before opening the store, but all alternate publication
and recovery routes must be checked before relying on that lifecycle.

Remaining regression coverage must include barriers before read, after deletion commit,
during staged intent, before gate release, and at source/publication commit;
normal deletion, bulk and conditional paths; rollback and cancellation; a new
post-deletion visit; unrelated captures; multipart partial stages and cleanup;
restart and store replacement; and no callbacks or background indexing for
rejected acquisitions. Add encrypted-store and native-sink integration tests,
then run focused race checks and a fresh full suite. The native write fence is a
partial repair; post-commit effects and in-flight stage erasure are not fixed.
