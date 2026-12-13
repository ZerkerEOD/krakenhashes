-- Reverse 20261117120200_add_engine_to_benchmarks.
--
-- Rows measured under any scope other than ('hashcat', 'gpu') are deleted
-- first. Once the engine/compute columns are gone they would be
-- indistinguishable from hashcat GPU rows (a John CPU speed would size hashcat
-- chunks), and they could collide when the old, narrower unique keys are
-- restored. After the delete every remaining row has the same scope, so the
-- old keys hold exactly when the new ones did.
--
-- The binary_type enum belongs to migration 000012 and is left in place.

DELETE FROM agent_benchmarks          WHERE engine <> 'hashcat' OR compute <> 'gpu';
DELETE FROM benchmark_requests        WHERE engine <> 'hashcat' OR compute <> 'gpu';
DELETE FROM agent_benchmark_blocklist WHERE engine <> 'hashcat' OR compute <> 'gpu';
DELETE FROM agent_benchmark_history   WHERE engine <> 'hashcat' OR compute <> 'gpu';

-- ---------------------------------------------------------------------------
-- job_tasks (tasks are kept; only the column goes)
-- ---------------------------------------------------------------------------
ALTER TABLE job_tasks DROP CONSTRAINT IF EXISTS job_tasks_compute_check;
ALTER TABLE job_tasks DROP COLUMN IF EXISTS compute;

-- ---------------------------------------------------------------------------
-- agent_benchmark_history: restore migration 000132's lookup index
-- ---------------------------------------------------------------------------
DROP INDEX IF EXISTS idx_bench_hist_agent_lookup;
CREATE INDEX idx_bench_hist_agent_lookup
    ON agent_benchmark_history(agent_id, attack_mode, hash_type, recorded_at DESC);

ALTER TABLE agent_benchmark_history DROP CONSTRAINT IF EXISTS agent_benchmark_history_compute_check;
ALTER TABLE agent_benchmark_history DROP COLUMN IF EXISTS compute;
ALTER TABLE agent_benchmark_history DROP COLUMN IF EXISTS engine;

-- ---------------------------------------------------------------------------
-- agent_benchmark_blocklist: restore migration 000139's indexes
-- ---------------------------------------------------------------------------
DROP INDEX IF EXISTS idx_bench_blocklist_active_job_scoped;
CREATE UNIQUE INDEX idx_bench_blocklist_active_job_scoped
    ON agent_benchmark_blocklist(agent_id, job_execution_id, attack_mode, hash_type)
    WHERE cleared_at IS NULL AND job_execution_id IS NOT NULL;

DROP INDEX IF EXISTS idx_bench_blocklist_active_global;
CREATE UNIQUE INDEX idx_bench_blocklist_active_global
    ON agent_benchmark_blocklist(agent_id, attack_mode, hash_type)
    WHERE cleared_at IS NULL AND job_execution_id IS NULL;

DROP INDEX IF EXISTS idx_bench_blocklist_lookup;
CREATE INDEX idx_bench_blocklist_lookup
    ON agent_benchmark_blocklist(agent_id, job_execution_id, attack_mode, hash_type, expires_at)
    WHERE cleared_at IS NULL;

ALTER TABLE agent_benchmark_blocklist DROP CONSTRAINT IF EXISTS agent_benchmark_blocklist_compute_check;
ALTER TABLE agent_benchmark_blocklist DROP COLUMN IF EXISTS compute;
ALTER TABLE agent_benchmark_blocklist DROP COLUMN IF EXISTS engine;

-- ---------------------------------------------------------------------------
-- benchmark_requests: restore migration 000083's inline UNIQUE
-- ---------------------------------------------------------------------------
ALTER TABLE benchmark_requests DROP CONSTRAINT IF EXISTS benchmark_requests_scope_key;
ALTER TABLE benchmark_requests DROP CONSTRAINT IF EXISTS benchmark_requests_agent_id_attack_mode_hash_type_key;
ALTER TABLE benchmark_requests
    ADD CONSTRAINT benchmark_requests_agent_id_attack_mode_hash_type_key
    UNIQUE (agent_id, attack_mode, hash_type);

ALTER TABLE benchmark_requests DROP CONSTRAINT IF EXISTS benchmark_requests_compute_check;
ALTER TABLE benchmark_requests DROP COLUMN IF EXISTS compute;
ALTER TABLE benchmark_requests DROP COLUMN IF EXISTS engine;

-- ---------------------------------------------------------------------------
-- agent_benchmarks: restore migration 000144's key and 000020's lookup index
-- ---------------------------------------------------------------------------
ALTER TABLE agent_benchmarks DROP CONSTRAINT IF EXISTS agent_benchmarks_scope_key;
ALTER TABLE agent_benchmarks DROP CONSTRAINT IF EXISTS agent_benchmarks_agent_attack_hash_salt_key;
ALTER TABLE agent_benchmarks
    ADD CONSTRAINT agent_benchmarks_agent_attack_hash_salt_key
    UNIQUE NULLS NOT DISTINCT (agent_id, attack_mode, hash_type, salt_count);

DROP INDEX IF EXISTS idx_agent_benchmarks_lookup;
CREATE INDEX idx_agent_benchmarks_lookup
    ON agent_benchmarks(agent_id, attack_mode, hash_type);

ALTER TABLE agent_benchmarks DROP CONSTRAINT IF EXISTS agent_benchmarks_compute_check;
ALTER TABLE agent_benchmarks DROP COLUMN IF EXISTS compute;
ALTER TABLE agent_benchmarks DROP COLUMN IF EXISTS engine;
