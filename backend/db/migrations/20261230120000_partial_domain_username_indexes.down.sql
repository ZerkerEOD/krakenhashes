-- Revert the hashes.domain and hashes.username indexes to full (non-partial) btrees.

DROP INDEX IF EXISTS idx_hashes_domain;
CREATE INDEX idx_hashes_domain ON hashes (domain);

DROP INDEX IF EXISTS idx_hashes_username;
CREATE INDEX idx_hashes_username ON hashes (username);
