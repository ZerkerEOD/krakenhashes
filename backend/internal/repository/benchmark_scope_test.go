package repository

import (
	"context"
	"testing"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// These tests guard the engine-aware benchmark keys (migration
// 20261117120200): for the same (agent, attack_mode, hash_type, salt_count) a
// hashcat GPU row and a John CPU row coexist in every benchmark table, each
// write touches only its own scope, and each lookup sees only its own scope.

var testJohnCPU = models.BenchmarkScope{Engine: models.BinaryTypeJohn, Compute: models.ComputeCPU}

func newBenchmarkScopeAgent(t *testing.T, database *db.DB) int {
	t.Helper()
	owner := testutil.CreateTestUser(t, database, "bscope-"+uuid.NewString()[:8],
		"bscope-"+uuid.NewString()[:8]+"@test.local", testutil.DefaultTestPassword, "admin")
	return testutil.CreateTestAgent(t, database, owner.ID, nil)
}

func countRows(t *testing.T, database *db.DB, query string, args ...interface{}) int {
	t.Helper()
	var n int
	require.NoError(t, database.QueryRowContext(context.Background(), query, args...).Scan(&n))
	return n
}

func TestBenchmarkRepository_AgentBenchmarksScoped(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	repo := NewBenchmarkRepository(database)
	agentID := newBenchmarkScopeAgent(t, database)
	salts := 50

	for _, sc := range []*int{nil, &salts} {
		mode, ht := models.AttackModeStraight, 0

		// Both scopes for the same (agent, mode, type, salt_count).
		hc := &models.AgentBenchmark{AgentID: agentID, AttackMode: mode, HashType: ht, SaltCount: sc, Speed: 1_000_000}
		require.NoError(t, repo.CreateOrUpdateAgentBenchmark(ctx, models.HashcatScope(), hc))
		require.Equal(t, models.HashcatScope(), hc.BenchmarkScope)
		jn := &models.AgentBenchmark{AgentID: agentID, AttackMode: mode, HashType: ht, SaltCount: sc, Speed: 700}
		require.NoError(t, repo.CreateOrUpdateAgentBenchmark(ctx, testJohnCPU, jn))
		require.NotEqual(t, hc.ID, jn.ID, "the John row must be a separate row")

		// Upserts update only their own row.
		hc2 := &models.AgentBenchmark{AgentID: agentID, AttackMode: mode, HashType: ht, SaltCount: sc, Speed: 2_000_000}
		require.NoError(t, repo.CreateOrUpdateAgentBenchmark(ctx, models.HashcatScope(), hc2))
		require.Equal(t, hc.ID, hc2.ID, "hashcat upsert must update the hashcat row in place")

		got, err := repo.GetAgentBenchmark(ctx, agentID, models.HashcatScope(), mode, ht, sc)
		require.NoError(t, err)
		require.Equal(t, int64(2_000_000), got.Speed)
		require.Equal(t, models.HashcatScope(), got.BenchmarkScope)

		got, err = repo.GetAgentBenchmark(ctx, agentID, testJohnCPU, mode, ht, sc)
		require.NoError(t, err)
		require.Equal(t, int64(700), got.Speed, "the hashcat upsert must not touch the John row")
		require.Equal(t, testJohnCPU, got.BenchmarkScope)

		// John EMA updates only the John row.
		oldSpeed, newSpeed, err := repo.UpdateSpeedEMA(ctx, agentID, testJohnCPU, mode, ht, sc, 1_700, 0.5)
		require.NoError(t, err)
		require.Equal(t, int64(700), oldSpeed)
		require.Equal(t, int64(1_200), newSpeed)
		got, err = repo.GetAgentBenchmark(ctx, agentID, models.HashcatScope(), mode, ht, sc)
		require.NoError(t, err)
		require.Equal(t, int64(2_000_000), got.Speed, "the John EMA must not touch the hashcat row")

		recent, err := repo.IsRecentBenchmark(ctx, agentID, testJohnCPU, mode, ht, sc, time.Hour)
		require.NoError(t, err)
		require.True(t, recent)
	}

	require.Equal(t, 4, countRows(t, database, `SELECT COUNT(*) FROM agent_benchmarks WHERE agent_id = $1`, agentID),
		"one row per (salt_count, scope)")

	// A scope with no row is absent even though the other scope has one.
	_, err := repo.GetAgentBenchmark(ctx, agentID, testJohnCPU, models.AttackModeStraight, 1000, nil)
	require.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, repo.CreateOrUpdateAgentBenchmark(ctx, models.HashcatScope(),
		&models.AgentBenchmark{AgentID: agentID, AttackMode: models.AttackModeStraight, HashType: 1000, Speed: 5}))
	_, err = repo.GetAgentBenchmark(ctx, agentID, testJohnCPU, models.AttackModeStraight, 1000, nil)
	require.ErrorIs(t, err, ErrNotFound, "a hashcat row must not satisfy a John lookup")
	recent, err := repo.IsRecentBenchmark(ctx, agentID, testJohnCPU, models.AttackModeStraight, 1000, nil, time.Hour)
	require.NoError(t, err)
	require.False(t, recent)

	// The unique key itself (NULLS NOT DISTINCT) still rejects a duplicate in
	// the same scope and accepts the other scope.
	_, err = database.ExecContext(ctx, `
		INSERT INTO agent_benchmarks (agent_id, attack_mode, hash_type, salt_count, speed, engine, compute)
		VALUES ($1, 0, 1000, NULL, 1, 'hashcat', 'gpu')`, agentID)
	require.Error(t, err, "duplicate hashcat row for the same key must be rejected")
	_, err = database.ExecContext(ctx, `
		INSERT INTO agent_benchmarks (agent_id, attack_mode, hash_type, salt_count, speed, engine, compute)
		VALUES ($1, 0, 1000, NULL, 1, 'john', 'cpu')`, agentID)
	require.NoError(t, err)
	_, err = database.ExecContext(ctx, `
		INSERT INTO agent_benchmarks (agent_id, attack_mode, hash_type, salt_count, speed, engine, compute)
		VALUES ($1, 0, 1001, NULL, 1, 'hashcat', 'tpu')`, agentID)
	require.Error(t, err, "compute is limited to gpu/cpu")

	// Listings are unscoped and return the scope of each row.
	all, err := repo.GetAgentBenchmarks(ctx, agentID)
	require.NoError(t, err)
	require.Len(t, all, 6)
	seen := map[models.BenchmarkScope]int{}
	for _, b := range all {
		seen[b.BenchmarkScope]++
	}
	require.Equal(t, 3, seen[models.HashcatScope()])
	require.Equal(t, 3, seen[testJohnCPU])
}

func TestBenchmarkRepository_CountAgentsWithRecentBenchmarkScoped(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	repo := NewBenchmarkRepository(database)
	failing := newBenchmarkScopeAgent(t, database)
	other := newBenchmarkScopeAgent(t, database)

	require.NoError(t, repo.CreateOrUpdateAgentBenchmark(ctx, models.HashcatScope(),
		&models.AgentBenchmark{AgentID: other, AttackMode: models.AttackModeStraight, HashType: 0, Speed: 10}))

	n, err := repo.CountAgentsWithRecentBenchmark(ctx, failing, models.HashcatScope(), models.AttackModeStraight, 0, time.Hour)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	n, err = repo.CountAgentsWithRecentBenchmark(ctx, failing, testJohnCPU, models.AttackModeStraight, 0, time.Hour)
	require.NoError(t, err)
	require.Equal(t, 0, n, "a hashcat success is no evidence that John works on this combo")
}

func TestBenchmarkRepository_HistoryScoped(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	repo := NewBenchmarkRepository(database)
	agentID := newBenchmarkScopeAgent(t, database)

	require.NoError(t, repo.CreateOrUpdateAgentBenchmark(ctx, models.HashcatScope(),
		&models.AgentBenchmark{AgentID: agentID, AttackMode: models.AttackModeStraight, HashType: 0, Speed: 10}))
	_, _, err := repo.UpdateSpeedEMA(ctx, agentID, testJohnCPU, models.AttackModeStraight, 0, nil, 20, 0.3)
	require.NoError(t, err)

	// The cooldown lookup's shape (scheduler agentBenchmarkedSuccessfullyRecently)
	// sees one success per scope.
	q := `SELECT COUNT(*) FROM agent_benchmark_history
	      WHERE agent_id = $1 AND attack_mode = 0 AND hash_type = 0 AND success = true
	        AND engine = $2 AND compute = $3`
	require.Equal(t, 1, countRows(t, database, q, agentID, models.BinaryTypeHashcat, models.ComputeGPU))
	require.Equal(t, 1, countRows(t, database, q, agentID, models.BinaryTypeJohn, models.ComputeCPU))

	entries, total, err := repo.GetBenchmarkHistory(ctx, &agentID, nil, nil, 10, 0)
	require.NoError(t, err)
	require.Equal(t, 2, total)
	scopes := map[models.BenchmarkScope]string{}
	for _, e := range entries {
		scopes[e.BenchmarkScope] = e.Source
	}
	require.Equal(t, models.BenchmarkHistorySourceSpeedtest, scopes[models.HashcatScope()])
	require.Equal(t, models.BenchmarkHistorySourceObservedTask, scopes[testJohnCPU])

	trends, err := repo.GetBenchmarkTrends(ctx, agentID, nil, nil, time.Now().Add(-time.Hour))
	require.NoError(t, err)
	require.Len(t, trends, 2)
}

func TestBenchmarkRepository_BlocklistScoped(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	repo := NewBenchmarkRepository(database)
	agentID := newBenchmarkScopeAgent(t, database)
	jobID := createSchedulerV2Prereqs(t, database)
	expires := time.Now().Add(time.Hour)
	mode := models.AttackModeStraight

	// Job-scoped: one entry per scope, and a repeat refreshes in place.
	hc, err := repo.AddBlocklistEntry(ctx, agentID, &jobID, models.HashcatScope(), mode, 0, "hashcat", expires)
	require.NoError(t, err)
	require.Equal(t, models.HashcatScope(), hc.BenchmarkScope)

	blocked, err := repo.IsBlocklisted(ctx, agentID, jobID, testJohnCPU, mode, 0)
	require.NoError(t, err)
	require.False(t, blocked, "a hashcat entry must not block John")

	jn, err := repo.AddBlocklistEntry(ctx, agentID, &jobID, testJohnCPU, mode, 0, "john", expires)
	require.NoError(t, err)
	require.NotEqual(t, hc.ID, jn.ID)
	again, err := repo.AddBlocklistEntry(ctx, agentID, &jobID, models.HashcatScope(), mode, 0, "hashcat again", expires.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, hc.ID, again.ID, "ON CONFLICT must refresh the hashcat entry, not insert another")

	for _, scope := range []models.BenchmarkScope{models.HashcatScope(), testJohnCPU} {
		blocked, err := repo.IsBlocklisted(ctx, agentID, jobID, scope, mode, 0)
		require.NoError(t, err)
		require.True(t, blocked)
		e, err := repo.GetActiveBlocklistEntry(ctx, agentID, &jobID, scope, mode, 0)
		require.NoError(t, err)
		require.NotNil(t, e)
		require.Equal(t, scope, e.BenchmarkScope)
	}
	e, err := repo.GetActiveBlocklistEntry(ctx, agentID, &jobID, models.HashcatScope(), mode, 0)
	require.NoError(t, err)
	require.Equal(t, "hashcat again", e.Reason)

	// Global entries: the same separation.
	g, err := repo.AddBlocklistEntry(ctx, agentID, nil, testJohnCPU, mode, 100, "global john", expires)
	require.NoError(t, err)
	g2, err := repo.AddBlocklistEntry(ctx, agentID, nil, testJohnCPU, mode, 100, "global john again", expires)
	require.NoError(t, err)
	require.Equal(t, g.ID, g2.ID)
	blocked, err = repo.IsBlocklisted(ctx, agentID, jobID, models.HashcatScope(), mode, 100)
	require.NoError(t, err)
	require.False(t, blocked, "a global John entry must not block hashcat")
	blocked, err = repo.IsBlocklisted(ctx, agentID, jobID, testJohnCPU, mode, 100)
	require.NoError(t, err)
	require.True(t, blocked)

	// The job listing is unscoped and reports each entry's scope.
	list, err := repo.ListBlocklistForJob(ctx, jobID)
	require.NoError(t, err)
	require.Len(t, list, 3)
	seen := map[models.BenchmarkScope]int{}
	for _, l := range list {
		seen[l.BenchmarkScope]++
	}
	require.Equal(t, 1, seen[models.HashcatScope()])
	require.Equal(t, 2, seen[testJohnCPU])
}

func insertBenchmarkRequest(t *testing.T, database *db.DB, agentID int, jobID uuid.UUID, scope models.BenchmarkScope, requestedAt time.Time) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, database.QueryRowContext(context.Background(), `
		INSERT INTO benchmark_requests (agent_id, job_execution_id, attack_mode, hash_type, request_type, requested_at, engine, compute)
		VALUES ($1, $2, '0', 0, 'agent_speed', $3, $4, $5)
		RETURNING id`, agentID, jobID, requestedAt, scope.Engine, scope.Compute).Scan(&id))
	return id
}

func TestBenchmarkRepository_BenchmarkRequestsScoped(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	repo := NewBenchmarkRepository(database)
	agentID := newBenchmarkScopeAgent(t, database)
	hashcatJob := createSchedulerV2Prereqs(t, database)
	johnJob := createSchedulerV2Prereqs(t, database)
	now := time.Now()

	// No pending request: nothing to match.
	req, err := repo.FindPendingBenchmarkRequest(ctx, agentID, 0, 0, hashcatJob)
	require.NoError(t, err)
	require.Nil(t, req)

	// One pending row: it is the answer whatever job was echoed.
	hcID := insertBenchmarkRequest(t, database, agentID, hashcatJob, models.HashcatScope(), now.Add(-time.Minute))
	req, err = repo.FindPendingBenchmarkRequest(ctx, agentID, 0, 0, uuid.New())
	require.NoError(t, err)
	require.NotNil(t, req)
	require.Equal(t, hcID, req.ID)
	require.Equal(t, models.HashcatScope(), req.Scope)

	// A second scope for the same (agent, mode, type) coexists...
	jnID := insertBenchmarkRequest(t, database, agentID, johnJob, testJohnCPU, now)
	// ...but not a second row in the same scope.
	_, err = database.ExecContext(ctx, `
		INSERT INTO benchmark_requests (agent_id, job_execution_id, attack_mode, hash_type, request_type, engine, compute)
		VALUES ($1, $2, '0', 0, 'agent_speed', 'john', 'cpu')`, agentID, hashcatJob)
	require.Error(t, err)

	// The echoed job picks the row, regardless of which is newer.
	req, err = repo.FindPendingBenchmarkRequest(ctx, agentID, 0, 0, hashcatJob)
	require.NoError(t, err)
	require.Equal(t, hcID, req.ID)
	require.Equal(t, models.HashcatScope(), req.Scope)
	req, err = repo.FindPendingBenchmarkRequest(ctx, agentID, 0, 0, uuid.Nil, johnJob)
	require.NoError(t, err)
	require.Equal(t, jnID, req.ID)
	require.Equal(t, testJohnCPU, req.Scope)

	// Two scopes outstanding and no job match: ambiguous, so no row.
	req, err = repo.FindPendingBenchmarkRequest(ctx, agentID, 0, 0, uuid.New())
	require.NoError(t, err)
	require.Nil(t, req)

	// Completing one scope leaves the other in flight.
	require.NoError(t, repo.CompleteBenchmarkRequests(ctx, agentID, testJohnCPU, 0, 0, true, ""))
	require.Equal(t, 1, countRows(t, database,
		`SELECT COUNT(*) FROM benchmark_requests WHERE id = $1 AND completed_at IS NOT NULL AND success`, jnID))
	require.Equal(t, 1, countRows(t, database,
		`SELECT COUNT(*) FROM benchmark_requests WHERE id = $1 AND completed_at IS NULL`, hcID))

	req, err = repo.FindPendingBenchmarkRequest(ctx, agentID, 0, 0, johnJob)
	require.NoError(t, err)
	require.Equal(t, hcID, req.ID, "only the hashcat row is still pending")
}

func TestBenchmarkRepository_GetTaskBenchmarkScope(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	repo := NewBenchmarkRepository(database)

	insertTask := func(jobID uuid.UUID, compute *string) uuid.UUID {
		id := uuid.New()
		if compute == nil {
			_, err := database.ExecContext(ctx, `
				INSERT INTO job_tasks (id, job_execution_id, keyspace_start, keyspace_end, chunk_duration, status)
				VALUES ($1, $2, 0, 10, 60, 'running')`, id, jobID)
			require.NoError(t, err)
		} else {
			_, err := database.ExecContext(ctx, `
				INSERT INTO job_tasks (id, job_execution_id, keyspace_start, keyspace_end, chunk_duration, status, compute)
				VALUES ($1, $2, 0, 10, 60, 'running', $3)`, id, jobID, *compute)
			require.NoError(t, err)
		}
		return id
	}

	hashcatJob := createSchedulerV2Prereqs(t, database)
	scope, err := repo.GetTaskBenchmarkScope(ctx, insertTask(hashcatJob, nil))
	require.NoError(t, err)
	require.Equal(t, models.HashcatScope(), scope, "a task written without compute reads back as hashcat/gpu")

	johnJob := createSchedulerV2Prereqs(t, database)
	_, err = database.ExecContext(ctx, `UPDATE job_executions SET engine = 'john' WHERE id = $1`, johnJob)
	require.NoError(t, err)
	cpu := models.ComputeCPU
	scope, err = repo.GetTaskBenchmarkScope(ctx, insertTask(johnJob, &cpu))
	require.NoError(t, err)
	require.Equal(t, testJohnCPU, scope)

	_, err = repo.GetTaskBenchmarkScope(ctx, uuid.New())
	require.ErrorIs(t, err, ErrNotFound)
}
