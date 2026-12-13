package services

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
)

// newJohnProgressService wires the minimal JobExecutionService that
// UpdateTaskProgress needs: a real DB (for the engine lookup) and a real task
// repository (GetByID + UpdateProgress). Every other dependency is unused by
// the progress path.
func newJohnProgressService(database *db.DB) *JobExecutionService {
	return &JobExecutionService{
		db:          database,
		jobTaskRepo: repository.NewJobTaskRepository(database),
	}
}

// createEngineJob builds a distinct user/hashlist/preset/job_execution chain
// with the given engine and returns the job_execution ID. Each call uses a
// unique suffix so several jobs can coexist in one test (createCompletionTestJob
// hardcodes its preset name and cannot).
func createEngineJob(t *testing.T, database *db.DB, engine string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	suffix := uuid.NewString()[:8]

	user := testutil.CreateTestUser(t, database, "john-progress-"+suffix,
		"john-progress-"+suffix+"@test.local", testutil.DefaultTestPassword, "user")

	var hashlistID int64
	if err := database.QueryRowContext(ctx, `
		INSERT INTO hashlists (name, user_id, hash_type_id, status)
		VALUES ('john-progress-'||$3, $1, 0, $2)
		RETURNING id
	`, user.ID, models.HashListStatusReady, suffix).Scan(&hashlistID); err != nil {
		t.Fatalf("create test hashlist: %v", err)
	}

	presetJobID := uuid.New()
	if _, err := database.ExecContext(ctx, `
		INSERT INTO preset_jobs (id, name, attack_mode, priority, chunk_size_seconds)
		VALUES ($1, $2, 0, 0, 60)
	`, presetJobID, "john-progress-"+suffix); err != nil {
		t.Fatalf("create test preset_job: %v", err)
	}

	jobID := uuid.New()
	if _, err := database.ExecContext(ctx, `
		INSERT INTO job_executions (id, preset_job_id, hashlist_id, attack_mode, priority, status, engine)
		VALUES ($1, $2, $3, 0, 0, 'running', $4)
	`, jobID, presetJobID, hashlistID, engine); err != nil {
		t.Fatalf("create test job_execution: %v", err)
	}
	return jobID
}

// insertJohnProgressTask inserts a legacy-shaped job_tasks row (NULL
// scheduling_unit_id — UpdateTaskProgress doesn't care) over base range
// [start,end) with all GetByID-scanned columns populated. keyspace_processed
// and progress_percent start at 0.
func insertJohnProgressTask(t *testing.T, database *db.DB, jobID uuid.UUID, start, end int64) uuid.UUID {
	t.Helper()
	taskID := uuid.New()
	_, err := database.ExecContext(context.Background(), `
		INSERT INTO job_tasks (
			id, job_execution_id, scheduling_unit_id, agent_id, status, detailed_status,
			priority, keyspace_start, keyspace_end, keyspace_processed, effective_keyspace_processed,
			chunk_duration, range_start, range_end, progress_percent,
			crack_count, retry_count, expected_crack_count, received_crack_count,
			batches_complete_signaled, is_actual_keyspace, is_keyspace_split
		) VALUES (
			$1, $2, NULL, NULL, 'running', 'running',
			0, $3, $4, 0, 0,
			60, $3, $4, 0,
			0, 0, 0, 0,
			false, false, true
		)
	`, taskID, jobID, start, end)
	if err != nil {
		t.Fatalf("failed to create test job_task [%d,%d): %v", start, end, err)
	}
	return taskID
}

// readJohnTaskProgress reads back the three columns UpdateProgress writes.
func readJohnTaskProgress(t *testing.T, database *db.DB, taskID uuid.UUID) (keyspaceProcessed int64, effectiveProcessed int64, percent float64) {
	t.Helper()
	if err := database.QueryRowContext(context.Background(), `
		SELECT keyspace_processed, COALESCE(effective_keyspace_processed, 0), COALESCE(progress_percent, 0)
		FROM job_tasks WHERE id = $1
	`, taskID).Scan(&keyspaceProcessed, &effectiveProcessed, &percent); err != nil {
		t.Fatalf("read task %s progress: %v", taskID, err)
	}
	return keyspaceProcessed, effectiveProcessed, percent
}

// TestUpdateTaskProgress_JohnUsesReportedPercent proves Package C's progress
// rule. Both subtests feed the IDENTICAL inputs into UpdateTaskProgress —
// keyspaceProcessed=0, progressPercent=42.5, nil progress[1] — against the
// IDENTICAL task shape (base range [0,100)). They differ only in the job's
// engine:
//
//   - hashcat computes progress from the BASE coordinate: with keyspace_processed
//     0 of a [0,100) chunk and no progress[1] for the Step-11s fallback, the
//     chunk-local fraction is 0%, so the reported 42.5 is DISCARDED.
//   - john has no contiguous base coordinate, so it takes the reported 42.5
//     verbatim, and records effective_keyspace_processed so the chunk-overrun
//     guard's MadeProgress check still sees it alive.
//
// The side-by-side 0 vs 42.5 is the whole point: it proves hashcat's base-unit
// math is untouched and that John bypasses it.
func TestUpdateTaskProgress_JohnUsesReportedPercent(t *testing.T) {
	database := requireCompletionTestDB(t)
	svc := newJohnProgressService(database)
	ctx := context.Background()

	const reportedPercent = 42.5
	const effectiveCandidates int64 = 4222000
	hashRate := int64(4222000)

	t.Run("john takes the reported status-line percent verbatim", func(t *testing.T) {
		jobID := createEngineJob(t, database, "john")
		taskID := insertJohnProgressTask(t, database, jobID, 0, 100)

		if err := svc.UpdateTaskProgress(ctx, taskID, 0, effectiveCandidates, nil, &hashRate, reportedPercent); err != nil {
			t.Fatalf("UpdateTaskProgress (john): %v", err)
		}

		ksProc, effProc, percent := readJohnTaskProgress(t, database, taskID)
		if percent != reportedPercent {
			t.Errorf("progress_percent = %v, want %v — John must use the reported percent, not base-coordinate math", percent, reportedPercent)
		}
		if effProc <= 0 {
			t.Errorf("effective_keyspace_processed = %d, want > 0 — the chunk-overrun guard's MadeProgress check needs this liveness signal for John", effProc)
		}
		if ksProc != 0 {
			t.Errorf("keyspace_processed = %d, want 0 — John has no resumable mid-chunk coordinate", ksProc)
		}
	})

	t.Run("hashcat control derives 0%% from the base coordinate, discarding the reported percent", func(t *testing.T) {
		jobID := createEngineJob(t, database, "hashcat")
		taskID := insertJohnProgressTask(t, database, jobID, 0, 100)

		if err := svc.UpdateTaskProgress(ctx, taskID, 0, effectiveCandidates, nil, &hashRate, reportedPercent); err != nil {
			t.Fatalf("UpdateTaskProgress (hashcat): %v", err)
		}

		_, _, percent := readJohnTaskProgress(t, database, taskID)
		if percent != 0 {
			t.Errorf("progress_percent = %v, want 0 — the hashcat path must compute from the (zero) base coordinate, NOT the reported %v", percent, reportedPercent)
		}
	})
}
