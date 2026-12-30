-- Add ref_count to hashes: number of hashlist_hashes rows referencing each hash.
-- Maintained in bulk (set-based) by application code at every junction mutation;
-- NOT maintained by triggers (triggers would cripple 24M-row ingest).
--
-- The column is added here (a fast metadata-only default in PostgreSQL 11+), but
-- it is POPULATED by a resumable startup migration (internal/database/backfill.go),
-- which also owns the acceleration index idx_hashes_ref_count_zero: that index is
-- created by the backfill AFTER ref_count is populated (so it is tiny, covering
-- only true orphans) rather than here (where every row would momentarily match
-- ref_count = 0 and the index would span the whole table). The backfill drops and
-- rebuilds the other hashes indexes around the populate step to avoid non-HOT
-- index write amplification on 24M rows; schema_backfill_state makes the whole
-- operation resumable and crash-safe.

ALTER TABLE hashes ADD COLUMN ref_count INTEGER NOT NULL DEFAULT 0;

-- Resumable state for the ref_count populate migration. One row (name='ref_count').
--   phase:        pending -> indexes_dropped -> backfilling -> backfilled
--                 -> recreating_indexes -> completed
--   cursor_block: next hashes heap block to process (ctid keyset, resumable)
--   total_blocks: relpages snapshot captured at populate start (progress denominator)
--   index_defs:   {indexname: "CREATE INDEX ..."} captured BEFORE dropping, so the
--                 indexes can always be rebuilt verbatim after a crash
--   indexes_done: ["indexname", ...] already rebuilt (resume skips these)
CREATE TABLE schema_backfill_state (
    name         TEXT PRIMARY KEY,
    phase        TEXT NOT NULL DEFAULT 'pending',
    cursor_block BIGINT NOT NULL DEFAULT 0,
    total_blocks BIGINT NOT NULL DEFAULT 0,
    index_defs   JSONB NOT NULL DEFAULT '{}'::jsonb,
    indexes_done JSONB NOT NULL DEFAULT '[]'::jsonb,
    completed    BOOLEAN NOT NULL DEFAULT false,
    started_at   TIMESTAMPTZ,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
