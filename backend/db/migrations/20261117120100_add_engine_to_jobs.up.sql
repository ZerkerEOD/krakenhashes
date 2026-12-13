-- John the Ripper as a second cracking engine: per-job engine selection.
--
-- engine reuses the binary_type enum ('hashcat', 'john') created in migration
-- 000012; no new enum is created. Every existing preset and job defaults to
-- 'hashcat' with empty options, so hashcat behaviour is unchanged.
--
-- engine_options holds engine-specific settings (models.EngineOptions), e.g.
-- {"john_compute": "opencl", "john_incremental_mode": "ASCII"}. It is always
-- '{}' for hashcat.

ALTER TABLE preset_jobs
    ADD COLUMN IF NOT EXISTS engine binary_type NOT NULL DEFAULT 'hashcat';
ALTER TABLE preset_jobs
    ADD COLUMN IF NOT EXISTS engine_options JSONB NOT NULL DEFAULT '{}'::jsonb;

ALTER TABLE job_executions
    ADD COLUMN IF NOT EXISTS engine binary_type NOT NULL DEFAULT 'hashcat';
ALTER TABLE job_executions
    ADD COLUMN IF NOT EXISTS engine_options JSONB NOT NULL DEFAULT '{}'::jsonb;

COMMENT ON COLUMN preset_jobs.engine IS
    'Cracking engine for jobs created from this preset: hashcat (default) or john.';
COMMENT ON COLUMN preset_jobs.engine_options IS
    'Engine-specific options as JSON (john_compute: auto|cpu|opencl, john_incremental_mode). Empty object for hashcat.';
COMMENT ON COLUMN job_executions.engine IS
    'Cracking engine for this job: hashcat (default) or john. Copied from the preset for preset and workflow jobs.';
COMMENT ON COLUMN job_executions.engine_options IS
    'Engine-specific options as JSON (john_compute: auto|cpu|opencl, john_incremental_mode). Empty object for hashcat.';
