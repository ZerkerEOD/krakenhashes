-- Precheck performance hardening (F1/F4).
--
-- F1 - population staging: the corpus populator previously keyset-paginated
--      SELECT DISTINCT password FROM hashes on every chunk, forcing a re-scan
--      + sort of the whole cracked set per chunk (hours at 18M+ distinct
--      passwords). precheck_corpus materializes DISTINCT cracked passwords
--      ONCE (chunked, resumable bootstrap in Go) so population chunks are
--      index-only scans over this small PK. Refreshed incrementally by the
--      reconciler tick (GrowRecentCorpus), so it never needs a second full
--      rebuild under normal operation.
--
-- F4 - reconciler drive-by candidates: partial index over uncracked rows'
--      last_updated lets reconcileOnce pick up "changed since watermark"
--      candidates via an index range scan and probe cracked_digests by its
--      PK, instead of seq-scanning the entire lookup (and all uncracked
--      hashes) every 15 minutes.
--
-- Both are plain DDL/app tables; no existing table is altered, nothing on
-- origin/master is touched. Reversibility drops only what this creates.

CREATE TABLE precheck_corpus (
    password TEXT PRIMARY KEY
);

COMMENT ON TABLE precheck_corpus IS 'Materialized DISTINCT cracked passwords backing the precheck digest population; bootstrap-filled from hashes, refreshed incrementally by the reconciler tick';

CREATE INDEX IF NOT EXISTS idx_hashes_uncracked_last_updated
    ON hashes (last_updated, id) WHERE is_cracked = FALSE;
