DROP INDEX IF EXISTS idx_agents_ephemeral_heartbeat;
ALTER TABLE agents DROP COLUMN IF EXISTS ephemeral;
