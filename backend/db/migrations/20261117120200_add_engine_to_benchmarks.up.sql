-- John the Ripper as a second cracking engine: engine-aware benchmark keys.
--
-- A John speed and a hashcat speed for the same (agent, attack_mode,
-- hash_type) measure different programs and must never overwrite or satisfy
-- each other. Every benchmark bookkeeping table therefore gains the engine
-- half of the key:
--
--   engine  reuses the binary_type enum ('hashcat', 'john') from migration
--           000012; no new enum is created.
--   compute is the device class the speed was measured on: 'gpu' (hashcat,
--           and John OpenCL in a later phase) or 'cpu' (John CPU formats).
--
-- Every existing row is a hashcat GPU measurement, so the defaults
-- ('hashcat', 'gpu') describe them exactly and hashcat behaviour is unchanged:
-- with only hashcat rows, each rebuilt key below is equivalent to the old one.
--
-- job_tasks.compute records the compute a task was dispatched with, so the
-- progress-driven speed refresh can update the matching benchmark row. The
-- engine comes from the task's job (job_executions.engine).

-- ---------------------------------------------------------------------------
-- agent_benchmarks
-- ---------------------------------------------------------------------------
ALTER TABLE agent_benchmarks
    ADD COLUMN IF NOT EXISTS engine binary_type NOT NULL DEFAULT 'hashcat';
ALTER TABLE agent_benchmarks
    ADD COLUMN IF NOT EXISTS compute TEXT NOT NULL DEFAULT 'gpu';
ALTER TABLE agent_benchmarks
    DROP CONSTRAINT IF EXISTS agent_benchmarks_compute_check;
ALTER TABLE agent_benchmarks
    ADD CONSTRAINT agent_benchmarks_compute_check CHECK (compute IN ('gpu', 'cpu'));

-- Unique key (migration 000144): keep NULLS NOT DISTINCT so a NULL salt_count
-- (non-salted hash types) still collapses to one row per scope.
ALTER TABLE agent_benchmarks
    DROP CONSTRAINT IF EXISTS agent_benchmarks_agent_attack_hash_salt_key;
ALTER TABLE agent_benchmarks
    DROP CONSTRAINT IF EXISTS agent_benchmarks_scope_key;
ALTER TABLE agent_benchmarks
    ADD CONSTRAINT agent_benchmarks_scope_key
    UNIQUE NULLS NOT DISTINCT (agent_id, attack_mode, hash_type, engine, compute, salt_count);

-- Lookup index (migration 000020; 000109's 4-column version was a no-op
-- because of IF NOT EXISTS, so the live index is 3 columns).
DROP INDEX IF EXISTS idx_agent_benchmarks_lookup;
CREATE INDEX idx_agent_benchmarks_lookup
    ON agent_benchmarks(agent_id, attack_mode, hash_type, engine, compute);

COMMENT ON COLUMN agent_benchmarks.engine IS
    'Cracking engine that produced this speed (hashcat or john). Part of the cache key.';
COMMENT ON COLUMN agent_benchmarks.compute IS
    'Device class the speed was measured on: gpu or cpu. Part of the cache key.';

-- ---------------------------------------------------------------------------
-- benchmark_requests
-- ---------------------------------------------------------------------------
ALTER TABLE benchmark_requests
    ADD COLUMN IF NOT EXISTS engine binary_type NOT NULL DEFAULT 'hashcat';
ALTER TABLE benchmark_requests
    ADD COLUMN IF NOT EXISTS compute TEXT NOT NULL DEFAULT 'gpu';
ALTER TABLE benchmark_requests
    DROP CONSTRAINT IF EXISTS benchmark_requests_compute_check;
ALTER TABLE benchmark_requests
    ADD CONSTRAINT benchmark_requests_compute_check CHECK (compute IN ('gpu', 'cpu'));

-- Unique key (migration 000083, inline UNIQUE).
ALTER TABLE benchmark_requests
    DROP CONSTRAINT IF EXISTS benchmark_requests_agent_id_attack_mode_hash_type_key;
ALTER TABLE benchmark_requests
    DROP CONSTRAINT IF EXISTS benchmark_requests_scope_key;
ALTER TABLE benchmark_requests
    ADD CONSTRAINT benchmark_requests_scope_key
    UNIQUE (agent_id, attack_mode, hash_type, engine, compute);

COMMENT ON COLUMN benchmark_requests.engine IS
    'Engine of the requested benchmark, stored at dispatch. HandleBenchmarkResult files the result under this scope.';
COMMENT ON COLUMN benchmark_requests.compute IS
    'Compute (gpu or cpu) of the requested benchmark, stored at dispatch.';

-- ---------------------------------------------------------------------------
-- agent_benchmark_blocklist
-- ---------------------------------------------------------------------------
ALTER TABLE agent_benchmark_blocklist
    ADD COLUMN IF NOT EXISTS engine binary_type NOT NULL DEFAULT 'hashcat';
ALTER TABLE agent_benchmark_blocklist
    ADD COLUMN IF NOT EXISTS compute TEXT NOT NULL DEFAULT 'gpu';
ALTER TABLE agent_benchmark_blocklist
    DROP CONSTRAINT IF EXISTS agent_benchmark_blocklist_compute_check;
ALTER TABLE agent_benchmark_blocklist
    ADD CONSTRAINT agent_benchmark_blocklist_compute_check CHECK (compute IN ('gpu', 'cpu'));

-- Partial unique indexes (migration 000139). AddBlocklistEntry targets these
-- with ON CONFLICT, so its conflict target must list the same columns.
DROP INDEX IF EXISTS idx_bench_blocklist_active_job_scoped;
CREATE UNIQUE INDEX idx_bench_blocklist_active_job_scoped
    ON agent_benchmark_blocklist(agent_id, job_execution_id, attack_mode, hash_type, engine, compute)
    WHERE cleared_at IS NULL AND job_execution_id IS NOT NULL;

DROP INDEX IF EXISTS idx_bench_blocklist_active_global;
CREATE UNIQUE INDEX idx_bench_blocklist_active_global
    ON agent_benchmark_blocklist(agent_id, attack_mode, hash_type, engine, compute)
    WHERE cleared_at IS NULL AND job_execution_id IS NULL;

DROP INDEX IF EXISTS idx_bench_blocklist_lookup;
CREATE INDEX idx_bench_blocklist_lookup
    ON agent_benchmark_blocklist(agent_id, job_execution_id, attack_mode, hash_type, engine, compute, expires_at)
    WHERE cleared_at IS NULL;

-- ---------------------------------------------------------------------------
-- agent_benchmark_history
-- ---------------------------------------------------------------------------
ALTER TABLE agent_benchmark_history
    ADD COLUMN IF NOT EXISTS engine binary_type NOT NULL DEFAULT 'hashcat';
ALTER TABLE agent_benchmark_history
    ADD COLUMN IF NOT EXISTS compute TEXT NOT NULL DEFAULT 'gpu';
ALTER TABLE agent_benchmark_history
    DROP CONSTRAINT IF EXISTS agent_benchmark_history_compute_check;
ALTER TABLE agent_benchmark_history
    ADD CONSTRAINT agent_benchmark_history_compute_check CHECK (compute IN ('gpu', 'cpu'));

-- Cooldown lookup index (migration 000132).
DROP INDEX IF EXISTS idx_bench_hist_agent_lookup;
CREATE INDEX idx_bench_hist_agent_lookup
    ON agent_benchmark_history(agent_id, attack_mode, hash_type, engine, compute, recorded_at DESC);

-- ---------------------------------------------------------------------------
-- job_tasks
-- ---------------------------------------------------------------------------
ALTER TABLE job_tasks
    ADD COLUMN IF NOT EXISTS compute TEXT NOT NULL DEFAULT 'gpu';
ALTER TABLE job_tasks
    DROP CONSTRAINT IF EXISTS job_tasks_compute_check;
ALTER TABLE job_tasks
    ADD CONSTRAINT job_tasks_compute_check CHECK (compute IN ('gpu', 'cpu'));

COMMENT ON COLUMN job_tasks.compute IS
    'Compute (gpu or cpu) this task was dispatched with. With the job engine it selects the agent_benchmarks row the progress EWMA refreshes.';
