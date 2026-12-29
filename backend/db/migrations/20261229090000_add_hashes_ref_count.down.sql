-- Reverse of 20261229090000_add_hashes_ref_count.up.sql
-- WARNING: dropping ref_count removes the orphan-lookup acceleration; hashlist
-- deletion falls back to NOT EXISTS scans only if the accompanying code changes
-- are also reverted. Down migrations assume the full feature revert.

DROP TABLE IF EXISTS schema_backfill_state;
DROP INDEX IF EXISTS idx_hashes_ref_count_zero;
ALTER TABLE hashes DROP COLUMN IF EXISTS ref_count;
