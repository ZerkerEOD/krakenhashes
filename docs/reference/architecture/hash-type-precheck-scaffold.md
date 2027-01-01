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

## 2. `cracked_digests` lookup (migration 20270101120000)

`(hash_type_id, digest) -> password`, PK `(hash_type_id, digest)`. The corpus
is `SELECT DISTINCT password FROM hashes WHERE is_cracked` — the DB-native
global cracked-password corpus (the potfile file mirrors it; potfile_staging
is transient staging, not the durable corpus — design choice recorded here).

Population (service.go `RunPopulate`): keyset page over DISTINCT passwords
(`precheck_state` cursor, one tx per chunk — data + cursor advance commit
atomically, exactly like the ref_count backfill pattern), COPY-stages the
computed digests (temp table ON COMMIT DROP), upserts with ON CONFLICT DO
NOTHING. Bounded transient retries; failure leaves the app not-ready (never a
crash-loop), next boot resumes. Batch knob: `KH_PRECHECK_CORPUS_BATCH`
(default 20000, floor 1000).

Ingestion-time growth: the reconciler tick runs `GrowRecentCorpus` (24h
lookback over `cracked_at`, capped, idempotent upserts) before each
inheritance pass, so freshly cracked passwords enter the lookup within one
tick of being cracked — no hot-path coupling into crack ingest.

## 3. Ingest hook (`BulkImportHashes`, step 6b)

Because a stored `original_hash` IS the digest in stored form, the upload-time
join is pure SQL — zero crypto at ingest:

```sql
UPDATE hashes h SET is_cracked = TRUE, password = cd.password, ...
FROM cracked_digests cd
WHERE cd.hash_type_id = <list type> AND cd.digest = h.original_hash
  AND h.is_cracked = FALSE AND h is in THIS list
```

Runs inside the import transaction; inherited count folds into
`CrackedInBatch` so hashlist totals stay exact. Skip is silent for types
without a spec. Semantics deliberately mirror the pre-existing same-hash
inheritance (steps 3-5): the global dedup row flips, and OTHER lists sharing
that row obtain the crack via the normal cross-list reuse flows (their
counters heal through their own ingest/reconcile paths — unchanged behavior).

## 4. Cross-list reconciler (`service.ReconcileLists`)

One set-based CTE across ALL lists of precheckable types: inherit matching
uncracked rows, count per-hashlist deltas, bump `hashlists.cracked_hashes` in
the same tx. Gated on population readiness (below), run on a 15-min timer;
deadlock-retried, display/stats-only side effects.

## 5. Readiness gating (mirrors bloom/ref_count pattern)

`readiness.Begin(..., "digests")` in main.go; population goroutine
`MarkComponentDone("digests")` on completion with retry/backoff on failure.
Until done, `/api/health/ready` stays 503 and traffic is refused — so no
ingest can join a half-built lookup. `Service.Ready()` mirrors
`PotfileService.BloomReady()` for in-process consumers.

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

## 7. Non-goals (per spec)

Salted/slow/engine-only types (potfile_job) get NO automatic precheck — users
run their own potfile-wordlist jobs. The `none` bucket gets nothing. No user
surface yet beyond inherited cracks appearing (and logged counters); a future
"precheck insights" panel is out of scope here.
