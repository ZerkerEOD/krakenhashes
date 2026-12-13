package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/google/uuid"
)

// JobExecutionRepository handles database operations for job executions
type JobExecutionRepository struct {
	db *db.DB
}

// NewJobExecutionRepository creates a new job execution repository
func NewJobExecutionRepository(db *db.DB) *JobExecutionRepository {
	return &JobExecutionRepository{db: db}
}

// Create creates a new job execution
func (r *JobExecutionRepository) Create(ctx context.Context, exec *models.JobExecution) error {
	query := `
		INSERT INTO job_executions (
			preset_job_id, hashlist_id, association_wordlist_id, status, priority, max_agents, attack_mode, created_by,
			name, wordlist_ids, rule_ids, mask, custom_charsets, custom_charset_files, hex_charset, binary_version, hash_type,
			chunk_size_seconds, status_updates_enabled, allow_high_priority_override, additional_args,
			increment_mode, increment_min, increment_max,
			base_keyspace, effective_keyspace, multiplication_factor, is_accurate_keyspace,
			cloud_burst_enabled, cloud_max_instances, cloud_allow_community_hosts,
			engine, engine_options
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32, $33)
		RETURNING id, created_at`

	err := r.db.QueryRowContext(ctx, query,
		exec.PresetJobID,
		exec.HashlistID,
		exec.AssociationWordlistID,
		exec.Status,
		exec.Priority,
		exec.MaxAgents,
		exec.AttackMode,
		exec.CreatedBy,
		exec.Name,
		exec.WordlistIDs,
		exec.RuleIDs,
		exec.Mask,
		exec.CustomCharsets,
		exec.CustomCharsetFiles,
		exec.HexCharset,
		exec.BinaryVersion,
		exec.HashType,
		exec.ChunkSizeSeconds,
		exec.StatusUpdatesEnabled,
		exec.AllowHighPriorityOverride,
		exec.AdditionalArgs,
		exec.IncrementMode,
		exec.IncrementMin,
		exec.IncrementMax,
		exec.BaseKeyspace,
		exec.EffectiveKeyspace,
		exec.MultiplicationFactor,
		exec.IsAccurateKeyspace,
		exec.CloudBurstEnabled,
		exec.CloudMaxInstances,
		exec.CloudAllowCommunityHosts,
		models.NormalizeEngine(exec.Engine),
		exec.EngineOptions,
	).Scan(&exec.ID, &exec.CreatedAt)

	if err != nil {
		return fmt.Errorf("failed to create job execution: %w", err)
	}

	return nil
}

// GetByID retrieves a job execution by ID
func (r *JobExecutionRepository) GetByID(ctx context.Context, id uuid.UUID) (*models.JobExecution, error) {
	query := `
		SELECT
			je.id, je.name, je.preset_job_id, je.hashlist_id, je.association_wordlist_id, je.status, je.priority, COALESCE(je.max_agents, 0) as max_agents,
			je.processed_keyspace, je.attack_mode, je.created_by,
			je.created_at, je.started_at, je.completed_at, je.cracking_completed_at, je.error_message, je.interrupted_by,
			je.consecutive_failures, je.accumulated_run_seconds, je.running_since,
			je.base_keyspace, je.effective_keyspace, je.multiplication_factor,
			je.overall_progress_percent, je.last_progress_update,
			je.dispatched_keyspace,
			je.completion_email_sent, je.completion_email_sent_at, je.completion_email_error,
			je.wordlist_ids, je.rule_ids, je.mask, je.custom_charsets, je.custom_charset_files, je.hex_charset, je.binary_version,
			je.chunk_size_seconds, je.status_updates_enabled, je.allow_high_priority_override,
			je.additional_args, je.hash_type, je.updated_at,
			je.is_accurate_keyspace,
			je.increment_mode, je.increment_min, je.increment_max,
			je.cloud_burst_enabled, je.cloud_max_instances, je.cloud_allow_community_hosts,
			je.engine, je.engine_options
		FROM job_executions je
		WHERE je.id = $1`

	var exec models.JobExecution
	err := r.db.QueryRowContext(ctx, query, id).Scan(
		&exec.ID, &exec.Name, &exec.PresetJobID, &exec.HashlistID, &exec.AssociationWordlistID, &exec.Status, &exec.Priority, &exec.MaxAgents,
		&exec.ProcessedKeyspace, &exec.AttackMode, &exec.CreatedBy,
		&exec.CreatedAt, &exec.StartedAt, &exec.CompletedAt, &exec.CrackingCompletedAt, &exec.ErrorMessage, &exec.InterruptedBy,
		&exec.ConsecutiveFailures, &exec.AccumulatedRunSeconds, &exec.RunningSince,
		&exec.BaseKeyspace, &exec.EffectiveKeyspace, &exec.MultiplicationFactor,
		&exec.OverallProgressPercent, &exec.LastProgressUpdate,
		&exec.DispatchedKeyspace,
		&exec.CompletionEmailSent, &exec.CompletionEmailSentAt, &exec.CompletionEmailError,
		&exec.WordlistIDs, &exec.RuleIDs, &exec.Mask, &exec.CustomCharsets, &exec.CustomCharsetFiles, &exec.HexCharset, &exec.BinaryVersion,
		&exec.ChunkSizeSeconds, &exec.StatusUpdatesEnabled, &exec.AllowHighPriorityOverride,
		&exec.AdditionalArgs, &exec.HashType, &exec.UpdatedAt,
		&exec.IsAccurateKeyspace,
		&exec.IncrementMode, &exec.IncrementMin, &exec.IncrementMax,
		&exec.CloudBurstEnabled, &exec.CloudMaxInstances, &exec.CloudAllowCommunityHosts,
		&exec.Engine, &exec.EngineOptions,
	)

	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get job execution: %w", err)
	}

	return &exec, nil
}

// GetPendingJobs retrieves pending jobs ordered by priority and creation time
func (r *JobExecutionRepository) GetPendingJobs(ctx context.Context) ([]models.JobExecution, error) {
	query := `
		SELECT
			je.id, je.preset_job_id, je.hashlist_id, je.status, je.priority,
			je.processed_keyspace, je.attack_mode, je.created_by,
			je.created_at, je.started_at, je.completed_at, je.error_message, je.interrupted_by,
			je.consecutive_failures,
			je.max_agents, je.updated_at,
			je.base_keyspace, je.effective_keyspace, je.multiplication_factor,
			je.is_accurate_keyspace,
			je.overall_progress_percent, je.last_progress_update,
			je.dispatched_keyspace,
			je.name, je.wordlist_ids, je.rule_ids, je.mask, je.custom_charsets, je.custom_charset_files,
			je.hex_charset, je.binary_version, je.chunk_size_seconds, je.status_updates_enabled,
			je.allow_high_priority_override, je.additional_args,
			je.hash_type,
			je.increment_mode, je.increment_min, je.increment_max,
			je.engine, je.engine_options
		FROM job_executions je
		WHERE je.status = 'pending'
		ORDER BY je.priority DESC, je.created_at ASC`

	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to get pending jobs: %w", err)
	}
	defer rows.Close()

	var executions []models.JobExecution
	for rows.Next() {
		var exec models.JobExecution
		err := rows.Scan(
			&exec.ID, &exec.PresetJobID, &exec.HashlistID, &exec.Status, &exec.Priority,
			&exec.ProcessedKeyspace, &exec.AttackMode, &exec.CreatedBy,
			&exec.CreatedAt, &exec.StartedAt, &exec.CompletedAt, &exec.ErrorMessage, &exec.InterruptedBy,
			&exec.ConsecutiveFailures,
			&exec.MaxAgents, &exec.UpdatedAt,
			&exec.BaseKeyspace, &exec.EffectiveKeyspace, &exec.MultiplicationFactor,
			&exec.IsAccurateKeyspace,
			&exec.OverallProgressPercent, &exec.LastProgressUpdate,
			&exec.DispatchedKeyspace,
			&exec.Name, &exec.WordlistIDs, &exec.RuleIDs, &exec.Mask, &exec.CustomCharsets, &exec.CustomCharsetFiles,
			&exec.HexCharset, &exec.BinaryVersion, &exec.ChunkSizeSeconds, &exec.StatusUpdatesEnabled,
			&exec.AllowHighPriorityOverride, &exec.AdditionalArgs,
			&exec.HashType,
			&exec.IncrementMode, &exec.IncrementMin, &exec.IncrementMax,
			&exec.Engine, &exec.EngineOptions,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job execution: %w", err)
		}
		executions = append(executions, exec)
	}

	return executions, nil
}

// GetRunningJobs retrieves all currently running jobs
func (r *JobExecutionRepository) GetRunningJobs(ctx context.Context) ([]models.JobExecution, error) {
	query := `
		SELECT
			je.id, je.preset_job_id, je.hashlist_id, je.status, je.priority,
			je.processed_keyspace, je.attack_mode,
			je.created_at, je.started_at, je.completed_at, je.error_message, je.interrupted_by,
			je.increment_mode, je.increment_min, je.increment_max
		FROM job_executions je
		WHERE je.status = 'running'`

	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to get running jobs: %w", err)
	}
	defer rows.Close()

	var executions []models.JobExecution
	for rows.Next() {
		var exec models.JobExecution
		err := rows.Scan(
			&exec.ID, &exec.PresetJobID, &exec.HashlistID, &exec.Status, &exec.Priority,
			&exec.ProcessedKeyspace, &exec.AttackMode,
			&exec.CreatedAt, &exec.StartedAt, &exec.CompletedAt, &exec.ErrorMessage, &exec.InterruptedBy,
			&exec.IncrementMode, &exec.IncrementMin, &exec.IncrementMax,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job execution: %w", err)
		}
		executions = append(executions, exec)
	}

	return executions, nil
}

// GetJobsByStatus retrieves all job executions with the specified status
func (r *JobExecutionRepository) GetJobsByStatus(ctx context.Context, status models.JobExecutionStatus) ([]models.JobExecution, error) {
	query := `
		SELECT
			id, hashlist_id, preset_job_id, priority,
			status, started_at, completed_at, created_at, updated_at,
			attack_mode, processed_keyspace
		FROM job_executions
		WHERE status = $1
		ORDER BY created_at DESC`

	rows, err := r.db.QueryContext(ctx, query, status)
	if err != nil {
		return nil, fmt.Errorf("failed to get jobs by status: %w", err)
	}
	defer rows.Close()

	var jobs []models.JobExecution
	for rows.Next() {
		var job models.JobExecution
		err := rows.Scan(
			&job.ID, &job.HashlistID, &job.PresetJobID, &job.Priority,
			&job.Status, &job.StartedAt, &job.CompletedAt, &job.CreatedAt, &job.UpdatedAt,
			&job.AttackMode, &job.ProcessedKeyspace,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job execution: %w", err)
		}
		jobs = append(jobs, job)
	}

	return jobs, nil
}

// UpdateStatus updates the status of a job execution.
//
// Terminal-state guard: once a job is in completed/failed/cancelled, this
// method REFUSES to flip it to a different status. The runaway-dispatch bug
// we hit on 2026-05-17 was caused by HandleHashlistFullyCracked correctly
// marking a job 'completed' at 13:13:52, then the per-tuple hard-cap blindly
// re-marking it 'failed' at 13:18:36 after empty-hashlist tasks accumulated
// failures. The fix: enforce that terminal is terminal at the repository
// layer so no caller can accidentally overwrite a closed job's status.
//
// For terminal targets (completed, failed, cancelled), sets completed_at.
// For non-terminal targets (pending, running, paused), clears completed_at
// (supports an explicit retry workflow where the caller resets the job).
// The non-terminal path is ALSO gated by the terminal guard — to retry a
// terminal job, the caller must use ResetToPendingForRetry, which is the
// one method allowed to make that transition.
//
// That method did not exist when the guard landed, and this comment used to
// claim "no current code retries from a terminal state via this method."
// Both RetryJob handlers did exactly that, and because a guard-refused
// update returns nil (see below), they reported success while the job stayed
// 'failed'. Retry was a no-op from 2026-05-22 until ResetToPendingForRetry
// was added. Do not route a retry through here again.
// SetCloudBurst overrides a job's cloud opt-in after creation.
//
// Used by the workflow path: a workflow-level opt-in applies to every step,
// overriding whatever the individual presets say. Applying it after creation
// rather than threading an override through CreateJobExecution's four call
// sites is safe because the job is still `pending` and the autoscaler only
// reads this flag when deciding to spend — a one-cycle delay can postpone a
// rental, never cause an unwanted one.
func (r *JobExecutionRepository) SetCloudBurst(ctx context.Context, id uuid.UUID, enabled bool, maxInstances *int) error {
	/*
	 * cloud_allow_community_hosts is DELIBERATELY NOT TOUCHED here.
	 *
	 * This is the workflow-level burst override, and "burst to paid capacity"
	 * and "consent to peer-operated hardware" are separate decisions. Setting
	 * the flag here would let a workflow toggle silently grant peer consent
	 * that nobody gave; clearing it would silently revoke consent a preset
	 * legitimately carries. Either way the value would stop reflecting anyone's
	 * choice. The job already carries the preset's own value, copied at
	 * creation, so leaving it alone is the only reading that stays true.
	 */
	_, err := r.db.ExecContext(ctx, `
		UPDATE job_executions
		SET cloud_burst_enabled = $2, cloud_max_instances = $3, updated_at = NOW()
		WHERE id = $1`, id, enabled, maxInstances)
	if err != nil {
		return fmt.Errorf("failed to set cloud burst on job execution: %w", err)
	}
	return nil
}

func (r *JobExecutionRepository) UpdateStatus(ctx context.Context, id uuid.UUID, status models.JobExecutionStatus) error {
	var query string
	var args []interface{}

	// For terminal states, set completed_at
	if status == models.JobExecutionStatusCompleted ||
		status == models.JobExecutionStatusFailed ||
		status == models.JobExecutionStatusCancelled {
		query = `UPDATE job_executions SET status = $1, completed_at = $2 WHERE id = $3
		         AND status NOT IN ('completed', 'failed', 'cancelled')`
		args = []interface{}{status, time.Now(), id}
	} else {
		// For non-terminal states (pending, running, paused), clear completed_at
		query = `UPDATE job_executions SET status = $1, completed_at = NULL WHERE id = $2
		         AND status NOT IN ('completed', 'failed', 'cancelled')`
		args = []interface{}{status, id}
	}

	result, err := r.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("failed to update job execution status: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		// Either: (a) the row doesn't exist, or (b) the job is already in
		// a terminal state and the guard refused the update. Distinguish
		// by a quick read. The two cases need different reactions: (a) is
		// a genuine "not found" (ErrNotFound), (b) is a no-op that the
		// caller should ignore.
		var currentStatus string
		err := r.db.QueryRowContext(ctx, `SELECT status FROM job_executions WHERE id = $1`, id).Scan(&currentStatus)
		if err != nil {
			// Row really doesn't exist, or some other read error — preserve
			// ErrNotFound semantics for the no-row case.
			return ErrNotFound
		}
		// Row exists; guard refused the write. Debug-log only — this is
		// expected when e.g. the hard-cap fires on a job that
		// HandleHashlistFullyCracked already marked completed.
		debug.Debug("UpdateStatus(%s -> %s) skipped: job already in terminal state %s",
			id, status, currentStatus)
		return nil
	}

	return nil
}

/*
ResetToPendingForRetry reopens a terminal job so the scheduler will pick it up
again. This is the single sanctioned exception to the terminal-state guard on
UpdateStatus, and it is deliberately the only one.

Only 'failed' and 'cancelled' are retryable. A 'completed' job is NOT: it
finished, and reopening it would re-dispatch keyspace that was legitimately
exhausted. A job in a live status has nothing to retry. Both cases return
ErrJobNotRetryable so the handler can answer 400 rather than a misleading 200.

The three writes are one statement on purpose. The old handler flow did them
as separate calls — UpdateStatus, then ClearError — which meant a failure
between them left the job reopened but still showing its old error, or (as
actually happened) the error cleared while the status stayed 'failed'. Either
half-state is worse than failing cleanly.

completed_at must be cleared alongside the status. GetJobsNeedingUpdate keys
its terminal grace window off completed_at, and a reopened job that kept a
stale timestamp would be skipped by progress recalculation.

What this does NOT do, deliberately:

  - It does not touch job_keyspace_intervals. Coverage is computed from those
    rows with `status <> 'failed'`, so intervals that failed are already gaps
    the dispatcher will re-issue, and intervals that completed represent work
    that really was done. A retry resumes; it does not redo.
  - It does not clear the benchmark blocklist or failure counters. That is
    ClearBlocklistForJob's job and the handler calls it separately, because
    it needs the acting user for the cleared_by audit column.
*/
func (r *JobExecutionRepository) ResetToPendingForRetry(ctx context.Context, id uuid.UUID) error {
	const query = `
		UPDATE job_executions
		SET status = 'pending', completed_at = NULL, error_message = NULL
		WHERE id = $1 AND status IN ('failed', 'cancelled')`

	result, err := r.db.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("failed to reset job execution for retry: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		// No row matched: either the job is gone, or it is in a status this
		// method refuses to reopen. Distinguish by reading it back — unlike
		// UpdateStatus, neither case may return nil here. A silent success is
		// exactly the failure mode this method exists to fix.
		var currentStatus string
		if err := r.db.QueryRowContext(ctx,
			`SELECT status FROM job_executions WHERE id = $1`, id).Scan(&currentStatus); err != nil {
			return ErrNotFound
		}
		return fmt.Errorf("%w: job %s is %s", ErrJobNotRetryable, id, currentStatus)
	}

	debug.Info("Reset job %s to pending for retry", id)
	return nil
}

// UpdateErrorMessage updates the error message for a job execution
func (r *JobExecutionRepository) UpdateErrorMessage(ctx context.Context, id uuid.UUID, errorMessage string) error {
	query := `UPDATE job_executions SET error_message = $1 WHERE id = $2`
	result, err := r.db.ExecContext(ctx, query, errorMessage, id)
	if err != nil {
		return fmt.Errorf("failed to update job execution error message: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// UpdateProgressPercent updates the overall progress percentage for a job execution
func (r *JobExecutionRepository) UpdateProgressPercent(ctx context.Context, id uuid.UUID, progressPercent float64) error {
	now := time.Now()
	query := `UPDATE job_executions SET overall_progress_percent = $1, last_progress_update = $2 WHERE id = $3`
	result, err := r.db.ExecContext(ctx, query, progressPercent, now, id)
	if err != nil {
		return fmt.Errorf("failed to update job execution progress percent: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// UpdateCrackedCount updates the cracked_hashes count for a job execution
// DEPRECATED: This method is deprecated as cracked counts are now tracked at the hashlist level
func (r *JobExecutionRepository) UpdateCrackedCount(ctx context.Context, id uuid.UUID, crackedCount int) error {
	// This method is deprecated and should not be used
	// The job_executions table does not have a cracked_hashes column
	// Cracked counts are tracked on the hashlists table
	return fmt.Errorf("UpdateCrackedCount is deprecated - cracked counts are tracked on hashlists table")
}

// StartExecution marks a job execution as started
func (r *JobExecutionRepository) StartExecution(ctx context.Context, id uuid.UUID) error {
	now := time.Now()
	query := `UPDATE job_executions SET status = $1, started_at = $2 WHERE id = $3 AND status = 'pending'`
	result, err := r.db.ExecContext(ctx, query, models.JobExecutionStatusRunning, now, id)
	if err != nil {
		return fmt.Errorf("failed to start job execution: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// CompleteExecution marks a job execution as completed
func (r *JobExecutionRepository) CompleteExecution(ctx context.Context, id uuid.UUID) error {
	now := time.Now()
	// Use COALESCE to preserve cracking_completed_at if already set, otherwise set it to completed_at
	query := `UPDATE job_executions SET status = $1, completed_at = $2, cracking_completed_at = COALESCE(cracking_completed_at, $2) WHERE id = $3`
	result, err := r.db.ExecContext(ctx, query, models.JobExecutionStatusCompleted, now, id)
	if err != nil {
		return fmt.Errorf("failed to complete job execution: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// FailExecution marks a job execution as failed with an error message
func (r *JobExecutionRepository) FailExecution(ctx context.Context, id uuid.UUID, errorMessage string) error {
	now := time.Now()
	query := `UPDATE job_executions SET status = $1, completed_at = $2, error_message = $3 WHERE id = $4`
	result, err := r.db.ExecContext(ctx, query, models.JobExecutionStatusFailed, now, errorMessage, id)
	if err != nil {
		return fmt.Errorf("failed to fail job execution: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// FailJobsByHashlistID marks every non-terminal job execution on a hashlist as
// failed with the given reason and returns the number of jobs affected. Used by
// the HASHLIST_FATAL cascade: when hashcat rejects a hashlist for its hash type,
// every job on it would fail identically, so we fail them together. Terminal
// jobs (completed/failed/cancelled) are left untouched. Recovery is to change
// the hashlist's hash type, which re-queues these failed jobs.
func (r *JobExecutionRepository) FailJobsByHashlistID(ctx context.Context, hashlistID int64, errorMessage string) (int64, error) {
	now := time.Now()
	query := `
		UPDATE job_executions
		SET status = $1, completed_at = $2, error_message = $3
		WHERE hashlist_id = $4
		  AND status NOT IN ('completed', 'failed', 'cancelled')`
	result, err := r.db.ExecContext(ctx, query, models.JobExecutionStatusFailed, now, errorMessage, hashlistID)
	if err != nil {
		return 0, fmt.Errorf("failed to fail jobs by hashlist %d: %w", hashlistID, err)
	}
	n, _ := result.RowsAffected()
	return n, nil
}

// RequeueFailedJobsByHashlist resets every FAILED job on a hashlist back to
// pending under a new hash type and returns their IDs. Used by the hash-type
// recovery flow after a HASHLIST_FATAL cascade: the operator picks the correct
// type, and the previously-failed jobs resume. Keyspace columns
// (base/effective/dispatched/total) are intentionally left untouched —
// --skip/--limit and --total-candidates are hash-type-independent for the same
// wordlist/mask, so the jobs resume from where they were. Failed tasks/intervals
// are left 'failed' for audit; their ranges already reopen as gaps for redispatch.
func (r *JobExecutionRepository) RequeueFailedJobsByHashlist(ctx context.Context, hashlistID int64, newHashType int) ([]uuid.UUID, error) {
	query := `
		UPDATE job_executions
		SET status = $1,
		    hash_type = $2,
		    error_message = NULL,
		    completed_at = NULL,
		    interrupted_by = NULL
		WHERE hashlist_id = $3
		  AND status = 'failed'
		RETURNING id`
	rows, err := r.db.QueryContext(ctx, query, models.JobExecutionStatusPending, newHashType, hashlistID)
	if err != nil {
		return nil, fmt.Errorf("failed to requeue failed jobs for hashlist %d: %w", hashlistID, err)
	}
	defer rows.Close()

	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan requeued job id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// InterruptExecution marks a job as interrupted by another job
func (r *JobExecutionRepository) InterruptExecution(ctx context.Context, id uuid.UUID, interruptingJobID uuid.UUID) error {
	query := `UPDATE job_executions SET status = $1, interrupted_by = $2 WHERE id = $3 AND status = 'running'`
	result, err := r.db.ExecContext(ctx, query, models.JobExecutionStatusPending, interruptingJobID, id)
	if err != nil {
		return fmt.Errorf("failed to interrupt job execution: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// GetPendingJobsWithHighPriorityOverride retrieves pending jobs that have the high priority override flag set
// Returns jobs ordered by priority DESC (highest first)
func (r *JobExecutionRepository) GetPendingJobsWithHighPriorityOverride(ctx context.Context) ([]models.JobExecution, error) {
	query := `
		SELECT
			id, preset_job_id, hashlist_id, status, priority,
			processed_keyspace, attack_mode, created_by,
			created_at, started_at, completed_at, error_message, interrupted_by,
			consecutive_failures,
			max_agents, updated_at,
			base_keyspace, effective_keyspace, multiplication_factor,
			is_accurate_keyspace,
			overall_progress_percent, last_progress_update,
			dispatched_keyspace,
			name, wordlist_ids, rule_ids, mask, custom_charsets, custom_charset_files,
			hex_charset, binary_version, chunk_size_seconds, status_updates_enabled,
			allow_high_priority_override, additional_args,
			hash_type,
			engine, engine_options
		FROM job_executions
		WHERE status = 'pending'
			AND allow_high_priority_override = true
		ORDER BY priority DESC, created_at ASC`

	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to get pending jobs with high priority override: %w", err)
	}
	defer rows.Close()

	var executions []models.JobExecution
	for rows.Next() {
		var exec models.JobExecution
		err := rows.Scan(
			&exec.ID, &exec.PresetJobID, &exec.HashlistID, &exec.Status, &exec.Priority,
			&exec.ProcessedKeyspace, &exec.AttackMode, &exec.CreatedBy,
			&exec.CreatedAt, &exec.StartedAt, &exec.CompletedAt, &exec.ErrorMessage, &exec.InterruptedBy,
			&exec.ConsecutiveFailures,
			&exec.MaxAgents, &exec.UpdatedAt,
			&exec.BaseKeyspace, &exec.EffectiveKeyspace, &exec.MultiplicationFactor,
			&exec.IsAccurateKeyspace,
			&exec.OverallProgressPercent, &exec.LastProgressUpdate,
			&exec.DispatchedKeyspace,
			&exec.Name, &exec.WordlistIDs, &exec.RuleIDs, &exec.Mask, &exec.CustomCharsets, &exec.CustomCharsetFiles,
			&exec.HexCharset, &exec.BinaryVersion, &exec.ChunkSizeSeconds, &exec.StatusUpdatesEnabled,
			&exec.AllowHighPriorityOverride, &exec.AdditionalArgs,
			&exec.HashType,
			&exec.Engine, &exec.EngineOptions,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job execution: %w", err)
		}
		executions = append(executions, exec)
	}

	return executions, nil
}

// GetInterruptibleJobs retrieves running jobs that can be interrupted
// Returns jobs with priority lower than the given priority, ordered by priority ASC (lowest first)
func (r *JobExecutionRepository) GetInterruptibleJobs(ctx context.Context, priority int) ([]models.JobExecution, error) {
	// Now we look for ANY running job with lower priority, not checking allow_high_priority_override
	// The check for override permission is done by the caller
	// Order by priority ASC to get the lowest priority job first
	query := `
		SELECT
			je.id, je.preset_job_id, je.hashlist_id, je.status, je.priority,
			je.processed_keyspace, je.attack_mode,
			je.created_at, je.started_at, je.completed_at, je.error_message, je.interrupted_by,
			je.allow_high_priority_override
		FROM job_executions je
		WHERE je.status = 'running'
		AND je.priority < $1
		ORDER BY je.priority ASC
		LIMIT 1`

	rows, err := r.db.QueryContext(ctx, query, priority)
	if err != nil {
		return nil, fmt.Errorf("failed to get interruptible jobs: %w", err)
	}
	defer rows.Close()

	var executions []models.JobExecution
	for rows.Next() {
		var exec models.JobExecution
		err := rows.Scan(
			&exec.ID, &exec.PresetJobID, &exec.HashlistID, &exec.Status, &exec.Priority,
			&exec.ProcessedKeyspace, &exec.AttackMode,
			&exec.CreatedAt, &exec.StartedAt, &exec.CompletedAt, &exec.ErrorMessage, &exec.InterruptedBy,
			&exec.AllowHighPriorityOverride,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job execution: %w", err)
		}
		executions = append(executions, exec)
	}

	return executions, nil
}

// UpdateEmailStatus updates the email notification status for a job execution
func (r *JobExecutionRepository) UpdateEmailStatus(ctx context.Context, id uuid.UUID, sent bool, sentAt *time.Time, errorMsg *string) error {
	query := `UPDATE job_executions 
		SET completion_email_sent = $2,
			completion_email_sent_at = $3,
			completion_email_error = $4,
			updated_at = NOW()
		WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, id, sent, sentAt, errorMsg)
	if err != nil {
		return fmt.Errorf("failed to update email status: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rows == 0 {
		return fmt.Errorf("job execution not found: %s", id)
	}

	return nil
}

// ClearError was removed: its only callers were the two RetryJob handlers,
// which cleared the error in a second write after UpdateStatus. That pair could
// half-apply — and did, since the status half was silently refused while this
// half succeeded, leaving jobs showing no error but still 'failed'.
// ResetToPendingForRetry now clears error_message in the same statement that
// reopens the job. Reintroduce a standalone clear only with a reason that is not
// "part of a retry".

// UpdateKeyspaceInfo updates the enhanced keyspace information for a job execution
func (r *JobExecutionRepository) UpdateKeyspaceInfo(ctx context.Context, job *models.JobExecution) error {
	query := `
		UPDATE job_executions
		SET base_keyspace = $1,
		    effective_keyspace = $2,
		    multiplication_factor = $3,
		    is_accurate_keyspace = $4,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $5`

	result, err := r.db.ExecContext(ctx, query,
		job.BaseKeyspace,
		job.EffectiveKeyspace,
		job.MultiplicationFactor,
		job.IsAccurateKeyspace,
		job.ID,
	)
	if err != nil {
		return fmt.Errorf("failed to update job execution keyspace info: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// SetBaseKeyspaceEstimated flags a job whose base_keyspace came from stored word
// counts because the hashcat --keyspace pre-flight timed out.
//
// Deliberately a targeted UPDATE rather than a column on the INSERT: the flag is
// only ever written and then read back in SQL by the dispatcher's overrun guard,
// so keeping it out of the wide INSERT/SELECT lists avoids any risk of shifting
// an existing scan.
//
// Not to be confused with is_accurate_keyspace — see the keyspaceResult doc
// comment in services/job_execution_service.go for why they are different.
func (r *JobExecutionRepository) SetBaseKeyspaceEstimated(ctx context.Context, id uuid.UUID, estimated bool) error {
	query := `UPDATE job_executions SET base_keyspace_estimated = $1, updated_at = CURRENT_TIMESTAMP WHERE id = $2`
	if _, err := r.db.ExecContext(ctx, query, estimated, id); err != nil {
		return fmt.Errorf("failed to update job base_keyspace_estimated: %w", err)
	}
	return nil
}

// SetIsAccurateKeyspace updates only the is_accurate_keyspace flag for a job execution
func (r *JobExecutionRepository) SetIsAccurateKeyspace(ctx context.Context, id uuid.UUID, isAccurate bool) error {
	query := `UPDATE job_executions SET is_accurate_keyspace = $1, updated_at = CURRENT_TIMESTAMP WHERE id = $2`
	result, err := r.db.ExecContext(ctx, query, isAccurate, id)
	if err != nil {
		return fmt.Errorf("failed to update job is_accurate_keyspace: %w", err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateConsecutiveFailures updates the consecutive failures count for a job execution
func (r *JobExecutionRepository) UpdateConsecutiveFailures(ctx context.Context, id uuid.UUID, count int) error {
	query := `UPDATE job_executions SET consecutive_failures = $1 WHERE id = $2`
	result, err := r.db.ExecContext(ctx, query, count, id)
	if err != nil {
		return fmt.Errorf("failed to update job execution consecutive failures: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// UpdateDispatchedKeyspace updates the dispatched keyspace for a job execution
func (r *JobExecutionRepository) UpdateDispatchedKeyspace(ctx context.Context, id uuid.UUID, dispatchedKeyspace models.BigInt) error {
	query := `
		UPDATE job_executions 
		SET dispatched_keyspace = $1,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $2`

	result, err := r.db.ExecContext(ctx, query, dispatchedKeyspace, id)
	if err != nil {
		return fmt.Errorf("failed to update job execution dispatched keyspace: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// GetJobsWithPendingWork returns jobs that have work available
// Priority-based scheduling: max_agents filtering is now handled in the allocation algorithm
func (r *JobExecutionRepository) GetJobsWithPendingWork(ctx context.Context) ([]models.JobExecutionWithWork, error) {
	query := `
		WITH job_stats AS (
			SELECT
				je.id,
				COUNT(DISTINCT CASE WHEN jt.status IN ('running', 'assigned') THEN jt.agent_id END) as active_agents,
				COUNT(CASE WHEN jt.status IN ('pending') THEN 1 END) as pending_tasks,
				COUNT(CASE WHEN jt.status = 'failed' AND jt.retry_count < 3 THEN 1 END) as retryable_tasks
			FROM job_executions je
			LEFT JOIN job_tasks jt ON je.id = jt.job_execution_id
			WHERE je.status IN ('pending', 'running')
			GROUP BY je.id
		)
		SELECT
			je.id, je.preset_job_id, je.hashlist_id, je.association_wordlist_id, je.status, je.priority,
			je.processed_keyspace, je.attack_mode, je.created_by,
			je.created_at, je.started_at, je.completed_at, je.error_message, je.interrupted_by,
			je.consecutive_failures,
			COALESCE(je.max_agents, 999) as max_agents, je.updated_at,
			je.base_keyspace, je.effective_keyspace, je.multiplication_factor,
			je.is_accurate_keyspace,
			je.overall_progress_percent, je.last_progress_update,
			je.dispatched_keyspace,
			je.name, je.wordlist_ids, je.rule_ids, je.mask, je.custom_charsets, je.custom_charset_files,
			je.hex_charset, je.binary_version, je.chunk_size_seconds, je.status_updates_enabled,
			je.allow_high_priority_override, je.additional_args,
			je.hash_type,
			je.increment_mode, je.increment_min, je.increment_max,
			je.engine, je.engine_options,
			COALESCE(js.active_agents, 0) as active_agents,
			COALESCE(js.pending_tasks, 0) + COALESCE(js.retryable_tasks, 0) as pending_work
		FROM job_executions je
		LEFT JOIN job_stats js ON je.id = js.id
		WHERE je.status IN ('pending', 'running')
			AND (
				-- Job has no tasks yet (new job)
				(NOT EXISTS (SELECT 1 FROM job_tasks WHERE job_execution_id = je.id))
				OR
				-- Job has pending work
				(COALESCE(js.pending_tasks, 0) + COALESCE(js.retryable_tasks, 0) > 0)
				OR
				-- Increment mode job with layers that have pending work
				(je.increment_mode IS NOT NULL AND je.increment_mode != 'off'
				 AND EXISTS (
					SELECT 1 FROM job_increment_layers jil
					WHERE jil.job_execution_id = je.id
					  AND jil.status IN ('pending', 'running', 'paused')
					  AND (jil.effective_keyspace IS NULL
					       OR jil.dispatched_keyspace < jil.effective_keyspace)
				 ))
				OR
				-- Regular keyspace chunking job with more keyspace to dispatch
				((je.increment_mode IS NULL OR je.increment_mode = 'off')
				 AND je.effective_keyspace IS NOT NULL
				 AND je.dispatched_keyspace < je.effective_keyspace)
			)
		ORDER BY je.priority DESC, je.created_at ASC`

	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to get jobs with pending work: %w", err)
	}
	defer rows.Close()

	var executions []models.JobExecutionWithWork
	for rows.Next() {
		var exec models.JobExecutionWithWork
		err := rows.Scan(
			&exec.ID, &exec.PresetJobID, &exec.HashlistID, &exec.AssociationWordlistID, &exec.Status, &exec.Priority,
			&exec.ProcessedKeyspace, &exec.AttackMode, &exec.CreatedBy,
			&exec.CreatedAt, &exec.StartedAt, &exec.CompletedAt, &exec.ErrorMessage, &exec.InterruptedBy,
			&exec.ConsecutiveFailures,
			&exec.MaxAgents, &exec.UpdatedAt,
			&exec.BaseKeyspace, &exec.EffectiveKeyspace, &exec.MultiplicationFactor,
			&exec.IsAccurateKeyspace,
			&exec.OverallProgressPercent, &exec.LastProgressUpdate,
			&exec.DispatchedKeyspace,
			&exec.Name, &exec.WordlistIDs, &exec.RuleIDs, &exec.Mask, &exec.CustomCharsets, &exec.CustomCharsetFiles,
			&exec.HexCharset, &exec.BinaryVersion, &exec.ChunkSizeSeconds, &exec.StatusUpdatesEnabled,
			&exec.AllowHighPriorityOverride, &exec.AdditionalArgs,
			&exec.HashType,
			&exec.IncrementMode, &exec.IncrementMin, &exec.IncrementMax,
			&exec.Engine, &exec.EngineOptions,
			&exec.ActiveAgents, &exec.PendingWork,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job execution with work: %w", err)
		}
		executions = append(executions, exec)
	}

	return executions, nil
}

// GetNonCompletedJobsByHashlistID retrieves all non-completed job executions for a specific hashlist
func (r *JobExecutionRepository) GetNonCompletedJobsByHashlistID(ctx context.Context, hashlistID int64) ([]models.JobExecution, error) {
	query := `
		SELECT
			id, name, preset_job_id, hashlist_id, status, priority, max_agents, attack_mode,
			hash_type, effective_keyspace, base_keyspace, processed_keyspace,
			dispatched_keyspace, multiplication_factor, overall_progress_percent,
			chunk_size_seconds, allow_high_priority_override, wordlist_ids, rule_ids, mask, custom_charsets, custom_charset_files,
			hex_charset, additional_args, binary_version, started_at, completed_at, error_message, created_by,
			created_at, updated_at, increment_mode, increment_min, increment_max,
			engine, engine_options
		FROM job_executions
		WHERE hashlist_id = $1 AND status != 'completed'
		ORDER BY priority DESC, created_at ASC
	`

	rows, err := r.db.Query(query, hashlistID)
	if err != nil {
		return nil, fmt.Errorf("failed to query non-completed jobs by hashlist: %w", err)
	}
	defer rows.Close()

	var executions []models.JobExecution
	for rows.Next() {
		var exec models.JobExecution
		err := rows.Scan(
			&exec.ID, &exec.Name, &exec.PresetJobID, &exec.HashlistID, &exec.Status, &exec.Priority, &exec.MaxAgents,
			&exec.AttackMode, &exec.HashType, &exec.EffectiveKeyspace, &exec.BaseKeyspace,
			&exec.ProcessedKeyspace, &exec.DispatchedKeyspace, &exec.MultiplicationFactor,
			&exec.OverallProgressPercent, &exec.ChunkSizeSeconds, &exec.AllowHighPriorityOverride,
			&exec.WordlistIDs, &exec.RuleIDs, &exec.Mask, &exec.CustomCharsets, &exec.CustomCharsetFiles, &exec.HexCharset, &exec.AdditionalArgs, &exec.BinaryVersion,
			&exec.StartedAt, &exec.CompletedAt, &exec.ErrorMessage, &exec.CreatedBy,
			&exec.CreatedAt, &exec.UpdatedAt, &exec.IncrementMode, &exec.IncrementMin, &exec.IncrementMax,
			&exec.Engine, &exec.EngineOptions,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job execution: %w", err)
		}
		executions = append(executions, exec)
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating job executions: %w", err)
	}

	return executions, nil
}

// SetJobProcessing marks a job execution as processing (waiting for crack batch processing)
// Also sets cracking_completed_at to mark when all hashcat work finished
func (r *JobExecutionRepository) SetJobProcessing(ctx context.Context, id uuid.UUID) error {
	query := `
		UPDATE job_executions
		SET status = $2,
		    cracking_completed_at = CURRENT_TIMESTAMP,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, id, models.JobExecutionStatusProcessing)
	if err != nil {
		return fmt.Errorf("failed to set job processing: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// SetCrackingCompleted sets the cracking_completed_at timestamp for a job execution
// This marks when all hashcat work finished (job enters processing state)
func (r *JobExecutionRepository) SetCrackingCompleted(ctx context.Context, id uuid.UUID) error {
	query := `
		UPDATE job_executions
		SET cracking_completed_at = CURRENT_TIMESTAMP,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("failed to set cracking completed: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// GetPotentiallyStuckJobs finds jobs that may be stuck: in pending/running status with no active tasks
// and haven't been updated in minMinutes. These are candidates for structural completion checks.
func (r *JobExecutionRepository) GetPotentiallyStuckJobs(ctx context.Context, minMinutes int) ([]models.JobExecution, error) {
	query := fmt.Sprintf(`
		SELECT
			je.id, je.name, je.preset_job_id, je.hashlist_id, je.status, je.priority, COALESCE(je.max_agents, 0) as max_agents,
			je.processed_keyspace, je.attack_mode, je.created_by,
			je.created_at, je.started_at, je.completed_at, je.error_message, je.interrupted_by,
			je.consecutive_failures,
			je.base_keyspace, je.effective_keyspace, je.multiplication_factor,
			je.overall_progress_percent, je.last_progress_update,
			je.dispatched_keyspace,
			je.completion_email_sent, je.completion_email_sent_at, je.completion_email_error,
			je.wordlist_ids, je.rule_ids, je.mask, je.custom_charsets, je.custom_charset_files, je.hex_charset, je.binary_version,
			je.chunk_size_seconds, je.status_updates_enabled, je.allow_high_priority_override,
			je.additional_args, je.hash_type, je.updated_at,
			je.is_accurate_keyspace,
			je.increment_mode, je.increment_min, je.increment_max,
			je.engine, je.engine_options
		FROM job_executions je
		WHERE je.status IN ('pending', 'running')
		  AND je.updated_at < NOW() - INTERVAL '%d minutes'
		  AND NOT EXISTS (
			  SELECT 1 FROM job_tasks jt
			  WHERE jt.job_execution_id = je.id
			    AND jt.status NOT IN ('completed', 'cancelled', 'failed')
		  )
		ORDER BY je.created_at`, minMinutes)

	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to get potentially stuck jobs: %w", err)
	}
	defer rows.Close()

	var executions []models.JobExecution
	for rows.Next() {
		var exec models.JobExecution
		err := rows.Scan(
			&exec.ID, &exec.Name, &exec.PresetJobID, &exec.HashlistID, &exec.Status, &exec.Priority, &exec.MaxAgents,
			&exec.ProcessedKeyspace, &exec.AttackMode, &exec.CreatedBy,
			&exec.CreatedAt, &exec.StartedAt, &exec.CompletedAt, &exec.ErrorMessage, &exec.InterruptedBy,
			&exec.ConsecutiveFailures,
			&exec.BaseKeyspace, &exec.EffectiveKeyspace, &exec.MultiplicationFactor,
			&exec.OverallProgressPercent, &exec.LastProgressUpdate,
			&exec.DispatchedKeyspace,
			&exec.CompletionEmailSent, &exec.CompletionEmailSentAt, &exec.CompletionEmailError,
			&exec.WordlistIDs, &exec.RuleIDs, &exec.Mask, &exec.CustomCharsets, &exec.CustomCharsetFiles, &exec.HexCharset, &exec.BinaryVersion,
			&exec.ChunkSizeSeconds, &exec.StatusUpdatesEnabled, &exec.AllowHighPriorityOverride,
			&exec.AdditionalArgs, &exec.HashType, &exec.UpdatedAt,
			&exec.IsAccurateKeyspace,
			&exec.IncrementMode, &exec.IncrementMin, &exec.IncrementMax,
			&exec.Engine, &exec.EngineOptions,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan potentially stuck job: %w", err)
		}
		executions = append(executions, exec)
	}

	return executions, nil
}

// UpdateIncrementSettings updates the increment_min and increment_max fields for a job execution
// This is used to persist resolved default values when the user didn't specify them
func (r *JobExecutionRepository) UpdateIncrementSettings(ctx context.Context, id uuid.UUID, incrementMin int, incrementMax int) error {
	query := `
		UPDATE job_executions
		SET increment_min = $2,
		    increment_max = $3,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, id, incrementMin, incrementMax)
	if err != nil {
		return fmt.Errorf("failed to update increment settings: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// JobListFilters contains filters for job listing
type JobListFilters struct {
	Status     string
	HashlistID *int64
	Limit      int
	Offset     int
}

// ListJobsWithTeamFilter returns jobs filtered by team access
// Access is determined by: job → hashlist → client → client_teams
func (r *JobExecutionRepository) ListJobsWithTeamFilter(ctx context.Context, teamIDs []uuid.UUID, userID uuid.UUID, teamsEnabled bool, filters *JobListFilters) ([]models.JobExecution, int64, error) {
	if !teamsEnabled || len(teamIDs) == 0 {
		// Teams not enabled - return empty for now (would need to implement ListWithFilters first)
		return []models.JobExecution{}, 0, nil
	}

	var args []interface{}
	argIndex := 1

	// Build team placeholders
	teamPlaceholders := make([]string, len(teamIDs))
	for i, id := range teamIDs {
		teamPlaceholders[i] = fmt.Sprintf("$%d", argIndex)
		args = append(args, id)
		argIndex++
	}

	// Add userID for legacy hashlist check
	args = append(args, userID)
	userIDIndex := argIndex
	argIndex++

	baseQuery := fmt.Sprintf(`
		SELECT DISTINCT j.id, j.hashlist_id, j.preset_job_id, j.status, j.priority,
		       j.processed_keyspace, j.created_at, j.updated_at, j.started_at, j.completed_at
		FROM job_executions j
		INNER JOIN hashlists h ON j.hashlist_id = h.id
		LEFT JOIN client_teams ct ON h.client_id = ct.client_id
		WHERE (
			ct.team_id IN (%s)
			OR (h.client_id IS NULL AND h.user_id = $%d)
		)`, strings.Join(teamPlaceholders, ", "), userIDIndex)

	// Apply additional filters
	if filters != nil {
		if filters.Status != "" {
			baseQuery += fmt.Sprintf(` AND j.status = $%d`, argIndex)
			args = append(args, filters.Status)
			argIndex++
		}

		if filters.HashlistID != nil {
			baseQuery += fmt.Sprintf(` AND j.hashlist_id = $%d`, argIndex)
			args = append(args, *filters.HashlistID)
			argIndex++
		}
	}

	// Count query
	countQuery := `SELECT COUNT(*) FROM (` + baseQuery + `) AS filtered`

	var total int64
	err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count jobs: %w", err)
	}

	// Add ordering and pagination
	baseQuery += ` ORDER BY j.created_at DESC`

	if filters != nil && filters.Limit > 0 {
		baseQuery += fmt.Sprintf(` LIMIT $%d`, argIndex)
		args = append(args, filters.Limit)
		argIndex++

		if filters.Offset > 0 {
			baseQuery += fmt.Sprintf(` OFFSET $%d`, argIndex)
			args = append(args, filters.Offset)
		}
	}

	rows, err := r.db.QueryContext(ctx, baseQuery, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to query jobs: %w", err)
	}
	defer rows.Close()

	var jobs []models.JobExecution
	for rows.Next() {
		var j models.JobExecution
		err := rows.Scan(
			&j.ID, &j.HashlistID, &j.PresetJobID, &j.Status, &j.Priority,
			&j.ProcessedKeyspace, &j.CreatedAt, &j.UpdatedAt, &j.StartedAt, &j.CompletedAt,
		)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to scan job: %w", err)
		}
		jobs = append(jobs, j)
	}

	return jobs, total, rows.Err()
}
