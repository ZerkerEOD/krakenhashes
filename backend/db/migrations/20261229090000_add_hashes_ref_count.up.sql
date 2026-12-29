-- Add ref_count to hashes: number of hashlist_hashes rows referencing each hash.
-- Maintained in bulk (set-based) by application code at every junction mutation;
-- NOT maintained by triggers (triggers would cripple 24M-row ingest).
-- schema_backfill_state tracks resumable keyset backfill progress; the app runs
-- the backfill at startup (blocking, before serving) until completed = true.

ALTER TABLE hashes ADD COLUMN ref_count INTEGER NOT NULL DEFAULT 0;

-- Partial index for the orphan lookup used by hashlist deletion
-- (only hashes with zero remaining references are delete candidates).
CREATE INDEX idx_hashes_ref_count_zero ON hashes (id) WHERE ref_count = 0;

CREATE TABLE schema_backfill_state (
    name TEXT PRIMARY KEY,
    last_id UUID,
    completed BOOLEAN NOT NULL DEFAULT false,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
