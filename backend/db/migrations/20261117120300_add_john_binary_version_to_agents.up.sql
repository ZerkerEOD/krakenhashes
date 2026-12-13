-- John the Ripper as a second cracking engine: per-agent John binary pattern.
--
-- agents.binary_version (migration 000110) is the agent's HASHCAT version
-- pattern. John binaries are resolved separately, so an agent gets a second
-- pattern for John. It mirrors agents.binary_version exactly: nullable
-- VARCHAR(255) with DEFAULT 'default' (existing rows are filled with
-- 'default', i.e. "any John binary").

ALTER TABLE agents
    ADD COLUMN IF NOT EXISTS john_binary_version VARCHAR(255) DEFAULT 'default';

COMMENT ON COLUMN agents.john_binary_version IS
    'John the Ripper version pattern specifying compatible John binaries. Values: "default", "1.x", "1.9.x", "1.9.0", "1.9.0-suffix". agents.binary_version is the hashcat pattern.';
