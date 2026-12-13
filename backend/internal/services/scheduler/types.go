// Package scheduler is the new scheduling pipeline introduced by the
// rewrite. The 6-step cycle from plan §6.1 lives here:
//  1. EvictTimedOutTasks       (sweeper.go)
//  2. RefreshCompatibilityCache (not in Phase A; lands later)
//  3. SelectSchedulableUnits   (selector.go)
//  4. AllocateAgentsByPriority (allocator.go)
//  5. DispatchOneChunkPerAgent (dispatcher.go)
//  6. CommitTransaction        (each function owns its own transaction)
//
// This package intentionally has no dependency on the legacy
// job_scheduling_service.go. The clean cutover replaces the old pipeline
// in one PR; until then the legacy code keeps running on master and this
// package is exercised only by its tests.
package scheduler

import (
	"context"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/google/uuid"
)

// OverflowMode is the per-tier overflow policy applied after every unit at
// a given priority tier has been filled to its max_agents. Values match
// the agent_overflow_allocation_mode system_setting documented in
// migration 000149.
type OverflowMode string

const (
	// OverflowFIFO ("Priority - FIFO" in the UI): sends all overflow
	// agents at a tier to the oldest job at that tier (by created_at
	// ASC). Tier-local — lower-priority tiers may starve if the top
	// tier has agents to spare.
	OverflowFIFO OverflowMode = "fifo"

	// OverflowRoundRobin ("Priority - Round Robin" in the UI):
	// distributes overflow agents one at a time across all eligible
	// jobs at the tier. Tier-local — lower-priority tiers may starve.
	OverflowRoundRobin OverflowMode = "round_robin"

	// OverflowEnforceMaxAgents disallows overflow entirely. After every
	// tier has filled to its max_agents cap, any remaining agents stay
	// idle. Most predictable; can waste capacity.
	OverflowEnforceMaxAgents OverflowMode = "enforce_max_agents"

	// OverflowMaxAgentsFIFO ("Max Agents - FIFO" in the UI): phase 1
	// fills every job at every priority tier to its max_agents (strict
	// caps, like OverflowEnforceMaxAgents — no tier starves). Phase 2
	// dumps surplus agents on the highest-priority job with remaining
	// work (FIFO inside that tier), descending only when that tier has
	// no schedulable gap left. Differs from OverflowFIFO in Phase 1:
	// OverflowFIFO drains overflow into a single tier before descending,
	// starving lower tiers; this mode guarantees baseline first, then
	// uses extras to accelerate the highest-priority work.
	OverflowMaxAgentsFIFO OverflowMode = "max_agents_fifo"

	// OverflowMaxAgentsRoundRobin ("Max Agents - Round Robin" in the
	// UI): same phase 1 as OverflowMaxAgentsFIFO. Phase 2 rotates
	// surplus agents through units in priority-DESC then created_at-ASC
	// order — each round visits the highest-priority units first then
	// descends, so distribution is roughly proportional but tilted
	// toward higher priorities.
	OverflowMaxAgentsRoundRobin OverflowMode = "max_agents_round_robin"
)

// IsValid reports whether the mode is one of the documented values.
func (m OverflowMode) IsValid() bool {
	switch m {
	case OverflowFIFO,
		OverflowRoundRobin,
		OverflowEnforceMaxAgents,
		OverflowMaxAgentsFIFO,
		OverflowMaxAgentsRoundRobin:
		return true
	}
	return false
}

// UnitInfo is the subset of models.SchedulingUnit that the allocator needs.
// Keeping it narrow lets unit tests construct cheap synthetic units without
// touching the database. The selector populates it from the repository in
// production.
//
// `MaxAgents` and `ActiveAgentCount` are PARENT-job scoped, not per-unit.
// For non-increment jobs (one unit per parent) this is equivalent to
// per-unit accounting. For increment jobs (multiple layer units per
// parent), `MaxAgents` is the cap across all sibling units, and
// `ActiveAgentCount` is the sum of in-flight tasks across all of them.
// The allocator enforces this by tracking per-parent allocation across
// the cycle.
type UnitInfo struct {
	ID          uuid.UUID
	ParentJobID uuid.UUID
	Priority    int

	// MaxAgents is the PARENT JOB's max_agents — the cap on total
	// agents across all sibling units sharing the same ParentJobID.
	// 0 means unlimited. All units of the same parent carry the same
	// value (populated by buildUnitInfos via JOIN to job_executions).
	MaxAgents int

	BinaryVersion string

	// Engine is the PARENT JOB's cracking engine (job_executions.engine),
	// populated by buildUnitInfos. Empty means hashcat (tests that build
	// synthetic units leave it unset). Read by BenchmarkScopeFor to pick the
	// benchmark scope of (agent, unit) pairs.
	Engine models.BinaryType

	// ActiveAgentCount is the count of currently-assigned-or-running
	// tasks across ALL units of the same parent job — not just this
	// unit. The allocator subtracts it from MaxAgents to compute
	// remaining parent capacity. All sibling units of the same parent
	// carry the same value.
	ActiveAgentCount int

	// CreatedAtNanos sortable timestamp for tier-internal FIFO selection.
	// Stored as nanos so tests don't depend on time.Time equality
	// gymnastics.
	CreatedAtNanos int64

	// MaxNewChunksThisCycle is the cycle's pre-computed upper bound on
	// how many new chunks can be dispatched on this unit THIS cycle.
	// Computed in buildUnitInfos from:
	//   - remaining effective keyspace (base_keyspace - covered intervals,
	//     times multiplier)
	//   - target chunk duration × conservative agent speed (chunk size
	//     estimate in effective candidates)
	//   - floor of MaxAgents so baseline cap-fill always fits
	//
	// Used by the FIFO and Round-Robin overflow paths to cascade extras
	// off a unit whose keyspace is saturated for this cycle. Without it,
	// "all extras to oldest" piles agents on a unit whose dispatcher
	// will fail to create tasks (firstGap returns empty), leaving those
	// agents idle for the cycle. A value of 0 means "no overflow
	// allocations beyond Phase 1 cap" — the unit is full for the cycle.
	// A negative or unset value means "no hint available" — allocator
	// falls back to unbounded (current behavior).
	MaxNewChunksThisCycle int

	// AllowHighPriorityOverride is the PARENT JOB's
	// allow_high_priority_override flag: may this job stop someone else's
	// running task to get an agent? Only computeStarvingUnits reads it —
	// a unit whose parent has the flag off is never offered to
	// FindAndPreempt, so it waits for an agent to free up naturally. This
	// matches v1, where GetPendingJobsWithHighPriorityOverride filtered
	// the INTERRUPTING job on this column and GetInterruptibleJobs did
	// not check it on the victim. Defaults to false (migration 000049),
	// so preemption is opt-in per job. Allocation is unaffected.
	AllowHighPriorityOverride bool

	// RequiredFiles is the set of immutable, shareable files this unit needs
	// on the agent that runs it, in wire-path form ("wordlists/general/x.txt",
	// "rules/hashcat/best64.rule"). Built by buildUnitInfos from the unit's
	// WordlistRefs + RuleFileRefs, EXCLUDING per-task-only refs (client and
	// association wordlists), which every agent downloads regardless and which
	// never live on the share. Consumed ONLY by localityScore for the
	// dispatch tiebreak — it never gates allocation, so an empty slice simply
	// means "no locality preference for this unit." Not persisted.
	RequiredFiles []string
}

// AgentInfo is what the allocator needs to know about an agent.
type AgentInfo struct {
	ID int
	// BinaryVersion is the agent's hashcat version pattern
	// (agents.binary_version); JohnBinaryVersion is its John pattern
	// (agents.john_binary_version). Compatibility with a unit compares the
	// pattern for the UNIT'S engine (AgentPatternForEngine).
	BinaryVersion     string
	JohnBinaryVersion string
	BenchmarkSpeed    int64 // hashes/sec, from agent_benchmarks cache

	// IsCloud marks an ephemeral rented agent.
	//
	// Cloud agents are excluded from MaxAgents accounting. max_agents exists
	// for FLEET FAIRNESS — stopping one job from monopolising the shared
	// on-prem pool — but a rented instance is dedicated to a single job and
	// paid for by that job's client, so it is not a shared resource and must
	// not consume that budget. Without this exclusion the feature is a no-op
	// in the common case: a job with the default max_agents=1 that already has
	// one on-prem agent has zero capacity, so every rented instance is
	// compatible but never allocated, and you pay for idlers.
	//
	// Cloud concurrency is bounded instead by budget and
	// job_executions.cloud_max_instances.
	IsCloud bool

	// CloudTTLRemainingSec is how long a rented agent has left to live. Chunk
	// sizing clamps to it so work is never planned past the instance's death,
	// which would strand a claimed keyspace interval until the sweeper
	// evicted it. Zero for on-prem agents.
	CloudTTLRemainingSec int

	// StorageTier is the agent's storage mode: full_cache, on_demand, or
	// network_direct (models.StorageTier*). Used only by localityScore — a
	// network_direct agent reads every shareable file straight off the mount
	// and downloads nothing, so it is the strongest locality match for an
	// on-share job. Empty string = unknown, treated as full_cache (today's
	// behavior). Does not affect allocation counts or fairness.
	StorageTier string

	// HeldFiles is the set of immutable files this agent already holds
	// locally, in the same wire-path form as UnitInfo.RequiredFiles. Sourced
	// from the WS handler's in-memory inventory index (AgentHeldFiles); nil
	// for agents that haven't reported an inventory yet. Read only by
	// localityScore for the dispatch tiebreak; never gates allocation.
	HeldFiles map[string]bool
}

// AgentPatternForEngine returns the agent's binary version pattern for the
// given engine: the hashcat pattern for hashcat (an empty engine means
// hashcat), the John pattern for John. Any other value returns ok=false so
// callers can refuse it (treat as incompatible).
func AgentPatternForEngine(hashcatPattern, johnPattern string, engine models.BinaryType) (pattern string, ok bool) {
	switch models.NormalizeEngine(engine) {
	case models.BinaryTypeHashcat:
		return hashcatPattern, true
	case models.BinaryTypeJohn:
		return johnPattern, true
	default:
		return "", false
	}
}

// Allocation is one (unit, agent) pair the allocator decided on for this
// scheduling cycle. The dispatcher consumes the list and inserts the
// corresponding intervals + tasks.
type Allocation struct {
	UnitID  uuid.UUID
	AgentID int
}

// CompatibilityFn reports whether a given agent is compatible with a given
// unit. The production implementation is backed by the compatibility cache
// (binary-version match etc.); tests pass a synthetic closure.
type CompatibilityFn func(unitID uuid.UUID, agentID int) bool

// CloudAgentLocks reports which ephemeral agents are pinned to which job.
//
// Kept as a narrow interface so the scheduler does not depend on the cloud
// service's construction order, and so tests can inject a fixed map.
type CloudAgentLocks interface {
	// LoadAgentJobLocks returns agent_id -> job_execution_id for every cloud
	// agent whose instance is still live. Must include BUSY agents, not just
	// idle ones: preemption asks about the holder of a victim task.
	LoadAgentJobLocks(ctx context.Context) (map[int]uuid.UUID, error)
}

// BinaryResolver picks the binary version ID to use for a given
// (agent, job_execution) pair. Production implementation is
// services.JobExecutionService.DetermineBinaryForTask, which walks the
// agent + job binary-version patterns through the version resolver.
// engine is the job's engine as the caller already knows it (UnitInfo.Engine
// or the benchmark gap's scope); empty means hashcat. Only binaries of that
// engine are ever returned, and the agent pattern used is the agent's pattern
// for that engine.
// The interface keeps the scheduler package free of a circular import.
type BinaryResolver interface {
	DetermineBinaryForTask(ctx context.Context, agentID int, jobExecutionID uuid.UUID, engine models.BinaryType) (int64, error)
}

// JobExecutionStarter transitions a job_execution from 'pending' to
// 'running' on first dispatch. The repository-side StartExecution is
// idempotent (it gates on WHERE status='pending'), so calling it for
// every dispatched task is safe and only the first call has effect.
// Production implementation is services.JobExecutionService.
type JobExecutionStarter interface {
	StartJobExecution(ctx context.Context, jobExecutionID uuid.UUID) error
}

// DiagnosticsRecorder records deduplicated "why isn't this agent working"
// reasons so the UI can explain idleness without the scheduler spamming the DB.
// Record coalesces recurrences; ClearScope resolves a scope's reasons (e.g. the
// agent picked up work). Production implementation is
// services.DiagnosticsService. The interface keeps the scheduler package free of
// a circular import; a nil recorder disables capture.
type DiagnosticsRecorder interface {
	Record(scope, scopeID, reason, severity, detail string)
	ClearScope(scope, scopeID string)
}
