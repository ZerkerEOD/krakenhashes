package integration

import (
	"context"
	"testing"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	wsservice "github.com/ZerkerEOD/krakenhashes/backend/internal/services/websocket"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// johnStopWS is a no-op wsHandler: HandleJobProgress's stopped branch only ACKs
// through it, and nothing in these tests inspects the ACK.
type johnStopWS struct{}

func (johnStopWS) SendMessage(agentID int, msg *wsservice.Message) error { return nil }
func (johnStopWS) RegisterInventoryCallback(agentID int) <-chan *wsservice.FileSyncResponsePayload {
	return nil
}
func (johnStopWS) UnregisterInventoryCallback(agentID int) {}
func (johnStopWS) MarkRejected(agentID int)                {}

// johnStopHarness wires the minimal JobWebSocketIntegration that the stopped
// branch of HandleJobProgress touches: a DB, a task repo, a no-op wsHandler and
// the completion cache. refreshBenchmarkFromObserved early-returns on a zero
// hash rate, so its repos are not needed.
func johnStopHarness(database *db.DB) *JobWebSocketIntegration {
	return &JobWebSocketIntegration{
		db:              database.DB,
		jobTaskRepo:     repository.NewJobTaskRepository(database),
		wsHandler:       johnStopWS{},
		completionCache: make(map[string]time.Time),
	}
}

// johnStopFixture builds a job (with the given engine) + unit + task + interval.
// The task covers base range [0,100) with a restore_point of 50 and NO assigned
// agent (so the stopped-branch ownership check passes for any agent id). Returns
// the unit, task and interval IDs.
func johnStopFixture(t *testing.T, database *db.DB, engine string) (unitID, taskID, intervalID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	suffix := uuid.NewString()[:8]

	user := testutil.CreateTestUser(t, database, "john-stop-"+suffix,
		"john-stop-"+suffix+"@test.local", testutil.DefaultTestPassword, "user")

	var hashlistID int64
	require.NoError(t, database.QueryRowContext(ctx, `
		INSERT INTO hashlists (name, user_id, hash_type_id, status)
		VALUES ('john-stop-'||$3, $1, 0, $2)
		RETURNING id
	`, user.ID, models.HashListStatusReady, suffix).Scan(&hashlistID))

	jobID := uuid.New()
	_, err := database.ExecContext(ctx, `
		INSERT INTO job_executions (id, hashlist_id, attack_mode, priority, status, engine)
		VALUES ($1, $2, 0, 0, 'running', $3)
	`, jobID, hashlistID, engine)
	require.NoError(t, err)

	unitID = uuid.New()
	_, err = database.ExecContext(ctx, `
		INSERT INTO scheduling_units (id, parent_job_id, layer_index, status, attack_mode,
		                              effective_keyspace, base_keyspace, is_accurate_keyspace)
		VALUES ($1, $2, 0, 'running', 0, 1000, 1000, true)
	`, unitID, jobID)
	require.NoError(t, err)

	taskID = uuid.New()
	_, err = database.ExecContext(ctx, `
		INSERT INTO job_tasks (id, job_execution_id, scheduling_unit_id, agent_id, status, detailed_status,
		                       keyspace_start, keyspace_end, range_start, range_end, restore_point, chunk_duration)
		VALUES ($1, $2, $3, NULL, 'running', 'running', 0, 100, 0, 100, 50, 60)
	`, taskID, jobID, unitID)
	require.NoError(t, err)

	intervalID = uuid.New()
	_, err = database.ExecContext(ctx, `
		INSERT INTO job_keyspace_intervals (id, scheduling_unit_id, range_start, range_end, status, task_id)
		VALUES ($1, $2, 0, 100, 'assigned', $3)
	`, intervalID, unitID, taskID)
	require.NoError(t, err)

	return unitID, taskID, intervalID
}

// TestHandleJobProgress_JohnStoppedReopensWholeRange is the end-to-end proof
// that the stopped branch of HandleJobProgress routes a John task to the
// whole-range recovery while a hashcat task still truncates-and-preserves. Both
// subtests send the IDENTICAL stopped message against the IDENTICAL fixture
// (range [0,100), restore_point 50); only the job's engine differs.
func TestHandleJobProgress_JohnStoppedReopensWholeRange(t *testing.T) {
	database := testutil.SetupTestDB(t)
	s := johnStopHarness(database)
	ctx := context.Background()

	stopped := func(taskID uuid.UUID) *models.JobProgress {
		return &models.JobProgress{
			TaskID:            taskID,
			KeyspaceProcessed: 50, // agent's percent-derived value — must NOT resume John
			ProgressPercent:   50,
			HashRate:          0, // keeps refreshBenchmarkFromObserved an early no-op
			Status:            "stopped",
		}
	}

	t.Run("john stop reopens the whole node interval despite restore_point", func(t *testing.T) {
		_, taskID, intervalID := johnStopFixture(t, database, "john")

		require.NoError(t, s.HandleJobProgress(ctx, 1, stopped(taskID)))

		// Whole-range reopen: the assigned interval is deleted and the crack-free
		// task row is discarded — nothing claims [0,100), so the entire node range
		// is available again.
		if n := johnStopRowCount(t, database, `SELECT count(*) FROM job_keyspace_intervals WHERE id = $1`, intervalID); n != 0 {
			t.Errorf("interval row count = %d, want 0 — the whole node interval must reopen, not truncate", n)
		}
		if n := johnStopRowCount(t, database, `SELECT count(*) FROM job_tasks WHERE id = $1`, taskID); n != 0 {
			t.Errorf("task row count = %d, want 0 — a crack-free benign John stop discards the row", n)
		}
		// restore_point was never a resume coordinate: no 'completed' interval
		// over [0,50) was left behind.
		if n := johnStopRowCount(t, database, `SELECT count(*) FROM job_keyspace_intervals WHERE task_id = $1`, taskID); n != 0 {
			t.Errorf("leftover intervals for task = %d, want 0 — John must not truncate at restore_point", n)
		}
	})

	t.Run("hashcat control truncates at restore_point", func(t *testing.T) {
		_, taskID, intervalID := johnStopFixture(t, database, "hashcat")

		require.NoError(t, s.HandleJobProgress(ctx, 1, stopped(taskID)))

		// Truncate-and-preserve: the interval shrinks to [0,50) completed and the
		// task completes at its new range_end=50.
		var ivStart, ivEnd int64
		var ivStatus string
		require.NoError(t, database.QueryRowContext(ctx,
			`SELECT range_start, range_end, status FROM job_keyspace_intervals WHERE id = $1`, intervalID).
			Scan(&ivStart, &ivEnd, &ivStatus))
		if ivStart != 0 || ivEnd != 50 || ivStatus != "completed" {
			t.Errorf("interval = [%d,%d) %s, want [0,50) completed — hashcat preserves the work done", ivStart, ivEnd, ivStatus)
		}

		var taskStatus string
		var rangeEnd int64
		require.NoError(t, database.QueryRowContext(ctx,
			`SELECT status, range_end FROM job_tasks WHERE id = $1`, taskID).Scan(&taskStatus, &rangeEnd))
		if taskStatus != "completed" || rangeEnd != 50 {
			t.Errorf("task status=%q range_end=%d, want completed/50 — hashcat truncates at restore_point", taskStatus, rangeEnd)
		}
	})
}

func johnStopRowCount(t *testing.T, database *db.DB, query string, arg interface{}) int {
	t.Helper()
	var n int
	require.NoError(t, database.QueryRowContext(context.Background(), query, arg).Scan(&n))
	return n
}
