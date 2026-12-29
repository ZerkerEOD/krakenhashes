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

// JobTaskRepository handles database operations for job tasks
type JobTaskRepository struct {
	db *db.DB
}

// NewJobTaskRepository creates a new job task repository
func NewJobTaskRepository(db *db.DB) *JobTaskRepository {
	return &JobTaskRepository{db: db}
}

// OverrunTask identifies a running task that has exceeded its chunk-time budget.
type OverrunTask struct {
	TaskID         uuid.UUID
	AgentID        int
	ChunkDuration  int
	ElapsedSeconds int64
	// MadeProgress is false only when the task shows NO evidence of work at
	// all: restore_point never advanced past its own range_start, no effective
	// keyspace was processed, and nothing cracked. NULL columns (never
	// reported) count as no progress.
	//
	// This is deliberately WIDER than the restore_point/range_start pair
	// RecoverTaskByID uses for its truncate-or-fail decision, and the
	// divergence is the point: restore_point is a BASE-word coordinate, and
	// hashcat can leave it pinned at range_start for an entire run while
	// progress[0] climbs (one base word spans billions of candidates under a
	// large rule file). Recovery must stay on restore_point — it is the only
	// safe resume coordinate — but charging a benchmark failure to an agent at
	// 98% GPU utilization because of that is wrong. effective_keyspace_processed
	// (written by UpdateTaskProgress, incl. the Step 11s derived path) sees
	// sub-base-word work; crack_count sees a chunk that produced results.
	//
	// Nothing else works as a signal here: benchmark_speed is pre-seeded at
	// dispatch so > 0 is meaningless, and average_speed stays NULL until
	// CompleteTask.
	MadeProgress bool
}

// ListOverrunRunningTasks returns scheduler-v2 tasks still assigned/running
// whose wall time since started_at exceeds chunk_duration × toleranceFactor
// (e.g. 1.2 for a 20% grace window). Used by the chunk-overrun guard. Tasks
// without a chunk_duration, agent, or started_at are excluded.
func (r *JobTaskRepository) ListOverrunRunningTasks(ctx context.Context, toleranceFactor float64) ([]OverrunTask, error) {
	const query = `
		SELECT id, agent_id, chunk_duration,
		       EXTRACT(EPOCH FROM (NOW() - started_at))::bigint,
		       COALESCE(
		              COALESCE(restore_point, range_start) > range_start
		           OR COALESCE(effective_keyspace_processed, 0) > 0
		           OR COALESCE(crack_count, 0) > 0,
		       FALSE) AS made_progress
		FROM job_tasks
		WHERE status IN ('assigned', 'running')
		  AND scheduling_unit_id IS NOT NULL
		  AND agent_id IS NOT NULL
		  AND started_at IS NOT NULL
		  AND chunk_duration IS NOT NULL
		  AND chunk_duration > 0
		  AND started_at < NOW() - (INTERVAL '1 second' * (chunk_duration * $1::double precision))
	`
	rows, err := r.db.QueryContext(ctx, query, toleranceFactor)
	if err != nil {
		return nil, fmt.Errorf("list overrun tasks: %w", err)
	}
	defer rows.Close()

	var out []OverrunTask
	for rows.Next() {
		var t OverrunTask
		if err := rows.Scan(&t.TaskID, &t.AgentID, &t.ChunkDuration, &t.ElapsedSeconds, &t.MadeProgress); err != nil {
			return nil, fmt.Errorf("scan overrun task: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// nullStringToPtr converts a sql.NullString to *string for our model fields.
// Returns nil for NULL; otherwise a pointer to the string value.
func nullStringToPtr(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	s := ns.String
	return &s
}

// nullInt32ToIntPtr converts a sql.NullInt32 to *int for our model fields.
// Returns nil for NULL; otherwise a pointer to the int value.
func nullInt32ToIntPtr(ni sql.NullInt32) *int {
	if !ni.Valid {
		return nil
	}
	n := int(ni.Int32)
	return &n
}

// stringPtrToArg converts a *string into the value to pass to ExecContext /
// QueryContext. nil → nil (SQL NULL); non-nil → the string value.
func stringPtrToArg(s *string) interface{} {
	if s == nil {
		return nil
	}
	return *s
}

// intPtrToArg converts a *int into the value to pass to ExecContext /
// QueryContext. nil → nil (SQL NULL); non-nil → the int value.
func intPtrToArg(i *int) interface{} {
	if i == nil {
		return nil
	}
	return *i
}

// GetPreviousChunksActualKeyspace returns the cumulative actual keyspace size from all previous chunks
func (r *JobTaskRepository) GetPreviousChunksActualKeyspace(ctx context.Context, jobExecutionID uuid.UUID, currentChunkNumber int) (models.BigInt, error) {
	query := `
		SELECT COALESCE(SUM(chunk_actual_keyspace), 0)
		FROM job_tasks
		WHERE job_execution_id = $1
		  AND chunk_number < $2
		  AND chunk_actual_keyspace IS NOT NULL`

	var cumulativeKeyspace models.BigInt
	err := r.db.QueryRowContext(ctx, query, jobExecutionID, currentChunkNumber).Scan(&cumulativeKeyspace)
	if err != nil {
		return models.BigInt{}, fmt.Errorf("failed to get previous chunks' actual keyspace: %w", err)
	}

	return cumulativeKeyspace, nil
}

// GetTotalCracksForJob returns the sum of all crack_count values for tasks in a job execution
func (r *JobTaskRepository) GetTotalCracksForJob(ctx context.Context, jobExecutionID uuid.UUID) (int, error) {
	query := `
		SELECT COALESCE(SUM(crack_count), 0) as total_cracks
		FROM job_tasks
		WHERE job_execution_id = $1
	`
	var totalCracks int
	err := r.db.QueryRowContext(ctx, query, jobExecutionID).Scan(&totalCracks)
	if err != nil {
		return 0, fmt.Errorf("failed to get total cracks for job %s: %w", jobExecutionID, err)
	}
	return totalCracks, nil
}

// GetSumChunkActualKeyspace returns the sum of chunk_actual_keyspace for completed/processing tasks.
// This represents the actual work performed by completed tasks, used for keyspace reconciliation
// at job completion to ensure effective_keyspace matches actual work done.
func (r *JobTaskRepository) GetSumChunkActualKeyspace(ctx context.Context, jobExecutionID uuid.UUID) (models.BigInt, error) {
	query := `
		SELECT COALESCE(SUM(chunk_actual_keyspace), 0)
		FROM job_tasks
		WHERE job_execution_id = $1
		  AND chunk_actual_keyspace IS NOT NULL
		  AND status IN ('completed', 'processing')`

	var totalKeyspace models.BigInt
	err := r.db.QueryRowContext(ctx, query, jobExecutionID).Scan(&totalKeyspace)
	if err != nil {
		return models.BigInt{}, fmt.Errorf("failed to get sum of chunk actual keyspace: %w", err)
	}

	return totalKeyspace, nil
}

// HasUndispatchedBaseKeyspace reports whether a (non-rule-split) job still has
// BASE keyspace left to dispatch. It is the authoritative completion signal for
// regular jobs and is computed from the SAME source the scheduler-v2 dispatcher
// chunks from — job_keyspace_intervals against scheduling_units.base_keyspace —
// so the completion gate can never disagree with the dispatcher about whether
// work remains.
//
// Semantics mirror dispatcher.firstGap exactly: half-open [range_start,
// range_end) coverage, failed intervals excluded (their range reopens as a
// gap), tail bound = base_keyspace. Work remains when ANY unit of the job has a
// mid-gap or its coverage stops short of base_keyspace. We also return true
// when the job has no scheduling_units with a usable base_keyspace yet — we
// can't prove completion, so don't.
//
// This deliberately replaces the older effective_keyspace counter comparison,
// which drifted (float scaling + salt counts) and stranded finished jobs a
// fraction of a percent short forever.
func (r *JobTaskRepository) HasUndispatchedBaseKeyspace(ctx context.Context, jobExecutionID uuid.UUID) (bool, error) {
	const query = `
		WITH units AS (
			SELECT id, base_keyspace
			FROM scheduling_units
			WHERE parent_job_id = $1
			  AND base_keyspace IS NOT NULL
			  AND base_keyspace > 0
		),
		ordered AS (
			SELECT i.scheduling_unit_id AS uid, i.range_start AS rs, i.range_end AS re
			FROM job_keyspace_intervals i
			JOIN units u ON u.id = i.scheduling_unit_id
			WHERE i.status <> 'failed'
		),
		with_prev AS (
			SELECT uid, rs, re,
			       LAG(re, 1, 0::BIGINT) OVER (PARTITION BY uid ORDER BY rs) AS prev_end
			FROM ordered
		),
		mid_gaps AS (
			SELECT 1 FROM with_prev WHERE rs > prev_end
		),
		tail_gaps AS (
			SELECT 1 FROM units u
			WHERE COALESCE((SELECT MAX(o.re) FROM ordered o WHERE o.uid = u.id), 0) < u.base_keyspace
		)
		SELECT
			(SELECT COUNT(*) FROM units) AS unit_count,
			EXISTS (SELECT 1 FROM mid_gaps UNION ALL SELECT 1 FROM tail_gaps) AS has_gap`

	var unitCount int64
	var hasGap bool
	err := r.db.QueryRowContext(ctx, query, jobExecutionID).Scan(&unitCount, &hasGap)
	if err != nil {
		return false, fmt.Errorf("failed to check undispatched base keyspace: %w", err)
	}
	// No usable units → can't confirm completion; be conservative.
	if unitCount == 0 {
		return true, nil
	}
	return hasGap, nil
}

// Create creates a new job task
func (r *JobTaskRepository) Create(ctx context.Context, task *models.JobTask) error {
	query := `
		INSERT INTO job_tasks (
			job_execution_id, increment_layer_id, agent_id, status, priority, attack_cmd,
			keyspace_start, keyspace_end, keyspace_processed,
			effective_keyspace_start, effective_keyspace_end, effective_keyspace_processed,
			benchmark_speed, chunk_duration,
			chunk_number, is_actual_keyspace, is_keyspace_split
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
		RETURNING id, assigned_at, created_at, updated_at`

	err := r.db.QueryRowContext(ctx, query,
		task.JobExecutionID,
		task.IncrementLayerID,
		task.AgentID,
		task.Status,
		task.Priority,
		stringPtrToArg(task.AttackCmd),
		task.KeyspaceStart,
		task.KeyspaceEnd,
		task.KeyspaceProcessed,
		task.EffectiveKeyspaceStart,
		task.EffectiveKeyspaceEnd,
		task.EffectiveKeyspaceProcessed,
		task.BenchmarkSpeed,
		task.ChunkDuration,
		intPtrToArg(task.ChunkNumber),
		task.IsActualKeyspace,
		task.IsKeyspaceSplit,
	).Scan(&task.ID, &task.AssignedAt, &task.CreatedAt, &task.UpdatedAt)

	if err != nil {
		return fmt.Errorf("failed to create job task: %w", err)
	}

	debug.Log("Created job task", map[string]interface{}{
		"task_id":           task.ID,
		"job_execution_id":  task.JobExecutionID,
		"status":            task.Status,
		"is_keyspace_split": task.IsKeyspaceSplit,
	})

	return nil
}

// GetByID retrieves a job task by ID
func (r *JobTaskRepository) GetByID(ctx context.Context, id uuid.UUID) (*models.JobTask, error) {
	query := `
		SELECT
			jt.id, jt.job_execution_id, jt.increment_layer_id, jt.agent_id, jt.status,
			jt.priority, jt.attack_cmd,
			jt.keyspace_start, jt.keyspace_end, jt.keyspace_processed,
			jt.effective_keyspace_start, jt.effective_keyspace_end, jt.effective_keyspace_processed,
			jt.benchmark_speed, jt.average_speed, jt.chunk_duration, jt.assigned_at,
			jt.started_at, jt.completed_at, jt.cracking_completed_at, jt.last_checkpoint, jt.error_message,
			jt.failure_reason,
			jt.crack_count, jt.detailed_status, jt.retry_count,
			jt.expected_crack_count, jt.received_crack_count, jt.batches_complete_signaled,
			jt.chunk_number, jt.is_actual_keyspace, jt.chunk_actual_keyspace, jt.is_keyspace_split,
			jt.progress_percent, jt.created_at, jt.updated_at,
			a.name as agent_name
		FROM job_tasks jt
		LEFT JOIN agents a ON jt.agent_id = a.id
		WHERE jt.id = $1`

	var task models.JobTask
	var attackCmd sql.NullString
	var chunkNumber sql.NullInt32
	err := r.db.QueryRowContext(ctx, query, id).Scan(
		&task.ID, &task.JobExecutionID, &task.IncrementLayerID, &task.AgentID, &task.Status,
		&task.Priority, &attackCmd,
		&task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
		&task.EffectiveKeyspaceStart, &task.EffectiveKeyspaceEnd, &task.EffectiveKeyspaceProcessed,
		&task.BenchmarkSpeed, &task.AverageSpeed, &task.ChunkDuration, &task.AssignedAt,
		&task.StartedAt, &task.CompletedAt, &task.CrackingCompletedAt, &task.LastCheckpoint, &task.ErrorMessage,
		&task.FailureReason,
		&task.CrackCount, &task.DetailedStatus, &task.RetryCount,
		&task.ExpectedCrackCount, &task.ReceivedCrackCount, &task.BatchesCompleteSignaled,
		&chunkNumber, &task.IsActualKeyspace, &task.ChunkActualKeyspace, &task.IsKeyspaceSplit,
		&task.ProgressPercent, &task.CreatedAt, &task.UpdatedAt,
		&task.AgentName,
	)

	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get job task: %w", err)
	}
	task.AttackCmd = nullStringToPtr(attackCmd)
	task.ChunkNumber = nullInt32ToIntPtr(chunkNumber)

	return &task, nil
}

// GetTasksByJobExecution retrieves all tasks for a job execution
func (r *JobTaskRepository) GetTasksByJobExecution(ctx context.Context, jobExecutionID uuid.UUID) ([]models.JobTask, error) {
	query := `
		SELECT
			jt.id, jt.job_execution_id, jt.agent_id, jt.status,
			jt.keyspace_start, jt.keyspace_end, jt.keyspace_processed,
			jt.effective_keyspace_start, jt.effective_keyspace_end, jt.effective_keyspace_processed,
			jt.benchmark_speed, jt.average_speed, jt.chunk_duration, jt.assigned_at,
			jt.started_at, jt.completed_at, jt.cracking_completed_at, jt.last_checkpoint, jt.error_message,
			jt.failure_reason,
			jt.crack_count,
			jt.increment_layer_id,
			jt.progress_percent,
			a.name as agent_name
		FROM job_tasks jt
		LEFT JOIN agents a ON jt.agent_id = a.id
		WHERE jt.job_execution_id = $1
		ORDER BY jt.keyspace_start ASC`

	rows, err := r.db.QueryContext(ctx, query, jobExecutionID)
	if err != nil {
		return nil, fmt.Errorf("failed to get tasks by job execution: %w", err)
	}
	defer rows.Close()

	var tasks []models.JobTask
	for rows.Next() {
		var task models.JobTask
		err := rows.Scan(
			&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status,
			&task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
			&task.EffectiveKeyspaceStart, &task.EffectiveKeyspaceEnd, &task.EffectiveKeyspaceProcessed,
			&task.BenchmarkSpeed, &task.AverageSpeed, &task.ChunkDuration, &task.AssignedAt,
			&task.StartedAt, &task.CompletedAt, &task.CrackingCompletedAt, &task.LastCheckpoint, &task.ErrorMessage,
			&task.FailureReason,
			&task.CrackCount,
			&task.IncrementLayerID,
			&task.ProgressPercent,
			&task.AgentName,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job task: %w", err)
		}
		tasks = append(tasks, task)
	}

	return tasks, nil
}

// GetTasksByJobExecutions returns the tasks for each of the given job executions in a single
// query, grouped by job_execution_id. Used to avoid an N+1 when listing jobs. Mirrors the
// columns of GetTasksByJobExecution.
func (r *JobTaskRepository) GetTasksByJobExecutions(ctx context.Context, jobExecutionIDs []uuid.UUID) (map[uuid.UUID][]models.JobTask, error) {
	result := make(map[uuid.UUID][]models.JobTask, len(jobExecutionIDs))
	if len(jobExecutionIDs) == 0 {
		return result, nil
	}

	placeholders := make([]string, len(jobExecutionIDs))
	args := make([]interface{}, len(jobExecutionIDs))
	for i, id := range jobExecutionIDs {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args[i] = id
	}

	query := fmt.Sprintf(`
		SELECT
			jt.id, jt.job_execution_id, jt.agent_id, jt.status,
			jt.keyspace_start, jt.keyspace_end, jt.keyspace_processed,
			jt.effective_keyspace_start, jt.effective_keyspace_end, jt.effective_keyspace_processed,
			jt.benchmark_speed, jt.average_speed, jt.chunk_duration, jt.assigned_at,
			jt.started_at, jt.completed_at, jt.cracking_completed_at, jt.last_checkpoint, jt.error_message,
			jt.failure_reason,
			jt.crack_count,
			jt.increment_layer_id,
			jt.progress_percent,
			a.name as agent_name
		FROM job_tasks jt
		LEFT JOIN agents a ON jt.agent_id = a.id
		WHERE jt.job_execution_id IN (%s)
		ORDER BY jt.job_execution_id, jt.keyspace_start ASC`, strings.Join(placeholders, ", "))

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to get tasks by job executions: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var task models.JobTask
		if err := rows.Scan(
			&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status,
			&task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
			&task.EffectiveKeyspaceStart, &task.EffectiveKeyspaceEnd, &task.EffectiveKeyspaceProcessed,
			&task.BenchmarkSpeed, &task.AverageSpeed, &task.ChunkDuration, &task.AssignedAt,
			&task.StartedAt, &task.CompletedAt, &task.CrackingCompletedAt, &task.LastCheckpoint, &task.ErrorMessage,
			&task.FailureReason,
			&task.CrackCount,
			&task.IncrementLayerID,
			&task.ProgressPercent,
			&task.AgentName,
		); err != nil {
			return nil, fmt.Errorf("failed to scan job task: %w", err)
		}
		result[task.JobExecutionID] = append(result[task.JobExecutionID], task)
	}
	return result, rows.Err()
}

// GetActiveTasksByAgent retrieves active tasks for an agent
func (r *JobTaskRepository) GetActiveTasksByAgent(ctx context.Context, agentID int) ([]models.JobTask, error) {
	debug.Info("GetActiveTasksByAgent called for agent %d", agentID)

	query := `
		SELECT
			id, job_execution_id, agent_id, status,
			keyspace_start, keyspace_end, COALESCE(keyspace_processed, 0),
			benchmark_speed, chunk_duration, assigned_at,
			started_at, completed_at, last_checkpoint, error_message
		FROM job_tasks
		WHERE agent_id = $1 AND status IN ('assigned', 'running')
		ORDER BY assigned_at ASC`

	rows, err := r.db.QueryContext(ctx, query, agentID)
	if err != nil {
		debug.Error("GetActiveTasksByAgent query error for agent %d: %v", agentID, err)
		return nil, fmt.Errorf("failed to get active tasks by agent: %w", err)
	}
	defer rows.Close()

	var tasks []models.JobTask
	for rows.Next() {
		var task models.JobTask
		err := rows.Scan(
			&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status,
			&task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
			&task.BenchmarkSpeed, &task.ChunkDuration, &task.AssignedAt,
			&task.StartedAt, &task.CompletedAt, &task.LastCheckpoint, &task.ErrorMessage,
		)
		if err != nil {
			debug.Error("GetActiveTasksByAgent scan error for agent %d: %v", agentID, err)
			return nil, fmt.Errorf("failed to scan job task: %w", err)
		}
		debug.Info("GetActiveTasksByAgent found task %s for agent %d", task.ID, agentID)
		tasks = append(tasks, task)
	}

	// Check for iteration errors
	if err := rows.Err(); err != nil {
		debug.Error("GetActiveTasksByAgent iteration error for agent %d: %v", agentID, err)
		return nil, fmt.Errorf("error iterating tasks: %w", err)
	}

	debug.Info("GetActiveTasksByAgent returning %d tasks for agent %d", len(tasks), agentID)
	return tasks, nil
}

// GetRecentFailedTasksByAgent retrieves the agent's most recently failed tasks
// within the given window. Failed tasks retain agent_id (the failure path clears
// only the agents-table busy status, not job_tasks.agent_id), so this attributes
// failures to the agent for the detail page's "why isn't this agent working"
// view. It covers the case where an agent loops through failing tasks and so
// appears momentarily idle with no scheduling diagnostic between failures.
func (r *JobTaskRepository) GetRecentFailedTasksByAgent(ctx context.Context, agentID int, since time.Time, limit int) ([]models.JobTask, error) {
	query := `
		SELECT
			id, job_execution_id, agent_id, status,
			keyspace_start, keyspace_end, COALESCE(keyspace_processed, 0),
			benchmark_speed, chunk_duration, assigned_at,
			started_at, completed_at, last_checkpoint, error_message
		FROM job_tasks
		WHERE agent_id = $1 AND status = 'failed'
		  AND COALESCE(completed_at, updated_at) > $2
		ORDER BY COALESCE(completed_at, updated_at) DESC
		LIMIT $3`

	rows, err := r.db.QueryContext(ctx, query, agentID, since, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to get recent failed tasks by agent: %w", err)
	}
	defer rows.Close()

	var tasks []models.JobTask
	for rows.Next() {
		var task models.JobTask
		if err := rows.Scan(
			&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status,
			&task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
			&task.BenchmarkSpeed, &task.ChunkDuration, &task.AssignedAt,
			&task.StartedAt, &task.CompletedAt, &task.LastCheckpoint, &task.ErrorMessage,
		); err != nil {
			return nil, fmt.Errorf("failed to scan failed task: %w", err)
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating failed tasks: %w", err)
	}
	return tasks, nil
}

// GetStaleTasks retrieves tasks that are in assigned or running state
func (r *JobTaskRepository) GetStaleTasks(ctx context.Context) ([]models.JobTask, error) {
	query := `
		SELECT 
			id, job_execution_id, agent_id, status,
			keyspace_start, keyspace_end, keyspace_processed,
			benchmark_speed, chunk_duration, assigned_at,
			started_at, completed_at, last_checkpoint, error_message,
			created_at, updated_at
		FROM job_tasks
		WHERE status IN ('assigned', 'running')
		ORDER BY assigned_at ASC`

	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to get stale tasks: %w", err)
	}
	defer rows.Close()

	var tasks []models.JobTask
	for rows.Next() {
		var task models.JobTask
		err := rows.Scan(
			&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status,
			&task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
			&task.BenchmarkSpeed, &task.ChunkDuration, &task.AssignedAt,
			&task.StartedAt, &task.CompletedAt, &task.LastCheckpoint, &task.ErrorMessage,
			&task.CreatedAt, &task.UpdatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job task: %w", err)
		}
		tasks = append(tasks, task)
	}

	return tasks, nil
}

// GetTasksNotUpdatedSince retrieves tasks that haven't been updated since the given time
func (r *JobTaskRepository) GetTasksNotUpdatedSince(ctx context.Context, since time.Time) ([]models.JobTask, error) {
	query := `
		SELECT 
			id, job_execution_id, agent_id, status,
			keyspace_start, keyspace_end, keyspace_processed,
			benchmark_speed, chunk_duration, assigned_at,
			started_at, completed_at, last_checkpoint, error_message,
			crack_count, created_at, updated_at
		FROM job_tasks
		WHERE status IN ('assigned', 'running')
		  AND (last_checkpoint IS NULL OR last_checkpoint < $1)
		  AND updated_at < $1
		ORDER BY assigned_at ASC`

	rows, err := r.db.QueryContext(ctx, query, since)
	if err != nil {
		return nil, fmt.Errorf("failed to get tasks not updated since %v: %w", since, err)
	}
	defer rows.Close()

	var tasks []models.JobTask
	for rows.Next() {
		var task models.JobTask
		err := rows.Scan(
			&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status,
			&task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
			&task.BenchmarkSpeed, &task.ChunkDuration, &task.AssignedAt,
			&task.StartedAt, &task.CompletedAt, &task.LastCheckpoint, &task.ErrorMessage,
			&task.CrackCount, &task.CreatedAt, &task.UpdatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job task: %w", err)
		}
		tasks = append(tasks, task)
	}

	return tasks, nil
}

// UpdateTaskError marks a task as failed with an error message
// NOTE: This function does NOT adjust dispatched_keyspace. Use MarkTaskFailedPermanently
// if the task should be permanently failed and dispatched keyspace needs to be decremented.
func (r *JobTaskRepository) UpdateTaskError(ctx context.Context, taskID uuid.UUID, errorMessage string) error {
	query := `
		UPDATE job_tasks
		SET status = $2,
		    error_message = $3,
		    completed_at = NOW(),
		    updated_at = NOW()
		WHERE id = $1`

	_, err := r.db.ExecContext(ctx, query, taskID, models.JobTaskStatusFailed, errorMessage)
	if err != nil {
		return fmt.Errorf("failed to update task error: %w", err)
	}

	return nil
}

// MarkTaskFailedPermanently marks a task as permanently failed and decrements the job's dispatched keyspace
// This should be used when a task fails and will NOT be retried (e.g., max retries exceeded)
func (r *JobTaskRepository) MarkTaskFailedPermanently(ctx context.Context, taskID uuid.UUID, errorMessage string) error {
	// Get task details including keyspace ranges
	var jobExecutionID uuid.UUID
	var keyspaceProcessed int64
	var keyspaceStart int64
	var keyspaceEnd int64
	var effectiveKeyspaceStart sql.NullInt64
	var effectiveKeyspaceEnd sql.NullInt64
	err := r.db.QueryRowContext(ctx,
		"SELECT job_execution_id, keyspace_processed, keyspace_start, keyspace_end, "+
			"effective_keyspace_start, effective_keyspace_end FROM job_tasks WHERE id = $1",
		taskID).Scan(&jobExecutionID, &keyspaceProcessed, &keyspaceStart, &keyspaceEnd,
		&effectiveKeyspaceStart, &effectiveKeyspaceEnd)
	if err != nil {
		return fmt.Errorf("failed to get task details: %w", err)
	}

	// Begin transaction to ensure atomicity
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	// Mark task as failed.
	// Step 11q: same status guard as MarkTaskFailedPermanentlyAndClearAgentStatus
	// — don't clobber a task that recovery already truncated-and-completed.
	query := `
		UPDATE job_tasks
		SET status = $2,
		    error_message = $3,
		    completed_at = NOW(),
		    updated_at = NOW()
		WHERE id = $1
		  AND status NOT IN ('completed', 'cancelled')`
	res, err := tx.ExecContext(ctx, query, taskID, models.JobTaskStatusFailed, errorMessage)
	if err != nil {
		return fmt.Errorf("failed to mark task as failed: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Already terminal — skip keyspace subtraction.
		debug.Info("MarkTaskFailedPermanently no-op for task %s (already terminal)", taskID)
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit transaction (no-op path): %w", err)
		}
		return nil
	}

	// Subtract any processed keyspace from the job execution
	if keyspaceProcessed > 0 {
		updateJobQuery := `
			UPDATE job_executions
			SET processed_keyspace = processed_keyspace - $1,
			    updated_at = CURRENT_TIMESTAMP
			WHERE id = $2 AND processed_keyspace >= $1`
		_, err = tx.ExecContext(ctx, updateJobQuery, keyspaceProcessed, jobExecutionID)
		if err != nil {
			return fmt.Errorf("failed to update job processed keyspace: %w", err)
		}
	}

	// Note: Job-level progress is now calculated by the polling service (JobProgressCalculationService)
	// which runs every 2 seconds and recalculates from task data. No manual decrement needed.

	// Commit transaction
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

// UpdateStatus updates the status of a job task
func (r *JobTaskRepository) UpdateStatus(ctx context.Context, id uuid.UUID, status models.JobTaskStatus) error {
	// Map status to appropriate detailed_status to maintain database constraint consistency
	var detailedStatus string
	switch status {
	case models.JobTaskStatusPending:
		detailedStatus = "pending"
	case models.JobTaskStatusAssigned:
		detailedStatus = "dispatched"
	case models.JobTaskStatusRunning:
		detailedStatus = "running"
	case models.JobTaskStatusCompleted:
		detailedStatus = "completed_no_cracks"
	case models.JobTaskStatusFailed:
		detailedStatus = "failed"
	case models.JobTaskStatusCancelled:
		detailedStatus = "cancelled"
	case models.JobTaskStatusReconnectPending:
		// Keep the existing detailed_status for reconnect_pending
		// This is a temporary state and detailed_status should remain as it was
		query := `UPDATE job_tasks SET status = $1, updated_at = CURRENT_TIMESTAMP WHERE id = $2`
		result, err := r.db.ExecContext(ctx, query, status, id)
		if err != nil {
			return fmt.Errorf("failed to update job task status: %w", err)
		}
		rowsAffected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("failed to get rows affected: %w", err)
		}
		if rowsAffected == 0 {
			debug.Error("Task not found when updating status: task_id=%s, status=%s", id, status)
			return ErrNotFound
		}
		debug.Log("Updated task status to reconnect_pending", map[string]interface{}{
			"task_id":       id,
			"status":        status,
			"rows_affected": rowsAffected,
		})
		return nil
	default:
		detailedStatus = "pending" // Safe default
	}

	query := `UPDATE job_tasks SET status = $1, detailed_status = $2, updated_at = CURRENT_TIMESTAMP WHERE id = $3`
	result, err := r.db.ExecContext(ctx, query, status, detailedStatus, id)
	if err != nil {
		return fmt.Errorf("failed to update job task status: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		debug.Error("Task not found when updating status: task_id=%s, status=%s", id, status)
		return ErrNotFound
	}

	debug.Log("Updated task status", map[string]interface{}{
		"task_id":         id,
		"status":          status,
		"detailed_status": detailedStatus,
		"rows_affected":   rowsAffected,
	})

	return nil
}

// StartTask marks a task as started
func (r *JobTaskRepository) StartTask(ctx context.Context, id uuid.UUID) error {
	now := time.Now()
	query := `UPDATE job_tasks SET status = $1, started_at = $2 WHERE id = $3 AND status = 'assigned'`
	result, err := r.db.ExecContext(ctx, query, models.JobTaskStatusRunning, now, id)
	if err != nil {
		return fmt.Errorf("failed to start job task: %w", err)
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

// UpdateProgress updates the progress of a task
func (r *JobTaskRepository) UpdateProgress(ctx context.Context, id uuid.UUID, keyspaceProcessed int64, effectiveKeyspaceProcessed models.BigInt, benchmarkSpeed *int64, progressPercent float64) error {
	now := time.Now()
	// Monotonic-progress guard: reject UPDATEs that would decrease
	// keyspace_processed. Real work is monotonic; any backward write is
	// a buggy agent message (e.g., the empty 0%/0H/s message previously
	// sent on Ctrl+C cancellation — Step 10c-1 fixed the agent, this
	// guard prevents future regressions of the same class).
	//
	// progress_percent is NOT part of the row-level guard: it is a derived
	// display value recomputed from the chunk-local keyspace on every call
	// (see UpdateTaskProgress Step 11r) and is capped below 100 for
	// in-flight tasks. keyspace_processed remains the sole monotonic
	// signal; guarding on it alone still rejects the buggy backward
	// keyspace_processed=0 Ctrl+C message this guard exists for.
	//
	// effective_keyspace_processed and progress_percent are instead clamped
	// per-column with GREATEST. Step 11s can derive both from hashcat's
	// progress[0]/progress[1] pair, and progress[1] shrinks mid-run as salts
	// drop out when hashes crack — without the clamp that moving denominator
	// would walk the displayed position backwards. GREATEST keeps the display
	// forward-only without blocking the keyspace_processed write.
	//
	// COALESCE so a row with NULL keyspace_processed (just dispatched,
	// no progress yet) accepts the first write.
	//
	// We do NOT return ErrNotFound when rowsAffected=0, because that
	// can mean "guard rejected" rather than "row missing." To
	// distinguish, we read the existence separately on miss.
	query := `
		UPDATE job_tasks
		SET keyspace_processed = $1,
		    effective_keyspace_processed = GREATEST(COALESCE(effective_keyspace_processed, 0), $2::numeric),
		    benchmark_speed = $3,
		    last_checkpoint = $4,
		    progress_percent = GREATEST(COALESCE(progress_percent, 0), $5::numeric)
		WHERE id = $6
		  AND COALESCE(keyspace_processed, 0) <= $1`

	result, err := r.db.ExecContext(ctx, query, keyspaceProcessed, effectiveKeyspaceProcessed, benchmarkSpeed, now, progressPercent, id)
	if err != nil {
		return fmt.Errorf("failed to update job task progress: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		// Disambiguate: row missing vs. guard rejected. Cheap one-shot SELECT.
		var exists bool
		if checkErr := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM job_tasks WHERE id = $1)`, id).Scan(&exists); checkErr == nil && exists {
			// Row exists; guard rejected a backward write. Not an error — just a no-op.
			return nil
		}
		return ErrNotFound
	}

	return nil
}

// CompleteTask marks a task as completed
func (r *JobTaskRepository) CompleteTask(ctx context.Context, id uuid.UUID) error {
	now := time.Now()

	// Calculate and store average speed before marking as complete
	err := r.CalculateAndStoreAverageSpeed(ctx, id)
	if err != nil {
		// Log error but don't fail the completion
		// Average speed is nice to have but not critical
		fmt.Printf("Warning: failed to calculate average speed for task %s: %v\n", id, err)
	}

	// Update agent benchmark with the average speed from this task
	task, err := r.GetByID(ctx, id)
	if err == nil && task.AverageSpeed != nil && *task.AverageSpeed > 0 && task.AgentID != nil {
		// Get job execution to find attack mode and hash type, plus the
		// benchmark scope this task ran under: the job's engine and the
		// task's dispatched compute. Only that scope's rows are updated, so a
		// John task never rewrites a hashcat speed (or vice versa).
		jobExecQuery := `
			SELECT je.attack_mode, je.hash_type, je.engine, jt.compute
			FROM job_executions je
			JOIN job_tasks jt ON jt.job_execution_id = je.id
			WHERE je.id = $1 AND jt.id = $2`
		var attackMode int
		var hashType int
		var scope models.BenchmarkScope

		err = r.db.QueryRowContext(ctx, jobExecQuery, task.JobExecutionID, id).Scan(&attackMode, &hashType, &scope.Engine, &scope.Compute)
		if err == nil {
			scope = scope.Normalize()
			// Update the existing benchmark (it must exist or task wouldn't have run)
			updateBenchmarkQuery := `
				UPDATE agent_benchmarks
				SET speed = $1, updated_at = NOW()
				WHERE agent_id = $2 AND attack_mode = $3 AND hash_type = $4
				  AND engine = $5 AND compute = $6`

			_, err = r.db.ExecContext(ctx, updateBenchmarkQuery,
				*task.AverageSpeed, *task.AgentID, attackMode, hashType, scope.Engine, scope.Compute)
			if err != nil {
				// Log but don't fail task completion
				fmt.Printf("Warning: failed to update benchmark for agent %d: %v\n", *task.AgentID, err)
			} else {
				fmt.Printf("Updated benchmark for agent %d, mode %d, type %d: %d H/s\n",
					*task.AgentID, attackMode, hashType, *task.AverageSpeed)
			}
		}
	}

	// Update both status and detailed_status to maintain database constraint consistency
	// Use COALESCE to preserve cracking_completed_at if already set (cracks > 0 path),
	// otherwise set it to completed_at (0 cracks path - hashcat finished at same time as completion)
	//
	// detailed_status is derived in SQL rather than passed in: the caller does
	// not reliably know the final crack count (crack batches land on their own
	// goroutines and may have bumped crack_count after the caller's snapshot),
	// and the old hardcoded "completed_no_cracks" mislabelled every task that
	// actually found cracks. Same CASE as the truncate branch in
	// services/scheduler/recovery.go.
	//
	// Terminal-status guard: this is the EXACTLY-ONCE MECHANISM for
	// TryFinalizeTask in internal/integration. Several independently scheduled
	// crack-handshake paths may each conclude the task is finished and race
	// here. Under READ COMMITTED the second UPDATE blocks on the first's row
	// lock and then re-evaluates its WHERE against the newly committed tuple,
	// so exactly one caller sees rowsAffected = 1 and everyone else gets
	// ErrTaskTerminal. That is what stops the once-only side effects
	// (benchmark EMA update, completion notification, job-completion cascade)
	// from running twice.
	//
	// Deliberately NOT a SELECT ... FOR UPDATE: that would take a second lock
	// on a very hot row and introduce a new ordering hazard against the
	// documented task->interval lock order in services/scheduler/recovery.go.
	// The guarded UPDATE alone is sufficient.
	//
	// Scope note: the side effects the guard protects are the CALLER's, in
	// checkTaskCompletion — HandleTaskCompletion's benchmark EMA, the
	// completion notification, the job-completion cascade. The average-speed
	// and agent_benchmarks writes ABOVE this UPDATE are not covered by it and
	// a losing racer will redo them; that is deliberate and harmless, because
	// both recompute the same values from the same rows and neither
	// accumulates.
	query := `UPDATE job_tasks SET status = $1,
		detailed_status = CASE WHEN COALESCE(crack_count, 0) > 0 THEN 'completed_with_cracks' ELSE 'completed_no_cracks' END,
		completed_at = $2, progress_percent = 100,
		cracking_completed_at = COALESCE(cracking_completed_at, $2)
		WHERE id = $3
		  AND status NOT IN ('completed', 'cancelled', 'failed')`
	result, err := r.db.ExecContext(ctx, query, models.JobTaskStatusCompleted, now, id)
	if err != nil {
		return fmt.Errorf("failed to complete job task: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		// Disambiguate: row missing vs. guard rejected (see SetTaskProcessing).
		var currentStatus string
		checkErr := r.db.QueryRowContext(ctx, `SELECT status FROM job_tasks WHERE id = $1`, id).Scan(&currentStatus)
		if checkErr == sql.ErrNoRows {
			return ErrNotFound
		}
		if checkErr != nil {
			return fmt.Errorf("failed to read task status after guarded update miss: %w", checkErr)
		}
		return fmt.Errorf("cannot complete task %s, status is %q: %w", id, currentStatus, ErrTaskTerminal)
	}

	return nil
}

// FailTask marks a task as failed with an error message
func (r *JobTaskRepository) FailTask(ctx context.Context, id uuid.UUID, errorMessage string) error {
	now := time.Now()
	// Update both status and detailed_status to maintain database constraint consistency
	query := `UPDATE job_tasks SET status = $1, detailed_status = $2, completed_at = $3, error_message = $4 WHERE id = $5`
	result, err := r.db.ExecContext(ctx, query, models.JobTaskStatusFailed, "failed", now, errorMessage, id)
	if err != nil {
		return fmt.Errorf("failed to fail job task: %w", err)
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

// CompleteTaskAndClearAgentStatus atomically marks a task as completed AND clears the agent's busy status.
// This prevents the race condition where task completion and agent status update are separate operations.
// If either operation fails, the entire transaction is rolled back ensuring consistency.
func (r *JobTaskRepository) CompleteTaskAndClearAgentStatus(ctx context.Context, taskID uuid.UUID, agentID int) error {
	// Begin transaction for atomicity
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	now := time.Now()

	// Calculate and store average speed (same as CompleteTask)
	// This is done outside the transaction since it's nice-to-have
	if err := r.CalculateAndStoreAverageSpeed(ctx, taskID); err != nil {
		// Log but don't fail - average speed is not critical
		debug.Warning("Failed to calculate average speed for task %s: %v", taskID, err)
	}

	// Step 1: Mark task as complete
	//
	// detailed_status is derived in SQL for the same reason as CompleteTask:
	// the caller cannot know the final crack count (crack batches land on
	// their own goroutines), and the old hardcoded "completed_no_cracks"
	// mislabelled every task that actually cracked something. Same CASE as
	// the truncate branch in services/scheduler/recovery.go.
	//
	// Terminal-status guard: this is the EXACTLY-ONCE MECHANISM for
	// TryFinalizeTask in internal/integration. The crack handshake is
	// satisfied by three independently scheduled agent messages, any of which
	// may re-evaluate completion; under READ COMMITTED the losers block on
	// this row's lock, re-check the WHERE against the committed tuple, and
	// come back with rowsAffected = 0 -> ErrTaskTerminal. Exactly one caller
	// therefore proceeds to the once-only side effects (benchmark EMA update,
	// completion notification, job-completion cascade).
	//
	// Deliberately NOT a SELECT ... FOR UPDATE: a second lock on this hot row
	// would create a new ordering hazard against the documented task->interval
	// lock order in services/scheduler/recovery.go.
	taskQuery := `
		UPDATE job_tasks
		SET status = $1,
		    detailed_status = CASE WHEN COALESCE(crack_count, 0) > 0 THEN 'completed_with_cracks' ELSE 'completed_no_cracks' END,
		    completed_at = $2,
		    progress_percent = 100,
		    cracking_completed_at = COALESCE(cracking_completed_at, $2)
		WHERE id = $3
		  AND status NOT IN ('completed', 'cancelled', 'failed')`

	result, err := tx.ExecContext(ctx, taskQuery, models.JobTaskStatusCompleted, now, taskID)
	if err != nil {
		return fmt.Errorf("failed to complete task: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected for task: %w", err)
	}
	if rowsAffected == 0 {
		// Disambiguate: row missing vs. guard rejected. This SELECT MUST run
		// on tx, not on r.db: our own UPDATE already holds (or waited on) the
		// row lock inside this transaction, and a read on a different pooled
		// connection would see a different snapshot — or block behind our own
		// uncommitted work and deadlock the request.
		var currentStatus string
		checkErr := tx.QueryRowContext(ctx, `SELECT status FROM job_tasks WHERE id = $1`, taskID).Scan(&currentStatus)
		if checkErr == sql.ErrNoRows {
			return ErrNotFound
		}
		if checkErr != nil {
			return fmt.Errorf("failed to read task status after guarded update miss: %w", checkErr)
		}
		return fmt.Errorf("cannot complete task %s, status is %q: %w", taskID, currentStatus, ErrTaskTerminal)
	}

	// Step 2: Clear agent busy status atomically with task completion
	// Use JSONB operators to update metadata
	agentQuery := `
		UPDATE agents
		SET metadata = COALESCE(metadata, '{}'::jsonb)
		              || '{"busy_status": "false"}'::jsonb
		              - 'current_task_id'
		              - 'current_job_id',
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	_, err = tx.ExecContext(ctx, agentQuery, agentID)
	if err != nil {
		return fmt.Errorf("failed to clear agent busy status: %w", err)
	}

	// Commit the transaction
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	debug.Log("Atomically completed task and cleared agent status", map[string]interface{}{
		"task_id":  taskID,
		"agent_id": agentID,
	})

	return nil
}

// CancelTaskAndClearAgentStatus atomically marks a task as cancelled AND clears the agent's busy status.
// Mirrors CompleteTaskAndClearAgentStatus but uses a 'cancelled' terminal state instead of 'completed'.
// Used by the all-hashes-cracked flow to terminalize sibling tasks that are being stopped (GH #62):
// the DB must NEVER be in state job=completed with a task still in {running,assigned,processing,pending}.
// We deliberately do NOT force progress_percent=100 here — the chunk did not finish its keyspace; it was
// stopped early because the hashlist is already fully cracked. 'cancelled' (NOT 'failed') is used so
// HasFailedTasks does not flip the job to 'failed'.
func (r *JobTaskRepository) CancelTaskAndClearAgentStatus(ctx context.Context, taskID uuid.UUID, agentID int) error {
	// Begin transaction for atomicity
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	now := time.Now()

	// Step 1: Mark task as cancelled (terminal)
	taskQuery := `
		UPDATE job_tasks
		SET status = $1,
		    detailed_status = $2,
		    completed_at = $3
		WHERE id = $4`

	result, err := tx.ExecContext(ctx, taskQuery, models.JobTaskStatusCancelled, "cancelled", now, taskID)
	if err != nil {
		return fmt.Errorf("failed to cancel task: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected for task: %w", err)
	}
	if rowsAffected == 0 {
		return ErrNotFound
	}

	// Step 2: Clear agent busy status atomically with task cancellation
	// Use JSONB operators to update metadata
	agentQuery := `
		UPDATE agents
		SET metadata = COALESCE(metadata, '{}'::jsonb)
		              || '{"busy_status": "false"}'::jsonb
		              - 'current_task_id'
		              - 'current_job_id',
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	_, err = tx.ExecContext(ctx, agentQuery, agentID)
	if err != nil {
		return fmt.Errorf("failed to clear agent busy status: %w", err)
	}

	// Commit the transaction
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	debug.Log("Atomically cancelled task and cleared agent status", map[string]interface{}{
		"task_id":  taskID,
		"agent_id": agentID,
	})

	return nil
}

// FailTaskAndClearAgentStatus atomically marks a task as failed AND clears the agent's busy status.
// This prevents the race condition where task failure and agent status update are separate operations.
func (r *JobTaskRepository) FailTaskAndClearAgentStatus(ctx context.Context, taskID uuid.UUID, agentID int, errorMessage string) error {
	// Begin transaction for atomicity
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	now := time.Now()

	// Step 1: Mark task as failed
	taskQuery := `
		UPDATE job_tasks
		SET status = $1,
		    detailed_status = $2,
		    completed_at = $3,
		    error_message = $4
		WHERE id = $5`

	result, err := tx.ExecContext(ctx, taskQuery, models.JobTaskStatusFailed, "failed", now, errorMessage, taskID)
	if err != nil {
		return fmt.Errorf("failed to mark task as failed: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected for task: %w", err)
	}
	if rowsAffected == 0 {
		return ErrNotFound
	}

	// Step 2: Clear agent busy status atomically
	agentQuery := `
		UPDATE agents
		SET metadata = COALESCE(metadata, '{}'::jsonb)
		              || '{"busy_status": "false"}'::jsonb
		              - 'current_task_id'
		              - 'current_job_id',
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	_, err = tx.ExecContext(ctx, agentQuery, agentID)
	if err != nil {
		return fmt.Errorf("failed to clear agent busy status: %w", err)
	}

	// Commit the transaction
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	debug.Log("Atomically failed task and cleared agent status", map[string]interface{}{
		"task_id":       taskID,
		"agent_id":      agentID,
		"error_message": errorMessage,
	})

	return nil
}

// ClearAgentBusyStatusOnly clears only the agent's busy status without affecting task status.
// Used for recovery scenarios where task is already in a terminal state but agent is still marked busy.
func (r *JobTaskRepository) ClearAgentBusyStatusOnly(ctx context.Context, agentID int) error {
	query := `
		UPDATE agents
		SET metadata = COALESCE(metadata, '{}'::jsonb)
		              || '{"busy_status": "false"}'::jsonb
		              - 'current_task_id'
		              - 'current_job_id',
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, agentID)
	if err != nil {
		return fmt.Errorf("failed to clear agent busy status: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	debug.Log("Cleared agent busy status", map[string]interface{}{
		"agent_id": agentID,
	})

	return nil
}

// MarkTaskFailedPermanentlyAndClearAgentStatus atomically marks a task as permanently failed,
// decrements the job's dispatched keyspace, AND clears the agent's busy status.
// This combines MarkTaskFailedPermanently with agent status clearing in a single atomic transaction.
func (r *JobTaskRepository) MarkTaskFailedPermanentlyAndClearAgentStatus(ctx context.Context, taskID uuid.UUID, agentID int, errorMessage string) error {
	// Get task details including keyspace ranges
	var jobExecutionID uuid.UUID
	var keyspaceProcessed int64
	var keyspaceStart int64
	var keyspaceEnd int64
	var effectiveKeyspaceStart sql.NullInt64
	var effectiveKeyspaceEnd sql.NullInt64
	err := r.db.QueryRowContext(ctx,
		"SELECT job_execution_id, keyspace_processed, keyspace_start, keyspace_end, "+
			"effective_keyspace_start, effective_keyspace_end FROM job_tasks WHERE id = $1",
		taskID).Scan(&jobExecutionID, &keyspaceProcessed, &keyspaceStart, &keyspaceEnd,
		&effectiveKeyspaceStart, &effectiveKeyspaceEnd)
	if err != nil {
		return fmt.Errorf("failed to get task details: %w", err)
	}

	// Begin transaction to ensure atomicity of all operations
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	// Step 1: Mark task as failed.
	// Step 11q: status guard — don't downgrade a terminal task. This
	// prevents the shutdown race where:
	//   1. handleAgentShutdown runs RecoverTaskByID → truncate-and-complete → task='completed'
	//   2. ~170ms later, agent's status='failed' message arrives (hashcat killed)
	//   3. This UPDATE used to clobber the completed task back to failed
	// With the guard, rowsAffected=0 on race-loss and we early-return
	// (the recovery path already handled everything correctly).
	taskQuery := `
		UPDATE job_tasks
		SET status = $2,
		    error_message = $3,
		    completed_at = NOW(),
		    updated_at = NOW()
		WHERE id = $1
		  AND status NOT IN ('completed', 'cancelled')`
	res, err := tx.ExecContext(ctx, taskQuery, taskID, models.JobTaskStatusFailed, errorMessage)
	if err != nil {
		return fmt.Errorf("failed to mark task as failed: %w", err)
	}
	rowsAffected, _ := res.RowsAffected()
	if rowsAffected == 0 {
		// Task was already in a terminal-success state (raced with
		// recovery's truncate-and-complete). Skip the downstream
		// keyspace-subtract and agent-clear logic — recovery already
		// did the right thing.
		debug.Info("MarkTaskFailedPermanently no-op for task %s (already terminal; shutdown race won by recovery)", taskID)
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit transaction (no-op path): %w", err)
		}
		return nil
	}

	// Step 2: Subtract any processed keyspace from the job execution
	if keyspaceProcessed > 0 {
		updateJobQuery := `
			UPDATE job_executions
			SET processed_keyspace = processed_keyspace - $1,
			    updated_at = CURRENT_TIMESTAMP
			WHERE id = $2 AND processed_keyspace >= $1`
		_, err = tx.ExecContext(ctx, updateJobQuery, keyspaceProcessed, jobExecutionID)
		if err != nil {
			return fmt.Errorf("failed to update job processed keyspace: %w", err)
		}
	}

	// Step 3: Clear agent busy status atomically
	agentQuery := `
		UPDATE agents
		SET metadata = COALESCE(metadata, '{}'::jsonb)
		              || '{"busy_status": "false"}'::jsonb
		              - 'current_task_id'
		              - 'current_job_id',
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`
	_, err = tx.ExecContext(ctx, agentQuery, agentID)
	if err != nil {
		return fmt.Errorf("failed to clear agent busy status: %w", err)
	}

	// Commit transaction
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	debug.Log("Atomically failed task permanently and cleared agent status", map[string]interface{}{
		"task_id":       taskID,
		"agent_id":      agentID,
		"error_message": errorMessage,
	})

	return nil
}

// CancelTask marks a task as cancelled
func (r *JobTaskRepository) CancelTask(ctx context.Context, id uuid.UUID) error {
	now := time.Now()
	// Update both status and detailed_status to maintain database constraint consistency
	query := `UPDATE job_tasks SET status = $1, detailed_status = $2, completed_at = $3 WHERE id = $4 AND status IN ('pending', 'assigned', 'running')`
	result, err := r.db.ExecContext(ctx, query, models.JobTaskStatusCancelled, "cancelled", now, id)
	if err != nil {
		return fmt.Errorf("failed to cancel job task: %w", err)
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

// SetTaskPending sets a task back to pending status for reassignment.
// This is used when interrupting a task for a higher priority job, or when an agent
// shuts down with a running task.
// Returns the task's increment_layer_id (nil for non-increment-mode jobs) so the caller
// can cascade the reset to the parent layer when no other tasks for that layer are active.
func (r *JobTaskRepository) SetTaskPending(ctx context.Context, id uuid.UUID) (*uuid.UUID, error) {
	query := `
		UPDATE job_tasks
		SET
			status = 'pending',
			detailed_status = 'pending',
			agent_id = NULL,
			assigned_at = NULL,
			started_at = NULL,
			last_checkpoint = CURRENT_TIMESTAMP,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND status IN ('assigned', 'running')
		RETURNING increment_layer_id`

	var layerID uuid.NullUUID
	err := r.db.QueryRowContext(ctx, query, id).Scan(&layerID)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("failed to set task to pending: %w", err)
	}

	if layerID.Valid {
		return &layerID.UUID, nil
	}
	return nil, nil
}

// SetTaskStopping marks a task as stopping but preserves agent_id
// This is used when interrupting a task - we mark it stopping and wait for the agent to acknowledge
func (r *JobTaskRepository) SetTaskStopping(ctx context.Context, id uuid.UUID) error {
	query := `
		UPDATE job_tasks
		SET
			detailed_status = 'stopping',
			updated_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND status IN ('assigned', 'running')`

	result, err := r.db.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("failed to set task to stopping: %w", err)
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

// ClearTaskAgentAndSetPending clears agent_id and sets task to pending after stop ack received
// This should only be called after the agent has acknowledged stopping the task.
//
// It must NOT resurrect a task whose recovery already finished: a stop-ack can arrive AFTER
// the heartbeat sweeper's recovery marked a truncated/overrun chunk terminal ('completed',
// 'cancelled' or 'failed'). The terminal-state guard in the WHERE clause makes that a safe
// no-op (rowsAffected == 0) instead of clobbering the terminal row back to 'pending', which
// would strand an orphaned pending-at-100% task that blocks job completion forever.
func (r *JobTaskRepository) ClearTaskAgentAndSetPending(ctx context.Context, id uuid.UUID, agentID int) error {
	query := `
		UPDATE job_tasks
		SET
			status = 'pending',
			detailed_status = 'pending',
			agent_id = NULL,
			assigned_at = NULL,
			started_at = NULL,
			last_checkpoint = CURRENT_TIMESTAMP,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND agent_id = $2
		  AND status NOT IN ('completed', 'cancelled', 'failed')`

	result, err := r.db.ExecContext(ctx, query, id, agentID)
	if err != nil {
		return fmt.Errorf("failed to clear task agent and set pending: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		// Task may have already been cleared or reassigned - not necessarily an error
		debug.Log("ClearTaskAgentAndSetPending: no rows affected", map[string]interface{}{
			"task_id":  id,
			"agent_id": agentID,
		})
	}

	return nil
}

// GetNextKeyspaceRange gets the next available keyspace range for a job
func (r *JobTaskRepository) GetNextKeyspaceRange(ctx context.Context, jobExecutionID uuid.UUID) (start int64, end int64, err error) {
	query := `
		SELECT COALESCE(MAX(keyspace_end), 0) as last_end
		FROM job_tasks
		WHERE job_execution_id = $1`

	var lastEnd int64
	err = r.db.QueryRowContext(ctx, query, jobExecutionID).Scan(&lastEnd)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to get next keyspace range: %w", err)
	}

	return lastEnd, 0, nil // End will be calculated by the service based on chunk size
}

// GetIncompleteTasksCount returns the number of incomplete tasks for a job
func (r *JobTaskRepository) GetIncompleteTasksCount(ctx context.Context, jobExecutionID uuid.UUID) (int, error) {
	query := `
		SELECT COUNT(*)
		FROM job_tasks
		WHERE job_execution_id = $1 AND status NOT IN ('completed', 'cancelled')`

	var count int
	err := r.db.QueryRowContext(ctx, query, jobExecutionID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to get incomplete tasks count: %w", err)
	}

	return count, nil
}

// GetMaxKeyspaceEnd returns the maximum keyspace_end value for a job
func (r *JobTaskRepository) GetMaxKeyspaceEnd(ctx context.Context, jobExecutionID uuid.UUID) (int64, error) {
	query := `
		SELECT COALESCE(MAX(keyspace_end), 0)
		FROM job_tasks
		WHERE job_execution_id = $1`

	var maxEnd int64
	err := r.db.QueryRowContext(ctx, query, jobExecutionID).Scan(&maxEnd)
	if err != nil {
		return 0, fmt.Errorf("failed to get max keyspace end: %w", err)
	}

	return maxEnd, nil
}

// GetMaxKeyspaceEndByLayer returns the maximum keyspace_end value for tasks in a specific increment layer.
// This is used to determine where the next task should start for keyspace-split jobs.
// Returns 0 if no tasks exist for the layer yet.
func (r *JobTaskRepository) GetMaxKeyspaceEndByLayer(ctx context.Context, layerID uuid.UUID) (int64, error) {
	query := `
		SELECT COALESCE(MAX(keyspace_end), 0)
		FROM job_tasks
		WHERE increment_layer_id = $1`

	var maxEnd int64
	err := r.db.QueryRowContext(ctx, query, layerID).Scan(&maxEnd)
	if err != nil {
		return 0, fmt.Errorf("failed to get max keyspace end for layer: %w", err)
	}

	return maxEnd, nil
}

// GetFailedTasksByJobExecution returns all failed tasks for a job execution
func (r *JobTaskRepository) GetFailedTasksByJobExecution(ctx context.Context, jobExecutionID uuid.UUID) ([]models.JobTask, error) {
	query := `
		SELECT 
			id, job_execution_id, agent_id, status, keyspace_start, keyspace_end,
			keyspace_processed, benchmark_speed, chunk_duration, assigned_at,
			started_at, completed_at, last_checkpoint, error_message,
			COALESCE(crack_count, 0) as crack_count,
			COALESCE(detailed_status, 'pending') as detailed_status,
			COALESCE(retry_count, 0) as retry_count
		FROM job_tasks
		WHERE job_execution_id = $1 AND status = 'failed'`

	rows, err := r.db.QueryContext(ctx, query, jobExecutionID)
	if err != nil {
		return nil, fmt.Errorf("failed to query failed tasks: %w", err)
	}
	defer rows.Close()

	var tasks []models.JobTask
	for rows.Next() {
		var task models.JobTask
		err := rows.Scan(
			&task.ID,
			&task.JobExecutionID,
			&task.AgentID,
			&task.Status,
			&task.KeyspaceStart,
			&task.KeyspaceEnd,
			&task.KeyspaceProcessed,
			&task.BenchmarkSpeed,
			&task.ChunkDuration,
			&task.AssignedAt,
			&task.StartedAt,
			&task.CompletedAt,
			&task.LastCheckpoint,
			&task.ErrorMessage,
			&task.CrackCount,
			&task.DetailedStatus,
			&task.RetryCount,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan task: %w", err)
		}
		tasks = append(tasks, task)
	}

	return tasks, nil
}

// UpdateTaskStatus updates both status and detailed_status fields
func (r *JobTaskRepository) UpdateTaskStatus(ctx context.Context, id uuid.UUID, status, detailedStatus string) error {
	query := `
		UPDATE job_tasks 
		SET status = $2, detailed_status = $3
		WHERE id = $1`

	_, err := r.db.ExecContext(ctx, query, id, status, detailedStatus)
	if err != nil {
		return fmt.Errorf("failed to update task status: %w", err)
	}

	return nil
}

// ResetTaskForRetry resets a task for retry by incrementing retry count and resetting status.
// When the task belongs to an increment layer and no other tasks for that layer remain
// active, the layer's status is also cascaded back to 'pending' inside the same transaction
// so the scheduler treats it as having available work.
func (r *JobTaskRepository) ResetTaskForRetry(ctx context.Context, id uuid.UUID) error {
	// First, get the current task details including both base and effective keyspace ranges
	// plus the increment_layer_id for the layer-cascade decision.
	var jobExecutionID uuid.UUID
	var keyspaceProcessed int64
	var keyspaceStart int64
	var keyspaceEnd int64
	var effectiveKeyspaceStart sql.NullInt64
	var effectiveKeyspaceEnd sql.NullInt64
	var incrementLayerID uuid.NullUUID
	err := r.db.QueryRowContext(ctx,
		"SELECT job_execution_id, keyspace_processed, keyspace_start, keyspace_end, "+
			"effective_keyspace_start, effective_keyspace_end, increment_layer_id FROM job_tasks WHERE id = $1",
		id).Scan(&jobExecutionID, &keyspaceProcessed, &keyspaceStart, &keyspaceEnd,
		&effectiveKeyspaceStart, &effectiveKeyspaceEnd, &incrementLayerID)
	if err != nil {
		return fmt.Errorf("failed to get task details: %w", err)
	}

	// Begin transaction to ensure atomicity
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	// Reset the task
	query := `
		UPDATE job_tasks
		SET
			status = 'pending',
			detailed_status = 'pending',
			retry_count = retry_count + 1,
			started_at = NULL,
			completed_at = NULL,
			error_message = NULL,
			keyspace_processed = 0,
			effective_keyspace_processed = 0,
			progress_percent = 0,
			agent_id = NULL,
			last_checkpoint = NULL,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`
	_, err = tx.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("failed to reset task for retry: %w", err)
	}

	// Subtract the processed keyspace from the job execution
	if keyspaceProcessed > 0 {
		updateJobQuery := `
			UPDATE job_executions
			SET processed_keyspace = processed_keyspace - $1,
			    updated_at = CURRENT_TIMESTAMP
			WHERE id = $2 AND processed_keyspace >= $1`
		_, err = tx.ExecContext(ctx, updateJobQuery, keyspaceProcessed, jobExecutionID)
		if err != nil {
			return fmt.Errorf("failed to update job processed keyspace: %w", err)
		}
	}

	// Cascade: if this was an increment-layer task and no other tasks for the same layer
	// remain active (running/assigned), reset the layer's status back to 'pending'.
	// The `status = 'running'` guard on the layer UPDATE ensures completed/failed/cancelled
	// layers are left untouched. The task we just reset is excluded from the active count
	// since its row in this transaction is already 'pending'.
	if incrementLayerID.Valid {
		var activeCount int
		err = tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM job_tasks WHERE increment_layer_id = $1 AND status IN ('running', 'assigned') AND id != $2",
			incrementLayerID.UUID, id).Scan(&activeCount)
		if err != nil {
			return fmt.Errorf("failed to count active tasks for layer cascade: %w", err)
		}
		if activeCount == 0 {
			_, err = tx.ExecContext(ctx,
				"UPDATE job_increment_layers SET status = 'pending', updated_at = CURRENT_TIMESTAMP WHERE id = $1 AND status = 'running'",
				incrementLayerID.UUID)
			if err != nil {
				return fmt.Errorf("failed to cascade layer reset to pending: %w", err)
			}
		}
	}

	// Note: Job-level progress is now calculated by the polling service (JobProgressCalculationService)
	// which runs every 2 seconds and recalculates from task data. No manual decrement needed.

	// Commit transaction
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

// UpdateTaskWithCracks updates a task with crack count and detailed status
func (r *JobTaskRepository) UpdateTaskWithCracks(ctx context.Context, id uuid.UUID, crackCount int, detailedStatus string) error {
	status := "completed"
	if crackCount > 0 {
		detailedStatus = "completed_with_cracks"
	} else if detailedStatus == "" {
		detailedStatus = "completed_no_cracks"
	}

	query := `
		UPDATE job_tasks
		SET
			status = $2,
			detailed_status = $3,
			crack_count = $4,
			completed_at = CURRENT_TIMESTAMP,
			cracking_completed_at = COALESCE(cracking_completed_at, CURRENT_TIMESTAMP)
		WHERE id = $1`

	_, err := r.db.ExecContext(ctx, query, id, status, detailedStatus, crackCount)
	if err != nil {
		return fmt.Errorf("failed to update task with cracks: %w", err)
	}

	return nil
}

// UpdateCrackCount increments the crack count for a task
func (r *JobTaskRepository) UpdateCrackCount(ctx context.Context, id uuid.UUID, additionalCracks int) error {
	if additionalCracks <= 0 {
		return nil // Nothing to update
	}

	query := `
		UPDATE job_tasks 
		SET 
			crack_count = COALESCE(crack_count, 0) + $2,
			detailed_status = CASE 
				WHEN COALESCE(crack_count, 0) + $2 > 0 THEN 'running'
				ELSE detailed_status
			END,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	_, err := r.db.ExecContext(ctx, query, id, additionalCracks)
	if err != nil {
		return fmt.Errorf("failed to update crack count: %w", err)
	}

	return nil
}

// UpdateCrackCountTx updates the crack count for a task within a transaction
func (r *JobTaskRepository) UpdateCrackCountTx(tx *sql.Tx, id uuid.UUID, additionalCracks int) error {
	if additionalCracks <= 0 {
		return nil // Nothing to update
	}

	query := `
		UPDATE job_tasks 
		SET 
			crack_count = COALESCE(crack_count, 0) + $2,
			detailed_status = CASE 
				WHEN COALESCE(crack_count, 0) + $2 > 0 THEN 'running'
				ELSE detailed_status
			END,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	_, err := tx.ExecContext(context.Background(), query, id, additionalCracks)
	if err != nil {
		return fmt.Errorf("failed to update crack count: %w", err)
	}

	return nil
}

// IncrementPotfileEntriesAddedTx increments the potfile_entries_added counter for a task within a transaction
func (r *JobTaskRepository) IncrementPotfileEntriesAddedTx(tx *sql.Tx, id uuid.UUID) error {
	query := `
		UPDATE job_tasks 
		SET 
			potfile_entries_added = COALESCE(potfile_entries_added, 0) + 1,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	_, err := tx.ExecContext(context.Background(), query, id)
	if err != nil {
		return fmt.Errorf("failed to increment potfile entries added: %w", err)
	}

	return nil
}

// GetActiveTaskForAgentAndHashlist finds the active task for a specific agent and hashlist
func (r *JobTaskRepository) GetActiveTaskForAgentAndHashlist(ctx context.Context, agentID int, hashlistID int64) (*models.JobTask, error) {
	query := `
		SELECT
			jt.id, jt.job_execution_id, jt.agent_id, jt.status, jt.priority,
			jt.attack_cmd, jt.keyspace_start, jt.keyspace_end, jt.keyspace_processed,
			jt.progress_percent, jt.benchmark_speed, jt.average_speed, jt.chunk_duration,
			jt.created_at, jt.assigned_at, jt.started_at, jt.completed_at, jt.updated_at,
			jt.last_checkpoint, jt.error_message, jt.crack_count, jt.detailed_status,
			jt.retry_count
		FROM job_tasks jt
		JOIN job_executions je ON jt.job_execution_id = je.id
		WHERE jt.agent_id = $1
		  AND je.hashlist_id = $2
		  AND jt.status IN ('running', 'assigned')
		ORDER BY jt.assigned_at DESC
		LIMIT 1`

	var task models.JobTask
	var attackCmd sql.NullString
	err := r.db.QueryRowContext(ctx, query, agentID, hashlistID).Scan(
		&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status, &task.Priority,
		&attackCmd, &task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
		&task.ProgressPercent, &task.BenchmarkSpeed, &task.AverageSpeed, &task.ChunkDuration,
		&task.CreatedAt, &task.AssignedAt, &task.StartedAt, &task.CompletedAt, &task.UpdatedAt,
		&task.LastCheckpoint, &task.ErrorMessage, &task.CrackCount, &task.DetailedStatus,
		&task.RetryCount,
	)

	if err == sql.ErrNoRows {
		return nil, nil // No active task found
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get active task: %w", err)
	}
	task.AttackCmd = nullStringToPtr(attackCmd)

	return &task, nil
}

// GetActiveTaskForAgentAndHashlistTx finds the active task within a transaction
func (r *JobTaskRepository) GetActiveTaskForAgentAndHashlistTx(tx *sql.Tx, agentID int, hashlistID int64) (*models.JobTask, error) {
	query := `
		SELECT
			jt.id, jt.job_execution_id, jt.agent_id, jt.status, jt.priority,
			jt.attack_cmd, jt.keyspace_start, jt.keyspace_end, jt.keyspace_processed,
			jt.progress_percent, jt.benchmark_speed, jt.average_speed, jt.chunk_duration,
			jt.created_at, jt.assigned_at, jt.started_at, jt.completed_at, jt.updated_at,
			jt.last_checkpoint, jt.error_message, jt.crack_count, jt.detailed_status,
			jt.retry_count
		FROM job_tasks jt
		JOIN job_executions je ON jt.job_execution_id = je.id
		WHERE jt.agent_id = $1
		  AND je.hashlist_id = $2
		  AND jt.status IN ('running', 'assigned')
		ORDER BY jt.assigned_at DESC
		LIMIT 1`

	var task models.JobTask
	var attackCmd sql.NullString
	err := tx.QueryRowContext(context.Background(), query, agentID, hashlistID).Scan(
		&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status, &task.Priority,
		&attackCmd, &task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
		&task.ProgressPercent, &task.BenchmarkSpeed, &task.AverageSpeed, &task.ChunkDuration,
		&task.CreatedAt, &task.AssignedAt, &task.StartedAt, &task.CompletedAt, &task.UpdatedAt,
		&task.LastCheckpoint, &task.ErrorMessage, &task.CrackCount, &task.DetailedStatus,
		&task.RetryCount,
	)

	if err == sql.ErrNoRows {
		return nil, nil // No active task found
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get active task: %w", err)
	}
	task.AttackCmd = nullStringToPtr(attackCmd)

	return &task, nil
}

// GetActiveAgentCountByJob returns the number of agents actively working on a job
func (r *JobTaskRepository) GetActiveAgentCountByJob(ctx context.Context, jobExecutionID uuid.UUID) (int, error) {
	query := `
		SELECT COUNT(DISTINCT agent_id) 
		FROM job_tasks 
		WHERE job_execution_id = $1 
		  AND status IN ('running', 'assigned')
		  AND agent_id IS NOT NULL`

	var count int
	err := r.db.QueryRowContext(ctx, query, jobExecutionID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to get active agent count: %w", err)
	}

	return count, nil
}

// GetTaskCountByJobExecution returns the total number of tasks for a job execution
func (r *JobTaskRepository) GetTaskCountByJobExecution(ctx context.Context, jobExecutionID uuid.UUID) (int, error) {
	query := `
		SELECT COUNT(*) 
		FROM job_tasks 
		WHERE job_execution_id = $1`

	var count int
	err := r.db.QueryRowContext(ctx, query, jobExecutionID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to get task count: %w", err)
	}

	return count, nil
}

// GetActiveTasksCount returns the number of active tasks (running or assigned) for a job
func (r *JobTaskRepository) GetActiveTasksCount(ctx context.Context, jobExecutionID uuid.UUID) (int, error) {
	query := `
		SELECT COUNT(*)
		FROM job_tasks
		WHERE job_execution_id = $1
		  AND status IN ('running', 'assigned')`

	var count int
	err := r.db.QueryRowContext(ctx, query, jobExecutionID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to get active tasks count: %w", err)
	}

	return count, nil
}

// GetActiveTaskCountByLayer returns the number of active tasks (running or assigned) for an
// increment layer. Used by the cascade in handleAgentShutdown / ResetTaskForRetry to decide
// whether resetting one task should also reset the parent layer's status.
// "Active" matches GetActiveTasksCount (job-level) — running and assigned only. Tasks in
// reconnect_pending are NOT counted; when they transition (back to running on reconnect, or
// to pending after grace expires), the appropriate cascade re-evaluates layer status.
func (r *JobTaskRepository) GetActiveTaskCountByLayer(ctx context.Context, layerID uuid.UUID) (int, error) {
	query := `
		SELECT COUNT(*)
		FROM job_tasks
		WHERE increment_layer_id = $1
		  AND status IN ('running', 'assigned')`

	var count int
	err := r.db.QueryRowContext(ctx, query, layerID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to get active task count for layer: %w", err)
	}

	return count, nil
}

// GetCompletedTaskCount returns the number of completed tasks for a job execution
func (r *JobTaskRepository) GetCompletedTaskCount(ctx context.Context, jobExecutionID uuid.UUID) (int, error) {
	query := `
		SELECT COUNT(*)
		FROM job_tasks
		WHERE job_execution_id = $1
		  AND status = 'completed'`

	var count int
	err := r.db.QueryRowContext(ctx, query, jobExecutionID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to get completed tasks count: %w", err)
	}

	return count, nil
}

// GetTasksByStatuses retrieves tasks with specific statuses
func (r *JobTaskRepository) GetTasksByStatuses(ctx context.Context, statuses []string) ([]models.JobTask, error) {
	if len(statuses) == 0 {
		return []models.JobTask{}, nil
	}

	// Build placeholders for IN clause
	placeholders := make([]string, len(statuses))
	args := make([]interface{}, len(statuses))
	for i, status := range statuses {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args[i] = status
	}

	// The crack-handshake counters are selected because the stale-processing
	// backstop (services/job_cleanup_service.go) reports them in the
	// failure_reason it persists when it abandons a task. Omitting them left
	// every abandoned task permanently labelled "expected 0, received 0" —
	// exactly the kind of misleading persisted diagnostic this sweep exists to
	// replace.
	query := fmt.Sprintf(`
		SELECT
			id, job_execution_id, agent_id, status,
			keyspace_start, keyspace_end, keyspace_processed,
			benchmark_speed, chunk_duration, assigned_at,
			started_at, completed_at, last_checkpoint, error_message,
			created_at, updated_at, retry_count,
			COALESCE(expected_crack_count, 0), COALESCE(received_crack_count, 0),
			COALESCE(batches_complete_signaled, false)
		FROM job_tasks
		WHERE status IN (%s)
		ORDER BY created_at ASC`, strings.Join(placeholders, ", "))

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to get tasks by statuses: %w", err)
	}
	defer rows.Close()

	var tasks []models.JobTask
	for rows.Next() {
		var task models.JobTask
		err := rows.Scan(
			&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status,
			&task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
			&task.BenchmarkSpeed, &task.ChunkDuration, &task.AssignedAt,
			&task.StartedAt, &task.CompletedAt, &task.LastCheckpoint, &task.ErrorMessage,
			&task.CreatedAt, &task.UpdatedAt, &task.RetryCount,
			&task.ExpectedCrackCount, &task.ReceivedCrackCount, &task.BatchesCompleteSignaled,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job task: %w", err)
		}
		tasks = append(tasks, task)
	}

	return tasks, nil
}

// GetNextChunkNumber returns the next chunk number for a job execution
// Chunk numbers are sequential per job (1, 2, 3, ...)
func (r *JobTaskRepository) GetNextChunkNumber(ctx context.Context, jobExecutionID uuid.UUID) (int, error) {
	query := `
		SELECT COALESCE(MAX(chunk_number), 0) + 1
		FROM job_tasks
		WHERE job_execution_id = $1`

	var nextNumber int
	err := r.db.QueryRowContext(ctx, query, jobExecutionID).Scan(&nextNumber)
	if err != nil {
		return 0, fmt.Errorf("failed to get next chunk number: %w", err)
	}

	return nextNumber, nil
}

// GetReconnectPendingTasksByAgent retrieves all reconnect_pending tasks for a specific agent
func (r *JobTaskRepository) GetReconnectPendingTasksByAgent(ctx context.Context, agentID int) ([]models.JobTask, error) {
	query := `
		SELECT 
			id, job_execution_id, agent_id, status, priority,
			attack_cmd, keyspace_start, keyspace_end, keyspace_processed,
			progress_percent, benchmark_speed, chunk_duration,
			created_at, assigned_at, started_at, completed_at, updated_at,
			last_checkpoint, error_message, crack_count, detailed_status,
			retry_count, chunk_number,
			effective_keyspace_start, effective_keyspace_end, effective_keyspace_processed
		FROM job_tasks
		WHERE agent_id = $1 AND status = $2
		ORDER BY created_at ASC`

	rows, err := r.db.QueryContext(ctx, query, agentID, models.JobTaskStatusReconnectPending)
	if err != nil {
		return nil, fmt.Errorf("failed to get reconnect_pending tasks for agent: %w", err)
	}
	defer rows.Close()

	var tasks []models.JobTask
	for rows.Next() {
		var task models.JobTask
		var attackCmd sql.NullString
		var chunkNumber sql.NullInt32
		err := rows.Scan(
			&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status, &task.Priority,
			&attackCmd, &task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
			&task.ProgressPercent, &task.BenchmarkSpeed, &task.ChunkDuration,
			&task.CreatedAt, &task.AssignedAt, &task.StartedAt, &task.CompletedAt, &task.UpdatedAt,
			&task.LastCheckpoint, &task.ErrorMessage, &task.CrackCount, &task.DetailedStatus,
			&task.RetryCount, &chunkNumber,
			&task.EffectiveKeyspaceStart, &task.EffectiveKeyspaceEnd, &task.EffectiveKeyspaceProcessed,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job task: %w", err)
		}
		task.AttackCmd = nullStringToPtr(attackCmd)
		task.ChunkNumber = nullInt32ToIntPtr(chunkNumber)
		tasks = append(tasks, task)
	}

	return tasks, nil
}

// GetTasksByChunkNumber retrieves tasks by job execution ID and chunk number
// Useful for user queries like "show me chunk 5 for job X"
func (r *JobTaskRepository) GetTasksByChunkNumber(ctx context.Context, jobExecutionID uuid.UUID, chunkNumber int) ([]models.JobTask, error) {
	query := `
		SELECT 
			id, job_execution_id, agent_id, status, priority,
			attack_cmd, keyspace_start, keyspace_end, keyspace_processed,
			progress_percent, benchmark_speed, chunk_duration,
			created_at, assigned_at, started_at, completed_at, updated_at,
			last_checkpoint, error_message, crack_count, detailed_status,
			retry_count, chunk_number
		FROM job_tasks
		WHERE job_execution_id = $1 AND chunk_number = $2
		ORDER BY created_at ASC`

	rows, err := r.db.QueryContext(ctx, query, jobExecutionID, chunkNumber)
	if err != nil {
		return nil, fmt.Errorf("failed to get tasks by chunk number: %w", err)
	}
	defer rows.Close()

	var tasks []models.JobTask
	for rows.Next() {
		var task models.JobTask
		var attackCmd sql.NullString
		var chunkNumber sql.NullInt32
		err := rows.Scan(
			&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status, &task.Priority,
			&attackCmd, &task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
			&task.ProgressPercent, &task.BenchmarkSpeed, &task.ChunkDuration,
			&task.CreatedAt, &task.AssignedAt, &task.StartedAt, &task.CompletedAt, &task.UpdatedAt,
			&task.LastCheckpoint, &task.ErrorMessage, &task.CrackCount, &task.DetailedStatus,
			&task.RetryCount, &chunkNumber,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan task: %w", err)
		}
		task.AttackCmd = nullStringToPtr(attackCmd)
		task.ChunkNumber = nullInt32ToIntPtr(chunkNumber)
		tasks = append(tasks, task)
	}

	return tasks, nil
}

// GetRetriableErrorTask gets a task in error state that can be retried
func (r *JobTaskRepository) GetRetriableErrorTask(ctx context.Context, jobExecutionID uuid.UUID, maxRetries int) (*models.JobTask, error) {
	query := `
		SELECT id, job_execution_id, agent_id, status, priority, attack_cmd,
			keyspace_start, keyspace_end, keyspace_processed, progress_percent,
			benchmark_speed, chunk_duration, created_at, assigned_at, started_at, 
			completed_at, updated_at, last_checkpoint, error_message, crack_count, 
			detailed_status, retry_count, chunk_number
		FROM job_tasks
		WHERE job_execution_id = $1 
			AND status = 'error' 
			AND retry_count < $2
		ORDER BY created_at ASC
		LIMIT 1`

	var task models.JobTask
	var attackCmd sql.NullString
	var chunkNumber sql.NullInt32
	err := r.db.QueryRowContext(ctx, query, jobExecutionID, maxRetries).Scan(
		&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status, &task.Priority,
		&attackCmd, &task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
		&task.ProgressPercent, &task.BenchmarkSpeed, &task.ChunkDuration,
		&task.CreatedAt, &task.AssignedAt, &task.StartedAt, &task.CompletedAt, &task.UpdatedAt,
		&task.LastCheckpoint, &task.ErrorMessage, &task.CrackCount, &task.DetailedStatus,
		&task.RetryCount, &chunkNumber,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get retriable error task: %w", err)
	}
	task.AttackCmd = nullStringToPtr(attackCmd)
	task.ChunkNumber = nullInt32ToIntPtr(chunkNumber)

	return &task, nil
}

// GetStalePendingTask gets a pending task that hasn't been updated in the specified duration
func (r *JobTaskRepository) GetStalePendingTask(ctx context.Context, jobExecutionID uuid.UUID, staleDuration time.Duration) (*models.JobTask, error) {
	cutoffTime := time.Now().Add(-staleDuration)
	query := `
		SELECT id, job_execution_id, agent_id, status, priority, attack_cmd,
			keyspace_start, keyspace_end, keyspace_processed, progress_percent,
			benchmark_speed, chunk_duration, created_at, assigned_at, started_at, 
			completed_at, updated_at, last_checkpoint, error_message, crack_count, 
			detailed_status, retry_count, chunk_number
		FROM job_tasks
		WHERE job_execution_id = $1 
			AND status IN ('pending', 'running')
			AND agent_id IS NOT NULL
			AND (last_checkpoint IS NULL OR last_checkpoint < $2)
			AND assigned_at < $2
		ORDER BY created_at ASC
		LIMIT 1`

	var task models.JobTask
	var attackCmd sql.NullString
	var chunkNumber sql.NullInt32
	err := r.db.QueryRowContext(ctx, query, jobExecutionID, cutoffTime).Scan(
		&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status, &task.Priority,
		&attackCmd, &task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
		&task.ProgressPercent, &task.BenchmarkSpeed, &task.ChunkDuration,
		&task.CreatedAt, &task.AssignedAt, &task.StartedAt, &task.CompletedAt, &task.UpdatedAt,
		&task.LastCheckpoint, &task.ErrorMessage, &task.CrackCount, &task.DetailedStatus,
		&task.RetryCount, &chunkNumber,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get stale pending task: %w", err)
	}
	task.AttackCmd = nullStringToPtr(attackCmd)
	task.ChunkNumber = nullInt32ToIntPtr(chunkNumber)

	return &task, nil
}

// GetUnassignedPendingTask gets a pending task that hasn't been assigned to any agent
func (r *JobTaskRepository) GetUnassignedPendingTask(ctx context.Context, jobExecutionID uuid.UUID) (*models.JobTask, error) {
	query := `
		SELECT id, job_execution_id, agent_id, status, priority, attack_cmd,
			keyspace_start, keyspace_end, keyspace_processed, progress_percent,
			benchmark_speed, chunk_duration, created_at, assigned_at, started_at, 
			completed_at, updated_at, last_checkpoint, error_message, crack_count, 
			detailed_status, retry_count, chunk_number
		FROM job_tasks
		WHERE job_execution_id = $1 
			AND status = 'pending'
			AND agent_id IS NULL
		ORDER BY created_at ASC
		LIMIT 1`

	var task models.JobTask
	var attackCmd sql.NullString
	var chunkNumber sql.NullInt32
	err := r.db.QueryRowContext(ctx, query, jobExecutionID).Scan(
		&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status, &task.Priority,
		&attackCmd, &task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
		&task.ProgressPercent, &task.BenchmarkSpeed, &task.ChunkDuration,
		&task.CreatedAt, &task.AssignedAt, &task.StartedAt, &task.CompletedAt, &task.UpdatedAt,
		&task.LastCheckpoint, &task.ErrorMessage, &task.CrackCount, &task.DetailedStatus,
		&task.RetryCount, &chunkNumber,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get unassigned pending task: %w", err)
	}
	task.AttackCmd = nullStringToPtr(attackCmd)
	task.ChunkNumber = nullInt32ToIntPtr(chunkNumber)

	return &task, nil
}

// AssignTaskToAgent assigns a pending task to an agent
func (r *JobTaskRepository) AssignTaskToAgent(ctx context.Context, taskID uuid.UUID, agentID int) error {
	query := `
		UPDATE job_tasks 
		SET status = 'assigned', 
		    agent_id = $2,
		    assigned_at = CURRENT_TIMESTAMP,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND status = 'pending'`

	result, err := r.db.ExecContext(ctx, query, taskID, agentID)
	if err != nil {
		return fmt.Errorf("failed to assign task to agent: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return fmt.Errorf("task not found or not in pending status")
	}

	return nil
}

// GetTasksByAgentAndStatus gets all tasks for a specific agent with a given status
func (r *JobTaskRepository) GetTasksByAgentAndStatus(ctx context.Context, agentID int, status models.JobTaskStatus) ([]uuid.UUID, error) {
	query := `
		SELECT id
		FROM job_tasks
		WHERE agent_id = $1 AND status = $2
		ORDER BY created_at DESC`

	rows, err := r.db.QueryContext(ctx, query, agentID, status)
	if err != nil {
		return nil, fmt.Errorf("failed to get tasks by agent and status: %w", err)
	}
	defer rows.Close()

	var taskIDs []uuid.UUID
	for rows.Next() {
		var taskID uuid.UUID
		if err := rows.Scan(&taskID); err != nil {
			return nil, fmt.Errorf("failed to scan task ID: %w", err)
		}
		taskIDs = append(taskIDs, taskID)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating rows: %w", err)
	}

	return taskIDs, nil
}

// UpdateTaskEffectiveKeyspace updates the effective keyspace for a task with actual values from hashcat
func (r *JobTaskRepository) UpdateTaskEffectiveKeyspace(ctx context.Context, taskID uuid.UUID, effectiveKeyspaceStart, effectiveKeyspaceEnd models.BigInt) error {
	query := `
		UPDATE job_tasks
		SET effective_keyspace_start = $2,
		    effective_keyspace_end = $3,
		    is_actual_keyspace = true,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, taskID, effectiveKeyspaceStart, effectiveKeyspaceEnd)
	if err != nil {
		return fmt.Errorf("failed to update task effective keyspace: %w", err)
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

// UpdateTaskEffectiveKeyspaceWithChunkSize updates effective keyspace values and stores the actual chunk size
// This enables self-correcting cascade updates for subsequent chunks
func (r *JobTaskRepository) UpdateTaskEffectiveKeyspaceWithChunkSize(ctx context.Context, taskID uuid.UUID, effectiveKeyspaceStart, effectiveKeyspaceEnd, chunkActualKeyspace models.BigInt) error {
	query := `
		UPDATE job_tasks
		SET effective_keyspace_start = $2,
		    effective_keyspace_end = $3,
		    chunk_actual_keyspace = $4,
		    is_actual_keyspace = true,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, taskID, effectiveKeyspaceStart, effectiveKeyspaceEnd, chunkActualKeyspace)
	if err != nil {
		return fmt.Errorf("failed to update task effective keyspace with chunk size: %w", err)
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

// CalculateAndStoreAverageSpeed calculates the time-weighted average speed for a task and stores it
func (r *JobTaskRepository) CalculateAndStoreAverageSpeed(ctx context.Context, taskID uuid.UUID) error {
	// Query all speed metrics for this task from agent_performance_metrics
	query := `
		SELECT value, timestamp
		FROM agent_performance_metrics
		WHERE task_id = $1
		  AND metric_type = 'hash_rate'
		  AND aggregation_level = 'realtime'
		ORDER BY timestamp ASC`

	rows, err := r.db.QueryContext(ctx, query, taskID)
	if err != nil {
		return fmt.Errorf("failed to query speed metrics: %w", err)
	}
	defer rows.Close()

	var metrics []struct {
		Speed     float64
		Timestamp time.Time
	}

	for rows.Next() {
		var m struct {
			Speed     float64
			Timestamp time.Time
		}
		err := rows.Scan(&m.Speed, &m.Timestamp)
		if err != nil {
			return fmt.Errorf("failed to scan metric: %w", err)
		}
		metrics = append(metrics, m)
	}

	if len(metrics) == 0 {
		// No metrics recorded, cannot calculate average
		return nil
	}

	// Calculate time-weighted average
	var totalWeightedSpeed float64
	var totalDuration float64

	for i := 0; i < len(metrics)-1; i++ {
		duration := metrics[i+1].Timestamp.Sub(metrics[i].Timestamp).Seconds()
		totalWeightedSpeed += metrics[i].Speed * duration
		totalDuration += duration
	}

	// For the last metric, use a reasonable duration (e.g., 10 seconds) or until now
	if len(metrics) > 0 {
		lastDuration := 10.0 // Default 10 seconds for last measurement
		// Or use time until now if task just completed
		timeSinceLast := time.Since(metrics[len(metrics)-1].Timestamp).Seconds()
		if timeSinceLast < 60 { // If less than 60 seconds ago, use actual time
			lastDuration = timeSinceLast
		}
		totalWeightedSpeed += metrics[len(metrics)-1].Speed * lastDuration
		totalDuration += lastDuration
	}

	var averageSpeed int64
	if totalDuration > 0 {
		averageSpeed = int64(totalWeightedSpeed / totalDuration)
	}

	// Update the task with the calculated average speed
	updateQuery := `
		UPDATE job_tasks
		SET average_speed = $1,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $2`

	_, err = r.db.ExecContext(ctx, updateQuery, averageSpeed, taskID)
	if err != nil {
		return fmt.Errorf("failed to update average speed: %w", err)
	}

	return nil
}

// GetTaskCountForJob returns the number of tasks (all statuses) for a job
func (r *JobTaskRepository) GetTaskCountForJob(ctx context.Context, jobExecutionID uuid.UUID) (int, error) {
	query := `SELECT COUNT(*) FROM job_tasks WHERE job_execution_id = $1`

	var count int
	err := r.db.QueryRowContext(ctx, query, jobExecutionID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to get task count: %w", err)
	}

	return count, nil
}

// SetTaskProcessing marks a task as processing with expected crack count from final progress message
// Also sets cracking_completed_at to mark when hashcat finished for this task
//
// Terminal-status guard: this UPDATE must NEVER move a task backwards out of
// 'completed'/'cancelled'/'failed'. Without the guard it resurrected tasks:
// HashlistCompletionService.completeJob reconciles sibling tasks to 'cancelled'
// when the hashlist is fully cracked, and a job_progress message carrying
// hashcat status 6 (all hashes cracked) — delivered on its own goroutine, with
// no ordering against that reconciliation — would land ~1s later and drag the
// row back to 'processing'. Nothing ever moves it out again, so the task sits
// in 'processing' until the agent disconnects and it is failed. (The live
// incident row's cracking_completed_at timestamp, set only here, is the
// fingerprint of exactly that resurrection.)
func (r *JobTaskRepository) SetTaskProcessing(ctx context.Context, taskID uuid.UUID, expectedCracks int) error {
	// expected_crack_count is set monotonically (GREATEST): several paths report
	// this count (status-6 progress, keyspace-exhausted progress, the
	// crack_batches_complete signal) and they can arrive in any order. A later one
	// carrying 0 (e.g. a fast/large crack whose recovered count the final status
	// message under-reports) must never erase a real count an earlier path already
	// recorded — doing so would reopen the "completes while still ingesting" bug.
	query := `
		UPDATE job_tasks
		SET status = $2,
		    expected_crack_count = GREATEST(COALESCE(expected_crack_count, 0), $3),
		    cracking_completed_at = CURRENT_TIMESTAMP,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1
		  AND status NOT IN ('completed', 'cancelled', 'failed')`

	result, err := r.db.ExecContext(ctx, query, taskID, models.JobTaskStatusProcessing, expectedCracks)
	if err != nil {
		return fmt.Errorf("failed to set task processing: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		// Disambiguate: row missing vs. guard rejected. Same shape as
		// UpdateProgress above. Callers must be able to tell "unknown task"
		// (ignore it) from "this message lost a race" (ACK, do not resurrect),
		// so we pay one cheap SELECT on the miss path only.
		var currentStatus string
		checkErr := r.db.QueryRowContext(ctx, `SELECT status FROM job_tasks WHERE id = $1`, taskID).Scan(&currentStatus)
		if checkErr == sql.ErrNoRows {
			return ErrNotFound
		}
		if checkErr != nil {
			return fmt.Errorf("failed to read task status after guarded update miss: %w", checkErr)
		}
		return fmt.Errorf("cannot set task %s to processing, status is %q: %w", taskID, currentStatus, ErrTaskTerminal)
	}

	debug.Log("Set task to processing status", map[string]interface{}{
		"task_id":         taskID,
		"expected_cracks": expectedCracks,
	})

	return nil
}

// SetCrackingCompleted sets the cracking_completed_at timestamp for a task
// This marks when hashcat finished for this task (enters processing state)
func (r *JobTaskRepository) SetCrackingCompleted(ctx context.Context, taskID uuid.UUID) error {
	query := `
		UPDATE job_tasks
		SET cracking_completed_at = CURRENT_TIMESTAMP,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, taskID)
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

// UpdateExpectedCrackCount updates the expected crack count for a task
// This is used when requesting crack retransmit after outfile delete rejection
func (r *JobTaskRepository) UpdateExpectedCrackCount(ctx context.Context, taskID uuid.UUID, expectedCount int) error {
	query := `
		UPDATE job_tasks
		SET expected_crack_count = $2,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, taskID, expectedCount)
	if err != nil {
		return fmt.Errorf("failed to update expected crack count: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	debug.Log("Updated expected crack count", map[string]interface{}{
		"task_id":        taskID,
		"expected_count": expectedCount,
	})

	return nil
}

// IncrementReceivedCrackCount increments the received crack count as batches arrive
func (r *JobTaskRepository) IncrementReceivedCrackCount(ctx context.Context, taskID uuid.UUID, count int) error {
	if count <= 0 {
		return nil // Nothing to update
	}

	query := `
		UPDATE job_tasks
		SET received_crack_count = COALESCE(received_crack_count, 0) + $2,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, taskID, count)
	if err != nil {
		return fmt.Errorf("failed to increment received crack count: %w", err)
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

// SetReceivedCrackCount reconciles received_crack_count to an authoritative
// absolute value instead of incrementing it.
//
// Why this exists: the retransmit path does NOT process crack batches per
// message. handleRetransmitBatch merely COLLECTS each batch in memory so the
// whole outfile can be deduped against the DB in one pass, so it never calls
// IncrementReceivedCrackCount — received_crack_count stays at whatever the
// original (failed) delivery left it at, usually 0. Once
// processRetransmitCompletion has verified the entire outfile it holds the
// only trustworthy count in the system, and it must write that count here.
// Without this reconciliation CheckTaskReadyToComplete can never return true
// for a task recovered by retransmit, and the task is stranded in 'processing'
// until an agent disconnect fails it.
//
// GREATEST (not a plain assignment) because a normal-path crack batch may be
// in flight on another goroutine and may already have incremented the counter
// past our value; lowering it would re-open a handshake that is genuinely
// satisfied. The counter is monotonic by construction, so taking the max is
// always the safe merge.
func (r *JobTaskRepository) SetReceivedCrackCount(ctx context.Context, taskID uuid.UUID, count int) error {
	query := `
		UPDATE job_tasks
		SET received_crack_count = GREATEST(COALESCE(received_crack_count, 0), $2::int),
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, taskID, count)
	if err != nil {
		return fmt.Errorf("failed to set received crack count: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	debug.Log("Reconciled received crack count", map[string]interface{}{
		"task_id": taskID,
		"count":   count,
	})

	return nil
}

// MarkBatchesComplete signals that agent has finished sending all crack batches
func (r *JobTaskRepository) MarkBatchesComplete(ctx context.Context, taskID uuid.UUID) error {
	query := `
		UPDATE job_tasks
		SET batches_complete_signaled = true,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, taskID)
	if err != nil {
		return fmt.Errorf("failed to mark batches complete: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return ErrNotFound
	}

	debug.Log("Marked batches complete for task", map[string]interface{}{
		"task_id": taskID,
	})

	return nil
}

/*
 * IncrementUnrecoverableCrackCount records cracks that ARRIVED but could not be
 * persisted, after retries, for a reason that will not change.
 *
 * Deliberately NOT IncrementReceivedCrackCount. That counter means "cracks we
 * hold", and it is what the retransmit decision and the completion handshake
 * read; bumping it for cracks that were thrown away would let the task complete
 * looking healthy while silently missing passwords. Counting them here instead
 * keeps the loss explicit and lets CheckTaskHandshakeUnsatisfiable prove the
 * handshake is over rather than waiting for it to time out.
 */
func (r *JobTaskRepository) IncrementUnrecoverableCrackCount(ctx context.Context, taskID uuid.UUID, count int) error {
	if count <= 0 {
		return nil // Nothing to record.
	}

	result, err := r.db.ExecContext(ctx, `
		UPDATE job_tasks
		SET unrecoverable_crack_count = COALESCE(unrecoverable_crack_count, 0) + $2,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $1`, taskID, count)
	if err != nil {
		return fmt.Errorf("failed to increment unrecoverable crack count: %w", err)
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

/*
 * CheckTaskHandshakeUnsatisfiable reports whether this task's crack handshake
 * can NEVER complete, so waiting for it is pointless.
 *
 * The condition is a proof, not a heuristic: the agent has signalled it sent
 * everything it had, and every crack it sent has now been accounted for as
 * either persisted or permanently rejected — yet the persisted count is still
 * short. No further batch can arrive to close that gap, and retransmitting
 * cannot help, because a batch rejected for a deterministic reason is rejected
 * identically every time.
 *
 * Returning the lost count as well as the verdict so the caller can say HOW MANY
 * passwords went missing. "Abandoned the handshake" without a number is not
 * something an operator can weigh.
 */
func (r *JobTaskRepository) CheckTaskHandshakeUnsatisfiable(ctx context.Context, taskID uuid.UUID) (bool, int, error) {
	var expected, received, unrecoverable int
	var signaled bool

	err := r.db.QueryRowContext(ctx, `
		SELECT
			COALESCE(expected_crack_count, 0),
			COALESCE(received_crack_count, 0),
			COALESCE(unrecoverable_crack_count, 0),
			COALESCE(batches_complete_signaled, false)
		FROM job_tasks
		WHERE id = $1`, taskID).Scan(&expected, &received, &unrecoverable, &signaled)
	if err == sql.ErrNoRows {
		return false, 0, ErrNotFound
	}
	if err != nil {
		return false, 0, fmt.Errorf("failed to check task handshake: %w", err)
	}

	// Nothing was rejected, so the ordinary rules apply: anything still missing
	// may yet arrive, and the retransmit path is the right response to that.
	if unrecoverable <= 0 {
		return false, 0, nil
	}
	// Still short of what the agent said it sent even counting the rejects, so
	// batches remain genuinely outstanding. Not provable yet.
	if !signaled || received+unrecoverable < expected {
		return false, unrecoverable, nil
	}
	// Already satisfiable on persisted cracks alone — CheckTaskReadyToComplete
	// owns this case, and completing is better than abandoning.
	if received >= expected {
		return false, unrecoverable, nil
	}

	return true, unrecoverable, nil
}

// CheckTaskReadyToComplete checks if a task has received all expected crack batches
// Returns true if received_crack_count >= expected_crack_count AND batches_complete_signaled
func (r *JobTaskRepository) CheckTaskReadyToComplete(ctx context.Context, taskID uuid.UUID) (bool, error) {
	query := `
		SELECT
			COALESCE(expected_crack_count, 0) as expected,
			COALESCE(received_crack_count, 0) as received,
			COALESCE(batches_complete_signaled, false) as signaled
		FROM job_tasks
		WHERE id = $1`

	var expected, received int
	var signaled bool

	err := r.db.QueryRowContext(ctx, query, taskID).Scan(&expected, &received, &signaled)
	if err == sql.ErrNoRows {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("failed to check task ready to complete: %w", err)
	}

	// Task is ready if:
	// 1. Agent signaled all batches sent
	// 2. We received at least as many cracks as expected
	ready := signaled && received >= expected

	debug.Log("Checked task ready to complete", map[string]interface{}{
		"task_id":  taskID,
		"expected": expected,
		"received": received,
		"signaled": signaled,
		"ready":    ready,
	})

	return ready, nil
}

// GetProcessingTasksForJob retrieves all tasks in processing status for a job
func (r *JobTaskRepository) GetProcessingTasksForJob(ctx context.Context, jobExecutionID uuid.UUID) ([]*models.JobTask, error) {
	query := `
		SELECT
			id, job_execution_id, agent_id, status, priority,
			attack_cmd, keyspace_start, keyspace_end, keyspace_processed,
			progress_percent, benchmark_speed, chunk_duration,
			created_at, assigned_at, started_at, completed_at, updated_at,
			last_checkpoint, error_message, crack_count, detailed_status,
			retry_count, expected_crack_count, received_crack_count, batches_complete_signaled
		FROM job_tasks
		WHERE job_execution_id = $1 AND status = $2
		ORDER BY created_at ASC`

	rows, err := r.db.QueryContext(ctx, query, jobExecutionID, models.JobTaskStatusProcessing)
	if err != nil {
		return nil, fmt.Errorf("failed to get processing tasks: %w", err)
	}
	defer rows.Close()

	var tasks []*models.JobTask
	for rows.Next() {
		var task models.JobTask
		var attackCmd sql.NullString
		err := rows.Scan(
			&task.ID, &task.JobExecutionID, &task.AgentID, &task.Status, &task.Priority,
			&attackCmd, &task.KeyspaceStart, &task.KeyspaceEnd, &task.KeyspaceProcessed,
			&task.ProgressPercent, &task.BenchmarkSpeed, &task.ChunkDuration,
			&task.CreatedAt, &task.AssignedAt, &task.StartedAt, &task.CompletedAt, &task.UpdatedAt,
			&task.LastCheckpoint, &task.ErrorMessage, &task.CrackCount, &task.DetailedStatus,
			&task.RetryCount, &task.ExpectedCrackCount, &task.ReceivedCrackCount, &task.BatchesCompleteSignaled,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan processing task: %w", err)
		}
		task.AttackCmd = nullStringToPtr(attackCmd)
		tasks = append(tasks, &task)
	}

	return tasks, nil
}

// NOTE: SetTaskProcessingError was removed here. It wrote status =
// 'processing_error', which is NOT one of the values permitted by the
// valid_task_status CHECK constraint on job_tasks (pending, assigned,
// reconnect_pending, running, processing, completed, failed, cancelled), so
// every call it ever made failed with a CHECK violation and left the task in
// 'processing'. Tasks whose crack handshake is abandoned are now left for the
// stale-processing backstop in services/job_cleanup_service.go, which
// terminalises them without poisoning the job.

// IncrementRetransmitCount increments the retransmit counter for a task and updates the timestamp.
func (r *JobTaskRepository) IncrementRetransmitCount(ctx context.Context, taskID uuid.UUID) error {
	query := `
		UPDATE job_tasks
		SET retransmit_count = COALESCE(retransmit_count, 0) + 1,
		    last_retransmit_at = NOW(),
		    updated_at = NOW()
		WHERE id = $1`

	_, err := r.db.ExecContext(ctx, query, taskID)
	if err != nil {
		return fmt.Errorf("failed to increment retransmit count: %w", err)
	}

	return nil
}
