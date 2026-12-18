-- Mark agents that enrolled in ephemeral mode (KH_EPHEMERAL=true), e.g. a
-- disposable Kubernetes burst pod. The stale-agent reaper deletes these when
-- their heartbeat lapses, so dead on-prem ephemeral rows do not accumulate.
--
-- This is distinct from cloud agents (cloud_instance_id): those are soft-retired
-- by the cloud reaper to preserve cost attribution. On-prem ephemeral agents
-- carry no cost ledger, so they are fully deleted. Stable agents (DaemonSet on
-- tagged nodes) do NOT set KH_EPHEMERAL even when they share a continuous
-- voucher, so they are never reaped.
ALTER TABLE agents
    ADD COLUMN IF NOT EXISTS ephemeral BOOLEAN NOT NULL DEFAULT false;

-- Supports the reaper's lookup: ephemeral agents whose heartbeat is stale.
CREATE INDEX IF NOT EXISTS idx_agents_ephemeral_heartbeat
    ON agents (last_heartbeat)
    WHERE ephemeral = true;
