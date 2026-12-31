-- Add system setting for the parallel hashlist-ingest worker count.
-- Parsed hashes are partitioned by value across these workers so each hash is owned
-- by exactly one worker, keeping dedup and reference counts exact (see
-- hashBatchDispatcher). The repository clamps the value to 1-16.
INSERT INTO system_settings (key, value, description, data_type)
VALUES (
    'hashlist_ingest_workers',
    '4',
    'Number of parallel workers that bulk-import a hashlist during upload. Hashes are partitioned by value across workers so deduplication and reference counts stay exact. Higher values speed up large uploads but use more database connections and memory; clamped to 1-16.',
    'integer'
)
ON CONFLICT (key) DO NOTHING;
