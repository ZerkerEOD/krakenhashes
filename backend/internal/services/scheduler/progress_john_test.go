package scheduler

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/google/uuid"
)

// setJobEngine flips job_executions.engine for a job created by
// createTestJobExecution (which defaults to 'hashcat').
func setJobEngine(t *testing.T, database *db.DB, jobID uuid.UUID, engine string) {
	t.Helper()
	if _, err := database.ExecContext(context.Background(),
		`UPDATE job_executions SET engine = $2 WHERE id = $1`, jobID, engine); err != nil {
		t.Fatalf("set engine=%s on job %s: %v", engine, jobID, err)
	}
}

// readTaskRestoreAndActivity returns restore_point (nullable) and
// last_activity_at for a task.
func readTaskRestoreAndActivity(t *testing.T, database *db.DB, taskID uuid.UUID) (sql.NullInt64, time.Time) {
	t.Helper()
	var rp sql.NullInt64
	var lastAct time.Time
	if err := database.QueryRowContext(context.Background(),
		`SELECT restore_point, last_activity_at FROM job_tasks WHERE id = $1`, taskID).Scan(&rp, &lastAct); err != nil {
		t.Fatalf("read task %s: %v", taskID, err)
	}
	return rp, lastAct
}

// TestIngestProgressV2_JohnSkipsRestorePoint pins Package C's restore_point
// rule: a John task's keyspace_processed (which the agent derives from John's
// status-line percent) must NEVER become a resume coordinate, because John's
// interleaved node split means a mid-chunk restore_point would silently skip
// the un-run interleaved lines. The hashcat control, sharing the same inputs,
// still persists the restore_point — proving the John branch is isolated.
func TestIngestProgressV2_JohnSkipsRestorePoint(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()

	// JOHN: keyspace_processed=50 is reported, but restore_point must stay NULL.
	t.Run("john task does not persist a restore_point but still bumps last_activity_at", func(t *testing.T) {
		jobID := createTestJobExecution(t, database)
		setJobEngine(t, database, jobID, "john")
		unitID := createTestUnit(t, database, jobID, 1000)
		taskID := insertTestTask(t, database, jobID, unitID, testTask{
			RangeStart: 0,
			RangeEnd:   100,
			// RestorePoint nil: starts NULL and must STAY NULL for John.
			LastActivityAt: time.Now().Add(-time.Hour), // backdated, to prove the heartbeat bump
		})

		if err := IngestProgressV2(ctx, database, taskID, 50, nil); err != nil {
			t.Fatalf("IngestProgressV2: %v", err)
		}

		rp, lastAct := readTaskRestoreAndActivity(t, database, taskID)
		if rp.Valid {
			t.Errorf("restore_point = %d, want NULL — John must never persist a resume coordinate", rp.Int64)
		}
		if time.Since(lastAct) > time.Minute {
			t.Errorf("last_activity_at = %s (still stale) — the stall sweeper's heartbeat must be bumped for John too", lastAct)
		}
	})

	// HASHCAT CONTROL: identical call, restore_point IS persisted.
	t.Run("hashcat control persists keyspace_processed as restore_point", func(t *testing.T) {
		jobID := createTestJobExecution(t, database) // engine defaults to hashcat
		unitID := createTestUnit(t, database, jobID, 1000)
		taskID := insertTestTask(t, database, jobID, unitID, testTask{
			RangeStart: 0,
			RangeEnd:   100,
		})

		if err := IngestProgressV2(ctx, database, taskID, 50, nil); err != nil {
			t.Fatalf("IngestProgressV2: %v", err)
		}

		rp, _ := readTaskRestoreAndActivity(t, database, taskID)
		if !rp.Valid || rp.Int64 != 50 {
			t.Errorf("restore_point = %v, want 50 — hashcat restore_point handling must be byte-identical", rp)
		}
	})
}
