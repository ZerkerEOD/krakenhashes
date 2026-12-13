package integration

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	wsservice "github.com/ZerkerEOD/krakenhashes/backend/internal/services/websocket"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// These tests cover HandleBenchmarkResult's half of the engine-aware benchmark
// keys (migration 20261117120200): the speed is stored under the scope of the
// benchmark_requests row written at dispatch, never under anything the agent
// reports (the result payload carries no engine or compute at all).

// benchmarkResultHarness wires only what HandleBenchmarkResult's success path
// touches for a non-salted, non-keyspace result.
func benchmarkResultHarness(t *testing.T, database *db.DB) *JobWebSocketIntegration {
	t.Helper()
	benchRepo := repository.NewBenchmarkRepository(database)
	agentRepo := repository.NewAgentRepository(database)
	layerRepo := repository.NewJobIncrementLayerRepository(database)
	hashlistRepo := repository.NewHashListRepository(database)
	jobExecSvc := services.NewJobExecutionService(
		database,
		repository.NewJobExecutionRepository(database),
		repository.NewJobTaskRepository(database),
		layerRepo,
		nil, // presetIncrementLayerRepo
		benchRepo,
		nil, // agentHashlistRepo
		agentRepo,
		nil, // deviceRepo
		nil, // presetJobRepo
		hashlistRepo,
		repository.NewHashTypeRepository(database),
		nil, nil, nil, nil, nil, nil, nil,
		"", t.TempDir(),
	)
	return &JobWebSocketIntegration{
		db:                    database.DB,
		benchmarkRepo:         benchRepo,
		agentRepo:             agentRepo,
		jobIncrementLayerRepo: layerRepo,
		hashlistRepo:          hashlistRepo,
		jobExecutionService:   jobExecSvc,
	}
}

// benchmarkResultAgent creates an on-prem agent that AgentRepository.GetByID
// can scan (it requires a non-NULL last_heartbeat).
func benchmarkResultAgent(t *testing.T, database *db.DB, ownerID uuid.UUID) int {
	t.Helper()
	id := testutil.CreateTestAgent(t, database, ownerID, nil)
	_, err := database.ExecContext(context.Background(), `UPDATE agents SET last_heartbeat = NOW() WHERE id = $1`, id)
	require.NoError(t, err)
	return id
}

// benchmarkResultJob creates a job (hash type 0, attack mode 0) with the
// given engine.
func benchmarkResultJob(t *testing.T, database *db.DB, userID uuid.UUID, engine models.BinaryType) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	var hashlistID int64
	require.NoError(t, database.QueryRowContext(ctx, `
		INSERT INTO hashlists (name, user_id, hash_type_id, status)
		VALUES ('bench-scope-'||$2, $1, 0, 'ready')
		RETURNING id`, userID, uuid.NewString()[:8]).Scan(&hashlistID))
	jobID := uuid.New()
	_, err := database.ExecContext(ctx, `
		INSERT INTO job_executions (id, hashlist_id, attack_mode, priority, engine)
		VALUES ($1, $2, 0, 0, $3)`, jobID, hashlistID, engine)
	require.NoError(t, err)
	return jobID
}

func pendingRequest(t *testing.T, database *db.DB, agentID int, jobID uuid.UUID, scope models.BenchmarkScope) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, database.QueryRowContext(context.Background(), `
		INSERT INTO benchmark_requests (agent_id, job_execution_id, attack_mode, hash_type, request_type, engine, compute)
		VALUES ($1, $2, '0', 0, 'agent_speed', $3, $4)
		RETURNING id`, agentID, jobID, scope.Engine, scope.Compute).Scan(&id))
	return id
}

func storedSpeeds(t *testing.T, database *db.DB, agentID int) map[models.BenchmarkScope]int64 {
	t.Helper()
	rows, err := database.QueryContext(context.Background(), `
		SELECT engine, compute, speed FROM agent_benchmarks
		WHERE agent_id = $1 AND attack_mode = 0 AND hash_type = 0 AND salt_count IS NULL`, agentID)
	require.NoError(t, err)
	defer rows.Close()
	out := map[models.BenchmarkScope]int64{}
	for rows.Next() {
		var s models.BenchmarkScope
		var speed int64
		require.NoError(t, rows.Scan(&s.Engine, &s.Compute, &speed))
		out[s] = speed
	}
	require.NoError(t, rows.Err())
	return out
}

func requestCompleted(t *testing.T, database *db.DB, id uuid.UUID) bool {
	t.Helper()
	var done bool
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT completed_at IS NOT NULL FROM benchmark_requests WHERE id = $1`, id).Scan(&done))
	return done
}

func TestHandleBenchmarkResult_StoresUnderRequestScope(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	s := benchmarkResultHarness(t, database)

	user := testutil.CreateTestUser(t, database, "bres-"+uuid.NewString()[:8],
		"bres-"+uuid.NewString()[:8]+"@test.local", testutil.DefaultTestPassword, "admin")
	agentID := benchmarkResultAgent(t, database, user.ID)
	hashcatJob := benchmarkResultJob(t, database, user.ID, models.BinaryTypeHashcat)
	johnJob := benchmarkResultJob(t, database, user.ID, models.BinaryTypeJohn)
	johnCPU := models.BenchmarkScope{Engine: models.BinaryTypeJohn, Compute: models.ComputeCPU}

	// A hashcat and a John benchmark are both in flight for the same
	// (agent, attack_mode, hash_type).
	hcReq := pendingRequest(t, database, agentID, hashcatJob, models.HashcatScope())
	jnReq := pendingRequest(t, database, agentID, johnJob, johnCPU)

	// The John result arrives first. Its payload is indistinguishable from a
	// hashcat one except for the echoed job id.
	require.NoError(t, s.HandleBenchmarkResult(ctx, agentID, &wsservice.BenchmarkResultPayload{
		JobExecutionID: johnJob.String(), AttackMode: 0, HashType: 0, Speed: 1_234, Success: true,
	}))
	require.Equal(t, map[models.BenchmarkScope]int64{johnCPU: 1_234}, storedSpeeds(t, database, agentID),
		"the John result must land only in the John scope")
	require.True(t, requestCompleted(t, database, jnReq))
	require.False(t, requestCompleted(t, database, hcReq), "the hashcat benchmark is still in flight")

	require.NoError(t, s.HandleBenchmarkResult(ctx, agentID, &wsservice.BenchmarkResultPayload{
		JobExecutionID: hashcatJob.String(), AttackMode: 0, HashType: 0, Speed: 9_999_999, Success: true,
	}))
	require.Equal(t, map[models.BenchmarkScope]int64{johnCPU: 1_234, models.HashcatScope(): 9_999_999},
		storedSpeeds(t, database, agentID))
	require.True(t, requestCompleted(t, database, hcReq))
}

func TestHandleBenchmarkResult_NoRequestRowFallsBackToJobEngine(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	s := benchmarkResultHarness(t, database)

	user := testutil.CreateTestUser(t, database, "bres-"+uuid.NewString()[:8],
		"bres-"+uuid.NewString()[:8]+"@test.local", testutil.DefaultTestPassword, "admin")

	// Hashcat job, no tracking row (e.g. the dispatcher's INSERT failed):
	// stored under the hashcat scope, exactly as before engine-aware keys.
	hcAgent := benchmarkResultAgent(t, database, user.ID)
	hashcatJob := benchmarkResultJob(t, database, user.ID, models.BinaryTypeHashcat)
	require.NoError(t, s.HandleBenchmarkResult(ctx, hcAgent, &wsservice.BenchmarkResultPayload{
		JobExecutionID: hashcatJob.String(), AttackMode: 0, HashType: 0, Speed: 500, Success: true,
	}))
	require.Equal(t, map[models.BenchmarkScope]int64{models.HashcatScope(): 500}, storedSpeeds(t, database, hcAgent))

	// John job, no tracking row: the job's engine decides, via the same
	// scheduler.BenchmarkScopeFor the dispatcher uses.
	jnAgent := benchmarkResultAgent(t, database, user.ID)
	johnJob := benchmarkResultJob(t, database, user.ID, models.BinaryTypeJohn)
	require.NoError(t, s.HandleBenchmarkResult(ctx, jnAgent, &wsservice.BenchmarkResultPayload{
		JobExecutionID: johnJob.String(), AttackMode: 0, HashType: 0, Speed: 42, Success: true,
	}))
	require.Equal(t, map[models.BenchmarkScope]int64{
		{Engine: models.BinaryTypeJohn, Compute: models.ComputeCPU}: 42,
	}, storedSpeeds(t, database, jnAgent))
}

// TestRefreshBenchmarkFromObserved_ScopedByTask checks the progress-driven
// EWMA: a task's hash rate refreshes only the benchmark row of the task's own
// scope (job engine + job_tasks.compute).
func TestRefreshBenchmarkFromObserved_ScopedByTask(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	s := benchmarkResultHarness(t, database)
	johnCPU := models.BenchmarkScope{Engine: models.BinaryTypeJohn, Compute: models.ComputeCPU}

	user := testutil.CreateTestUser(t, database, "bres-"+uuid.NewString()[:8],
		"bres-"+uuid.NewString()[:8]+"@test.local", testutil.DefaultTestPassword, "admin")
	agentID := benchmarkResultAgent(t, database, user.ID)
	for _, sc := range []models.BenchmarkScope{models.HashcatScope(), johnCPU} {
		require.NoError(t, s.benchmarkRepo.CreateOrUpdateAgentBenchmark(ctx, sc, &models.AgentBenchmark{
			AgentID: agentID, AttackMode: models.AttackModeStraight, HashType: 0, Speed: 1_000,
		}))
	}

	newTask := func(jobID uuid.UUID, compute string) uuid.UUID {
		id := uuid.New()
		_, err := database.ExecContext(ctx, `
			INSERT INTO job_tasks (id, job_execution_id, agent_id, keyspace_start, keyspace_end, chunk_duration, status, compute)
			VALUES ($1, $2, $3, 0, 10, 60, 'running', $4)`, id, jobID, agentID, compute)
		require.NoError(t, err)
		return id
	}
	johnJob := benchmarkResultJob(t, database, user.ID, models.BinaryTypeJohn)
	johnTask := newTask(johnJob, models.ComputeCPU)

	// EWMA 0.3*2000 + 0.7*1000 = 1300 on the John row only.
	require.NoError(t, s.refreshBenchmarkFromObserved(ctx, agentID, johnJob, johnTask,
		&models.JobProgress{TaskID: johnTask, HashRate: 2_000, ProgressPercent: 50}))
	require.Equal(t, map[models.BenchmarkScope]int64{models.HashcatScope(): 1_000, johnCPU: 1_300},
		storedSpeeds(t, database, agentID))

	hashcatJob := benchmarkResultJob(t, database, user.ID, models.BinaryTypeHashcat)
	hashcatTask := newTask(hashcatJob, models.ComputeGPU)
	require.NoError(t, s.refreshBenchmarkFromObserved(ctx, agentID, hashcatJob, hashcatTask,
		&models.JobProgress{TaskID: hashcatTask, HashRate: 2_000, ProgressPercent: 50}))
	require.Equal(t, map[models.BenchmarkScope]int64{models.HashcatScope(): 1_300, johnCPU: 1_300},
		storedSpeeds(t, database, agentID))
}
