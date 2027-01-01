-- Reverse of 20270101120300_precheck_retention_index.up.sql.
-- Retention pruning falls back to seq-scan probes when the index is absent;
-- correctness never depends on the index.

DROP INDEX IF EXISTS idx_hashes_cracked_password;
