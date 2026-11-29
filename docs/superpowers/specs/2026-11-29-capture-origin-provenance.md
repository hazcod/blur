# Capture origin and deleted recap recovery

An explicit recap deletion must not be undone by rebuilding the hour from
older retained sources. A later real visit may contribute to a new recap,
but its content, time and deletion history must be established together.
Ordinary source cleanup and rollup deletion are separate from explicit recap
deletion. Untagged visits, including imports and visits recorded by older
versions, have unknown origin; neither a missing legacy-intent marker nor
zero counters proves that they followed an explicit deletion.

## Authority and storage

Trusted in-process acquisition obtains one store- and UTC-hour-bound receipt
before it reads content. The receipt snapshots both generation epochs and
explicit deletion epochs atomically. The original receipt accompanies every
retry. It is not a cryptographic capability and must never be minted after
acquisition or for untrusted extension messages. Active bulk recap erasure
prevents issuance. Capture should not block its event loop waiting for storage;
admission must be arranged before capture and a failed receipt must leave the
ordinary source save available without asserting origin.

The receipt's caller-supplied `NotBefore` is a lower bound, not proof of an
actual visit time. The consumer must separately record and validate the real
acquisition time, and withhold eligibility if capture crosses the bound hour.

For bounded observations, persist a presence-tagged origin on the source's
hourly sighting node, alongside an actual recorded visit instant. A source's
first capture needs a sighting node and month entry too, with the existing
source-owned chain and erasure invariants preserved. In the source transaction,
validate store, hour, acquisition and visit times, both generation epochs and
both explicit epochs. Stale, missing or mismatched receipts do not establish
origin and must not overwrite valid newer provenance. A subsequent unproven
visit must not turn a tagged visit into proof of its own origin. Normal source
erasure removes the marker with its owning source. Budget exhaustion while
adding origin must leave capture persistable without the marker; corruption and
cancellation remain visible rather than being hidden by a retry.

This node format requires schema 19: schema-18 readers ignore unknown JSON
fields and could silently discard a marker on rewrite. Upgrade 18 to 19
without changing existing explicit counters or the legacy-intent marker;
upgrades from before 18 still record unknown historical deletion intent.
Reject old readers and validate malformed tagged nodes instead of treating
them as untagged. Test interrupted upgrades, both old and new stores, pending
erasure journals, source erasure, count and month indexes, replay and concurrent
deletion, duplicate sightings, and corrupted or oversized nodes.

Multipart captures need provenance on each actual visit, not on the shared
edition or its original timestamp. Schema 20 records the explicit epochs on
the exact source-owned visit row and maintains a per-edition/hour projection,
which is validated against the publication and visit receipt before use. Source
erasure removes the projection through the existing hour directory cleanup. Safari DOM captures need an extension-side
pre-acquisition handshake; the arrival of already-read DOM is not proof.
Imported observations require their own cross-device causality or remain
unknown. A recap-generation receipt does not by itself fence source deletion
during acquisition; that requires a separate acquisition/deletion ordering.

## Recovery

After explicit deletion, recovery must select only actual visits whose stored
origin matches current explicit epochs. Apply eligibility before candidate
ranking and page limits, retaining bounded continuation, or older ineligible
sources can hide newer eligible ones. Preserve ordinary unscoped recall and
the original content of retained sources. Carry the original acquisition
receipt through the queue and retries; do not authorize a whole recovered hour
merely because one new visit is eligible. Publication must revalidate epochs
atomically, and concurrent compatible captures need bounded coalescing without
silently dropping evidence.

The trusted observation APIs now persist and revalidate visit-level origin in
schema 19, including first sightings and source-owned erasure. Bounded native
observation capture uses a nonblocking cached receipt taken before the read;
a cold, stale or wrong-hour cache saves the source without claiming origin.
The cache is warmed at store open, after relevant erasures and by later
observation writes. Model-independent maintenance also prepares the next UTC
hour and refreshes both slots periodically. A cached receipt is not returned
for a future caller timestamp or a different current hour; acquisition still
relies on a trusted in-process caller to request it before reading content.
The macOS adapter for bounded and multipart capture snapshots the cache before sampling the
acquisition time, retaining a prepared receipt across a concurrent replacement.
Adapters using the older timestamped lookup can still race replacement. The native adapter explicitly opts into the clocked method; embedding the
store alone cannot opt a restricting wrapper into it. A wrapper embedding an
already opted-in sink inherits both the marker and clocked method and must
override the latter when restricting acquisition. Sleep,
clock changes, contention, stale epochs, and bounded reads spanning hours can
still leave a visit unverified. For known
explicit deletions, closed-hour recovery selects matching observation origins
before ranking, preserves the original generation fence across bounded scan
retries, and conservatively reports limited coverage. Unrelated writes can
force a retry; under sustained churn delayed capture rotates behind other queued jobs and startup
recovery retries a bounded number of times before skipping that hour. Bounded native visits now carry their pre-read generation into the live feed,
including repeat visits. Missing or stale origin leaves capture searchable but
marks the recap limited. The live feed checks known explicit deletion intent
before allowing an unverified item to start an hour, and never combines such
an item with a protected post-deletion buffer. Native multipart capture now
takes its receipt before opening the document, records it with the committed
visit, and binds live paging to the committed publication. Filtered recovery
selects proven multipart visits before ranking. Safari extension captures still
lack pre-read authority and remain withheld in affected hours. Exact acquisition
identities still need to accompany all model inputs and be validated atomically
at recap publication; a source ID or timestamp alone is insufficient.
Already-recreated recaps and derived rollups need cleanup, direct recap writes
can bypass this selection behavior, and pre-schema-18 deletion intent is
unknown. Schema-19 readers reject the schema-20 store. Source-deletion ordering during acquisition is also open.
