# Cross-Type Precheck — Handling Design (Scaffold Note)

Companion to `hash-type-precheck-classification.md` (the per-type table).
Scope: how the db_digest bucket is exploited end-to-end. Everything here is
DB-only: no GPU, no hashcat/John execution, no scheduler involvement.

## 1. Digest registry (`backend/internal/precheck/digest_registry.go`)

`hash_type_id -> DigestSpec{Input encoding, Compute(password) -> stored form}`,
covering 42 hashcat/John modes verified against the seed examples ("hashcat"
vectors = independent hashcat-wiki oracles) plus frozen "password" vectors
(digest_registry_test.go; ≥2 vectors per type, plus LM full-form/blank-half/
truncation pins and a UTF-16 multibyte guard).

Wave-1 selection criteria: unsalted, slow=FALSE, and Go-implementable with
stdlib + already-present `golang.org/x/crypto` (md4/blake2b/blake2s/ripemd160/
sha3 + a 60-line Keccak-f1600 sponge for the legacy-Keccak sizes x/crypto does
not expose). Wave-2 (documented, unimplemented): GOST/Streebog/SM3/Whirlpool/
RIPEMD-320 (new deps) and the John-only `$dynamic_NN$` naturals (tag-strip +
formula audit first).

Key semantics encoded in `StoredForm` and pinned by tests:
- 300 chains RAW inner sha1 bytes; 4500 chains the HEX string. `_bin` modes
  (21000/21400) consume raw digests. Mixing these is the classic silent-wrong
  bug — the dual-vector tests make it loud.
- LM (3000) is uppercase→14-byte-cap→7+7 split→DES("KGS!@#$%"), full 32-char
  form; blank half `aad3b435b51404ee`.
- Wrappers are part of the stored form (`{SHA}`, `$BLAKE2$`); 5100 is a
  truncated (16-hex) form; 99999 (Plaintext) is the identity — populated
  digests are the corpus passwords themselves.

## 2. `cracked_digests` lookup (migration 20270101120000) + staging (20270101120200)

`(hash_type_id, digest) -> password`, PK `(hash_type_id, digest)`. The corpus
is `SELECT DISTINCT password FROM hashes WHERE is_cracked` — the DB-native
global cracked-password corpus (the potfile file mirrors it; potfile_staging
is transient staging, not the durable corpus — design choice recorded here).

**Perf revision (post-e2e, F1/F3):** the populator no longer keysets over
`hashes` on every chunk (that re-sorted 18M+ cracked rows per chunk, ~8-12h).
Migration 20270101120200 adds `precheck_corpus(password PK)` — a staging table
built ONCE by a resumable id-keyset bootstrap over `hashes` — and population
chunks are now index-only scans of that small PK. Population is **active-type
scoped** (F3): the registry is intersected with
`SELECT DISTINCT hash_type_id FROM hashlists`, so types no list uses never
build rows; a `precheck.Registry`-covered type that appears LATER is
back-filled by a single-type supplemental pass (own `precheck_state` cursor),
triggered when `InheritForList` finds the lookup empty for that type.

Population runs as a PURE BACKGROUND JOB (F0 revision): it is deliberately NOT
part of the server readiness gate (a first population takes hours on big
corpora; the server must serve throughout). Safety moved to the points of use:
ingest inheritance skips until `Service.Ready()` (deferring to the reconciler),
and the reconciler waits on the same signal. Chunking and commit discipline
are unchanged: one tx per chunk, cursor advance rides the data tx, COPY
through a temp table (ON COMMIT DROP), bounded transient retries.
Batch knob: `KH_PRECHECK_CORPUS_BATCH` (default 20000, floor 1000).

Ingestion-time growth: the reconciler tick runs `GrowRecentCorpus` (24h
lookback over `last_updated`, riding the partial cracked-recent index, capped,
idempotent) before each inheritance pass, refreshing BOTH `precheck_corpus`
staging and the lookup — so freshly cracked passwords participate within one
tick of being cracked, with no hot-path coupling into crack ingest.

## 3. Upload-time inheritance (processor, once per list — F2 revision)

Because a stored `original_hash` IS the digest in stored form, the upload-time
join is pure SQL — zero crypto at ingest:

```sql
UPDATE hashes h SET is_cracked = TRUE, password = cd.password, ...
FROM cracked_digests cd
WHERE cd.hash_type_id = <list type> AND cd.digest = h.original_hash
  AND h.is_cracked = FALSE AND <h belongs to THIS list>
```

Originally wired inside `BulkImportHashes`; after e2e measurement it moved OUT
of the per-batch/per-worker path (it was O(batches × workers × list-size)
redundant probing with row-lock contention). It now runs ONCE per hashlist in
`hashlist_processor` right after the dispatcher drains, via
`precheck.Service.InheritForList` — before the unconditional
`SyncCrackedCount`, which recounts `cracked_hashes` authoritatively from the
real tables and absorbs both parse-heuristic cracks and precheck inherits
(that's also why the hook needs NO counter arithmetic). Skips silently for
types without a spec, and defers (returns 0, reconciler back-fills) while the
lookup is still populating (F0).

## 4. Cross-list reconciler (watermark + PK probes — F4 revision)

The original reconciler joined ALL uncracked hashes against the whole lookup
every 15 minutes — a seq-scan of both sides that scaled badly (~12.8s at 10M
lookup rows, unusable at 100M+). Revised shape, one tick = a TIME-BUDGETED
(30s) loop of bounded batches:

1. **Candidates**: the oldest uncracked rows whose `(last_updated, id)`
   composite key exceeds a persisted watermark — an index range scan on the
   new partial index `idx_hashes_uncracked_last_updated` (migration
   20270101120200). Flipping a row to cracked removes it from the partial
   index, so reconciled rows never reappear (no self-feedback loop).
2. **Match**: each candidate probes `cracked_digests` on its PK
   `(hash_type_id, digest)` — nested-loop probes, never a lookup scan.
3. **Commit**: inherit + per-hashlist counter deltas in ONE tx
   (`bumped` CTE; the reconciler owns its counter arithmetic;
   `SyncCrackedCount` plays no role here), watermark persisted in
   `precheck_state`. First run after deploy progressively sweeps history from
   the epoch (replaces the global join's completeness, amortized); steady
   state touches only changed rows. Empty window ⇒ watermark jumps to
   `now() − 60s` overlap so concurrent commits are re-probed, not skipped.
   Transient retries are attempt-capped; a poison window bails and the next
   tick resumes from the persisted watermark.

Ticks stay at 15 minutes — but each is now O(changes), not
O(corpus × lookup).

## 5. Availability (F0 revision — server NEVER gates on digests)

`readiness.Begin("migration", "bloom")` — the digest population is
deliberately excluded: first population takes hours on big corpora and
total-outage regression (8-12h of 503s on the 24M copy) was unacceptable. The
server serves throughout population; safety lives at the points of use:

- `Service.Ready()` (mirroring `PotfileService.BloomReady()`) signals
  population completion in-process;
- the processor's `InheritForList` non-blockingly checks Ready — before it,
  upload-time inheritance is skipped and the reconciler back-fills;
- the reconciler loop in main.go waits on Ready() before its first tick;
- population failures log + retry with backoff (never a crash-loop), and are
  invisible to serving traffic.

## 6. Relation to the per-list `hash_entries` migration (prospective)

When storage moves to `hash_entries` partitions per hashlist, this design
shrinks, not breaks:
- the ingest hook becomes a partition-local join (`hash_entries` of list L ⋈
  `cracked_digests` on (type, digest)) — still zero crypto;
- the reconciler's global form becomes per-partition (parallelizable,
  partition DROP wipes inherited state naturally; re-inherit is cheap because
  the digest table is list-independent);
- `cracked_digests` itself does NOT move: it is corpus-keyed (password), not
  list-keyed, and remains the single shared lookup. Delete-a-list semantics
  stay O(1) (partition DROP) with no digest-table cleanup needed.
- the corpus read shifts from `hashes.password` to wherever cracked passwords
  durably live post-migration (expected: the potfile table proper); the
  populator's keyset chunk shape is unchanged.

## 7. Scoped assessment + alternative (owner decision recorded)

The precheck's at-ingest exact-match output overlaps the existing
potfile-wordlist first pass (a plaintext wordlist run re-hashes known
plaintexts under the new type on-GPU). The precheck's unique value is
ZERO-job-latency inheritance for fast unsalted types at upload time; salted/
slow types were always potfile_job. This round ADDS the governed-plaintext
cleanup the caches require under client-retention rules regardless. If, after
measuring at-ingest savings vs the potfile pass, the owner judges the feature
not worth its storage, a `precheck_enabled` system-setting gate (skip
populator + InheritForList + reconciler) is a small follow-up - the retention
prune would then simply drain both tables naturally.

## 8. Data retention / client governance (plaintext lifecycle)

`precheck_corpus.password` and `cracked_digests.password` cache cracked
PLAINTEXT globally (deduplicated across clients; no per-client back-reference
by design). Governed by an EXISTENCE rule on three layers:

- **Inline, atomic (user delete ≤ threshold + retention purge)**:
  `HashListRepository.Delete` snapshots the list's DISTINCT cracked plaintexts
  into a temp table BEFORE its hashes go, then prunes both caches in the SAME
  transaction as the deletions - a crash cannot leave plaintext behind.
  Retention-expiry purges route through this same method
  (retention_service.DeleteHashlistAndOrphanedHashes), so expiry is covered.
- **Inline, batched (large delete)**: `DeleteWithProgressStreaming` snapshots
  into a session temp at candidate-capture time and runs a batched,
  deadlock-retried prune as its FINAL phase; a crash mid-prune leaves a
  bounded window of plaintext, converged by the backstop.
- **Backstop (convergent)**: `precheck.Service.PruneOrphans` runs on the
  reconciler tick (cap 100k rows/tick, cycle cursor `precheck_state.prune_cursor`),
  deleting entries with no live reference from BOTH tables. Covers cascade
  paths that bypass repository delete code (user deletion cascading
  hashlists) and any crash window.

The liveness probe ("does any surviving live cracked hash still hold this
password?") rides `idx_hashes_cracked_password` (migration 20270101120300;
partial on is_cracked=TRUE - deliberately WITHOUT a NOT NULL leg, which would
defeat partial-index matching against a nullable column).

Contract asymmetry (deliberate): the sync `Delete` prune is FATAL-on-error
(single tx - failure rolls the whole delete back and is retried by the
caller), while the streaming delete's prune is NON-FATAL (per-batch, best-
effort; failure logs and leaves a bounded residue for the backstop) - matching
each path's transaction topology.

Semantics: a password cracked EARLIER by a surviving list is still live client
data and is KEPT (existence, not recency). A password pruned after its last
live hash disappears is transparently re-staged by GrowRecentCorpus if a
future crack resurrects it.

## 9. Non-goals (per spec)

Salted/slow/engine-only types (potfile_job) get NO automatic precheck — users
run their own potfile-wordlist jobs. The `none` bucket gets nothing. No user
surface yet beyond inherited cracks appearing (and logged counters); a future
"precheck insights" panel is out of scope here.
