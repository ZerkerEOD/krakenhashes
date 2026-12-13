-- Reverse 20261117120100_add_engine_to_jobs.
-- The binary_type enum belongs to migration 000012 and is left in place.

ALTER TABLE job_executions DROP COLUMN IF EXISTS engine_options;
ALTER TABLE job_executions DROP COLUMN IF EXISTS engine;

ALTER TABLE preset_jobs DROP COLUMN IF EXISTS engine_options;
ALTER TABLE preset_jobs DROP COLUMN IF EXISTS engine;
