package scheduler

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

// These tests guard the engine half of the benchmark key (migration
// 20261117120200): a hashcat speed must never satisfy a John unit and a John
// speed must never satisfy a hashcat unit, at every scheduler-v2 decision.

var johnCPU = models.BenchmarkScope{Engine: models.BinaryTypeJohn, Compute: models.ComputeCPU}

func TestBenchmarkScopeFor(t *testing.T) {
	agent := AgentInfo{ID: 7}
	cases := []struct {
		name   string
		engine models.BinaryType
		want   models.BenchmarkScope
	}{
		{"unset engine is hashcat", "", models.HashcatScope()},
		{"hashcat", models.BinaryTypeHashcat, models.HashcatScope()},
		{"john is cpu", models.BinaryTypeJohn, johnCPU},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := BenchmarkScopeFor(agent, UnitInfo{ID: uuid.New(), Engine: tc.engine})
			require.Equal(t, tc.want, got)
		})
	}
}

// recordingSender is a WSSender that connects a fixed agent list and records
// what was sent, so a RunOnce can be observed end to end.
type recordingSender struct {
	stubSender
	sent []wsservice.MessageType
}

func (r *recordingSender) SendMessage(_ int, msg *wsservice.Message) error {
	r.sent = append(r.sent, msg.Type)
	return nil
}

// scopeFixture is one job + unit + agent on the shared test database.
type scopeFixture struct {
	jobID   uuid.UUID
	unitID  uuid.UUID
	agentID int
}

// newScopeFixture creates a job with the given engine (hash type 0, unsalted,
// attack mode 0), one accurate unit over [0, 1e6) and one on-prem agent.
func newScopeFixture(t *testing.T, database *db.DB, engine models.BinaryType) scopeFixture {
	t.Helper()
	ctx := context.Background()

	jobID := createTestJobExecution(t, database)
	_, err := database.ExecContext(ctx, `UPDATE job_executions SET engine = $2 WHERE id = $1`, jobID, engine)
	require.NoError(t, err)
	unitID := createTestUnit(t, database, jobID, 1_000_000)
	// -a 0 needs a wordlist ref for BuildTaskAssignment (benchmark payload).
	_, err = database.ExecContext(ctx, `UPDATE scheduling_units SET wordlist_refs = ARRAY['wordlists/general/scope-test.txt'] WHERE id = $1`, unitID)
	require.NoError(t, err)

	owner := testutil.CreateTestUser(t, database, "scope-"+uuid.NewString()[:8],
		"scope-"+uuid.NewString()[:8]+"@test.local", testutil.DefaultTestPassword, "admin")
	agentID := testutil.CreateTestAgent(t, database, owner.ID, nil)
	// Post-1D the engine-capability gate (withEngineCompat in cycle.go) denies a
	// non-hashcat unit to an agent that has not advertised that engine. This
	// fixture's one agent is meant to run whatever engine the job uses, so it
	// advertises both. (Harmless for hashcat units, which the gate never checks.)
	_, err = database.ExecContext(ctx, `UPDATE agents SET capabilities = '["hashcat","john"]'::jsonb WHERE id = $1`, agentID)
	require.NoError(t, err)
	return scopeFixture{jobID: jobID, unitID: unitID, agentID: agentID}
}

func testExpiry() time.Time { return time.Now().Add(time.Hour) }

func storeSpeed(t *testing.T, database *db.DB, agentID int, scope models.BenchmarkScope, speed int64) {
	t.Helper()
	require.NoError(t, repository.NewBenchmarkRepository(database).CreateOrUpdateAgentBenchmark(
		context.Background(), scope, &models.AgentBenchmark{
			AgentID: agentID, AttackMode: models.AttackModeStraight, HashType: 0, Speed: speed,
		}))
}

func scopeCycle(database *db.DB, sender *recordingSender) *Cycle {
	return &Cycle{
		db:             database,
		unitRepo:       repository.NewSchedulingUnitRepository(database),
		intervalRepo:   repository.NewKeyspaceIntervalRepository(database),
		wsSender:       sender,
		binaryResolver: fakeBinaryResolver{},
	}
}

// TestRunOnce_CachedSpeedOfOtherEngineDoesNotCount drives the real
// scheduler-v2 cycle: an agent whose only cached speed is for the OTHER
// engine must be sent a benchmark (recorded under the unit's scope), not a
// task. Before engine-aware keys, the agent_benchmarks lookup ignored the
// engine, so the hashcat speed would have sized a John chunk.
func TestRunOnce_CachedSpeedOfOtherEngineDoesNotCount(t *testing.T) {
	cases := []struct {
		name       string
		unitEngine models.BinaryType
		cached     models.BenchmarkScope
		wantScope  models.BenchmarkScope
	}{
		{"john unit, hashcat speed only", models.BinaryTypeJohn, models.HashcatScope(), johnCPU},
		{"hashcat unit, john speed only", models.BinaryTypeHashcat, johnCPU, models.HashcatScope()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			database := requireSchedulerTestDB(t)
			ctx := context.Background()
			f := newScopeFixture(t, database, tc.unitEngine)
			storeSpeed(t, database, f.agentID, tc.cached, 5_000_000)

			sender := &recordingSender{stubSender: stubSender{connected: []int{f.agentID}}}
			res, err := scopeCycle(database, sender).RunOnce(ctx)
			require.NoError(t, err)
			require.Equal(t, 1, res.Benchmarked, "the agent must be benchmarked for the unit's engine; errors: %v", res.Errors)
			require.Equal(t, 0, res.Dispatched, "no task may be sized from another engine's speed")
			require.Equal(t, []wsservice.MessageType{wsservice.TypeBenchmarkRequest}, sender.sent, "errors: %v", res.Errors)

			var got models.BenchmarkScope
			require.NoError(t, database.QueryRowContext(ctx, `
				SELECT engine, compute FROM benchmark_requests
				WHERE agent_id = $1 AND job_execution_id = $2 AND completed_at IS NULL`,
				f.agentID, f.jobID).Scan(&got.Engine, &got.Compute))
			require.Equal(t, tc.wantScope, got, "the in-flight request must carry the unit's scope")
		})
	}
}

// TestRunOnce_CachedSpeedOfSameEngineDispatches is the control: with a
// cached speed in the unit's own scope the cycle dispatches a task, and the
// task row records the compute it was sized for.
func TestRunOnce_CachedSpeedOfSameEngineDispatches(t *testing.T) {
	cases := []struct {
		name        string
		unitEngine  models.BinaryType
		cached      models.BenchmarkScope
		wantCompute string
	}{
		{"hashcat unit, hashcat speed", models.BinaryTypeHashcat, models.HashcatScope(), models.ComputeGPU},
		{"john unit, john speed", models.BinaryTypeJohn, johnCPU, models.ComputeCPU},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			database := requireSchedulerTestDB(t)
			ctx := context.Background()
			f := newScopeFixture(t, database, tc.unitEngine)
			// The other engine's speed is present too and must not be picked
			// for sizing: it is 1000x slower, so a chunk sized from it would be
			// visibly smaller.
			storeSpeed(t, database, f.agentID, tc.cached, 5_000_000)
			other := models.HashcatScope()
			if tc.cached == other {
				other = johnCPU
			}
			storeSpeed(t, database, f.agentID, other, 5_000)

			sender := &recordingSender{stubSender: stubSender{connected: []int{f.agentID}}}
			res, err := scopeCycle(database, sender).RunOnce(ctx)
			require.NoError(t, err)
			require.Equal(t, 0, res.Benchmarked)
			require.Equal(t, 1, res.Dispatched, "errors: %v", res.Errors)

			var compute string
			var benchSpeed int64
			require.NoError(t, database.QueryRowContext(ctx, `
				SELECT compute, benchmark_speed FROM job_tasks
				WHERE scheduling_unit_id = $1 AND agent_id = $2`,
				f.unitID, f.agentID).Scan(&compute, &benchSpeed))
			require.Equal(t, tc.wantCompute, compute, "job_tasks.compute must record the dispatch scope")
			require.Equal(t, int64(5_000_000), benchSpeed, "the chunk must be sized from the unit's own scope")
		})
	}
}

// TestRunOnce_EngineGate_DeniesHashcatOnlyAgent is the security control for the
// Phase 1D capability gate: it is TestRunOnce_CachedSpeedOfSameEngineDispatches
// (john_unit, john_speed) MINUS the john capability. The same fixture that
// dispatches when the agent advertises john must, with a hashcat-only agent,
// neither dispatch nor even benchmark the John unit — the gate drops the agent
// from the unit entirely, so an un-upgraded agent can never be handed, or even
// probed for, a John task. This proves manual-test check #3 end to end.
func TestRunOnce_EngineGate_DeniesHashcatOnlyAgent(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()

	f := newScopeFixture(t, database, models.BinaryTypeJohn)
	// Downgrade the fixture's agent to hashcat-only (the fixture advertises both).
	_, err := database.ExecContext(ctx, `UPDATE agents SET capabilities = '["hashcat"]'::jsonb WHERE id = $1`, f.agentID)
	require.NoError(t, err)
	// A john speed IS cached, so without the gate the cycle would dispatch a task
	// (exactly as the /john_unit,_john_speed control does). The only difference
	// from that passing control is the missing capability.
	storeSpeed(t, database, f.agentID, johnCPU, 5_000_000)

	sender := &recordingSender{stubSender: stubSender{connected: []int{f.agentID}}}
	res, err := scopeCycle(database, sender).RunOnce(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, res.Dispatched, "a hashcat-only agent must never be dispatched a John task; errors: %v", res.Errors)
	require.Equal(t, 0, res.Benchmarked, "a hashcat-only agent must not even be benchmarked for a John unit")
	require.Empty(t, sender.sent, "no task_assignment or benchmark_request may be sent to a gated agent")

	var taskCount int
	require.NoError(t, database.QueryRowContext(ctx, `
		SELECT count(*) FROM job_tasks WHERE scheduling_unit_id = $1 AND agent_id = $2`,
		f.unitID, f.agentID).Scan(&taskCount))
	require.Equal(t, 0, taskCount, "no job_tasks row may exist for a gated agent/unit pairing")
}

// TestIdentifyMissingBenchmarks_ScopedByEngine covers the standalone gap
// finder and its in-flight, blocklist and cooldown guards: each must only see
// rows of the unit's own scope.
func TestIdentifyMissingBenchmarks_ScopedByEngine(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()
	always := func(uuid.UUID, int) bool { return true }

	john := newScopeFixture(t, database, models.BinaryTypeJohn)
	hashcat := newScopeFixture(t, database, models.BinaryTypeHashcat)
	johnUnit := &models.SchedulingUnit{ID: john.unitID, ParentJobID: john.jobID, AttackMode: AttackModeStraight}
	hashcatUnit := &models.SchedulingUnit{ID: hashcat.unitID, ParentJobID: hashcat.jobID, AttackMode: AttackModeStraight}

	// Agent A has only a hashcat speed. Its successful hashcat benchmark also
	// lands in agent_benchmark_history, which the cooldown guard reads: an
	// unscoped guard would wrongly suppress A's John benchmark.
	agentA := john.agentID
	storeSpeed(t, database, agentA, models.HashcatScope(), 1_000_000)

	gaps, err := IdentifyMissingBenchmarks(ctx, database, []*models.SchedulingUnit{johnUnit}, []int{agentA}, always)
	require.NoError(t, err)
	require.Len(t, gaps, 1, "an agent with only a hashcat speed needs a John benchmark")
	require.Equal(t, johnCPU, gaps[0].Scope)

	gaps, err = IdentifyMissingBenchmarks(ctx, database, []*models.SchedulingUnit{hashcatUnit}, []int{agentA}, always)
	require.NoError(t, err)
	require.Empty(t, gaps, "the hashcat speed satisfies the hashcat unit")

	// Agent B has only a John speed: the mirror image.
	agentB := hashcat.agentID
	storeSpeed(t, database, agentB, johnCPU, 1_000)

	gaps, err = IdentifyMissingBenchmarks(ctx, database, []*models.SchedulingUnit{hashcatUnit}, []int{agentB}, always)
	require.NoError(t, err)
	require.Len(t, gaps, 1, "an agent with only a John speed needs a hashcat benchmark")
	require.Equal(t, models.HashcatScope(), gaps[0].Scope)

	gaps, err = IdentifyMissingBenchmarks(ctx, database, []*models.SchedulingUnit{johnUnit}, []int{agentB}, always)
	require.NoError(t, err)
	require.Empty(t, gaps, "the John speed satisfies the John unit")

	// A hashcat in-flight request and a hashcat blocklist entry for agent A
	// must not block A's John benchmark; the same rows in John scope must.
	_, err = database.ExecContext(ctx, `
		INSERT INTO benchmark_requests (agent_id, job_execution_id, attack_mode, hash_type, request_type)
		VALUES ($1, $2, '0', 0, 'agent_speed')`, agentA, hashcat.jobID)
	require.NoError(t, err)
	_, err = repository.NewBenchmarkRepository(database).AddBlocklistEntry(ctx, agentA, nil,
		models.HashcatScope(), models.AttackModeStraight, 0, "test", testExpiry())
	require.NoError(t, err)

	gaps, err = IdentifyMissingBenchmarks(ctx, database, []*models.SchedulingUnit{johnUnit}, []int{agentA}, always)
	require.NoError(t, err)
	require.Len(t, gaps, 1, "hashcat in-flight and blocklist rows must not gate a John benchmark")

	inFlight, err := agentHasInFlightBenchmark(ctx, database, agentA, johnCPU, 0, 0)
	require.NoError(t, err)
	require.False(t, inFlight)
	inFlight, err = agentHasInFlightBenchmark(ctx, database, agentA, models.HashcatScope(), 0, 0)
	require.NoError(t, err)
	require.True(t, inFlight)

	blocked, err := agentBenchmarkBlocklisted(ctx, database, agentA, john.jobID, johnCPU, 0, 0)
	require.NoError(t, err)
	require.False(t, blocked)
	blocked, err = agentBenchmarkBlocklisted(ctx, database, agentA, john.jobID, models.HashcatScope(), 0, 0)
	require.NoError(t, err)
	require.True(t, blocked, "the global hashcat entry blocks the hashcat scope")

	recent, err := agentBenchmarkedSuccessfullyRecently(ctx, database, agentA, johnCPU, 0, 0, benchmarkRedispatchCooldown)
	require.NoError(t, err)
	require.False(t, recent, "a hashcat success is not a recent John success")
	recent, err = agentBenchmarkedSuccessfullyRecently(ctx, database, agentA, models.HashcatScope(), 0, 0, benchmarkRedispatchCooldown)
	require.NoError(t, err)
	require.True(t, recent)
}
