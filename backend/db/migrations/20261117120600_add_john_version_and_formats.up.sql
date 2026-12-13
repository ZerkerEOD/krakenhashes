-- John the Ripper as a second cracking engine: John build version/format
-- reporting (data pipeline only — nothing here gates scheduling).
--
-- Agents probe their own John build and report it:
--   * john_version — the John build's version string, e.g. "1.9.0-jumbo-1".
--     Nullable: an agent with no John binary (or an older agent that never
--     reports the field) leaves it NULL.
--   * john_formats — the format names the agent's John build supports, as a
--     JSONB array (mirrors agents.capabilities). NOT NULL DEFAULT '[]' so
--     existing rows and agents that never report formats read as "none known".
--
-- Hash types carry an optional minimum John version a format needs:
--   * john_min_version — nullable TEXT, ships NULL for every existing row
--     (NULL = no floor). Purely descriptive in this pass; no code consults it
--     for gating yet.

ALTER TABLE agents
    ADD COLUMN IF NOT EXISTS john_version TEXT NULL;
ALTER TABLE agents
    ADD COLUMN IF NOT EXISTS john_formats JSONB NOT NULL DEFAULT '[]'::jsonb;

COMMENT ON COLUMN agents.john_version IS
    'Version string of the John the Ripper build on this agent (e.g. "1.9.0-jumbo-1"), as probed and reported by the agent. NULL when the agent has no John binary or has never reported it.';
COMMENT ON COLUMN agents.john_formats IS
    'Format names the agent''s John build supports, as a JSONB array of lowercased strings (e.g. ["nt","raw-md5"]). Agent-reported. Empty/absent = none known.';

ALTER TABLE hash_types
    ADD COLUMN IF NOT EXISTS john_min_version TEXT NULL;

COMMENT ON COLUMN hash_types.john_min_version IS
    'Minimum John the Ripper build version a John format for this hash type needs (e.g. "1.9.0-jumbo-1"). NULL = no floor. Descriptive only; not consulted for scheduling in this pass.';
