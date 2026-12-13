package scheduler

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/google/uuid"
)

// intervalRowCount reports how many job_keyspace_intervals rows carry this ID
// (0 or 1). The John whole-range reopen DELETEs the node interval outright, so
// "did the interval survive?" is the direct proof that the ENTIRE range
// re-opened rather than being truncated to a sub-range.
func intervalRowCount(t *testing.T, database *db.DB, intervalID uuid.UUID) int {
	t.Helper()
	var n int
	if err := database.QueryRowContext(context.Background(),
		`SELECT count(*) FROM job_keyspace_intervals WHERE id = $1`, intervalID).Scan(&n); err != nil {
		t.Fatalf("failed to count interval %s: %v", intervalID, err)
	}
	return n
}

// TestRecoverStoppedJohnTaskByID_ReopensWholeNodeInterval is the Package-C
// atomicity guard. John's node split is interleaved (line_number % node_count),
// so a stopped John chunk covers no contiguous keyspace prefix: its
// restore_point is NOT a valid resume coordinate and the WHOLE
// [range_start, range_end) node interval must re-open as one unit.
//
// Every subtest uses the IDENTICAL fixture (range [0,100), restore_point 50,
// over a unit of size 1000) and differs only in which recovery entry point is
// called, so the hashcat control proves the John branch changed nothing for
// hashcat: the same restore_point that John ignores, hashcat still honours.
func TestRecoverStoppedJohnTaskByID_ReopensWholeNodeInterval(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()

	// JOHN. A restore_point of 50 is present on the row, but it must be IGNORED:
	// the whole [0,100) node range re-opens, never a [0,50) truncate.
	t.Run("john reopens the whole range despite a restore_point", func(t *testing.T) {
		jobID := createTestJobExecution(t, database)
		unitID := createTestUnit(t, database, jobID, 1000)
		taskID := insertTestTask(t, database, jobID, unitID, testTask{
			RangeStart:   0,
			RangeEnd:     100,
			RestorePoint: int64Ptr(50), // present, but meaningless for interleaved John nodes
		})
		intervalID := insertTestInterval(t, database, unitID, &taskID, 0, 100, "assigned")

		res, err := RecoverStoppedJohnTaskByID(ctx, database, taskID, "agent stopped by operator")
		if err != nil {
			t.Fatalf("RecoverStoppedJohnTaskByID: %v", err)
		}

		// No restore_point honoured -> nothing truncated; no cracks -> the row is
		// discarded outright under the benign-stop discard policy.
		want := RecoverResult{Handled: true, Discarded: true}
		if res != want {
			t.Errorf("RecoverResult = %+v, want %+v — a John chunk reopens whole, it must NOT truncate", res, want)
		}
		if res.Truncated {
			t.Error("John must never truncate-and-preserve at restore_point")
		}

		if n := taskRowCount(t, database, taskID); n != 0 {
			t.Errorf("task row count = %d, want 0 (discarded, no cracks)", n)
		}

		// The whole-range interval is deleted (not shortened), so the ENTIRE node
		// range re-opens — not merely a [50,100) remainder.
		if n := intervalRowCount(t, database, intervalID); n != 0 {
			t.Errorf("interval row count = %d, want 0 — the whole node interval must be discarded, not truncated", n)
		}
		gap, ok, err := firstGap(ctx, database, unitID)
		if err != nil {
			t.Fatalf("firstGap: %v", err)
		}
		if !ok || gap.Start != 0 || gap.End != 1000 {
			t.Errorf("first gap = [%d,%d) ok=%v, want the whole unit [0,1000) — the entire node range reopens", gap.Start, gap.End, ok)
		}

		assertNoStrandedIntervals(t, database)
	})

	// HASHCAT CONTROL. Identical fixture, default recovery. The restore_point IS
	// honoured: the interval truncates to [0,50) and only [50,100) re-opens. This
	// is the byte-identical pre-John behaviour — proof the John path above is a
	// clean, isolated branch.
	t.Run("hashcat control truncates-and-preserves at restore_point", func(t *testing.T) {
		jobID := createTestJobExecution(t, database)
		unitID := createTestUnit(t, database, jobID, 1000)
		taskID := insertTestTask(t, database, jobID, unitID, testTask{
			RangeStart:   0,
			RangeEnd:     100,
			RestorePoint: int64Ptr(50),
		})
		intervalID := insertTestInterval(t, database, unitID, &taskID, 0, 100, "assigned")

		res, err := RecoverStoppedTaskByID(ctx, database, taskID, "agent stopped by operator")
		if err != nil {
			t.Fatalf("RecoverStoppedTaskByID: %v", err)
		}

		want := RecoverResult{Handled: true, Truncated: true}
		if res != want {
			t.Errorf("RecoverResult = %+v, want %+v — hashcat must still truncate at restore_point", res, want)
		}

		task := readTaskState(t, database, taskID)
		if task.Status != "completed" {
			t.Errorf("task status = %q, want completed", task.Status)
		}
		if !task.RangeEnd.Valid || task.RangeEnd.Int64 != 50 {
			t.Errorf("range_end = %v, want 50 (truncated to restore_point)", task.RangeEnd)
		}

		iv := readIntervalState(t, database, intervalID)
		if iv.RangeStart != 0 || iv.RangeEnd != 50 || iv.Status != "completed" {
			t.Errorf("interval = [%d,%d) %s, want [0,50) completed — hashcat preserves the work done", iv.RangeStart, iv.RangeEnd, iv.Status)
		}
		gap, ok, err := firstGap(ctx, database, unitID)
		if err != nil {
			t.Fatalf("firstGap: %v", err)
		}
		if !ok || gap.Start != 50 || gap.End != 1000 {
			t.Errorf("first gap = [%d,%d) ok=%v, want [50,1000) — only the unprocessed remainder reopens", gap.Start, gap.End, ok)
		}

		assertNoStrandedIntervals(t, database)
	})

	// JOHN WITH CRACKS. The final stopped message carried cracks, so the row must
	// survive as 'cancelled' (crack attribution preserved, never 'failed'), yet
	// the whole node range still re-opens.
	t.Run("john with cracks cancels the row but still reopens the whole range", func(t *testing.T) {
		jobID := createTestJobExecution(t, database)
		unitID := createTestUnit(t, database, jobID, 1000)
		taskID := insertTestTask(t, database, jobID, unitID, testTask{
			RangeStart:   0,
			RangeEnd:     100,
			RestorePoint: int64Ptr(50),
			CrackCount:   2,
		})
		intervalID := insertTestInterval(t, database, unitID, &taskID, 0, 100, "assigned")

		res, err := RecoverStoppedJohnTaskWithCracksByID(ctx, database, taskID, "agent stopped by operator")
		if err != nil {
			t.Fatalf("RecoverStoppedJohnTaskWithCracksByID: %v", err)
		}

		// Cracks block the discard and nothing is truncated: all three outcome
		// bools stay false.
		want := RecoverResult{Handled: true}
		if res != want {
			t.Errorf("RecoverResult = %+v, want %+v — cracks block the discard; John never truncates", res, want)
		}

		task := readTaskState(t, database, taskID)
		if task.Status != "cancelled" {
			t.Errorf("task status = %q, want cancelled (cracks preserved, never 'failed')", task.Status)
		}
		if n := taskRowCount(t, database, taskID); n != 1 {
			t.Errorf("task row count = %d, want 1 — the crack attribution must survive", n)
		}

		// Interval still discarded, so the whole range re-opens regardless.
		if n := intervalRowCount(t, database, intervalID); n != 0 {
			t.Errorf("interval row count = %d, want 0 — the whole node interval reopens even when the row is kept", n)
		}
		gap, ok, err := firstGap(ctx, database, unitID)
		if err != nil {
			t.Fatalf("firstGap: %v", err)
		}
		if !ok || gap.Start != 0 || gap.End != 1000 {
			t.Errorf("first gap = [%d,%d) ok=%v, want the whole unit [0,1000)", gap.Start, gap.End, ok)
		}

		assertNoStrandedIntervals(t, database)
	})
}
