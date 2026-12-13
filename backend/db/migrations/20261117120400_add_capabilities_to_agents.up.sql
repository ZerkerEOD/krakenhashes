-- John the Ripper as a second cracking engine: per-agent engine capability set.
--
-- agents.john_binary_version (migration 20261117120300) was backfilled to
-- 'default' on every row, so binary-version compatibility alone treats every
-- agent as John-capable. This column is the authoritative CAPABILITY gate: an
-- engine runs on an agent only if the agent has explicitly advertised it here.
--
-- A JSONB array of engine strings (e.g. '["hashcat"]', '["hashcat","john"]').
-- NOT NULL DEFAULT '[]' so existing rows and agents that never report
-- capabilities are hashcat-only (fail-closed): an empty set grants no
-- non-hashcat engine. Hashcat is never gated on this column; only non-hashcat
-- engines (John) consult it.

ALTER TABLE agents
    ADD COLUMN IF NOT EXISTS capabilities JSONB NOT NULL DEFAULT '[]'::jsonb;

COMMENT ON COLUMN agents.capabilities IS
    'Engine capabilities the agent has advertised, as a JSONB array of engine strings (e.g. ["hashcat","john"]). Authoritative capability gate: a non-hashcat engine runs on an agent only if listed here. Empty/absent = hashcat-only (fail-closed).';
