package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary/version"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/metrics"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/migrationgate"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	wsservice "github.com/ZerkerEOD/krakenhashes/backend/internal/services/websocket"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/google/uuid"
)

// WSSender is the subset of the WebSocket service the cycle needs.
// Defined as an interface so tests can swap a fake.
type WSSender interface {
	SendMessage(agentID int, msg *wsservice.Message) error
	GetConnectedAgents() []int
	// IsShuttingDown reports whether the given agent is currently
	// in a graceful-shutdown handshake. The cycle excludes such
	// agents from idle-allocation candidates. Implementations should
	// return false for unknown agent IDs.
	IsShuttingDown(agentID int) bool
	// WasRecentlyRejected reports whether the given agent rejected a
	// task assignment within the rejection-cooldown window. Used by
	// getIdleAgents to break the inter-cycle race where the dispatcher
	// would otherwise immediately re-dispatch to an agent that just
	// rejected (the agent's real task hasn't yet flipped to 'running'
	// in the DB). Implementations should return false for unknown
	// agent IDs.
	WasRecentlyRejected(agentID int) bool
	// IsFileMapReady reports whether the agent has finished its startup
	// file-map build and is safe to dispatch to (GH #61). Returns true
	// unless the agent has EXPLICITLY reported file_map_ready=false on its
	// periodic agent_status message. Fail-open: unknown agents (older
	// versions that never report the field, or agents whose first status
	// hasn't arrived) are treated as ready, mirroring the semantics of
	// IsShuttingDown/WasRecentlyRejected. Implementations should return
	// true for unknown agent IDs.
	IsFileMapReady(agentID int) bool

	// IsShareReady reports whether the agent's network-share storage is
	// currently usable (network-share feature). Returns true unless a
	// network_direct agent has EXPLICITLY reported share_ready=false (its mount
	// is offline). Fail-open with the same unknown-agent semantics as
	// IsFileMapReady, so non-share and older agents stay dispatch-eligible.
	IsShareReady(agentID int) bool

	// AgentHeldFiles returns the set of immutable files (wordlists, rules) the
	// agent currently holds locally, keyed by wire-path (matching
	// UnitInfo.RequiredFiles). Powers the locality tiebreak in the allocator:
	// among otherwise-equal candidates, prefer one that already has the job's
	// files. Fail-open — an unknown agent returns nil/empty (no preference),
	// never an exclusion.
	AgentHeldFiles(agentID int) map[string]bool
}

// Cycle is the scheduler-v2 dispatch pipeline. Holds long-lived
// dependencies; RunOnce performs one full pass and returns a result.
type Cycle struct {
	db                 *db.DB
	unitRepo           *repository.SchedulingUnitRepository
	intervalRepo       *repository.KeyspaceIntervalRepository
	systemSettingsRepo *repository.SystemSettingsRepository
	deviceRepo         *repository.AgentDeviceRepository
	agentRepo          *repository.AgentRepository
	scheduleRepo       *repository.AgentScheduleRepository
	wsSender           WSSender
	// binaryResolver may be nil — if so, sendAssignment falls back to
	// an empty BinaryPath (the agent will fail to spawn hashcat, but
	// the rest of the dispatch path still exercises). Production
	// wiring passes services.JobExecutionService.
	binaryResolver BinaryResolver
	// jobStarter transitions the parent job_execution from 'pending'
	// to 'running' on first dispatch. May be nil in tests — production
	// wiring passes services.JobExecutionService. The legacy scheduler
	// did this from inside executeTaskAssignment; the v2 cycle calls
	// it explicitly after each successful dispatch (StartExecution is
	// gated on WHERE status='pending' so the call is idempotent).
	jobStarter JobExecutionStarter
	// compatCache replaces the per-cycle linear scan with a cached
	// lookup. May be nil — if so, compatFn falls back to the inline
	// version.IsCompatibleStr call (correct but slower).
	compatCache *CompatCache

	// diag records per-agent "why idle" diagnostics for the UI. May be
	// nil (capture disabled). Set via SetDiagnostics after construction.
	diag DiagnosticsRecorder

	// cloudLocks pins ephemeral rented agents to the job that paid for them.
	// May be nil when cloud provisioning is not configured, in which case the
	// isolation predicate is skipped entirely and behavior is unchanged.
	// Set via SetCloudLocks after construction.
	cloudLocks CloudAgentLocks

	// starvation receives the cloud autoscaler's input once per cycle. May be
	// nil (no cloud provisioning), in which case publishing is skipped and the
	// cycle does no extra work. Set via SetStarvationPublisher.
	starvation StarvationPublisher

	// running is the single-flight guard. Today, the runner's
	// single-goroutine ticker pattern guarantees no overlap, but a
	// future refactor that adds a manual cycle trigger (e.g., on agent
	// connect or job creation) without remembering to coordinate with
	// the ticker would break that. CompareAndSwap returns false on
	// overlap and we skip — we deliberately don't queue (a sync.Mutex
	// would queue the second caller and produce exactly the pile-up
	// we're guarding against).
	running atomic.Bool

	// fanoutMu serializes appends to CycleResult.Errors from the
	// parallel fan-out goroutines in RunOnce. Held only briefly.
	fanoutMu sync.Mutex
}

// NewCycle wires the dependencies. binaryResolver, jobStarter,
// deviceRepo, agentRepo, scheduleRepo, and compatCache may be nil for
// tests that don't exercise those code paths. In production, agentRepo
// and scheduleRepo together gate idle agents on the agent-scheduling
// window (only run during the agent's approved hours when the global
// `agent_scheduling_enabled` setting is on AND the per-agent toggle is
// on). Mirrors legacy JobExecutionService.filterAvailableAgents.
func NewCycle(
	database *db.DB,
	unitRepo *repository.SchedulingUnitRepository,
	intervalRepo *repository.KeyspaceIntervalRepository,
	systemSettingsRepo *repository.SystemSettingsRepository,
	deviceRepo *repository.AgentDeviceRepository,
	agentRepo *repository.AgentRepository,
	scheduleRepo *repository.AgentScheduleRepository,
	wsSender WSSender,
	binaryResolver BinaryResolver,
	jobStarter JobExecutionStarter,
	compatCache *CompatCache,
) *Cycle {
	return &Cycle{
		db:                 database,
		unitRepo:           unitRepo,
		intervalRepo:       intervalRepo,
		systemSettingsRepo: systemSettingsRepo,
		deviceRepo:         deviceRepo,
		agentRepo:          agentRepo,
		scheduleRepo:       scheduleRepo,
		wsSender:           wsSender,
		binaryResolver:     binaryResolver,
		jobStarter:         jobStarter,
		compatCache:        compatCache,
	}
}

// SetDiagnostics wires the diagnostics recorder used to explain agent idleness.
// Optional; if never set, idle-reason capture is disabled.
func (c *Cycle) SetDiagnostics(d DiagnosticsRecorder) { c.diag = d }

// SetCloudLocks wires the cloud dispatch-isolation source. Leaving it nil
// disables the predicate entirely, so deployments without cloud provisioning
// behave exactly as before.
func (c *Cycle) SetCloudLocks(l CloudAgentLocks) { c.cloudLocks = l }

/*
 * StarvationPublisher receives the cloud-burst signal the autoscaler acts on.
 *
 * Declared here rather than imported from the cloud package so the scheduler
 * stays free of a dependency on provisioning; *cloud.StarvationSnapshot
 * satisfies it structurally. Implementations must not block — this is called on
 * the 3-second dispatch path.
 */
type StarvationPublisher interface {
	Publish(starvingJobs map[uuid.UUID]bool, idleOnPrem int)
}

// SetStarvationPublisher wires the cloud autoscaler's input. Leaving it nil
// disables publishing, which is correct for deployments without cloud
// provisioning.
func (c *Cycle) SetStarvationPublisher(p StarvationPublisher) { c.starvation = p }

/*
 * publishStarvation reports, once per cycle, which jobs could put another agent
 * to work and how much free on-prem capacity was left over.
 *
 * This is deliberately NOT computeStarvingUnits. That function serves
 * preemption and skips units with Priority <= 0 as well as parents with
 * AllowHighPriorityOverride == false — both opt-ins that default OFF, so a
 * normal cloud-burst job would publish an empty set and the autoscaler would
 * no-op forever.
 *
 * Two properties here exist purely to stop money burning:
 *
 *   1. A unit whose parent is already AT max_agents is not starving. It goes
 *      unallocated every single cycle by design, and an instance rented for it
 *      is one the allocator is then forbidden to use — an idle GPU billing by
 *      the second until its TTL expires.
 *
 *   2. idleOnPrem counts on-prem agents that were LEFT OVER after allocation,
 *      not every agent that started the cycle idle. Counting all of them would
 *      report "free capacity exists" on exactly the cycles where all of it was
 *      just consumed, and the autoscaler would refuse to ever rent.
 *
 * Cloud agents are excluded from that count: one rented instance sitting
 * between chunks must not read as spare capacity and suppress all further
 * scaling for the job that is paying for it.
 */
func (c *Cycle) publishStarvation(unitInfos []UnitInfo, agentInfos []AgentInfo, allocations []Allocation) {
	unitParent := make(map[uuid.UUID]uuid.UUID, len(unitInfos))
	for _, u := range unitInfos {
		unitParent[u.ID] = u.ParentJobID
	}

	allocatedUnits := make(map[uuid.UUID]bool, len(allocations))
	allocatedAgents := make(map[int]bool, len(allocations))
	perParent := make(map[uuid.UUID]int, len(allocations))
	for _, a := range allocations {
		allocatedUnits[a.UnitID] = true
		allocatedAgents[a.AgentID] = true
		perParent[unitParent[a.UnitID]]++
	}

	starving := make(map[uuid.UUID]bool)
	for _, u := range unitInfos {
		if allocatedUnits[u.ID] {
			continue
		}
		/*
		 * A parent that got ANY allocation this cycle is making progress, so it
		 * is not starving — even though siblings went unserved.
		 *
		 * Per-UNIT starvation is the wrong question to hand the autoscaler.
		 * Consumers age this signal to decide whether to rent paid capacity,
		 * and the question they ask is "has this job been unable to make any
		 * progress for N seconds". An increment job with 20 units on 3 agents
		 * leaves 17 units unallocated on every one of the 3-second cycles where
		 * an agent picks up new work, so a per-unit answer republishes it as
		 * starving forever: the age grows without bound while the job cracks at
		 * full throughput, and min_starvation_seconds protects nothing. The
		 * only jobs whose age ever reset would be single-unit ones and ones
		 * already capped by max_agents.
		 *
		 * The deliberate trade: a badly UNDER-SERVED job — one that could use
		 * twenty agents and lands one allocation every few cycles — has its age
		 * reset by that trickle and takes longer to qualify for cloud burst.
		 * That is the safe direction. Renting only after a job has been
		 * completely stalled for the configured window costs latency; renting
		 * for a job that never stopped working costs money, every hour, for
		 * something the operator believed they had switched off.
		 */
		if perParent[u.ParentJobID] > 0 {
			continue
		}
		// MaxAgents and ActiveAgentCount are parent-level: every sibling unit
		// of an increment job carries the same pair, so this cap check is
		// consistent across the parent regardless of unit iteration order.
		if u.MaxAgents > 0 && u.ActiveAgentCount+perParent[u.ParentJobID] >= u.MaxAgents {
			continue
		}
		starving[u.ParentJobID] = true
	}

	idleOnPrem := 0
	for _, a := range agentInfos {
		if !a.IsCloud && !allocatedAgents[a.ID] {
			idleOnPrem++
		}
	}

	// Publish operational demand gauges regardless of cloud configuration, so a
	// KEDA / Prometheus autoscaler works even when cloud provisioning is off.
	// This is computed from the same starving/idleOnPrem values the cloud-burst
	// snapshot uses, and runs on every non-error cycle exit (via the RunOnce
	// defer), so the gauges never go stale.
	connected := 0
	if c.wsSender != nil {
		connected = len(c.wsSender.GetConnectedAgents())
	}
	metrics.SetAgentDemand(connected, len(starving), idleOnPrem)

	// The cloud-burst snapshot is only wired when cloud provisioning is enabled.
	if c.starvation != nil {
		c.starvation.Publish(starving, idleOnPrem)
	}
}

/*
 * withCloudIsolation wraps a compatibility predicate so a rented agent can only
 * ever be offered work from the job that paid for it.
 *
 * locks maps agent_id -> job_execution_id for EVERY cloud agent, not just idle
 * ones: preemption asks about the agent holding a victim task, and a paid
 * instance must never be preempted away from the job that bought it.
 *
 * Fails CLOSED in both directions. An agent in the lock map is refused any unit
 * whose parent job differs, AND is refused a unit that is missing from
 * unitsByID entirely — an unknown unit cannot be shown to belong to the right
 * job, and guessing costs one client's hashes landing on another client's
 * rented hardware.
 *
 * Deliberately composed OUTSIDE CompatCache: that cache's invalidation is
 * unreliable, so a cached `true` for an unrelated unit could survive many
 * cycles. See the call site in RunOnce for the full reasoning.
 */
func withCloudIsolation(
	base func(unitID uuid.UUID, agentID int) bool,
	locks map[int]uuid.UUID,
	unitsByID map[uuid.UUID]*models.SchedulingUnit,
) func(unitID uuid.UUID, agentID int) bool {
	if len(locks) == 0 {
		return base
	}
	return func(unitID uuid.UUID, agentID int) bool {
		if jobID, isCloud := locks[agentID]; isCloud {
			unit, ok := unitsByID[unitID]
			if !ok || unit.ParentJobID != jobID {
				return false
			}
		}
		return base(unitID, agentID)
	}
}

/*
 * withEngineCompat enforces the per-agent ENGINE capability gate on top of the
 * binary-version compatibility predicate.
 *
 * Binary-version compat (CompatCache / the inline fallback) only proves that an
 * agent's version PATTERN for a unit's engine matches the unit's pattern. It
 * cannot prove the agent actually HAS that engine: migration 20261117120300
 * backfilled every agent's john_binary_version to 'default', so version compat
 * alone would treat every agent as John-capable and hand a hashcat-only agent a
 * John task. This decorator closes that hole: a unit whose engine is not hashcat
 * runs on an agent ONLY if that agent has explicitly advertised the engine in
 * agents.capabilities (agentEngines[agentID][engine] == true).
 *
 * Fails CLOSED. An agent absent from the map, with nil capabilities, or whose
 * capability set lacks the unit's engine is refused that unit. Absent/empty
 * capabilities therefore mean hashcat-only, which is the column default, so a
 * fresh or never-reported agent can run hashcat work and nothing else.
 *
 * Hashcat is NEVER gated here — a hashcat unit delegates straight to base
 * regardless of what the agent advertised, preserving existing behavior exactly
 * for the only engine in production today.
 *
 * Layered OUTSIDE CompatCache for the same reason as withCloudIsolation: the
 * cache's invalidation is unreliable (OnUnitChanged has no production callers,
 * OnAgentChanged only fires on connect/disconnect, WarmAll re-warms every ~30s),
 * so a cached binary-version `true` could outlive a change for many cycles. A
 * capability gate wrapped around the cache reads a fresh per-cycle snapshot and
 * leaves nothing stale to invalidate.
 *
 * Fast no-op: when NO unit this cycle uses a non-hashcat engine, the gate can
 * never deny anything, so base is returned unchanged and the per-call lookups
 * are skipped entirely. This keeps the all-hashcat production path free of
 * overhead while John remains inert.
 */
func withEngineCompat(
	base func(unitID uuid.UUID, agentID int) bool,
	unitEngines map[uuid.UUID]models.BinaryType,
	agentEngines map[int]map[models.BinaryType]bool,
) func(unitID uuid.UUID, agentID int) bool {
	anyNonHashcat := false
	for _, e := range unitEngines {
		if models.NormalizeEngine(e) != models.BinaryTypeHashcat {
			anyNonHashcat = true
			break
		}
	}
	if !anyNonHashcat {
		return base
	}
	return func(unitID uuid.UUID, agentID int) bool {
		engine := models.NormalizeEngine(unitEngines[unitID])
		if engine != models.BinaryTypeHashcat {
			if caps := agentEngines[agentID]; caps == nil || !caps[engine] {
				return false // fail closed: engine not advertised
			}
		}
		return base(unitID, agentID)
	}
}

/*
 * loadAgentEngineCaps reads every enabled, non-retired agent's advertised engine
 * capability set from agents.capabilities, keyed by agent id. The inner map
 * records each advertised engine as models.BinaryType → true.
 *
 * It MUST cover all enabled agents, not just idle ones: preemption asks the
 * composed predicate about the agent holding a VICTIM task (by definition busy),
 * and that query must be answerable or a John unit could preempt a hashcat-only
 * agent it can never actually run on.
 *
 * NULL/empty capabilities are tolerated and simply yield no engines for that
 * agent, which the gate reads as hashcat-only. Hashcat is recorded if present
 * but never consulted (the gate never checks it), so recording it is harmless.
 */
func (c *Cycle) loadAgentEngineCaps(ctx context.Context) (map[int]map[models.BinaryType]bool, error) {
	out := make(map[int]map[models.BinaryType]bool)
	rows, err := c.db.QueryContext(ctx, `
		SELECT id, COALESCE(capabilities, '[]'::jsonb)
		FROM agents
		WHERE is_enabled = true AND retired_at IS NULL`)
	if err != nil {
		return nil, fmt.Errorf("load agent engine capabilities: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var agentID int
		var capsJSON []byte
		if err := rows.Scan(&agentID, &capsJSON); err != nil {
			return nil, fmt.Errorf("scan agent engine capabilities: %w", err)
		}
		var caps []string
		if len(capsJSON) > 0 {
			if err := json.Unmarshal(capsJSON, &caps); err != nil {
				return nil, fmt.Errorf("unmarshal capabilities for agent %d: %w", agentID, err)
			}
		}
		set := make(map[models.BinaryType]bool, len(caps))
		for _, e := range caps {
			if e != "" {
				set[models.BinaryType(e)] = true
			}
		}
		out[agentID] = set
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent engine capabilities: %w", err)
	}
	return out, nil
}

// recordIdleReasons captures, for each idle-eligible agent that did NOT get a
// task or benchmark this cycle, the reason it's sitting idle — so the agent page
// can explain it. Agents that DID get work have their stale reasons cleared.
// Recording is deduped/buffered by the recorder, so calling this every cycle is
// cheap. compatFn is the same binary-compatibility check the allocator used.
func (c *Cycle) recordIdleReasons(agentInfos []AgentInfo, unitInfos []UnitInfo, allocations []Allocation, benchGaps []BenchmarkGap, compatFn CompatibilityFn, unitJohn map[uuid.UUID]johnUnitMeta, agentJohn map[int]agentJohnCaps) {
	if c.diag == nil {
		return
	}
	busy := make(map[int]bool, len(allocations)+len(benchGaps))
	for _, a := range allocations {
		busy[a.AgentID] = true
	}
	for _, g := range benchGaps {
		busy[g.AgentID] = true
	}
	for _, ag := range agentInfos {
		sid := strconv.Itoa(ag.ID)
		if busy[ag.ID] {
			// Got a task or benchmark this cycle → no longer idle.
			c.diag.ClearScope(models.DiagScopeAgent, sid)
			continue
		}
		if len(unitInfos) == 0 {
			c.diag.Record(models.DiagScopeAgent, sid, models.DiagReasonNoSchedulableWork,
				models.DiagSeverityInfo, "no jobs have dispatchable work right now")
			continue
		}
		compatibleAny := false
		for _, u := range unitInfos {
			if compatFn(u.ID, ag.ID) {
				compatibleAny = true
				break
			}
		}
		if !compatibleAny {
			// Prefer a specific John format/version explanation when that is why
			// the agent has no compatible unit — the generic binary-version
			// message is actively misleading for a John capability miss.
			if jdetail, isJohn := johnDenialDetail(unitInfos, unitJohn, agentJohn, ag.ID); isJohn {
				c.diag.Record(models.DiagScopeAgent, sid, models.DiagReasonNoCompatibleJob,
					models.DiagSeverityWarning, fmt.Sprintf("agent %d: %s", ag.ID, jdetail))
				continue
			}
			bin := ag.BinaryVersion
			if bin == "" {
				bin = "default"
			}
			detail := fmt.Sprintf("agent provides binary %q; no schedulable job targets a compatible version", bin)
			c.diag.Record(models.DiagScopeAgent, sid, models.DiagReasonNoCompatibleJob,
				models.DiagSeverityWarning, detail)
			continue
		}
		// Compatible with at least one unit but still unallocated: caps reached
		// or keyspace-saturated this cycle (e.g. enforce_max_agents surplus).
		c.diag.Record(models.DiagScopeAgent, sid, models.DiagReasonAtCapacity,
			models.DiagSeverityInfo, "compatible jobs are at their agent cap or fully dispatched this cycle")
	}
}

// enabledDeviceIDsForAgent returns the hashcat device IDs that should be
// passed via -d to hashcat. Returns nil if all devices are enabled (in
// which case the agent omits -d and hashcat uses everything). Matches
// the legacy behavior at job_websocket_integration.go:797-810.
func (c *Cycle) enabledDeviceIDsForAgent(_ context.Context, agentID int) ([]int, error) {
	if c.deviceRepo == nil {
		return nil, nil
	}
	devices, err := c.deviceRepo.GetByAgentID(agentID)
	if err != nil {
		return nil, fmt.Errorf("get devices for agent %d: %w", agentID, err)
	}
	var enabled []int
	hasDisabled := false
	for i := range devices {
		if !devices[i].Enabled {
			hasDisabled = true
		} else {
			enabled = append(enabled, devices[i].GetHashcatDeviceID())
		}
	}
	if !hasDisabled {
		// All enabled: agent uses every device; -d omitted.
		return nil, nil
	}
	return enabled, nil
}

// CycleResult is the per-cycle summary, used for logging and tests.
type CycleResult struct {
	UnitsSchedulable int
	IdleAgents       int
	Allocations      int
	// Benchmarked is the number of planned allocations that were turned into
	// benchmark dispatches this cycle (agent/unit pairs that lacked an accurate
	// keyspace or a cached speed) instead of task dispatches.
	Benchmarked int
	Dispatched  int
	Errors      []error
}

// RunOnce performs a single scheduling cycle: select schedulable
// units, find idle compatible agents, allocate them, dispatch one
// chunk per allocation, fan out WebSocket task_assignment messages.
//
// Per-step errors are accumulated in CycleResult.Errors so a single bad
// row doesn't abort the cycle. The cycle returns a non-nil error only
// when an early-stage failure (e.g., GetSchedulable) makes the rest
// pointless.
func (c *Cycle) RunOnce(ctx context.Context) (res CycleResult, retErr error) {
	// Single-flight guard. Returns the zero CycleResult immediately if
	// another RunOnce is already in flight (e.g., a slow DB query
	// blew past the ticker interval, or a future caller invoked
	// RunOnce manually from a different goroutine). We deliberately
	// skip rather than queue — queueing would produce the pile-up
	// we're guarding against.
	if !c.running.CompareAndSwap(false, true) {
		debug.Warning("scheduler-v2: RunOnce called while a cycle is already in flight; skipping")
		return CycleResult{}, nil
	}
	defer c.running.Store(false)

	// Storage-migration gate: while a migration is draining or copying, do not
	// dispatch new work. This is how the maintenance flow drains the fleet
	// (agents finish their current task and no more are handed out) and stays
	// drained through the locked copy/validate phases. Cheap in-memory check.
	if migrationgate.DispatchPaused() {
		debug.Debug("scheduler-v2: dispatch paused — storage migration in progress (phase=%s)", migrationgate.Phase())
		return CycleResult{}, nil
	}

	/*
	 * Cloud autoscaler signal.
	 *
	 * Declared up here and published from a defer so that EVERY successful exit
	 * reports — including the early returns for "no schedulable units", "no idle
	 * agents" and "no allocations". The middle two are precisely the states a
	 * cloud burst exists to relieve, so returning from them without publishing
	 * would let the snapshot go stale and the autoscaler would never fire.
	 *
	 * Registered AFTER the single-flight guard on purpose: a skipped overlapping
	 * cycle knows nothing, and publishing an empty set from it would falsely
	 * report "nothing is starving". Error returns publish nothing for the same
	 * reason — a partial view of the cycle is not a view of the cycle.
	 */
	var (
		unitInfos   []UnitInfo
		unitsByID   map[uuid.UUID]*models.SchedulingUnit
		agentInfos  []AgentInfo
		allocations []Allocation
	)
	defer func() {
		if retErr == nil {
			c.publishStarvation(unitInfos, agentInfos, allocations)
		}
	}()

	// Cloud dispatch isolation, part 1: load the lock snapshot BEFORE any work.
	//
	// Loading it depends on nothing else, and failing closed here means a
	// database that cannot answer costs one skipped cycle rather than a cycle
	// that dispatches every rented agent unrestricted. The snapshot is applied
	// to the compatibility predicate further down, once units are known.
	var cloudLocks map[int]uuid.UUID
	if c.cloudLocks != nil {
		var lockErr error
		cloudLocks, lockErr = c.cloudLocks.LoadAgentJobLocks(ctx)
		if lockErr != nil {
			// Dispatching without the lock map could leak one client's hashes
			// onto another client's rented hardware, which is strictly worse
			// than skipping a 3-second cycle.
			return res, fmt.Errorf("cycle: load cloud agent job locks: %w", lockErr)
		}
	}

	// Step 3: select schedulable units (Step 1 = sweeper, runs separately
	// via SweeperRunner; Step 2 = compatibility cache refresh, deferred
	// to a later phase — for now we recompute compatibility per cycle).
	units, err := SelectSchedulableUnits(ctx, c.unitRepo, c.intervalRepo)
	if err != nil {
		return res, fmt.Errorf("cycle: select schedulable: %w", err)
	}
	res.UnitsSchedulable = len(units)
	if len(units) == 0 {
		// No schedulable work, but connected idle on-prem agents must still be
		// counted so the autoscale gauge (agents_idle_onprem) is accurate on an
		// empty cycle. Demand stays zero because nothing is starving. Without
		// this, the deferred publish runs with an empty agent set and every idle
		// cycle wrongly exports idle_onprem=0.
		if agentInfos, err = c.getIdleAgents(ctx); err != nil {
			return res, fmt.Errorf("cycle: get idle agents (no-work path): %w", err)
		}
		res.IdleAgents = len(agentInfos)
		return res, nil
	}

	// Build UnitInfo with active-agent counts and binary versions
	// (joined from parent job_execution — scheduling_units doesn't
	// carry binary_version yet; Phase E may add it for perf).
	unitInfos, unitsByID, err = c.buildUnitInfos(ctx, units)
	if err != nil {
		return res, fmt.Errorf("cycle: build unit infos: %w", err)
	}

	// Step 2 (per-cycle rebuild): find idle compatible agents.
	agentInfos, err = c.getIdleAgents(ctx)
	if err != nil {
		return res, fmt.Errorf("cycle: get idle agents: %w", err)
	}
	res.IdleAgents = len(agentInfos)

	// Compatibility closure: prefer the cache when wired, fall back
	// to the inline closure for tests / setups that didn't construct
	// a CompatCache. Functionally identical; the cache just avoids
	// the per-cycle O(units × agents) version-pattern parse.
	//
	// Built BEFORE the no-idle-agents return below because preemption
	// needs it too. Note the fallback closure can only resolve agents in
	// agentInfos (idle ones), while preemption asks about the agent
	// holding the VICTIM task — which is by definition busy. That has
	// always been true; production wires compatCache, which reads from
	// the DB and answers for any agent.
	var compatFn CompatibilityFn
	if c.compatCache != nil {
		compatFn = c.compatCache.CompatFn(ctx)
	} else {
		// Engine-aware like CompatCache: the agent pattern compared is
		// the one for the unit's engine (binary_version for hashcat,
		// john_binary_version for John). For a hashcat unit this is the
		// original comparison unchanged.
		compatFn = func(unitID uuid.UUID, agentID int) bool {
			var unitVer string
			var unitEngine models.BinaryType
			for _, u := range unitInfos {
				if u.ID == unitID {
					unitVer = u.BinaryVersion
					unitEngine = u.Engine
					break
				}
			}
			var agentHashcatVer, agentJohnVer string
			for _, a := range agentInfos {
				if a.ID == agentID {
					agentHashcatVer = a.BinaryVersion
					agentJohnVer = a.JohnBinaryVersion
					break
				}
			}
			agentVer, ok := AgentPatternForEngine(agentHashcatVer, agentJohnVer, unitEngine)
			if !ok {
				return false
			}
			if unitVer == "" {
				return true
			}
			return version.IsCompatibleStr(agentVer, unitVer)
		}
	}

	// Engine capability gate (see withEngineCompat): stop a unit whose engine an
	// agent has not advertised in agents.capabilities from being handed to that
	// agent. Hashcat is never gated; a non-hashcat (John) unit runs only on an
	// agent that advertised the engine, else it fails closed. Composed outside
	// CompatCache for the same staleness reason as cloud isolation below.
	//
	// Only a non-hashcat unit can make this gate deny anything, so the per-cycle
	// capability snapshot is loaded ONLY when one is present — the all-hashcat
	// production path runs no extra query and the gate collapses to base.
	unitEngines := make(map[uuid.UUID]models.BinaryType, len(unitInfos))
	anyNonHashcatUnit := false
	johnUnitIDs := make([]uuid.UUID, 0)
	for _, u := range unitInfos {
		unitEngines[u.ID] = u.Engine
		if models.NormalizeEngine(u.Engine) != models.BinaryTypeHashcat {
			anyNonHashcatUnit = true
		}
		if models.NormalizeEngine(u.Engine) == models.BinaryTypeJohn {
			johnUnitIDs = append(johnUnitIDs, u.ID)
		}
	}
	agentEngines := map[int]map[models.BinaryType]bool{}
	if anyNonHashcatUnit {
		caps, capErr := c.loadAgentEngineCaps(ctx)
		if capErr != nil {
			// Fail closed for non-hashcat engines WITHOUT starving hashcat: an
			// empty map makes the gate deny every John unit this cycle (no agent
			// shows the engine) while hashcat — never gated — dispatches as usual.
			// Logged rather than propagated so a hiccup in this John-only query
			// cannot skip an all-hashcat cycle; the next cycle retries the load.
			debug.Error("cycle: load agent engine capabilities: %v (failing non-hashcat units closed this cycle)", capErr)
		} else {
			agentEngines = caps
		}
	}
	compatFn = withEngineCompat(compatFn, unitEngines, agentEngines)

	// John FORMAT + minimum-VERSION gate (see withJohnCapabilityCompat): once the
	// engine gate above has confirmed an agent even HAS John, this second layer
	// stops a John unit from landing on a John build that cannot run its hash
	// type's format, or whose version is below the format's floor.
	//
	// It FAILS OPEN on every missing/empty datum (see evalJohnGate): the backend
	// is upgraded before agents, so an agent that has not yet reported its
	// formats/version MUST keep receiving John work exactly as before. Unlike the
	// engine gate, a failed LOAD here therefore disables the gate (allows all)
	// rather than denying — a transient query error must never start withholding
	// John work from a working deployment.
	//
	// Loaded and composed as a real gate ONLY when some John unit this cycle has
	// a gating hash-type format; otherwise unitJohn is empty and the layer
	// collapses to base, so the all-hashcat path pays nothing.
	var unitJohn map[uuid.UUID]johnUnitMeta
	agentJohn := map[int]agentJohnCaps{}
	if len(johnUnitIDs) > 0 {
		meta, metaErr := c.loadUnitJohnMeta(ctx, johnUnitIDs)
		if metaErr != nil {
			debug.Error("cycle: load unit john metadata: %v (John format/version gate disabled this cycle)", metaErr)
		} else {
			unitJohn = meta
		}
		if len(unitJohn) > 0 {
			caps, capErr := c.loadAgentJohnCaps(ctx)
			if capErr != nil {
				debug.Error("cycle: load agent john capabilities: %v (John format/version gate allows all this cycle)", capErr)
			} else {
				agentJohn = caps
			}
		}
	}
	compatFn = withJohnCapabilityCompat(compatFn, unitJohn, agentJohn)

	// Cloud dispatch isolation.
	//
	// A rented instance may only ever receive work from the job it was
	// provisioned for. Composed HERE rather than inside CompatCache on
	// purpose: the cache's invalidation is unreliable (OnUnitChanged has no
	// production callers, OnAgentChanged only fires on connect/disconnect,
	// and WarmAll re-warms every 30s), so a cached `true` for an unrelated
	// unit could survive ~10 cycles. Since IsFileMapReady fails open and a
	// client is registered before its first agent_status arrives, that stale
	// entry could hand a freshly-registered cloud agent ANOTHER CLIENT'S JOB
	// on its very first cycle. Wrapping outside the cache caps staleness at
	// one 3-second cycle and leaves nothing to invalidate.
	//
	// The snapshot must cover ALL cloud agents, not just idle ones, because
	// preemption asks about the agent holding a victim task — and a paid
	// instance must never be preempted away from the job that bought it.
	compatFn = withCloudIsolation(compatFn, cloudLocks, unitsByID)

	if len(agentInfos) == 0 {
		// Every agent is busy. This used to return immediately, which made
		// preemption (Step 7, far below) unreachable in precisely the
		// situation it exists for: a high-priority job waiting while every
		// agent grinds on lower-priority work. Nothing can be allocated
		// this cycle, so pass no allocations — every eligible unit counts
		// as starving — and let the preemption pass free an agent for the
		// next cycle.
		c.preemptStarvingUnits(ctx, &res, unitInfos, nil, compatFn)
		return res, nil
	}

	// Step 4: allocate over ALL candidate units (accurate AND inaccurate).
	// The allocator decides which (agent, unit) pairs would run this cycle
	// per priority + max_agents + overflow + binary-compat. The next step
	// decides, per pair, whether it dispatches a real chunk or first needs a
	// benchmark — driving benchmarks off what would actually be dispatched
	// (so we only ever benchmark agent/unit combos that matter this cycle).
	mode := c.readOverflowMode(ctx)
	allocations = AllocateAgentsByPriority(unitInfos, agentInfos, mode, compatFn)
	res.Allocations = len(allocations)
	if len(allocations) == 0 {
		// Every idle-eligible agent is unallocated this cycle — record why
		// (no compatible job, no schedulable work) for the agent page.
		c.recordIdleReasons(agentInfos, unitInfos, allocations, nil, compatFn, unitJohn, agentJohn)
		// Same reasoning as the no-idle-agents return above: a starving
		// high-priority unit that the allocator couldn't place still
		// deserves a preemption attempt before we give up on the cycle.
		c.preemptStarvingUnits(ctx, &res, unitInfos, allocations, compatFn)
		return res, nil
	}

	// Step 4.5: classify each planned allocation as benchmark-vs-dispatch.
	// AllocateAgentsByPriority places each agent at most once, so a pair is
	// EITHER a benchmark OR a task this cycle — never both (hashcat runs one
	// thing at a time). A pair needs a benchmark when:
	//   - the unit's keyspace isn't accurate yet — the benchmark's progress[1]
	//     supplies the accurate effective keyspace (see HandleBenchmarkResult),
	//     OR
	//   - the agent has no cached speed for the unit's (attack_mode, hash_type,
	//     salt_count) combo — the dispatcher needs a speed to size the chunk.
	// Otherwise the pair is ready to dispatch a real chunk now.
	//
	// Every benchmark lookup below, the chunk-sizing speed read and the task's
	// job_tasks.compute use the pair's benchmark scope from BenchmarkScopeFor,
	// so a hashcat speed never satisfies a John unit or vice versa.
	unitInfoByID := make(map[uuid.UUID]UnitInfo, len(unitInfos))
	for _, ui := range unitInfos {
		unitInfoByID[ui.ID] = ui
	}
	agentInfoByID := make(map[int]AgentInfo, len(agentInfos))
	for _, ai := range agentInfos {
		agentInfoByID[ai.ID] = ai
	}
	allocScopes := make(map[Allocation]models.BenchmarkScope, len(allocations))

	var benchGaps []BenchmarkGap
	readyAllocations := make([]Allocation, 0, len(allocations))
	for _, alloc := range allocations {
		u := unitsByID[alloc.UnitID]
		if u == nil {
			res.Errors = append(res.Errors, fmt.Errorf("cycle: missing unit for allocation %s", alloc.UnitID))
			continue
		}
		scope := BenchmarkScopeFor(agentInfoByID[alloc.AgentID], unitInfoByID[alloc.UnitID])
		allocScopes[alloc] = scope
		hashType, saltNull := c.lookupHashTypeAndSalt(ctx, u.ParentJobID)
		if hashType < 0 {
			res.Errors = append(res.Errors, fmt.Errorf("cycle: hash-type lookup failed for unit %s", u.ID))
			continue
		}
		var saltPtr *int
		if saltNull.Valid {
			sc := int(saltNull.Int64)
			saltPtr = &sc
		}
		needsBench := !u.IsAccurateKeyspace
		if !needsBench {
			has, hErr := agentHasBenchmarkFor(ctx, c.db, alloc.AgentID, scope, u.AttackMode, hashType, saltPtr)
			if hErr != nil {
				res.Errors = append(res.Errors, fmt.Errorf("cycle: benchmark check (agent=%d unit=%s): %w", alloc.AgentID, u.ID, hErr))
				needsBench = true // can't confirm a cached speed → benchmark rather than mis-size a chunk
			} else if !has {
				needsBench = true
			}
		}
		if needsBench {
			// Storm guard: skip if this (agent, job, combo) is blocklisted —
			// a recent benchmark failed and AttributeBenchmarkFailure added an
			// entry (job-scoped or global). Without this we'd re-fire the same
			// failing benchmark every cycle, hammering the agent. The agent
			// sits this unit out until the entry clears/expires; another
			// compatible agent can still pick the unit up.
			if blocked, bErr := agentBenchmarkBlocklisted(ctx, c.db, alloc.AgentID, u.ParentJobID, scope, u.AttackMode, hashType); bErr != nil {
				res.Errors = append(res.Errors, fmt.Errorf("cycle: blocklist check (agent=%d unit=%s): %w", alloc.AgentID, u.ID, bErr))
				continue
			} else if blocked {
				continue
			}
			/*
			 * Readiness gate: never benchmark an agent that is mid-download.
			 *
			 * This is the asymmetry that cost a rented GPU eight minutes and a
			 * 24-hour blocklist. TASK dispatch is safe against missing files --
			 * the agent's ensure* chain fetches them and the rejection loop
			 * re-delivers -- so it is deliberately left fail-open here. A
			 * BENCHMARK had no such pre-flight and simply invoked hashcat.
			 *
			 * Applies to the benchmark branch ONLY, and only to 'in_progress'.
			 * A global sync_status gate was removed from getIdleAgents on
			 * purpose, because it means "holds the entire corpus" -- something
			 * cloud agents never do.
			 *
			 * A lookup error does NOT skip: refusing to benchmark on a
			 * transient DB error would stall dispatch, and the agent's own
			 * pre-flight now covers the case this gate is merely optimising.
			 */
			if syncing, sErr := agentFileSyncInProgress(ctx, c.db, alloc.AgentID, syncInProgressGrace); sErr != nil {
				debug.Warning("cycle: file-sync state check (agent=%d unit=%s): %v", alloc.AgentID, u.ID, sErr)
			} else if syncing {
				debug.Info("cycle: agent %d is still downloading its files; deferring benchmark for unit %s",
					alloc.AgentID, u.ID)
				continue
			}
			/*
			 * Second storm guard, for the case the blocklist cannot see: a
			 * benchmark that SUCCEEDED recently but was not accepted, so the
			 * cached-speed lookup above still reports the combo missing and we
			 * re-dispatch on every 3-second cycle forever.
			 *
			 * This throttle already existed but only in IdentifyMissingBenchmarks,
			 * which has no callers — the live path here inherited none of it. A
			 * lookup failure deliberately does NOT skip: refusing to benchmark
			 * on a transient DB error would stall dispatch entirely, and the
			 * blocklist above already bounds genuinely repeating failures.
			 */
			if recent, rErr := agentBenchmarkedSuccessfullyRecently(
				ctx, c.db, alloc.AgentID, scope, u.AttackMode, hashType, benchmarkRedispatchCooldown,
			); rErr != nil {
				debug.Warning("cycle: recent-benchmark check (agent=%d unit=%s): %v", alloc.AgentID, u.ID, rErr)
			} else if recent {
				debug.Warning("cycle: agent %d benchmarked (attack_mode=%d hash_type=%d) successfully "+
					"within %s but the cached-speed lookup still reports it missing — throttling "+
					"re-dispatch. This usually means the stored salt_count disagrees with the lookup.",
					alloc.AgentID, u.AttackMode, hashType, benchmarkRedispatchCooldown)
				continue
			}
			benchGaps = append(benchGaps, BenchmarkGap{
				AgentID:    alloc.AgentID,
				UnitID:     u.ID,
				AttackMode: u.AttackMode,
				HashType:   hashType,
				SaltCount:  saltPtr,
				Scope:      scope,
			})
			continue
		}
		readyAllocations = append(readyAllocations, alloc)
	}

	// Step 4.6: dispatch benchmarks for the pairs that need one. Fire-and-
	// forget — the result lands via HandleBenchmarkResult, which caches the
	// speed AND (for inaccurate units) flips is_accurate_keyspace using
	// progress[1]. These agents are excluded from task dispatch this cycle
	// (they aren't in readyAllocations) and from future idle pools until the
	// benchmark completes (getIdleAgents in-flight guard), so the agent never
	// runs a benchmark and a task at once. They pick up their real task on a
	// later cycle once the benchmark result lands.
	if len(benchGaps) > 0 {
		_, bdErrs := DispatchBenchmarks(ctx, c.db, c.wsSender, c.binaryResolver, benchGaps, unitsByID)
		res.Errors = append(res.Errors, bdErrs...)
		res.Benchmarked = len(benchGaps)
	}

	// Step 5: dispatch the ready allocations (accurate keyspace + cached speed).
	// Step 11m: read default_chunk_duration first — the v1 / unified system
	// setting the UI exposes. Fall back to the v2-era duplicate
	// target_chunk_seconds (migration 000149) only when default_chunk_duration
	// is missing or zero. Either name returns the same concept: target wall
	// time per chunk in seconds. This is only the STARTING point: dispatchOne
	// resolves system default -> per-job chunk_size_seconds -> cloud floor ->
	// TTL clamp. See resolveChunkDuration in dispatcher.go.
	targetChunkSec := c.readIntSetting(ctx, "default_chunk_duration", 0)
	if targetChunkSec <= 0 {
		targetChunkSec = c.readIntSetting(ctx, "target_chunk_seconds", 60)
	}
	minChunkSec := c.readIntSetting(ctx, "min_chunk_seconds", 5)

	var dispatched []DispatchedTask
	if len(readyAllocations) > 0 {
		agentSpeeds := c.readAgentSpeeds(ctx, readyAllocations, unitsByID, allocScopes)

		// Cloud sizing context: which allocated agents are rented, and how
		// long each has left. Chunks are clamped to that so work is never
		// planned past an instance's death.
		cloudTTL := make(map[int]int)
		for _, a := range agentInfos {
			if a.IsCloud {
				cloudTTL[a.ID] = a.CloudTTLRemainingSec
			}
		}

		dispatchIn := DispatchInputs{
			Allocations:        readyAllocations,
			Units:              unitsByID,
			AgentSpeeds:        agentSpeeds,
			Scopes:             allocScopes,
			TargetChunkSeconds: targetChunkSec,
			MinChunkSeconds:    minChunkSec,
			// A FLOOR for rented agents, not an override — 0 disables it.
			// String literal rather than cloud.SettingChunkDurationSeconds:
			// cloud's tests import scheduler, so a production edge the other
			// way would be an import cycle.
			CloudChunkSeconds:         c.readIntSetting(ctx, "cloud_chunk_duration_seconds", 0),
			CloudTTLRemaining:         cloudTTL,
			CloudTeardownSlackSeconds: c.readIntSetting(ctx, "cloud_teardown_slack_seconds", 120),
			EndgameShares: c.computeEndgameShares(ctx, readyAllocations, unitsByID,
				unitInfoByID, agentSpeeds, targetChunkSec, minChunkSec),
		}
		var dispatchErrs []error
		dispatched, dispatchErrs = DispatchOneChunkPerAgent(ctx, c.db, dispatchIn)
		res.Errors = append(res.Errors, dispatchErrs...)
		res.Dispatched = len(dispatched)
	}

	// Step 6: fan out WebSocket task_assignment messages.
	//
	// Each dispatched task's per-agent metadata lookup
	// (binary_path, extra_parameters, enabled_devices, hashlist meta)
	// runs read-only against the DB and finishes with a non-blocking
	// channel send. Nothing in the loop body shares mutable state
	// with another iteration except res.Errors, so we fan out with a
	// bounded semaphore to slash tail latency on large batches (e.g.,
	// 15 agents allocated in one cycle).
	//
	// Concurrency cap is a system setting so operators can dial it
	// down if the DB shows lock contention or up if dispatch tail is
	// visible. Default 16 matches typical fleet sizes.
	fanoutLimit := c.readIntSetting(ctx, "scheduler_v2_fanout_concurrency", 16)
	if fanoutLimit < 1 {
		fanoutLimit = 1
	}
	sem := make(chan struct{}, fanoutLimit)
	var wg sync.WaitGroup
	appendErr := func(err error) {
		c.fanoutMu.Lock()
		res.Errors = append(res.Errors, err)
		c.fanoutMu.Unlock()
	}
	for _, dt := range dispatched {
		unit := unitsByID[dt.UnitID]
		if unit == nil {
			appendErr(fmt.Errorf("cycle: missing unit for dispatched task %s", dt.TaskID))
			continue
		}
		// The parent job's engine, from the same UnitInfo the allocation
		// and its benchmark scope were computed from. A missing entry is
		// "" (hashcat); DetermineBinaryForTask cross-checks it against the
		// job row, so it can never resolve a binary of the wrong engine.
		engine := unitInfoByID[dt.UnitID].Engine
		wg.Add(1)
		sem <- struct{}{}
		go func(dt DispatchedTask, unit *models.SchedulingUnit, engine models.BinaryType) {
			defer wg.Done()
			defer func() { <-sem }()
			// Transition the parent job_execution from 'pending' to
			// 'running' on first dispatch. StartJobExecution is gated
			// on WHERE status='pending' at the repo layer, so
			// concurrent calls for the same job are no-ops on all but
			// one — safe to call from goroutines. Without this call
			// the job UI stays "pending" forever even though tasks
			// are flowing — the legacy scheduler did this from
			// inside executeTaskAssignment; the v2 cycle has no
			// equivalent and must do it explicitly here.
			if c.jobStarter != nil {
				if err := c.jobStarter.StartJobExecution(ctx, unit.ParentJobID); err != nil {
					debug.Debug("scheduler-v2: StartJobExecution(%s) noop or non-fatal: %v", unit.ParentJobID, err)
				}
			}
			if err := c.sendAssignment(ctx, dt, unit, engine, targetChunkSec); err != nil {
				appendErr(fmt.Errorf("cycle: send task %s to agent %d: %w", dt.TaskID, dt.AgentID, err))
				// Don't roll back the DB insert. The heartbeat sweep
				// recovers if the agent never gets the message.
			}
		}(dt, unit, engine)
	}
	wg.Wait()

	// Step 7: preemption. If any schedulable units got zero
	// allocations this cycle, look for compatible lower-priority
	// running tasks we can stop to free agents for them. The
	// preempted tasks become gaps via the existing stop ->
	// RecoverTaskByID flow (stopped-progress or stop-ack, whichever
	// lands first), and the freed agents are picked up in the next
	// cycle.
	//
	// Gated on BOTH the global job_interruption_enabled switch and the
	// per-job allow_high_priority_override flag (checked inside
	// computeStarvingUnits). Default for the global switch is FALSE,
	// matching v1's strict `*value != "true"` test in CanInterruptJob —
	// an unreadable or missing setting must not silently start stopping
	// running work.
	c.preemptStarvingUnits(ctx, &res, unitInfos, allocations, compatFn)

	// Step 8: record why any idle-eligible agent ended up with neither a task
	// nor a benchmark this cycle (binary mismatch, caps, etc.), and clear the
	// reasons for agents that did get work. Buffered + deduped by the recorder.
	c.recordIdleReasons(agentInfos, unitInfos, allocations, benchGaps, compatFn, unitJohn, agentJohn)

	return res, nil
}

// preemptStarvingUnits is Step 7: if any schedulable unit got zero
// allocations this cycle, try to free an agent for it by stopping a
// compatible lower-priority running task.
//
// Called from THREE places in RunOnce, all of which are "this cycle
// could not place work": no idle agents at all, no allocations made, and
// the normal end-of-cycle path. The first two used to return before ever
// reaching Step 7, which meant preemption never ran in the one situation
// that actually needs it — every agent busy on lower-priority work while
// a high-priority job waits (GH #77).
//
// Preemption is gated on BOTH the global job_interruption_enabled switch
// (checked here) and the per-job allow_high_priority_override flag
// (checked inside computeStarvingUnits). The global switch defaults to
// FALSE, matching v1's strict `*value != "true"` test in CanInterruptJob:
// an unreadable or missing setting must never silently start stopping
// running work.
//
// Errors accumulate into res.Errors; the freed agent is picked up on the
// next cycle.
func (c *Cycle) preemptStarvingUnits(
	ctx context.Context,
	res *CycleResult,
	unitInfos []UnitInfo,
	allocations []Allocation,
	compatFn CompatibilityFn,
) {
	starving := computeStarvingUnits(unitInfos, allocations)
	if len(starving) == 0 {
		return
	}
	if !c.readBoolSetting(ctx, "job_interruption_enabled", false) {
		debug.Info("scheduler-v2: %d unit(s) starving but preemption skipped (job_interruption_enabled is off)", len(starving))
		return
	}
	preempted, perrs := FindAndPreempt(ctx, c.db, c.wsSender, starving, compatFn)
	res.Errors = append(res.Errors, perrs...)
	if len(preempted) > 0 {
		debug.Info("scheduler-v2: issued %d preemption(s)", len(preempted))
	}
}

// computeStarvingUnits returns the schedulable units (from the
// allocator's input) that ended up with zero allocations this cycle
// AND could legitimately benefit from a preemption. Only those at
// non-zero priority are eligible — priority-0 jobs never preempt
// anything (and at the bottom of the queue there's nothing lower to
// preempt anyway) — and only those whose parent job opted in via
// allow_high_priority_override.
//
// Parent-cap awareness: a unit whose parent job is already at its
// MaxAgents cap (via in-flight tasks or via sibling units that took
// the cap this cycle) is NOT starving — preempting another job to
// free an agent wouldn't help because the parent cap blocks any new
// allocation to this unit. Without this check, increment-job sibling
// layers (which share the parent cap) get treated as starving and
// trigger needless preemption of lower-priority jobs every cycle —
// the dispatched task gets preempted milliseconds later and ends up
// in 'pending' with NULL agent_id (via SetTaskPending), thrashing
// agents and preventing the lower-priority job from making progress.
func computeStarvingUnits(units []UnitInfo, allocations []Allocation) []UnitInfo {
	allocated := map[uuid.UUID]bool{}
	// Build unit_id → parent map and tally per-parent allocations
	// produced this cycle. UnitInfo.ActiveAgentCount already includes
	// in-flight tasks across the parent's siblings.
	unitParent := map[uuid.UUID]uuid.UUID{}
	for _, u := range units {
		unitParent[u.ID] = u.ParentJobID
	}
	parentAllocatedThisCycle := map[uuid.UUID]int{}
	for _, a := range allocations {
		allocated[a.UnitID] = true
		if pid, ok := unitParent[a.UnitID]; ok {
			parentAllocatedThisCycle[pid]++
		}
	}

	var starving []UnitInfo
	for _, u := range units {
		if u.Priority <= 0 {
			continue
		}
		// Per-job opt-in: a job whose allow_high_priority_override is off
		// never stops anyone else's work to get an agent, no matter how
		// high its priority. Mirrors v1, where only pending jobs carrying
		// this flag were considered as interrupters.
		if !u.AllowHighPriorityOverride {
			continue
		}
		if allocated[u.ID] {
			continue
		}
		// Parent-cap check: if the parent's max_agents is set and the
		// parent has no remaining slots, this unit isn't starving —
		// it's parent-capped. Preemption can't help.
		if u.MaxAgents > 0 {
			parentTotal := u.ActiveAgentCount + parentAllocatedThisCycle[u.ParentJobID]
			if parentTotal >= u.MaxAgents {
				continue
			}
		}
		starving = append(starving, u)
	}
	return starving
}

// buildUnitInfos converts SchedulingUnit rows into the allocator's
// UnitInfo. JOINs job_executions to get the binary_version AND the
// live priority + max_agents — those two fields are NOT denormalized
// onto scheduling_units (migration 000153 dropped them) precisely
// because they need to reflect operator edits in the admin UI on the
// next scheduler cycle. Also returns a map of unit_id ->
// *SchedulingUnit for the dispatcher's lookup needs.
func (c *Cycle) buildUnitInfos(ctx context.Context, units []*models.SchedulingUnit) ([]UnitInfo, map[uuid.UUID]*models.SchedulingUnit, error) {
	if len(units) == 0 {
		return nil, nil, nil
	}

	// Collect parent job IDs and query the live job-level fields.
	parentIDs := make([]uuid.UUID, 0, len(units))
	for _, u := range units {
		parentIDs = append(parentIDs, u.ParentJobID)
	}

	// Single query: parent_id -> (binary_version, priority, max_agents).
	// ANY($1) with a UUID array; lib/pq handles the array marshalling.
	// allow_high_priority_override is nullable (migration 000049 added it
	// with DEFAULT false but no NOT NULL), so COALESCE it — a NULL would
	// otherwise fail the bool scan on rows predating the default.
	// engine is NOT NULL DEFAULT 'hashcat' (migration 20261117120100) and
	// feeds BenchmarkScopeFor.
	type parentRow struct {
		binaryVersion   string
		priority        int
		maxAgents       int
		allowPreemption bool
		engine          models.BinaryType
	}
	parents := make(map[uuid.UUID]parentRow)
	rows, err := c.db.QueryContext(ctx, `
		SELECT id, COALESCE(binary_version, ''), priority, max_agents,
		       COALESCE(allow_high_priority_override, false),
		       engine
		FROM job_executions
		WHERE id = ANY($1::uuid[])
	`, uuidSliceToTextArray(parentIDs))
	if err != nil {
		return nil, nil, fmt.Errorf("query parent job fields: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var pr parentRow
		if err := rows.Scan(&id, &pr.binaryVersion, &pr.priority, &pr.maxAgents, &pr.allowPreemption, &pr.engine); err != nil {
			return nil, nil, fmt.Errorf("scan parent job row: %w", err)
		}
		parents[id] = pr
	}

	// Get active-agent counts per PARENT JOB. For non-increment jobs
	// this is identical to per-unit. For increment jobs (multiple
	// layer units per parent), the count aggregates across siblings so
	// the allocator's parent-cap check sees the true total. All sibling
	// UnitInfos receive the same value below.
	counts, err := c.activeAgentCountsByParent(ctx, units)
	if err != nil {
		return nil, nil, err
	}

	// Per-unit interval coverage (sum of non-failed range widths in base
	// units). Used to compute MaxNewChunksThisCycle below — without
	// this hint, the FIFO/RR overflow paths blindly pile extras on the
	// oldest tier unit even when its keyspace is fully tiled by
	// in-flight chunks, leaving the surplus agents idle for the cycle.
	coverage, err := c.intervalCoverageByUnit(ctx, units)
	if err != nil {
		return nil, nil, fmt.Errorf("compute interval coverage: %w", err)
	}

	// Conservative per-chunk effective-keyspace estimate used to bound
	// "how many more chunks fit on this unit this cycle." Mirrors the
	// dispatcher's sizeChunk math when agent_speed is unknown:
	// chunk_size_effective ≈ target_chunk_seconds × conservative_speed.
	// Reading the system setting once here avoids per-unit lookups.
	targetChunkSeconds := c.readTargetChunkSeconds(ctx)
	if targetChunkSeconds <= 0 {
		targetChunkSeconds = 60
	}
	chunkEstimateEffective := int64(targetChunkSeconds) * ConservativeAgentSpeed

	infos := make([]UnitInfo, 0, len(units))
	byID := make(map[uuid.UUID]*models.SchedulingUnit, len(units))
	for _, u := range units {
		p := parents[u.ParentJobID]

		// MaxNewChunksThisCycle: how many fresh chunks could realistically
		// dispatch on this unit this cycle. Floor of MaxAgents so Phase 1
		// cap-fill always fits; ceiling of remaining-effective-keyspace
		// divided by the chunk-size estimate so overflow doesn't pile
		// past what the dispatcher could actually use. Unbounded (-1
		// sentinel via 0 default) for units missing base_keyspace —
		// safest fallback is current behavior.
		maxNew := 0
		if u.BaseKeyspace != nil && *u.BaseKeyspace > 0 {
			coveredBase := coverage[u.ID]
			remainingBase := *u.BaseKeyspace - coveredBase
			if remainingBase < 0 {
				remainingBase = 0
			}
			// remainingEffective = effective × remainingBase / base, an EXACT
			// big.Int multiply-then-divide (effective_keyspace is NUMERIC and the
			// product can exceed int64, e.g. base 1e10 × multiplier 1e9 = 1e19).
			// Using the exact ratio rather than a pre-divided/truncated multiplier
			// keeps this per-cycle chunk cap from under-counting on non-integer
			// ratios (base×2.9999 would have truncated to ×2). chunksFit only needs
			// to be an int per-cycle cap; clamp anything past MaxInt32 to
			// "effectively unlimited."
			remainingEffective := u.EffectiveKeyspace.MulInt64(remainingBase).DivInt64(*u.BaseKeyspace)
			if remainingEffective.CmpInt64(remainingBase) < 0 {
				// effective should be >= base; guard a shrunk/zero effective by
				// falling back to at least the base remainder (mirrors the old
				// multiplier>=1 clamp).
				remainingEffective = models.NewBigInt(remainingBase)
			}
			chunksFit := 0
			if remainingEffective.IsPositive() {
				fit := remainingEffective.DivInt64(chunkEstimateEffective)
				if v, ok := fit.Int64Checked(); ok && v <= int64(math.MaxInt32) {
					chunksFit = int(v)
				} else {
					chunksFit = math.MaxInt32
				}
				if chunksFit < 1 {
					chunksFit = 1
				}
			}
			// Floor at MaxAgents so the Phase 1 baseline cap always
			// fits even when the estimate would otherwise round to 0.
			// MaxAgents=0 means "unlimited," which we read as the larger
			// of the two.
			maxNew = chunksFit
			if p.maxAgents > 0 && maxNew < p.maxAgents {
				maxNew = p.maxAgents
			}
		}

		infos = append(infos, UnitInfo{
			ID:                        u.ID,
			ParentJobID:               u.ParentJobID,
			Priority:                  p.priority,
			MaxAgents:                 p.maxAgents,
			BinaryVersion:             p.binaryVersion,
			Engine:                    models.NormalizeEngine(p.engine),
			ActiveAgentCount:          counts[u.ParentJobID],
			CreatedAtNanos:            u.CreatedAt.UnixNano(),
			MaxNewChunksThisCycle:     maxNew,
			AllowHighPriorityOverride: p.allowPreemption,
			RequiredFiles:             unitRequiredFiles(u),
		})
		byID[u.ID] = u
	}
	return infos, byID, nil
}

// unitRequiredFiles returns the immutable, shareable files a unit needs, in
// wire-path form, for the allocator's locality tiebreak (UnitInfo.RequiredFiles).
// It combines the unit's already-resolved WordlistRefs and RuleFileRefs
// (populated once at unit creation in job_execution_v2.go — no query needed
// here) and drops the two ref shapes that are NOT locality-relevant:
//
//   - wordlists/clients/… — per-client wordlists an agent fetches per task and
//     which never live on the share.
//   - wordlists/association/… — the -a 9 association list, likewise per-task.
//
// Both download regardless of agent, so preferring a holder of them would be
// meaningless. A nil/empty result means "no locality preference," which
// localityScore treats as score 0 for every agent — identical to pre-WS7
// behavior.
func unitRequiredFiles(u *models.SchedulingUnit) []string {
	if u == nil {
		return nil
	}
	out := make([]string, 0, len(u.WordlistRefs)+len(u.RuleFileRefs))
	for _, ref := range u.WordlistRefs {
		if strings.HasPrefix(ref, "wordlists/clients/") || strings.HasPrefix(ref, "wordlists/association/") {
			continue
		}
		out = append(out, ref)
	}
	// Rule refs are always shareable (rules/…); include them all.
	out = append(out, u.RuleFileRefs...)
	if len(out) == 0 {
		return nil
	}
	return out
}

// intervalCoverageByUnit returns unit_id -> sum of (range_end - range_start)
// for all non-failed intervals on that unit. Used by buildUnitInfos to
// compute "remaining base keyspace" for the per-cycle overflow cap.
func (c *Cycle) intervalCoverageByUnit(ctx context.Context, units []*models.SchedulingUnit) (map[uuid.UUID]int64, error) {
	if len(units) == 0 {
		return nil, nil
	}
	ids := make([]uuid.UUID, 0, len(units))
	for _, u := range units {
		ids = append(ids, u.ID)
	}
	rows, err := c.db.QueryContext(ctx, `
		SELECT scheduling_unit_id, COALESCE(SUM(range_end - range_start), 0)
		FROM job_keyspace_intervals
		WHERE scheduling_unit_id = ANY($1::uuid[])
		  AND status <> 'failed'
		GROUP BY scheduling_unit_id
	`, uuidSliceToTextArray(ids))
	if err != nil {
		return nil, fmt.Errorf("query interval coverage: %w", err)
	}
	defer rows.Close()
	out := make(map[uuid.UUID]int64, len(ids))
	for rows.Next() {
		var id uuid.UUID
		var covered int64
		if err := rows.Scan(&id, &covered); err != nil {
			return nil, fmt.Errorf("scan interval coverage: %w", err)
		}
		out[id] = covered
	}
	return out, rows.Err()
}

// readTargetChunkSeconds fetches the target_chunk_seconds system setting,
// falling back to 60s if unset/invalid. Used by buildUnitInfos to
// estimate how many more chunks fit on a unit this cycle.
func (c *Cycle) readTargetChunkSeconds(ctx context.Context) int {
	if c.systemSettingsRepo == nil {
		return 60
	}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	setting, err := c.systemSettingsRepo.GetSetting(rctx, "target_chunk_seconds")
	if err != nil || setting == nil || setting.Value == nil {
		return 60
	}
	n, err := strconv.Atoi(*setting.Value)
	if err != nil || n <= 0 {
		return 60
	}
	return n
}

// activeAgentCountsByParent returns parent_job_id -> count of in-flight
// (assigned/running) scheduler-v2 tasks aggregated across ALL units of
// the parent, including units that may no longer be in the schedulable
// set. Critical for the parent-cap allocator: once a sibling unit has
// no more gaps it falls out of the schedulable list, but its running
// task still counts toward the parent's max_agents cap. Filtering on
// parent_job_id (not unit IDs) keeps the count correct in that case.
// Tasks without scheduling_unit_id are legacy and excluded by the JOIN.
func (c *Cycle) activeAgentCountsByParent(ctx context.Context, units []*models.SchedulingUnit) (map[uuid.UUID]int, error) {
	// De-dupe parent IDs — increment jobs have multiple units sharing
	// one parent.
	seen := make(map[uuid.UUID]struct{}, len(units))
	parentIDs := make([]uuid.UUID, 0, len(units))
	for _, u := range units {
		if _, dup := seen[u.ParentJobID]; dup {
			continue
		}
		seen[u.ParentJobID] = struct{}{}
		parentIDs = append(parentIDs, u.ParentJobID)
	}
	out := map[uuid.UUID]int{}
	// Cloud agents are excluded from this count for the same reason they
	// bypass the cap in fillTier: max_agents budgets the SHARED on-prem pool,
	// and a dedicated rented instance is not part of it. Counting them here
	// while exempting them in the allocator would double-book the cap from
	// opposite directions and starve the on-prem agents instead.
	rows, err := c.db.QueryContext(ctx, `
		SELECT su.parent_job_id, COUNT(*)
		FROM job_tasks t
		JOIN scheduling_units su ON su.id = t.scheduling_unit_id
		LEFT JOIN agents a ON a.id = t.agent_id
		WHERE su.parent_job_id = ANY($1::uuid[])
		  AND t.status IN ('assigned', 'running')
		  AND a.cloud_instance_id IS NULL
		GROUP BY su.parent_job_id
	`, uuidSliceToTextArray(parentIDs))
	if err != nil {
		return nil, fmt.Errorf("query active agent counts by parent: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var parentID uuid.UUID
		var n int
		if err := rows.Scan(&parentID, &n); err != nil {
			return nil, fmt.Errorf("scan active count: %w", err)
		}
		out[parentID] = n
	}
	return out, nil
}

// getIdleAgents returns agents that are:
//   - currently WebSocket-connected (per wsSender.GetConnectedAgents,
//     the source of truth for "agent is online" — not the agents.status
//     or agents.last_heartbeat columns, which are derived snapshots
//     maintained by legacy handlers and can be stale),
//   - operator-enabled (is_enabled is the only operator-controlled
//     "this agent should accept work" knob),
//   - not currently running a scheduler-v2 task.
//
// Intentionally does NOT filter on sync_status. The agent's per-task
// pre-flight (ensureHashlist, ensureAssociationFiles, ensureClientPotfile,
// etc. in agent/internal/jobs/jobs.go) handles file sync per-job at
// dispatch time. The legacy sync_status='completed' gate was a global
// "files are warm" precondition that doesn't match the v2 dispatch
// model.
func (c *Cycle) getIdleAgents(ctx context.Context) ([]AgentInfo, error) {
	connected := c.wsSender.GetConnectedAgents()
	if len(connected) == 0 {
		return nil, nil
	}

	// Filter out agents that are currently in graceful-shutdown
	// handshake, OR that rejected a task within the rejection-cooldown
	// window. Without these the cycle would push a fresh task at an
	// agent we already know can't accept it — wasting the round trip,
	// creating zombie 'assigned' rows, and (for the rejection case)
	// looping a rejection storm until the agent's real task finally
	// flips to 'running' in the DB.
	live := make([]int, 0, len(connected))
	for _, agentID := range connected {
		if c.wsSender.IsShuttingDown(agentID) {
			continue
		}
		if c.wsSender.WasRecentlyRejected(agentID) {
			debug.Debug("scheduler-v2: agent %d in rejection cooldown; skipping this cycle", agentID)
			continue
		}
		// Skip agents that EXPLICITLY reported their startup file map isn't
		// built yet. Dispatching to one would only earn a rejection that the
		// backend records as a permanent failed task row (GH #61). Fail-open:
		// agents that never report readiness (older versions) return true here
		// and stay eligible.
		if !c.wsSender.IsFileMapReady(agentID) {
			debug.Debug("scheduler-v2: agent %d file map not ready; skipping this cycle", agentID)
			continue
		}
		// Skip network_direct agents whose share mount is offline (they report
		// share_ready=false), so their tasks go to a healthy agent until the
		// mount returns. Fail-open for non-share/older agents (network-share
		// feature).
		if !c.wsSender.IsShareReady(agentID) {
			debug.Debug("scheduler-v2: agent %d network share not ready; skipping this cycle", agentID)
			continue
		}
		live = append(live, agentID)
	}
	if len(live) == 0 {
		return nil, nil
	}

	// Postgres int[] -> use ANY().
	connectedArr := intSliceToBigintArray(live)

	// An agent is idle only if it has no in-flight scheduler-v2 task AND no
	// in-flight benchmark. The benchmark exclusion enforces "one hashcat
	// invocation at a time" ACROSS cycles: DispatchBenchmarks records a
	// benchmark_requests row (completed_at NULL) before sending, and a real
	// benchmark can take minutes to return. Without this guard the next cycle
	// would see the still-benchmarking agent as idle and hand it a task,
	// colliding with the running benchmark. The window matches
	// benchmarkInFlightWindow so a crashed/never-returned benchmark eventually
	// frees the agent for a retry rather than wedging it forever.
	benchWindowSecs := int(benchmarkInFlightWindow / time.Second)
	// ci.ttl_epoch drives the chunk TTL clamp; ci.id marks the agent as cloud.
	// LEFT JOIN so on-prem agents are unaffected. retired_at excludes cloud
	// agents whose instance has finished — they are kept for cost attribution
	// rather than deleted, so they must be filtered here instead.
	rows, err := c.db.QueryContext(ctx, `
		SELECT a.id, COALESCE(a.binary_version, ''), COALESCE(a.john_binary_version, ''),
		       (a.cloud_instance_id IS NOT NULL) AS is_cloud,
		       COALESCE(GREATEST(0, EXTRACT(EPOCH FROM (ci.ttl_epoch - NOW()))), 0)::int AS cloud_ttl_remaining,
		       COALESCE(a.storage_tier, '') AS storage_tier
		FROM agents a
		LEFT JOIN cloud_instances ci ON ci.id = a.cloud_instance_id
		WHERE a.id = ANY($1::bigint[])
		  AND a.is_enabled = true
		  AND a.retired_at IS NULL
		  AND a.status <> 'updating'
		  /*
		   * A rented instance on the way DOWN must receive no new work.
		   *
		   * This is what gives cloud_instances.state = 'draining' meaning. The
		   * budget ladder's drain rung wrote that state and nothing read it, so
		   * an instance at >=99% of its client's cap kept being handed fresh
		   * chunks right up until the 100% rung killed it mid-chunk.
		   *
		   * An exclusion list, NOT a positive "state = running" filter: the
		   * pre-work states
		   * (requested/launching/provisioning/syncing) must stay eligible,
		   * because an agent registers and can accept a task while its instance
		   * row still says provisioning. Gating positively on 'running' would
		   * strand every cold cloud agent. Fail open on the way up, closed on
		   * the way down.
		   *
		   * 'terminating' is included because ListLive still returns it and the
		   * reaper retries it every sweep, so an instance whose Destroy call
		   * failed can sit there indefinitely.
		   *
		   * The ci.id IS NULL arm covers every on-prem agent, and a cloud agent
		   * whose instance row was deleted — the LEFT JOIN stays a no-op for
		   * the non-cloud fleet, which a bare state test would not.
		   *
		   * Benchmark dispatch needs no separate filter: benchGaps is built
		   * inside the loop over this function's output, so it inherits this.
		   */
		  AND (ci.id IS NULL OR ci.state NOT IN ('draining','terminating','terminated','failed'))
		  AND NOT EXISTS (
			  SELECT 1 FROM job_tasks t
			  WHERE t.agent_id = a.id
				AND t.status IN ('assigned', 'running')
				AND t.scheduling_unit_id IS NOT NULL
		  )
		  -- Deliberately NOT scoped by engine/compute: an agent running a
		  -- benchmark of ANY engine is busy.
		  AND NOT EXISTS (
			  SELECT 1 FROM benchmark_requests br
			  WHERE br.agent_id = a.id
				AND br.completed_at IS NULL
				AND br.requested_at > NOW() - ($2 || ' seconds')::INTERVAL
		  )
	`, connectedArr, benchWindowSecs)
	if err != nil {
		return nil, fmt.Errorf("query idle agents: %w", err)
	}
	defer rows.Close()

	var out []AgentInfo
	for rows.Next() {
		var id int
		var ver, johnVer string
		var isCloud bool
		var ttlRemaining int
		var storageTier string
		if err := rows.Scan(&id, &ver, &johnVer, &isCloud, &ttlRemaining, &storageTier); err != nil {
			return nil, fmt.Errorf("scan idle agent: %w", err)
		}
		out = append(out, AgentInfo{
			ID:                   id,
			BinaryVersion:        ver,
			JohnBinaryVersion:    johnVer,
			BenchmarkSpeed:       0, // filled later by readAgentSpeeds
			IsCloud:              isCloud,
			CloudTTLRemainingSec: ttlRemaining,
			StorageTier:          storageTier,
			// HeldFiles comes from the WS handler's in-memory inventory,
			// not the DB. Fail-open: an agent that hasn't reported an
			// inventory yet gets nil and simply scores 0 in the locality
			// tiebreak.
			HeldFiles: c.wsSender.AgentHeldFiles(id),
		})
	}

	// Agent scheduling filter (mirrors legacy
	// JobExecutionService.filterAvailableAgents). If the global
	// `agent_scheduling_enabled` setting is on, AND the per-agent
	// SchedulingEnabled toggle is on, AND the current UTC time is NOT
	// inside the agent's approved schedule window, exclude the agent.
	// Either dep being nil disables the filter entirely (safe default
	// for tests that don't wire these up).
	if c.scheduleRepo == nil || c.agentRepo == nil || c.systemSettingsRepo == nil || len(out) == 0 {
		return out, nil
	}
	schedulingSetting, sErr := c.systemSettingsRepo.GetSetting(ctx, "agent_scheduling_enabled")
	globalOn := sErr == nil && schedulingSetting != nil && schedulingSetting.Value != nil && *schedulingSetting.Value == "true"
	if !globalOn {
		return out, nil
	}
	filtered := out[:0]
	for _, ai := range out {
		agent, aErr := c.agentRepo.GetByID(ctx, ai.ID)
		if aErr != nil {
			debug.Warning("scheduler-v2: lookup agent %d for scheduling check: %v", ai.ID, aErr)
			// Treat as ineligible — safer than overdispatching outside an
			// agent's window.
			continue
		}
		if !agent.SchedulingEnabled {
			// Per-agent scheduling off → agent runs 24/7 (when connected).
			filtered = append(filtered, ai)
			continue
		}
		scheduled, schedErr := c.scheduleRepo.IsAgentScheduledNow(ctx, ai.ID)
		if schedErr != nil {
			debug.Warning("scheduler-v2: IsAgentScheduledNow(agent=%d): %v", ai.ID, schedErr)
			continue
		}
		if scheduled {
			filtered = append(filtered, ai)
		}
	}
	return filtered, nil
}

// readAgentSpeeds returns a (agent_id -> speed) map populated from
// agent_benchmarks for the (attack_mode, hash_type, salt_count) combo
// each allocated unit needs. Missing entries fall through to
// ConservativeAgentSpeed in the dispatcher.
//
// Salt-aware lookup:
//   - For salted hash types, the desired salt_count is the parent
//     hashlist's total_hashes (per the legacy benchmark insertion
//     convention at job_scheduling_benchmark_planning.go).
//   - For non-salted hash types, the desired salt_count is NULL.
//   - The query prefers an exact (NULL-safe) salt_count match and
//     falls back to the most-recent benchmark for the combo with any
//     salt count, so a new salt count doesn't kill the chunk size.
//   - The salt-count fallback stays inside the allocation's benchmark
//     scope (scopes[alloc], from BenchmarkScopeFor): a speed of another
//     engine or compute is never used. A missing entry means the hashcat
//     scope (Normalize of the zero value).
func (c *Cycle) readAgentSpeeds(ctx context.Context, allocations []Allocation, unitsByID map[uuid.UUID]*models.SchedulingUnit, scopes map[Allocation]models.BenchmarkScope) map[int]int64 {
	out := map[int]int64{}
	for _, alloc := range allocations {
		u := unitsByID[alloc.UnitID]
		if u == nil {
			continue
		}
		hashType, saltCount := c.lookupHashTypeAndSalt(ctx, u.ParentJobID)
		if hashType < 0 {
			continue
		}
		scope := scopes[alloc].Normalize()
		var speed int64
		// IS NOT DISTINCT FROM is NULL-safe equality. The ORDER BY
		// pushes the exact-salt match to the top, then most-recent.
		err := c.db.QueryRowContext(ctx, `
			SELECT speed FROM agent_benchmarks
			WHERE agent_id = $1 AND attack_mode = $2 AND hash_type = $3
			  AND engine = $5 AND compute = $6
			ORDER BY
			  CASE WHEN salt_count IS NOT DISTINCT FROM $4 THEN 0 ELSE 1 END,
			  updated_at DESC
			LIMIT 1
		`, alloc.AgentID, u.AttackMode, hashType, saltCount, scope.Engine, scope.Compute).Scan(&speed)
		if err == nil && speed > 0 {
			out[alloc.AgentID] = speed
		}
	}
	return out
}

// lookupHashTypeAndSalt resolves (hash_type_id, desired_salt_count)
// for a scheduling unit. desired_salt_count is the hashlist's
// total_hashes when the hash type is salted, or sql.NullInt64{}
// (meaning NULL) otherwise. Returns (-1, NullInt64{}) on any lookup
// failure; the caller treats that as "unknown" and skips speed
// lookup.
func (c *Cycle) lookupHashTypeAndSalt(ctx context.Context, parentJobID uuid.UUID) (int, sql.NullInt64) {
	var ht int
	var isSalted bool
	var totalHashes int
	err := c.db.QueryRowContext(ctx, `
		SELECT h.hash_type_id, ht.is_salted, h.total_hashes
		FROM job_executions je
		JOIN hashlists h ON h.id = je.hashlist_id
		JOIN hash_types ht ON ht.id = h.hash_type_id
		WHERE je.id = $1
	`, parentJobID).Scan(&ht, &isSalted, &totalHashes)
	if err != nil {
		return -1, sql.NullInt64{}
	}
	if isSalted && totalHashes > 0 {
		return ht, sql.NullInt64{Int64: int64(totalHashes), Valid: true}
	}
	return ht, sql.NullInt64{} // NULL salt_count
}

// formatJohnNodeSpec renders John's 1-indexed INCLUSIVE "--node=MIN-MAX/TOTAL"
// string from the scheduler's 0-indexed HALF-OPEN base interval
// [rangeStart,rangeEnd) and the unit's virtual-node TOTAL (its base keyspace).
//
// This is the ONE place the two conventions are bridged: the interval and
// sizeChunk math stay 0-indexed half-open everywhere else. The mapping is
// a = rangeStart+1, b = rangeEnd — so the first chunk [0,n) becomes "1-n/TOTAL"
// and [4,8) becomes "5-8/TOTAL". Returns "" (caller omits --node) when TOTAL is
// not positive or the interval is empty/invalid, rather than emit a node string
// John would reject.
//
// It also returns "" when the interval covers the ENTIRE keyspace
// ([0,total) → "1-total/total"): John rejects a node range that spans the whole
// set ("node numbers can't span the whole range"), and a single agent taking
// all the work needs no split — so we omit --node and let John run the full
// keyspace. This is the common small-job / single-chunk case.
func formatJohnNodeSpec(rangeStart, rangeEnd, total int64) string {
	if total <= 0 || rangeStart < 0 || rangeEnd <= rangeStart {
		return ""
	}
	if rangeStart == 0 && rangeEnd >= total {
		// Whole range in one chunk — no node split; John would reject "1-total/total".
		return ""
	}
	return fmt.Sprintf("%d-%d/%d", rangeStart+1, rangeEnd, total)
}

// sendAssignment composes the WebSocket TaskAssignmentPayload for a
// dispatched chunk and ships it to the agent. Fills mode-specific
// fields via BuildTaskAssignment, then enriches with the legacy
// fields the agent expects (HashlistPath, HashType, BinaryPath,
// ChunkDuration, etc.) by joining the parent job_execution and
// hashlist.
//
// For Phase B these enrichments are minimal — Phase E will pre-
// populate them on the scheduling_unit at creation time, eliminating
// the per-dispatch lookups.
// engine is the parent job's engine (UnitInfo.Engine); the binary is resolved
// for that engine only.
func (c *Cycle) sendAssignment(ctx context.Context, dt DispatchedTask, unit *models.SchedulingUnit, engine models.BinaryType, chunkDuration int) error {
	payload, err := BuildTaskAssignment(unit, dt.TaskID, dt.RangeStart, dt.RangeEnd, dt.EffectiveKeyspaceStart, dt.EffectiveKeyspaceEnd)
	if err != nil {
		return fmt.Errorf("build assignment: %w", err)
	}
	// Stamp the parent job's engine (threaded in as UnitInfo.Engine). JohnFormat
	// is left for a later phase; empty is fine for hashcat.
	payload.Engine = string(models.NormalizeEngine(engine))

	// Enrich from parent job_execution + hashlist + agent. Path format
	// matches the legacy emitter at job_websocket_integration.go:602,
	// 1106 — the agent expects the processed-into-DB version at
	// "hashlists/<id>.hash". Mode 9 additionally needs the original
	// file path so hashcat can pair hashes with candidates by line
	// order; that lives in hashlists.original_file_path.
	//
	// Fields the legacy dispatcher set that the v2 cycle previously
	// dropped on the floor (the agent reads them all):
	//   - job_executions.additional_args     → payload.JobAdditionalArgs
	//   - job_executions.base_keyspace       → payload.BaseKeyspace
	//   - hashlists.client_id                → payload.ClientID
	//   - job_executions.custom_charsets      → payload.CustomCharsets
	//   - job_executions.custom_charset_files → payload.CharsetFiles
	//   - job_executions.hex_charset          → payload.HexCharset
	//
	// Without the first three the agent runs hashcat with wrong tuning,
	// can't resolve client potfile routing, and (when -O kernel-split
	// fires) can land --skip/--limit in the wrong window. Without the
	// charset trio a mask (-a 3) attack that references a custom charset
	// ships the mask (e.g. ?1?1?1?1) with no -1 definition, so hashcat
	// aborts with "Custom-charset 1 is undefined" (GH #132). Restoring
	// them here matches the legacy emitter at
	// job_websocket_integration.go:805-807 verbatim.
	var hashlistID int64
	var hashType int
	var originalFilePath string
	var jobAdditionalArgs sql.NullString
	var baseKeyspace sql.NullInt64
	var hashlistClientID uuid.NullUUID
	var slow bool
	var customCharsets models.CustomCharsets
	var charsetFiles models.CustomCharsetFiles
	var hexCharset bool
	// johnFormat is the John --format token (hash_types.john_format). Nullable;
	// only read onto the payload for a John task below. Fetching it for a hashcat
	// task is harmless — it never reaches the wire.
	var johnFormat sql.NullString
	// LEFT JOIN hash_types so a missing/unknown hash type can never break dispatch —
	// slow just defaults to FALSE (no -S) via COALESCE. The custom_charsets /
	// custom_charset_files JSONB columns are nullable; their sql.Scanner impls
	// map SQL NULL to a nil map, which omitempty then drops from the wire.
	err = c.db.QueryRowContext(ctx, `
		SELECT je.hashlist_id, h.hash_type_id, COALESCE(h.original_file_path, ''),
		       je.additional_args, je.base_keyspace, h.client_id, COALESCE(ht.slow, FALSE),
		       je.custom_charsets, je.custom_charset_files, je.hex_charset,
		       ht.john_format
		FROM job_executions je
		JOIN hashlists h ON h.id = je.hashlist_id
		LEFT JOIN hash_types ht ON ht.id = h.hash_type_id
		WHERE je.id = $1
	`, unit.ParentJobID).Scan(&hashlistID, &hashType, &originalFilePath,
		&jobAdditionalArgs, &baseKeyspace, &hashlistClientID, &slow,
		&customCharsets, &charsetFiles, &hexCharset, &johnFormat)
	if err != nil {
		return fmt.Errorf("lookup parent + hashlist: %w", err)
	}

	payload.HashlistID = hashlistID
	payload.HashType = hashType
	payload.Slow = slow
	payload.HashlistPath = fmt.Sprintf("hashlists/%d.hash", hashlistID)
	payload.ChunkDuration = chunkDuration
	payload.ReportInterval = 5
	if unit.AttackMode == AttackModeAssociation && originalFilePath != "" {
		payload.OriginalHashlistPath = originalFilePath
	}
	if jobAdditionalArgs.Valid {
		payload.JobAdditionalArgs = jobAdditionalArgs.String
	}
	// Prefer the UNIT's base_keyspace over the parent job's. For
	// non-increment jobs they're equal (populateSingleUnit copies job's
	// base to the unit). For INCREMENT-mode jobs the job's base is the
	// SUM of all layer bases (e.g., 245218371 = 1+95+9025+...+81M+81M+81M),
	// while each unit holds its layer's local base (e.g., 81450625 for
	// ?a?a?a?a?a?a). The agent rescales when these disagree (visible in
	// agent log as "Keyspace coordinate conversion: ratio=0.33") — that
	// works but is fragile and obscures intent. Sending the layer's own
	// base aligns server and agent coordinates; ratio becomes 1 and no
	// rescale fires.
	if unit.BaseKeyspace != nil && *unit.BaseKeyspace > 0 {
		payload.BaseKeyspace = *unit.BaseKeyspace
	} else if baseKeyspace.Valid {
		payload.BaseKeyspace = baseKeyspace.Int64
	}
	if hashlistClientID.Valid {
		payload.ClientID = hashlistClientID.UUID.String()
	}

	// John per-chunk dispatch values. Strictly gated on engine==john: for a
	// hashcat task none of these are touched, so the payload is byte-identical
	// to before this package. The agent's John executor reads them in
	// buildJohnCommand; a hashcat agent ignores unknown/empty fields.
	if models.NormalizeEngine(engine) == models.BinaryTypeJohn {
		// --format comes from hash_types.john_format (the OpenCL-format /
		// compute-based choice is Package F; use john_format now). A John task
		// with no john_format is a mis-seeded hash type — leave it empty and let
		// the agent's buildJohnArgs reject the empty --format rather than guess.
		if johnFormat.Valid {
			payload.JohnFormat = johnFormat.String
		}

		// --node is 1-indexed INCLUSIVE; the dispatched interval is 0-indexed
		// half-open [RangeStart,RangeEnd) and TOTAL is the unit's virtual-node
		// base keyspace (Package A). Only the string is derived here; the
		// interval/sizeChunk math is unchanged. BaseKeyspace is nil only for
		// pre-accurate units the dispatcher already skips, so total<=0 just omits
		// --node rather than shipping a malformed one.
		var total int64
		if unit.BaseKeyspace != nil {
			total = *unit.BaseKeyspace
		}
		payload.NodeSpec = formatJohnNodeSpec(dt.RangeStart, dt.RangeEnd, total)

		// NOTE(phase: john rules): John's --rules takes a config SECTION name
		// (e.g. "Jumbo"), not a hashcat rule-file path. rule_type=john sections
		// are not wired onto the unit yet, so this stays "" and no --rules is
		// emitted. payload.RulePaths (hashcat rule files) must NEVER be routed
		// here. When the John-section data lands, set it from the assignment.
		payload.JohnRulesSection = ""

		// NOTE(phase 4): MaxRunTime left 0 — a John chunk exhausts its node
		// range. A time-boxed John mask chunk (hashcat chunk-duration analog) is
		// a later decision and belongs here when it lands.
		payload.MaxRunTime = 0

		// Tag-embedded John input file (Package 4E). The agent downloads this
		// DISTINCT path ("hashlists/<id>.john") via ?engine=john, which the backend
		// serves as "<hashes.id>:<ciphertext>" lines (serveJohnHashlist) so
		// `john --show` yields "<id>:<plaintext>" the backend reverse-maps to a
		// hash_value. The .john extension keeps it from clobbering the plain
		// "hashlists/<id>.hash" list; the hashcat download path is unchanged.
		payload.JohnInputPath = fmt.Sprintf("hashlists/%d.john", hashlistID)
	}

	// Custom charsets (inline, file-based, and the hex flag) — mode-agnostic;
	// mask attacks reference them via ?1..?4, other modes ignore them. A nil
	// map is dropped by omitempty, so non-charset jobs are unaffected.
	payload.CustomCharsets = map[string]string(customCharsets)
	payload.CharsetFiles = convertCharsetFiles(charsetFiles)
	payload.HexCharset = hexCharset

	// Client wordlists and the client potfile arrive flattened into the
	// generic payload.WordlistPaths as "wordlists/clients/{clientID}/{file}"
	// relative paths. The agent can't download those from the generic
	// wordlist endpoint — it needs the dedicated UUID/client-keyed fields
	// (ClientWordlistPaths/ClientWordlistIDs/ClientPotfilePath). routeClientLists
	// (called just before attachFileMD5s below) pulls those refs out of
	// WordlistPaths and into the dedicated fields.

	// Agent-level fields: extra_parameters + enabled device list.
	// Matches the legacy lookup at job_websocket_integration.go:561
	// (agentRepo.GetByID) and :793 (deviceRepo.GetByAgentID).
	var agentExtraParams sql.NullString
	if err := c.db.QueryRowContext(ctx, `
		SELECT extra_parameters FROM agents WHERE id = $1
	`, dt.AgentID).Scan(&agentExtraParams); err != nil {
		debug.Warning("scheduler-v2: lookup agent extra_parameters for agent %d failed: %v", dt.AgentID, err)
	} else if agentExtraParams.Valid {
		payload.ExtraParameters = agentExtraParams.String
	}

	// Enabled-device list: only populated when SOME devices are
	// disabled. If all are enabled, leave nil so the agent uses every
	// device hashcat detected. Matches legacy behavior at
	// job_websocket_integration.go:797-810.
	if enabled, err := c.enabledDeviceIDsForAgent(ctx, dt.AgentID); err != nil {
		debug.Warning("scheduler-v2: lookup enabled devices for agent %d failed: %v", dt.AgentID, err)
	} else {
		payload.EnabledDevices = enabled
	}

	// Resolve binary path via the injected resolver. Matches the
	// legacy format from job_websocket_integration.go:781 —
	// "binaries/<binary_version_id>".
	//
	// A task is never sent without a binary (GH #91). The allocator's
	// compatibility check already keeps agents with no compatible binary
	// out of the allocation, so a failure here is a transient lookup
	// error: returning it leaves the task unsent, and the stale-task sweep
	// recovers and re-dispatches it, without blaming the agent. Previously
	// the assignment went out with an empty BinaryPath, which the agent
	// resolved to its own data directory and failed to exec.
	if c.binaryResolver != nil {
		binaryID, berr := c.binaryResolver.DetermineBinaryForTask(ctx, dt.AgentID, unit.ParentJobID, engine)
		if berr != nil {
			return fmt.Errorf("resolve %s binary for task %s (agent %d, job %s): %w",
				models.NormalizeEngine(engine), dt.TaskID, dt.AgentID, unit.ParentJobID, berr)
		}
		if binaryID <= 0 {
			return fmt.Errorf("resolve %s binary for task %s (agent %d, job %s): got id %d",
				models.NormalizeEngine(engine), dt.TaskID, dt.AgentID, unit.ParentJobID, binaryID)
		}
		payload.BinaryPath = fmt.Sprintf("binaries/%d", binaryID)
	}

	// Route client-specific wordlists and the client potfile out of the
	// generic WordlistPaths and into their dedicated payload fields
	// (ClientWordlistPaths/ClientWordlistIDs/ClientPotfilePath) so the agent
	// can download them from the client-keyed endpoints. This MUST run before
	// attachFileMD5s so the MD5 lookup below only sees the remaining global
	// wordlist paths (client files live in a separate table with their own
	// verification/serving path). An unresolvable client ref is a hard error:
	// the agent skips "wordlists/clients/…" refs in ensureWordlists, so
	// dispatching anyway would guarantee a hashcat "file not found" (GH #135).
	if err := routeClientLists(ctx, c.db, payload); err != nil {
		return fmt.Errorf("route client lists for task %s (agent %d, job %s): %w",
			dt.TaskID, dt.AgentID, unit.ParentJobID, err)
	}

	// Attach the current on-server MD5 for every wordlist/rule/binary this
	// task references so the agent can verify each file and re-download any
	// that are missing or stale before running hashcat (GH #61). Without
	// this, a running agent never learns about a rule/wordlist changed after
	// it connected and the job fails until the agent restarts.
	c.attachFileMD5s(ctx, payload)

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal payload: %w", err)
	}
	msg := &wsservice.Message{Type: wsservice.TypeTaskAssignment, Payload: body}

	if err := c.wsSender.SendMessage(dt.AgentID, msg); err != nil {
		return fmt.Errorf("send WebSocket: %w", err)
	}
	debug.Info("scheduler-v2 dispatched task %s to agent %d (range [%d, %d))",
		dt.TaskID, dt.AgentID, dt.RangeStart, dt.RangeEnd)
	return nil
}

// convertCharsetFiles maps the DB's file-based charset refs to the wire-format
// CharsetFileInfo the agent expects (slot -> file metadata). Mirrors the legacy
// helper at integration/job_websocket_integration.go:30-42. The agent syncs each
// file by MD5 (agent ensureCharsetFiles), so Size is left 0 — it isn't stored on
// CharsetFileRef. Returns nil for an empty map so omitempty drops it from the wire.
func convertCharsetFiles(files models.CustomCharsetFiles) map[string]wsservice.CharsetFileInfo {
	if len(files) == 0 {
		return nil
	}
	result := make(map[string]wsservice.CharsetFileInfo, len(files))
	for slot, ref := range files {
		result[slot] = wsservice.CharsetFileInfo{
			Name:      filepath.Base(ref.FilePath),
			MD5Hash:   ref.MD5,
			ByteCount: ref.ByteCount,
		}
	}
	return result
}

// attachFileMD5s looks up the current on-server MD5 for each wordlist, rule,
// and binary the task references and stores them on the payload keyed by the
// exact wire path (e.g. "rules/hashcat/best64.rule"). The agent verifies each
// referenced file against these hashes at dispatch time and re-downloads any
// that are missing or stale — this is how a running agent picks up files
// changed on the server after it connected (GH #61). The DB md5 is kept current
// by the upload handlers, the directory monitor (direct-on-disk edits), and the
// potfile writers, so a dispatch-time lookup reflects the freshest file.
//
// Best-effort by design: a path with no matching verified DB row (an ephemeral
// filtered wordlist, or a client potfile served from a different table) is
// simply omitted, and the agent falls back to its existence check for that file.
// Lookup failures never block a dispatch.
func (c *Cycle) attachFileMD5s(ctx context.Context, payload *wsservice.TaskAssignmentPayload) {
	if len(payload.WordlistPaths) > 0 {
		m := make(map[string]string, len(payload.WordlistPaths))
		for _, p := range payload.WordlistPaths {
			name := strings.TrimPrefix(p, "wordlists/")
			var md5 string
			if err := c.db.QueryRowContext(ctx,
				`SELECT md5_hash FROM wordlists WHERE file_name = $1 AND verification_status = 'verified' LIMIT 1`,
				name).Scan(&md5); err == nil && md5 != "" {
				m[p] = md5
			}
		}
		if len(m) > 0 {
			payload.WordlistMD5s = m
		}
	}

	if len(payload.RulePaths) > 0 {
		m := make(map[string]string, len(payload.RulePaths))
		for _, p := range payload.RulePaths {
			name := strings.TrimPrefix(p, "rules/")
			var md5 string
			if err := c.db.QueryRowContext(ctx,
				`SELECT md5_hash FROM rules WHERE file_name = $1 AND verification_status = 'verified' LIMIT 1`,
				name).Scan(&md5); err == nil && md5 != "" {
				m[p] = md5
			}
		}
		if len(m) > 0 {
			payload.RuleMD5s = m
		}
	}

	/*
	 * BinaryPath format: "binaries/<binary_version_id>". Binary versions are
	 * immutable (a new binary gets a new id and path), so the agent treats the
	 * directory as present-or-absent rather than re-verifying this hash.
	 *
	 * The NAME is sent alongside because "binaries/5" names a directory, and
	 * the agent's downloader keys a binary on (id, archive filename). Without
	 * it the agent could detect a missing binary but not ask for it — which is
	 * why a freshly provisioned agent whose sync had not yet delivered hashcat
	 * failed its benchmark outright instead of fetching what it lacked.
	 */
	if payload.BinaryPath != "" {
		idStr := strings.TrimPrefix(payload.BinaryPath, "binaries/")
		if id, convErr := strconv.Atoi(idStr); convErr == nil {
			var md5, fileName string
			if err := c.db.QueryRowContext(ctx,
				`SELECT COALESCE(md5_hash,''), COALESCE(file_name,'')
				   FROM binary_versions WHERE id = $1`, id).Scan(&md5, &fileName); err == nil {
				payload.BinaryMD5 = md5
				payload.BinaryName = fileName
			}
		}
	}
}

// classifyClientWordlistPath reports whether a wire path refers to a
// client-specific file and, if so, extracts the owning client UUID and the
// filename. Client refs have the exact shape
// "wordlists/clients/{clientID}/{filename}" (4 slash-separated segments). Any
// other shape — global ("wordlists/general/x.txt"), custom
// ("wordlists/custom/x.txt"), association ("wordlists/association/5_x.txt"), a
// malformed UUID, the wrong prefix, or a missing/empty filename — returns
// (false, uuid.Nil, "").
//
// Pure and package-level so it's unit-testable without a DB.
func classifyClientWordlistPath(p string) (isClient bool, clientID uuid.UUID, filename string) {
	segments := strings.Split(p, "/")
	if len(segments) != 4 {
		return false, uuid.Nil, ""
	}
	if segments[0] != "wordlists" || segments[1] != "clients" || segments[3] == "" {
		return false, uuid.Nil, ""
	}
	id, err := uuid.Parse(segments[2])
	if err != nil {
		return false, uuid.Nil, ""
	}
	return true, id, segments[3]
}

// routeClientLists reclassifies client-specific wordlists and the client
// potfile out of the generic payload.WordlistPaths and into their dedicated
// payload fields so the agent can download them from the client-keyed
// endpoints (the generic wordlist endpoint can't serve them). Client refs are
// flattened into WordlistPaths as "wordlists/clients/{clientID}/{filename}"
// during unit resolution; here we pull them back out:
//
//   - "…/potfile.txt"    → ClientPotfilePath (agent downloads it by ClientID,
//     which is already set from hashlists.client_id).
//   - any other filename → ClientWordlistPaths + ClientWordlistIDs, with the
//     wordlist UUID recovered from client_wordlists by matching
//     filepath.Base(file_path) (the on-disk/wire name is sanitized, whereas
//     file_name is the raw original — so we must NOT match on file_name).
//
// The two client-wordlist slices are appended in lockstep so index i of
// ClientWordlistPaths corresponds to index i of ClientWordlistIDs — the agent
// relies on this pairing to download each file by its ID.
//
// Combinator exception (-a 1): for single-wordlist modes (0/6/7) a routed
// client ref is REMOVED from WordlistPaths entirely — the agent only needs it
// in the dedicated fields. But combinator uses exactly two wordlists read
// positionally from WordlistPaths[0] and WordlistPaths[1], so pulling a client
// ref out would lose both the count and the left/right order. When
// payload.AttackMode == AttackModeCombinator we therefore ALSO keep the ref in
// remaining (at its original position) while still populating the dedicated
// fields — the agent downloads/cleans it via the client endpoint and skips it
// in ensureWordlists, so no double-download results. Ordering is preserved
// because we iterate WordlistPaths in order and append to remaining in order.
//
// A client wordlist ref that cannot be resolved is a HARD error, not a
// best-effort fallback. Leaving the ref in the generic WordlistPaths does not
// degrade gracefully: the agent's ensureWordlists deliberately skips
// "wordlists/clients/…" paths (the generic wordlist endpoint 404s on that
// subpath), so the file would never be downloaded and hashcat would fail with
// "file not found" (GH #135). Failing the dispatch instead leaves the task
// unsent; the stale-task sweep retries the next cycle, where either the
// client_wordlists row is visible again or the job can be failed with a clear
// backend-side error instead of an agent-side hashcat crash.
func routeClientLists(ctx context.Context, database *db.DB, payload *wsservice.TaskAssignmentPayload) error {
	if len(payload.WordlistPaths) == 0 {
		return nil
	}

	remaining := make([]string, 0, len(payload.WordlistPaths))
	for _, p := range payload.WordlistPaths {
		isClient, clientID, filename := classifyClientWordlistPath(p)
		if !isClient {
			remaining = append(remaining, p)
			continue
		}

		// The client potfile is served by ClientID (already set from
		// hashlists.client_id), not by a wordlist UUID, so it never needs a
		// client_wordlists lookup.
		if filename == "potfile.txt" {
			if payload.ClientID != "" && clientID.String() != payload.ClientID {
				debug.Warning("scheduler-v2: client potfile ref %q client %s != hashlist client %s; using ref anyway",
					p, clientID, payload.ClientID)
			}
			payload.ClientPotfilePath = p
			// Combinator (-a 1) reads two wordlists positionally, so the ref
			// must also stay in WordlistPaths at its slot; other modes don't.
			if payload.AttackMode == AttackModeCombinator {
				remaining = append(remaining, p)
				debug.Info("scheduler-v2: routed client potfile %q to ClientPotfilePath (kept in WordlistPaths for combinator)", p)
			} else {
				debug.Info("scheduler-v2: routed client potfile %q to ClientPotfilePath", p)
			}
			continue
		}

		// Recover the wordlist UUID by matching the sanitized on-disk basename.
		// A miss here means the agent could never download this file, so fail
		// the dispatch (see the function comment) rather than shipping a
		// guaranteed hashcat "file not found".
		wordlistID, found := lookupClientWordlistID(ctx, database, clientID, filename)
		if !found {
			debug.Error("scheduler-v2: could not resolve client wordlist %q (client %s); failing dispatch so it is retried",
				p, clientID)
			return fmt.Errorf("unresolvable client wordlist ref %q (client %s): no matching client_wordlists row", p, clientID)
		}

		// Append path + ID together so indices stay aligned (the agent pairs
		// ClientWordlistPaths[i] with ClientWordlistIDs[i]).
		payload.ClientWordlistPaths = append(payload.ClientWordlistPaths, p)
		payload.ClientWordlistIDs = append(payload.ClientWordlistIDs, wordlistID)
		// Combinator (-a 1) reads two wordlists positionally, so the ref must
		// also stay in WordlistPaths at its slot; other modes don't.
		if payload.AttackMode == AttackModeCombinator {
			remaining = append(remaining, p)
			debug.Info("scheduler-v2: routed client wordlist %q (id %s) to ClientWordlistPaths (kept in WordlistPaths for combinator)", p, wordlistID)
		} else {
			debug.Info("scheduler-v2: routed client wordlist %q (id %s) to ClientWordlistPaths", p, wordlistID)
		}
	}

	payload.WordlistPaths = remaining
	return nil
}

// lookupClientWordlistID finds the client_wordlists row for the given client
// whose on-disk basename matches filename, returning its ID as a string. We
// match on filepath.Base(file_path) rather than file_name because file_path is
// the sanitized on-disk path the wire name derives from, whereas file_name is
// the raw original upload name (they can differ). Returns found=false on no
// match or any query/scan error — the caller treats that as an unresolvable
// ref and fails the dispatch (see routeClientLists).
func lookupClientWordlistID(ctx context.Context, database *db.DB, clientID uuid.UUID, filename string) (string, bool) {
	rows, err := database.QueryContext(ctx,
		`SELECT id, file_path FROM client_wordlists WHERE client_id = $1`, clientID)
	if err != nil {
		debug.Warning("scheduler-v2: query client_wordlists for client %s failed: %v", clientID, err)
		return "", false
	}
	defer rows.Close()

	for rows.Next() {
		var id, filePath string
		if err := rows.Scan(&id, &filePath); err != nil {
			debug.Warning("scheduler-v2: scan client_wordlists row for client %s failed: %v", clientID, err)
			return "", false
		}
		if filepath.Base(filePath) == filename {
			return id, true
		}
	}
	if err := rows.Err(); err != nil {
		debug.Warning("scheduler-v2: iterate client_wordlists for client %s failed: %v", clientID, err)
	}
	return "", false
}

// readOverflowMode reads the agent_overflow_allocation_mode setting,
// defaulting to fifo if unset / unparseable.
func (c *Cycle) readOverflowMode(ctx context.Context) OverflowMode {
	if c.systemSettingsRepo == nil {
		return OverflowFIFO
	}
	setting, err := c.systemSettingsRepo.GetSetting(ctx, "agent_overflow_allocation_mode")
	if err != nil || setting == nil || setting.Value == nil {
		return OverflowFIFO
	}
	mode := OverflowMode(*setting.Value)
	if !mode.IsValid() {
		return OverflowFIFO
	}
	return mode
}

// readIntSetting reads a system_setting expected to be an integer.
// Returns def on any failure (missing setting, parse error, non-positive).
func (c *Cycle) readIntSetting(ctx context.Context, key string, def int) int {
	if c.systemSettingsRepo == nil {
		return def
	}
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	setting, err := c.systemSettingsRepo.GetSetting(readCtx, key)
	if err != nil || setting == nil || setting.Value == nil {
		return def
	}
	n, err := strconv.Atoi(*setting.Value)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// readBoolSetting reads a system_setting expected to be a boolean.
// Returns def on any failure (missing repo, missing setting, NULL value).
// Only the exact string "true" is truthy — same strict test v1 used for
// job_interruption_enabled (job_execution_service.go CanInterruptJob), so a
// typo'd value can never be read as "yes, interrupt running work".
func (c *Cycle) readBoolSetting(ctx context.Context, key string, def bool) bool {
	if c.systemSettingsRepo == nil {
		return def
	}
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	setting, err := c.systemSettingsRepo.GetSetting(readCtx, key)
	if err != nil || setting == nil || setting.Value == nil {
		return def
	}
	return strings.TrimSpace(strings.ToLower(*setting.Value)) == "true"
}

// uuidSliceToTextArray formats a UUID slice as a Postgres text[]
// literal so the driver can cast to uuid[] via the $1::uuid[] hint.
// Used for `WHERE id = ANY(...)` queries. Returns an empty literal for
// empty input.
func uuidSliceToTextArray(ids []uuid.UUID) string {
	if len(ids) == 0 {
		return "{}"
	}
	out := "{"
	for i, id := range ids {
		if i > 0 {
			out += ","
		}
		out += id.String()
	}
	out += "}"
	return out
}

// intSliceToBigintArray formats an int slice as a Postgres array
// literal usable with $1::bigint[].
func intSliceToBigintArray(ids []int) string {
	if len(ids) == 0 {
		return "{}"
	}
	out := "{"
	for i, id := range ids {
		if i > 0 {
			out += ","
		}
		out += strconv.Itoa(id)
	}
	out += "}"
	return out
}
