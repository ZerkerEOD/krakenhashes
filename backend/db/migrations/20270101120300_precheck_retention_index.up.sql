-- Precheck data-retention support (client data governance).
--
-- The precheck caches cracked PLAINTEXT in two global tables
-- (precheck_corpus.password, cracked_digests.password). On hashlist deletion
-- or retention-expiry purge, entries whose plaintext is no longer held by ANY
-- live cracked hash must be pruned (see hashlist_repository.Delete /
-- DeleteWithProgressStreaming - both prune inline - and precheck.Service.
-- PruneOrphans, the convergent backstop that also covers cascade paths such
-- as user deletion).
--
-- This index backs the prune's liveness probe ("does any surviving live
-- cracked hash still hold this password?") without scanning the 24M-hash
-- table:
--
--   DELETE ... WHERE NOT EXISTS (SELECT 1 FROM hashes h
--                                WHERE h.is_cracked = TRUE
--                                  AND h.password = c.password)
--
-- Predicate deliberately omits `password IS NOT NULL`: hashes.password is a
-- nullable column, and an equality test cannot imply NOT NULL to the planner,
-- so a NOT NULL index predicate would defeat partial-index matching. A NULL
-- password can never equal a probe value, so correctness is unaffected.
--
-- Blocking build (non-CONCURRENTLY), mirroring 20260924120000's rationale:
-- golang-migrate wraps each migration file in a transaction, which forbids
-- CREATE INDEX CONCURRENTLY. The app is effectively gated while migrations
-- run at startup, so a blocking build is the established, accepted pattern.

CREATE INDEX IF NOT EXISTS idx_hashes_cracked_password
    ON hashes (password)
    WHERE is_cracked = TRUE;
