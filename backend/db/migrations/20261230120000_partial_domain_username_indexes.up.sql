-- Make the hashes.domain and hashes.username indexes PARTIAL (WHERE ... IS NOT NULL).
--
-- Most hashes have no domain/username (non-AD lists). The full btree stored a NULL
-- index entry per row that was maintained on every INSERT and DELETE for nothing.
-- Partial indexes skip those rows, which cuts per-row index maintenance on hashlist
-- upload AND delete, and shrinks the index on disk. Every query filters domain and
-- username by a concrete (non-null) value, so the planner still uses the partial
-- index; nothing searches "domain IS NULL" / "username IS NULL" through it.
--
-- Regular (non-CONCURRENTLY) DDL on purpose: this migration is multi-statement, which
-- the postgres simple-query protocol runs as one implicit transaction, and CREATE
-- INDEX CONCURRENTLY cannot run inside a transaction block (see 000096). The rebuild
-- therefore takes a brief ACCESS EXCLUSIVE lock on hashes during the startup migration
-- (one-time, like other index migrations). Operators with a very large AD-heavy table
-- who want a zero-lock rollout can run the CREATE INDEX CONCURRENTLY ... WHERE ...
-- equivalents by hand before upgrading.

DROP INDEX IF EXISTS idx_hashes_domain;
CREATE INDEX idx_hashes_domain ON hashes (domain) WHERE domain IS NOT NULL;

DROP INDEX IF EXISTS idx_hashes_username;
CREATE INDEX idx_hashes_username ON hashes (username) WHERE username IS NOT NULL;
