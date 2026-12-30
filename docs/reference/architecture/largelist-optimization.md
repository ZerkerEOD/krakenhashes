# Large-List Scaling Optimization — Implementation Handoff

Branch: `feature/largelist-optimization` (one commit per phase, no PR).
Author context: implemented statically per the no-DB rule — every migration,
DB behavior, throughput figure and UI interaction below is OWNER-VALIDATED.

The supporting invariant across Phases 1, 2 and 4:

    hashes.ref_count == number of hashlist_hashes rows pointing at that hash

maintained set-based (no triggers) at every junction mutation. If drift is ever
suspected, the Phase-1 backfill is the repair tool: clear the
`schema_backfill_state` row (`DELETE FROM schema_backfill_state WHERE name='ref_count'`)
and restart the server — it rescans and corrects every row.

---

## Phase 1 — `ref_count` column + resumable gated backfill

**Commit:** `764055d4` — migration, backfill, startup gate, health exposure.

**Files**
- `backend/db/migrations/20261229090000_add_hashes_ref_count.{up,down}.sql`
- `backend/internal/database/backfill.go` (new)
- `backend/cmd/server/main.go` (gate call after `EnsureSystemUser`, before listeners)
- `backend/internal/routes/public.go` (GET `/api/health/backfill`)

**Approach**
- `hashes.ref_count INTEGER NOT NULL DEFAULT 0`; partial index
  `idx_hashes_ref_count_zero ON hashes(id) WHERE ref_count = 0`;
  `schema_backfill_state(name, last_id, completed, updated_at)` for resume.
- `RunRefCountBackfill` walks `hashes` in uuid keyset order, one transaction
  per chunk (default 50 000): arm 1 recomputes ref_count from the junction for
  ids in range; arm 2 zeroes ids in range with no junction rows; the cursor
  advance rides the SAME transaction, so a crash never desynchronizes
  data-vs-cursor. Completed state short-circuits later startups.
- Server blocks on the backfill before binding listeners (the app gate).
  `GET /api/health/backfill` exposes the in-process snapshot (JSON; 503 on
  recorded error). `GET /api/health` body is unchanged (`OK`).

**Knobs**
- `KH_REF_COUNT_BACKFILL_BATCH` (default 50000, floor 1000).

**Owner validation**
- Migration up/down on a backup DB (down assumes feature revert as a whole).
- Kill the server mid-backfill and restart: it resumes from the committed
  cursor; verify `ref_count` matches
  `SELECT hash_id, COUNT(*) FROM hashlist_hashes GROUP BY hash_id` on sampled
  ids, including hashes with zero junction rows.
- Subsequent startups: instant skip (`completed=true`).

---

## Phase 2 — batch crack-ingestion + bulk prefetch (the headline speedup)

**Commit:** `dac7fdca`.

**Files**
- `backend/internal/repository/hash_repository.go`
- `backend/internal/integration/job_websocket_integration.go`

**Approach**
- `UpdateCrackStatusBatch` rewritten from a giant multi-row VALUES statement
  (~100k bind params at the old batch size) to: dedupe by hash id in Go →
  `CREATE TEMP TABLE tmp_cracks … ON COMMIT DROP` → `pq.CopyIn` → one
  set-based `UPDATE … FROM tmp_cracks WHERE h.id = t.hash_id AND
  h.is_cracked = FALSE`. Field semantics and the RowsAffected contract are
  byte-identical to the previous form (same COALESCEs, same already-cracked
  guard). Plaintext exists in the temp table only for the ingest transaction.
- N+1 elimination inside `processCrackedHashes` (the real measured slippage):
  new `GetHashlistMemberships` (one chunked `hash_id = ANY($1::uuid[])` query
  per batch over `idx_hashlist_hashes_hash_id`) and `GetLinkedHashesBatch`
  (batched form of `GetLinkedHash` for NTLM→LM propagation) replace per-crack
  queries. Snapshot rationale: crack ingestion does not mutate junctions
  mid-batch. Prefetch failure fails the whole batch (retried by
  `retryProcessCrackedHashes`) rather than silently skipping counter updates.
- ref_count increments wired at both junction INSERT sites via
  `WITH ins AS (INSERT … ON CONFLICT DO NOTHING RETURNING hash_id) UPDATE
  hashes SET ref_count = ref_count + 1 …` — only rows actually inserted are
  counted (same transaction):
  - `AddBatchToHashList`
  - `BulkImportHashes` association step

**Knobs**
- `KH_CRACK_INGEST_BATCH` (default 20000, floor 1000).

**Owner validation**
- Throughput comparison before/after on a large crack batch (target: minutes,
  not hours, for tens of millions).
- Confirm potfile staging, hashlist `cracked_count`, and task
  `received_crack_count` still reconcile (counter math untouched by design).
- NTLM→LM propagation and LM half/finalization flows still produce identical
  rows and attribution (same shared hashUpdateBatch path).
- Spot-check `ref_count` after import + after cracking.

---

## Phase 3 — agent drain-crash fix (composes with base commit 54311a6c)

**Commit:** `5abd547f`.

**Files**
- `agent/internal/jobs/hashcat_executor.go`
- `agent/internal/jobs/john_executor.go`

**Approach**
- Completion path: the fixed 30 s wait on the outfile monitor is now
  UNCONDITIONAL (decision Q6). Termination proof: `outfileCancel()` precedes
  the wait; `monitorOutfile` answers `ctx.Done()` with one final read and
  closes `outfileDone`; the outfile is finite, so the wait is bounded by drain
  time. Drain duration is logged.
- Panic-class elimination: `HashcatProcess` gains `chanStateMu` +
  `progressChanClosed`. Lifecycle close goes through
  `closeProgressChannel()` (idempotent; flag set under the same lock senders
  read); all producers (hashcat AND John executors, shared struct) send via
  `trySendProgress()` — non-blocking, closed-checks, plus a defensive
  `recover()`. A late flush after teardown now drops cleanly; the dropped tail
  is recovered by the existing outfile-line-count / `expected_crack_count`
  retransmit gate from the base commit.

**Owner validation**
- Run a ≥24M-crack job to completion: no `panic: send on closed channel`, agent
  survives, job leaves `processing` only after `received >= expected`
  (base-commit gate still engaged), outfile line count still authoritative.

---

## Phase 4 — ref_count-driven delete + deadlock retry (structural rewrite)

**Commits:** `68db43c0` (+ removals folded in).

**Files**
- `backend/internal/repository/hashlist_repository.go`
- `backend/internal/repository/hash_repository.go`
- `backend/internal/db/queries/hash_queries.go`

**Approach**
- `DeleteWithProgressStreaming` now runs ONE TRANSACTION PER BATCH on a
  dedicated `*sql.Conn` (session temp table must survive the commits):
  - Junction batches: atomic CTE —
    `WITH del AS (DELETE FROM hashlist_hashes WHERE ctid IN (…) RETURNING hash_id)
     UPDATE hashes SET ref_count = GREATEST(ref_count-1, 0) …`.
    Decrement covers exactly the rows removed in that batch/tx.
  - Deadlock retry helper `withDeadlockRetry` (pq `40P01`, 3 attempts,
    100 ms/400 ms/1 s) wraps EVERY batch; committed batches stand on late
    failure.
  - Orphan pass: window (10 000 candidates, keyset) → victims
    (`ref_count = 0` via the partial index) → DELETE re-verifying
    `ref_count = 0` inside the same statement (candidates-only scope, Q2 —
    never a global sweep; a hash referenced by ANY other hashlist is
    untouchable). Physical delete preserved (secure-delete intact).
  - Session temp table `deletion_candidates` is explicitly `DROP TABLE IF
    EXISTS`-ed in a defer on success AND failure (allowed pattern per the
    secure-delete rule; `ON COMMIT DROP` is incompatible with per-batch
    commits).
  - All progress phases/callbacks preserved.
- Small-sync-path `Delete` (three production callers: v1 API delete, validation
  cancel, `<10 000` synchronous delete) now runs the same decrement-CTE BEFORE
  deleting the hashlist row, so its CASCADE no longer bypasses the decrement.
- Removed as approved: legacy single-tx `DeleteWithProgress` (no callers) and
  the dead transactional helper family (`GetHashIDsByHashlistIDTx`,
  `DeleteHashlistAssociationsTx`, `IsHashOrphanedTx`, `DeleteHashByIDTx`) with
  their query constants — the helpers' junction DELETE carried no decrement.

**CASCADE-path enumeration (requested confirmation)**
All `DELETE FROM hashlists` / `DELETE FROM hashes` in non-test backend code:

| Site | Path | ref_count impact |
|---|---|---|
| `hashlist_repository.go` — `Delete` (:714 area) | `hashlist` row | Junction rows now deleted explicitly with decrement BEFORE the hashlist row; CASCADE removes nothing unseen. ✔ |
| `hashlist_repository.go` — `DeleteWithProgressStreaming` empty-list branch (:927 area) | `hashlist` row, junction already empty for this list | No junction rows exist to cascade (count is 0 → early branch); other lists' rows untouched. ✔ |
| `hashlist_repository.go` — `DeleteWithProgressStreaming` step 4 (:1150 area) | `hashlist` row after junction emptied by step 3 | Decrements already performed per batch. ✔ |
| `hashlist_repository.go` — orphan delete CTE (:1225 area) | `hashes` rows with `ref_count = 0` re-verified in-statement | Junction rows cascade away WITH the hash row itself; the row is gone so its ref_count is moot. Self-consistent. ✔ |

Reverse-CASCADE note: `hashlist_hashes.hash_id → hashes(id) ON DELETE CASCADE`
means deleting a hash row auto-removes its junction rows without app visibility —
acceptable because the hash row itself is deleted (there is no ref_count left to
maintain). Verified no other app-code `DELETE FROM hashes` exists outside the
two audited paths above.

**Owner validation**
- Delete a multi-million-hash hashlist: watch progress feed
  (`/api/hashlists/{id}/deletion-progress`), confirm per-batch latency (no
  one-giant-transaction stall), zero deadlock-aborted terminations (retries log
  `Deadlock (40P01) … retrying` and proceed).
- After delete: no orphaned `hashes` rows that should have died
  (`SELECT COUNT(*) FROM hashes h WHERE NOT EXISTS (SELECT 1 FROM hashlist_hashes
  hh WHERE hh.hash_id = h.id)` should equal pre-existing strays only), and no
  deletion of any hash still referenced (`ref_count > 0` rows survive).
- Cross-hashlist crack reuse: crack a hash present in lists A+B, delete A, hash
  and its password must survive for B.

---

## Phase 5 — progress %/rate/ETA everywhere (display-only)

**Commit:** `a2b669ab`.

**Files**
- `frontend/src/hooks/useProgressRate.ts` (new) — client-side rate from
  poll-to-poll deltas (smoothed, regression-tolerant) + `formatEtaClock` (Q7:
  no backend persistence).
- `frontend/src/components/ui/OperationProgress.tsx` (new) — shared bar:
  determinate when a positive total exists (clamped ≤100%), indeterminate
  otherwise; rate + ETA captions; raw counts on hover. Exported via ui kit.
- `HashlistsDashboard.tsx` — delete cell → `DeletionProgressCell` (hook-legal
  component) with %/rate/ETA.
- `HashlistDetailView.tsx` — delete banner and upload-ingest indicator upgraded
  to `OperationProgress` (upload-ingest uses the processing feed's lines/s).
- `JobDetails.tsx` — crack-ingestion panel while job is `processing`: summed
  `received/expected_crack_count` across processing tasks + derived rate/ETA.
- Locales (en only; fallback covers the rest): `common.operationProgress.*`,
  `jobs.details.crackIngestion`, `hashlists.deletionProgress.eta`,
  `hashlists.notifications.downloadStarted`, `pot.export.downloadStarted`.

**Owner validation**
- Watch all three surfaces on a long-running operation; bars track phase
  changes (rate momentarily null after a phase reset is intentional), percent
  never exceeds 100, unknown totals show an indeterminate bar.
- Confirm zero interference with job/task state (pure display).

---

## Phase 6 — agent re-download cache + browser streaming downloads

**Commit:** `08fa9d23`.

**Files**
- `backend/internal/routes/filesync.go` — ETag/304 on all three agent hashlist
  endpoints (Q3 approved):
  - `/{id}/download`: `"<uncracked_count>-<updated_at_unix>"` via new
    `CountUncrackedHashesForHashlist`; `?engine=john` variant salted `john-`;
    `/{id}/original`: `"<size>-<mtime>"`.
- `agent/internal/sync/sync.go` — `DownloadHashlistCached`,
  `HashlistCachePaths`, `SweepHashlistCache`, `materializeFromCache`.
- `agent/internal/jobs/jobs.go` — `ensureHashlist` cache-aware fetch; 0-byte
  integrity checks kept verbatim; 0-byte result purges the suspect cache entry.
- `frontend/src/utils/download.ts` (new) + PotTable / HashlistsDashboard /
  HashlistDetailView — direct anchor downloads; no whole-file Blob buffering.

**Semantics & safety**
- Cache key: `<hashlists>/cache/<id>.<hashcat|john|original>.cache` (+`.etag`
  sidecar). 304 → zero-transfer reuse; 200 → atomic cache refresh; any
  anomaly → standard retrying download. Re-download happens exactly when the
  uncracked set changed (ETag includes live uncracked count + hashlist
  updated_at).
- Semaphore/concurrency honored; TTL sweep
  (`KH_AGENT_HASHLIST_CACHE_TTL_HOURS`, default 24; 0 = purge-now) runs
  opportunistically before each fetch — no new goroutine.
- Browser downloads: same-origin anchor; httpOnly-cookie auth rides along
  (there is no Authorization header in the app); `download=""` honors the
  server's Content-Disposition filename; no tab memory spike.

**Owner validation**
- Chunked job on one agent: first task full download, subsequent tasks log
  `unchanged (ETag hit)` with ~0 transfer; edit/finish cracks → next task
  re-downloads fresh content; `md5`/Etag change detection on hashlist update.
- Delete/upload cycles never resurrect stale agent content (ETag covers it;
  verify one scenario end-to-end).
- Huge potfile export from the UI: browser downloads directly (memory flat);
  correct filename from server; auth redirects still work when logged out.
- Agent disk: `<data>/hashlists/cache` sized ≤ TTL×working set; TTL purge works.

---

## Deviations from the original spec (all review-approved)

1. **P2 premise corrected** (Q1): the crack-marking UPDATE was already batched;
   the actual bottleneck was per-row membership/linked-hash queries — fixed by
   bulk prefetch. The temp-table COPY write was still adopted (parameter-budget
   relief) with byte-identical semantics.
2. **P4 structural rewrite**: single long transaction → per-batch transactions
   (mandated by the spec's own durability requirement; callback contract kept).
3. **Backfill uses id-RANGE predicates** rather than `hash_id = ANY(ARRAY)`;
   equally exact/indexed, no 50k-element parameter lists. Cursor-in-same-tx
   strengthens the spec's resume requirement.
4. **Session-temp with explicit drop** for deletion candidates (spec rule
   explicitly allows "session-temp and explicitly dropped").
5. **P6 backend ETag additions** — minimal server counterpart so "re-download
   only when changed" is actually decidable client-side.
6. **Deletions**: legacy `DeleteWithProgress` and the dead `*Tx` helper family
   removed (review direction), not aligned.
7. **Pre-existing test failures noted, not caused by this work**
   (`agent/internal/jobs`): `TestHashcatExecutor_NormalExecutionNotRetried`,
   `TestJobManager_JobAssignmentParsing` — reproduced on the unmodified base.
   Backend `internal/repository` tests require a live Postgres
   (`testutil.SetupTestDB` → DSN + migrations) and were skipped per the no-DB
   rule; run them during owner validation.

## Knob summary

| Env var | Default | Purpose |
|---|---|---|
| `KH_REF_COUNT_BACKFILL_BATCH` | 50000 | backfill chunk size (floor 1000) |
| `KH_CRACK_INGEST_BATCH` | 20000 | crack-ingestion write batch (floor 1000) |
| `KH_AGENT_HASHLIST_CACHE_TTL_HOURS` | 24 | agent hashlist cache TTL (0 = purge) |
