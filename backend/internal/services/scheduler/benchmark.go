package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	wsservice "github.com/ZerkerEOD/krakenhashes/backend/internal/services/websocket"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/google/uuid"
)

// benchmarkInFlightWindow bounds how long an uncompleted
// benchmark_requests row is considered "still in flight" before the
// dispatcher will retry. Set generously because:
//   - Mock benchmarks under contention have been observed to take ~3
//     minutes to return a result.
//   - Real benchmarks on slow hash types (bcrypt, scrypt, NTLMv2) can
//     take longer than that.
//   - On the other end, an agent that crashed mid-benchmark will leave
//     an orphaned row; the staleness window is the longest we'll wait
//     before retrying without it.
//
// 5 minutes is the chosen middle ground. If real-world benchmarks need
// longer, lift this to a system setting in a follow-up.
const benchmarkInFlightWindow = 5 * time.Minute

/*
 * syncInProgressGrace bounds how long an agent reporting sync_status
 * 'in_progress' is treated as not-ready-to-benchmark.
 *
 * A bound is mandatory, not defensive. sync_status is cleared by the agent's
 * own sync_completed message or by readPump noticing a disconnect; an agent
 * that dies in some way neither path catches stays 'in_progress' forever, and
 * an unbounded gate would silently exclude it from every benchmark for the rest
 * of its life. Past the grace we fail open and benchmark anyway -- the
 * pre-flight on the agent will fetch whatever is missing, so the cost of being
 * wrong here is a slower benchmark rather than a stuck agent.
 *
 * Ten minutes comfortably covers a ~467 MB hashcat archive plus wordlists on a
 * slow link.
 */
const syncInProgressGrace = 10 * time.Minute

// benchmarkRedispatchCooldown is a defense-in-depth backstop against
// endless benchmark loops. If a SUCCESSFUL benchmark for an
// (agent, attack_mode, hash_type) was recorded within this window yet the
// salt-aware agent_benchmarks lookup still reports the combo missing, the
// stored salt_count almost certainly disagrees with the lookup's salt_count
// (the historic loop: benchmark succeeds every cycle but is never accepted).
// Rather than re-dispatch every cycle (~seconds apart) we throttle to at most
// once per cooldown and log loudly. Fix for that root cause lives in
// HandleBenchmarkResult (salt_count = hashlist.total_hashes); this is the
// belt-and-suspenders bound so a future regression can't storm the agents.
const benchmarkRedispatchCooldown = 5 * time.Minute

/*
 * ReadinessBudget is the longest a HEALTHY agent may legitimately go between
 * becoming ready and receiving its first task: the sync gate failing open,
 * plus one benchmark and one stale-window retry.
 *
 * Exported because it is a cross-package invariant, not a local detail. The
 * cloud reaper tears down an instance that has never been given a task, and if
 * that clock is shorter than this budget it destroys healthy instances for
 * doing exactly what the scheduler told them to do — which then re-rents, in a
 * loop. cloud.CommissioningGrace must exceed this, and a test asserts it so
 * that moving either constant fails CI rather than quietly reopening the loop.
 */
func ReadinessBudget() time.Duration {
	return syncInProgressGrace + 2*benchmarkInFlightWindow
}

// BenchmarkGap describes one (agent, unit-combo) tuple that lacks a
// cached speed in agent_benchmarks.
type BenchmarkGap struct {
	AgentID    int
	UnitID     uuid.UUID
	AttackMode int
	HashType   int
	SaltCount  *int // nil for non-salted; the actual count for salted
	// Scope is the benchmark scope from BenchmarkScopeFor. DispatchBenchmarks
	// stores it on the benchmark_requests row, and HandleBenchmarkResult files
	// the result under the stored scope.
	Scope models.BenchmarkScope
}

// BenchmarkScopeFor is the SINGLE decision point for which benchmark scope
// (engine, compute) an (agent, unit) pair is benchmarked, sized and dispatched
// under. Every scheduler-v2 benchmark read and write for that pair — the
// cached-speed check, blocklist and cooldown checks, the benchmark request,
// chunk sizing and the task's job_tasks.compute — uses its result, so they can
// never disagree.
//
//   - hashcat units (and units with no engine set): {hashcat, gpu}.
//   - john units: {john, cpu}.
//
// The agent is not consulted yet. A later package makes the John branch pick
// opencl (gpu compute) when the hash type has a John OpenCL format and the
// agent has an enabled John OpenCL device; that change belongs here and
// nowhere else. Callers that only know the engine pass AgentInfo{ID: id}.
func BenchmarkScopeFor(agent AgentInfo, unit UnitInfo) models.BenchmarkScope {
	_ = agent // reserved for the per-agent John OpenCL decision
	switch models.NormalizeEngine(unit.Engine) {
	case models.BinaryTypeJohn:
		// NOTE(phase 4F OpenCL, blocked on GPU spike): the John CPU benchmark
		// path is complete and ships {john,cpu} + john_format. OpenCL is the ONE
		// isolated edit that belongs here and nowhere else: when the hash type
		// has a John OpenCL format (hash_types.john_opencl_format) AND this agent
		// reports an enabled John OpenCL device, return
		// {Engine: BinaryTypeJohn, Compute: ComputeGPU} so dispatch ships
		// john_opencl_format instead of john_format. That requires AgentInfo to
		// carry John-OpenCL-device presence, which in turn needs the agent to
		// report `john --list=opencl-devices` — all gated on an OpenCL John build
		// on a GPU box, which does not exist here. Until then every John unit is
		// {john,cpu}; no fake OpenCL device reporting is added anywhere.
		return models.BenchmarkScope{Engine: models.BinaryTypeJohn, Compute: models.ComputeCPU}
	default:
		return models.HashcatScope()
	}
}

// IdentifyMissingBenchmarks scans the (agent, unit) cross-product and
// returns the subset where agent_benchmarks lacks a cached row for the
// unit's (attack_mode, hash_type, salt_count) combo.
//
// The salt_count match is NULL-safe via IS NOT DISTINCT FROM so
// non-salted lookups (salt_count IS NULL) and salted exact matches
// both work cleanly.
//
// To bound work, the function processes at most one missing-benchmark
// gap per agent per cycle — agents can only run one benchmark at a
// time, so additional gaps for the same agent are deferred to future
// cycles.
func IdentifyMissingBenchmarks(
	ctx context.Context,
	database *db.DB,
	units []*models.SchedulingUnit,
	agentIDs []int,
	compatFn CompatibilityFn,
) ([]BenchmarkGap, error) {
	if len(units) == 0 || len(agentIDs) == 0 {
		return nil, nil
	}

	// Pre-resolve each unit's (hash_type, salt_count) — same query
	// shape as cycle.lookupHashTypeAndSalt.
	type combo struct {
		hashType  int
		saltCount *int
		engine    models.BinaryType
	}
	unitCombos := map[uuid.UUID]combo{}
	for _, u := range units {
		var ht int
		var isSalted bool
		var totalHashes int
		var engine models.BinaryType
		err := database.QueryRowContext(ctx, `
			SELECT h.hash_type_id, ht.is_salted, h.total_hashes, je.engine
			FROM job_executions je
			JOIN hashlists h ON h.id = je.hashlist_id
			JOIN hash_types ht ON ht.id = h.hash_type_id
			WHERE je.id = $1
		`, u.ParentJobID).Scan(&ht, &isSalted, &totalHashes, &engine)
		if err != nil {
			debug.Warning("benchmark: lookup hash_type for unit %s failed: %v", u.ID, err)
			continue
		}
		c := combo{hashType: ht, engine: engine}
		if isSalted && totalHashes > 0 {
			sc := totalHashes
			c.saltCount = &sc
		}
		unitCombos[u.ID] = c
	}

	pickedPerAgent := map[int]bool{}
	var gaps []BenchmarkGap

	for _, agentID := range agentIDs {
		if pickedPerAgent[agentID] {
			continue
		}
		// Try units in priority order (units arg is already sorted
		// per SelectSchedulableUnits's GetSchedulable contract).
		for _, u := range units {
			if pickedPerAgent[agentID] {
				break
			}
			c, ok := unitCombos[u.ID]
			if !ok {
				continue
			}
			if !compatFn(u.ID, agentID) {
				continue
			}
			scope := BenchmarkScopeFor(AgentInfo{ID: agentID},
				UnitInfo{ID: u.ID, ParentJobID: u.ParentJobID, Engine: c.engine})
			has, err := agentHasBenchmarkFor(ctx, database, agentID, scope, int(u.AttackMode), c.hashType, c.saltCount)
			if err != nil {
				debug.Warning("benchmark: check (agent=%d combo=%d/%d/%v): %v", agentID, u.AttackMode, c.hashType, c.saltCount, err)
				continue
			}
			if has {
				continue
			}
			// In-flight guard: if benchmark_requests has an uncompleted
			// row for this (agent, attack_mode, hash_type) within the
			// in-flight window, the agent is still running the previous
			// benchmark — don't fire a duplicate. Without this check,
			// every cycle re-dispatches the same combo until the result
			// finally arrives in agent_benchmarks (which can take
			// minutes for slow hash types or large hashlists). The
			// agent then races multiple concurrent benchmark goroutines
			// against the same WebSocket and crashes with "concurrent
			// write to websocket connection".
			//
			// The WS handler updates completed_at on benchmark_result
			// arrival (see job_websocket_integration.go
			// HandleBenchmarkResult), so a normal completion releases
			// the guard immediately. Orphaned rows from crashed agents
			// time out after benchmarkInFlightWindow.
			inFlight, err := agentHasInFlightBenchmark(ctx, database, agentID, scope, int(u.AttackMode), c.hashType)
			if err != nil {
				debug.Warning("benchmark: in-flight check (agent=%d unit=%s): %v", agentID, u.ID, err)
				continue
			}
			if inFlight {
				continue
			}
			// Storm guard: if this (agent, job, combo) has an active
			// blocklist entry (typically because a recent benchmark
			// failed via HandleBenchmarkResult ->
			// AttributeBenchmarkFailure -> AddBlocklistEntry), skip.
			// Without this check, every cycle re-fires the same
			// failing benchmark, hammering the agent. Global entries
			// (job_execution_id IS NULL) also match.
			blocked, err := agentBenchmarkBlocklisted(ctx, database, agentID, u.ParentJobID, scope, int(u.AttackMode), c.hashType)
			if err != nil {
				debug.Warning("benchmark: blocklist check (agent=%d unit=%s): %v", agentID, u.ID, err)
				continue
			}
			if blocked {
				continue
			}
			// Safety cap (defense in depth): a SUCCESSFUL benchmark recorded
			// for this (agent, attack_mode, hash_type) within the cooldown
			// window, while agentHasBenchmarkFor() still reports the combo
			// missing, means the stored salt_count disagrees with the
			// lookup's salt_count — the exact shape of the historic endless
			// benchmark loop. Fix 2 (HandleBenchmarkResult stores
			// salt_count = total_hashes) keeps them in sync so this should
			// never trigger; if it does, throttle the re-dispatch to once
			// per cooldown and log loudly instead of storming the agent.
			recently, err := agentBenchmarkedSuccessfullyRecently(ctx, database, agentID, scope, int(u.AttackMode), c.hashType, benchmarkRedispatchCooldown)
			if err != nil {
				debug.Warning("benchmark: recent-success check (agent=%d unit=%s): %v", agentID, u.ID, err)
			} else if recently {
				debug.Warning("benchmark: SUPPRESSING re-dispatch for agent=%d combo=mode%d/type%d/salts=%v — a successful benchmark exists within %s but the salt-aware cache lookup still reports it missing (likely a salt_count cache-key mismatch in HandleBenchmarkResult). Throttling to avoid a benchmark storm; investigate the mismatch.",
					agentID, u.AttackMode, c.hashType, c.saltCount, benchmarkRedispatchCooldown)
				continue
			}
			gaps = append(gaps, BenchmarkGap{
				AgentID:    agentID,
				UnitID:     u.ID,
				AttackMode: int(u.AttackMode),
				HashType:   c.hashType,
				SaltCount:  c.saltCount,
				Scope:      scope,
			})
			pickedPerAgent[agentID] = true
		}
	}
	return gaps, nil
}

// agentBenchmarkBlocklisted reports whether agent_benchmark_blocklist
// has an active uncleared entry that prevents (agent, scope, attack_mode,
// hash_type) from being benchmarked. Job-scoped entries (matching
// parent_job_id) and global entries (job_execution_id IS NULL) both
// count. Matches the legacy IsBlocklisted query shape in
// benchmark_repository.go.
func agentBenchmarkBlocklisted(ctx context.Context, database *db.DB, agentID int, parentJobID uuid.UUID, scope models.BenchmarkScope, attackMode, hashType int) (bool, error) {
	scope = scope.Normalize()
	var exists bool
	err := database.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM agent_benchmark_blocklist
			WHERE agent_id = $1
			  AND (job_execution_id = $2 OR job_execution_id IS NULL)
			  AND attack_mode = $3
			  AND hash_type = $4
			  AND engine = $5
			  AND compute = $6
			  AND cleared_at IS NULL
			  AND expires_at > NOW()
		)
	`, agentID, parentJobID, attackMode, hashType, scope.Engine, scope.Compute).Scan(&exists)
	return exists, err
}

// agentHasInFlightBenchmark reports whether benchmark_requests has an
// uncompleted row for (agent, scope, attack_mode, hash_type) within the
// in-flight staleness window. Used by IdentifyMissingBenchmarks to
// skip combos where the agent is still running a previous benchmark.
//
// attack_mode is stored as text in benchmark_requests (legacy schema —
// see migration that created the table); we stringify the int to match.
// salt_count is NOT in benchmark_requests' UNIQUE constraint, so the
// in-flight guard is broader than agent_benchmarks's salt-aware lookup:
// any pending request for (agent, mode, type) blocks dispatch
// regardless of salt_count. That's the intended scope — agents run one
// benchmark at a time per (mode, type) regardless of salt count.
// (getIdleAgents separately keeps an agent with ANY in-flight benchmark, of
// any scope, out of the idle pool.)
func agentHasInFlightBenchmark(ctx context.Context, database *db.DB, agentID int, scope models.BenchmarkScope, attackMode, hashType int) (bool, error) {
	scope = scope.Normalize()
	var exists bool
	err := database.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM benchmark_requests
			WHERE agent_id = $1
			  AND attack_mode = $2
			  AND hash_type = $3
			  AND completed_at IS NULL
			  AND requested_at > NOW() - ($4::text || ' seconds')::interval
			  AND engine = $5
			  AND compute = $6
		)
	`, agentID, strconv.Itoa(attackMode), hashType, strconv.Itoa(int(benchmarkInFlightWindow.Seconds())),
		scope.Engine, scope.Compute).Scan(&exists)
	return exists, err
}

// agentHasBenchmarkFor reports whether agent_benchmarks already has a
// row for the (agent, scope, attack_mode, hash_type, salt_count) combo.
// NULL-safe equality on salt_count via IS NOT DISTINCT FROM. A speed of
// another scope (e.g. a hashcat speed for a John unit) does not count.
func agentHasBenchmarkFor(ctx context.Context, database *db.DB, agentID int, scope models.BenchmarkScope, attackMode, hashType int, saltCount *int) (bool, error) {
	scope = scope.Normalize()
	var sc interface{}
	if saltCount != nil {
		sc = *saltCount
	}
	var exists bool
	err := database.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM agent_benchmarks
			WHERE agent_id = $1 AND attack_mode = $2 AND hash_type = $3
			  AND salt_count IS NOT DISTINCT FROM $4
			  AND engine = $5 AND compute = $6
		)
	`, agentID, attackMode, hashType, sc, scope.Engine, scope.Compute).Scan(&exists)
	return exists, err
}

/*
 * agentFileSyncInProgress reports whether an agent is actively downloading
 * files right now, and therefore should not be handed a benchmark yet.
 *
 * Gates on 'in_progress' and deliberately NOT on 'pending'. That distinction is
 * the whole design: 'pending' is the normal RESTING state of a cloud agent --
 * they never run the full-corpus sync, and AgentSyncRecovery explicitly
 * excludes them for that reason -- so gating on it would strand every rented
 * agent permanently. 'in_progress' is transient by construction and is stamped
 * with sync_started_at, so it can be bounded.
 *
 * Cheap and non-blocking on purpose. The obvious existing candidate for this,
 * CheckAndSyncAgentFiles, sends the agent an inventory request and waits for
 * the reply; doing that inside a 3-second dispatch cycle would block the loop
 * on network I/O for every agent.
 */
func agentFileSyncInProgress(ctx context.Context, database *db.DB, agentID int, grace time.Duration) (bool, error) {
	var inProgress bool
	err := database.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM agents
			WHERE id = $1
			  AND sync_status = 'in_progress'
			  AND sync_started_at IS NOT NULL
			  AND sync_started_at > NOW() - ($2 * INTERVAL '1 second')
			  -- Skew guard: a timestamp in the future means the writer's clock
			  -- disagrees with the database's. Gating on a value we cannot
			  -- interpret would exclude the agent from benchmarks for as long as
			  -- the skew lasts, so treat it as not-syncing and let the agent's
			  -- own pre-flight sort the files out. This also caught the tz-naive
			  -- column bug that migration 20260908130000 fixes.
			  AND sync_started_at <= NOW() + INTERVAL '1 minute'
		)`, agentID, int(grace.Seconds())).Scan(&inProgress)
	if err != nil {
		return false, fmt.Errorf("check file sync state for agent %d: %w", agentID, err)
	}
	return inProgress, nil
}

// agentBenchmarkedSuccessfullyRecently reports whether agent_benchmark_history
// has a successful row for (agent, scope, attack_mode, hash_type) within the
// given window, IGNORING salt_count. Used as the endless-loop safety cap: a recent
// success that the salt-aware agent_benchmarks lookup nonetheless misses
// signals a cache-key mismatch, which we throttle rather than re-dispatch every
// cycle. See benchmarkRedispatchCooldown.
func agentBenchmarkedSuccessfullyRecently(ctx context.Context, database *db.DB, agentID int, scope models.BenchmarkScope, attackMode, hashType int, within time.Duration) (bool, error) {
	scope = scope.Normalize()
	var exists bool
	err := database.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM agent_benchmark_history
			WHERE agent_id = $1 AND attack_mode = $2 AND hash_type = $3
			  AND success = true
			  AND recorded_at > NOW() - ($4::text || ' seconds')::interval
			  AND engine = $5 AND compute = $6
		)
	`, agentID, attackMode, hashType, strconv.Itoa(int(within.Seconds())), scope.Engine, scope.Compute).Scan(&exists)
	return exists, err
}

// DispatchBenchmarks fires off benchmark_request messages for each
// gap. Fire-and-forget — the agent eventually sends back a
// benchmark_result, which the existing HandleBenchmarkResult handler
// stores into agent_benchmarks. The next cycle's IsCompatible /
// readAgentSpeeds lookup picks it up.
//
// Returns the set of agent IDs that were dispatched a benchmark
// this cycle. The caller (cycle.go) should exclude these from
// AllocateAgentsByPriority — agents can only run one
// benchmark-or-task at a time.
func DispatchBenchmarks(
	ctx context.Context,
	database *db.DB,
	wsSender WSSender,
	binaryResolver BinaryResolver,
	gaps []BenchmarkGap,
	unitsByID map[uuid.UUID]*models.SchedulingUnit,
) (busyAgents map[int]bool, errs []error) {
	busyAgents = map[int]bool{}
	if len(gaps) == 0 {
		return busyAgents, nil
	}

	for _, g := range gaps {
		unit, ok := unitsByID[g.UnitID]
		if !ok {
			continue
		}
		req, buildErr := buildBenchmarkRequest(ctx, database, binaryResolver, unit, g)
		if buildErr != nil {
			errs = append(errs, fmt.Errorf("benchmark: build request for agent %d unit %s: %w", g.AgentID, g.UnitID, buildErr))
			continue
		}
		body, mErr := json.Marshal(req)
		if mErr != nil {
			errs = append(errs, fmt.Errorf("benchmark: marshal request: %w", mErr))
			continue
		}
		msg := &wsservice.Message{
			Type:    wsservice.TypeBenchmarkRequest,
			Payload: body,
		}
		// Record the in-flight tracking row BEFORE sending. The next
		// cycle's IdentifyMissingBenchmarks consults this table to
		// suppress duplicate dispatches while the agent is still
		// running the benchmark. UPSERT (with DO UPDATE) handles
		// retries cleanly:
		//   - First dispatch: INSERT new row.
		//   - Stale uncompleted row (>5min): UPDATE refreshes
		//     requested_at, clears the previous completed_at/success/
		//     error_message (treated as a fresh attempt).
		//   - Completed row reaching this point means
		//     agentHasBenchmarkFor missed the cache write (race);
		//     resetting the row is still correct — we genuinely are
		//     re-running the benchmark.
		// The row stores the gap's scope (engine, compute) and the key
		// includes it, so a hashcat request and a John request for the same
		// (agent, attack_mode, hash_type) are separate rows.
		// If the INSERT fails (DB issue), we log and STILL send the
		// WS message — losing the tracking row is recoverable (worst
		// case: one duplicate dispatch next cycle), but losing the
		// benchmark request entirely would stall the cycle.
		scope := g.Scope.Normalize()
		if _, insErr := database.ExecContext(ctx, `
			INSERT INTO benchmark_requests (agent_id, job_execution_id, attack_mode, hash_type, request_type, requested_at, engine, compute)
			VALUES ($1, $2, $3, $4, 'agent_speed', NOW(), $5, $6)
			ON CONFLICT (agent_id, attack_mode, hash_type, engine, compute) DO UPDATE
			SET requested_at     = NOW(),
			    completed_at     = NULL,
			    success          = NULL,
			    error_message    = NULL,
			    job_execution_id = EXCLUDED.job_execution_id,
			    request_type     = EXCLUDED.request_type
		`, g.AgentID, unit.ParentJobID, strconv.Itoa(g.AttackMode), g.HashType, scope.Engine, scope.Compute); insErr != nil {
			debug.Warning("benchmark: failed to record in-flight row for agent %d combo=%d/%d: %v (continuing with dispatch)", g.AgentID, g.AttackMode, g.HashType, insErr)
		}
		if sErr := wsSender.SendMessage(g.AgentID, msg); sErr != nil {
			errs = append(errs, fmt.Errorf("benchmark: send to agent %d: %w", g.AgentID, sErr))
			continue
		}
		busyAgents[g.AgentID] = true
		debug.Info("scheduler-v2 benchmark dispatched: agent=%d combo=mode%d/type%d/salts=%v scope=%s/%s requestID=%s",
			g.AgentID, g.AttackMode, g.HashType, g.SaltCount, scope.Engine, scope.Compute, req.RequestID)
	}
	return busyAgents, errs
}

// buildBenchmarkRequest constructs the BenchmarkRequestPayload for a
// (agent, unit) pair. Mirrors the dispatch enrichment in
// cycle.sendAssignment but produces the benchmark payload instead of
// the task payload. The benchmark runs the SAME inputs as a real
// chunk would (real-world speed test) so the cached speed is
// representative.
func buildBenchmarkRequest(
	ctx context.Context,
	database *db.DB,
	binaryResolver BinaryResolver,
	unit *models.SchedulingUnit,
	g BenchmarkGap,
) (*wsservice.BenchmarkRequestPayload, error) {

	// Reuse BuildTaskAssignment to get the per-attack-mode field
	// layout. KeyspaceStart=0 KeyspaceEnd=1 is a placeholder; the
	// agent's benchmark code reads test_duration / timeout_duration
	// for the actual loop length, not the keyspace range.
	taskPayload, err := BuildTaskAssignment(unit, uuid.New(), 0, 1, 0, 0)
	if err != nil {
		return nil, fmt.Errorf("build task layout: %w", err)
	}

	// Route client-specific wordlists and the client potfile out of the
	// generic WordlistPaths into the dedicated fields, exactly as task
	// dispatch does in cycle.sendAssignment (GH #135). Without this the
	// benchmark payload kept the raw "wordlists/clients/{clientID}/…" ref,
	// which the agent's ensure chain deliberately skips (the generic wordlist
	// endpoint 404s on that subpath) — so the file was never downloaded and
	// the benchmark's hashcat run failed with "file not found". Must run
	// BEFORE the WordlistPaths copy below so the benchmark payload mirrors a
	// real task assignment. An unresolvable ref fails the benchmark request
	// (transient — retried next cycle) rather than shipping a guaranteed
	// hashcat failure.
	if err := routeClientLists(ctx, database, taskPayload); err != nil {
		return nil, fmt.Errorf("route client lists: %w", err)
	}

	// Enrich with hashlist + binary + the job's additional_args. The
	// additional_args (and the agent's extra_parameters fetched below) MUST
	// be passed so the benchmark runs the SAME flags as a real chunk —
	// crucially -O. Optimized kernels cap candidate length, which changes both
	// the measured speed AND the effective keyspace hashcat reports via
	// progress[1]. Running the benchmark without -O while real tasks use -O
	// caches a wrong speed (chunk-duration underestimation) and an unoptimized
	// keyspace. Mirrors the task-dispatch enrichment in cycle.sendAssignment.
	var hashlistID int64
	var hashType int
	var originalFilePath string
	var jobAdditionalArgs string
	// Custom charsets must ride along on the benchmark too: a mask (-a 3)
	// speed test with ?1..?4 but no -1 definition aborts with
	// "Custom-charset 1 is undefined" — which is exactly the RunSpeedTest
	// failure reported in GH #132. The JSONB columns are nullable; their
	// sql.Scanner impls map NULL to a nil map.
	var customCharsets models.CustomCharsets
	var charsetFiles models.CustomCharsetFiles
	var hexCharset bool
	// johnFormat (hash_types.john_format) rides the SAME lookup. LEFT JOIN so a
	// missing/unknown hash type can't break a benchmark; only read onto the
	// request for a John-scope benchmark below.
	var johnFormat sql.NullString
	// Owning client of the hashlist (hashlists.client_id). Carried onto the
	// benchmark so the agent can download a client potfile: ensureClientPotfile
	// routes that download by ClientID. routeClientLists above sets
	// ClientPotfilePath but NOT ClientID (that is populated on the dispatch
	// path, not here), so without this an empty download category makes the
	// backend reject the potfile and the benchmark fails preflight (GH #135
	// follow-up).
	var hashlistClientID uuid.NullUUID
	err = database.QueryRowContext(ctx, `
		SELECT je.hashlist_id, h.hash_type_id, COALESCE(h.original_file_path, ''),
		       COALESCE(je.additional_args, ''),
		       je.custom_charsets, je.custom_charset_files, je.hex_charset,
		       ht.john_format, h.client_id
		FROM job_executions je
		JOIN hashlists h ON h.id = je.hashlist_id
		LEFT JOIN hash_types ht ON ht.id = h.hash_type_id
		WHERE je.id = $1
	`, unit.ParentJobID).Scan(&hashlistID, &hashType, &originalFilePath, &jobAdditionalArgs,
		&customCharsets, &charsetFiles, &hexCharset, &johnFormat, &hashlistClientID)
	if err != nil {
		return nil, fmt.Errorf("lookup parent + hashlist: %w", err)
	}
	if hashlistClientID.Valid {
		taskPayload.ClientID = hashlistClientID.UUID.String()
	}

	// Agent-level extra_parameters (e.g. "-w 4 -O"). Non-fatal on error —
	// a benchmark without them is still better than none, but log it.
	var agentExtraParams string
	var agentStorageTier string
	if err := database.QueryRowContext(ctx, `
		SELECT COALESCE(extra_parameters, ''), COALESCE(storage_tier, '')
		  FROM agents WHERE id = $1
	`, g.AgentID).Scan(&agentExtraParams, &agentStorageTier); err != nil {
		debug.Warning("benchmark: lookup agent %d extra_parameters/storage_tier: %v", g.AgentID, err)
	}

	// Resolve WHICH binary to use, and enough about it for the agent to fetch
	// it if absent. Resolving the id without the name/md5 is what left the
	// agent able to detect a missing hashcat but not request one.
	binaryPath, binaryName, binaryMD5 := "", "", ""
	if binaryResolver != nil {
		// Never send a benchmark without a binary (GH #91): an error here
		// skips this request before it is recorded as in flight, so the next
		// cycle retries it instead of the agent failing on an empty path.
		// Resolve by the gap's engine (g.Scope comes from BenchmarkScopeFor,
		// i.e. the unit's engine), so a benchmark only ever gets a binary of
		// the job's own engine.
		binID, berr := binaryResolver.DetermineBinaryForTask(ctx, g.AgentID, unit.ParentJobID, g.Scope.Engine)
		if berr != nil {
			return nil, fmt.Errorf("resolve %s binary: %w", models.NormalizeEngine(g.Scope.Engine), berr)
		}
		if binID <= 0 {
			return nil, fmt.Errorf("resolve %s binary: got id %d", models.NormalizeEngine(g.Scope.Engine), binID)
		}
		binaryPath = fmt.Sprintf("binaries/%d", binID)
		// Non-fatal: an unnamed binary simply reverts to the older
		// present-or-absent behaviour rather than blocking the benchmark.
		if err := database.QueryRowContext(ctx,
			`SELECT COALESCE(file_name,''), COALESCE(md5_hash,'')
			   FROM binary_versions WHERE id = $1`, binID).Scan(&binaryName, &binaryMD5); err != nil {
			debug.Warning("benchmark: lookup binary %d name/md5: %v", binID, err)
		}
	}

	hashlistPath := fmt.Sprintf("hashlists/%d.hash", hashlistID)

	// Resolve the speed-test timeouts from admin settings (compression-aware)
	// using the shared resolver — the SAME logic the legacy integration path
	// uses. Previously these were hardcoded to 10s/30s/2 here, which is far too
	// short for a "cold" agent to compile kernels and emit status updates,
	// causing spurious BENCHMARK_TIMEOUT failures and 24h blocklists.
	//
	// Include the routed client wordlists: routeClientLists moved client refs
	// OUT of WordlistPaths into ClientWordlistPaths, so a client-only compressed
	// (.gz) wordlist would otherwise be invisible to the compression check and
	// select the short uncompressed window — risking a BENCHMARK_TIMEOUT and a
	// 24h blocklist (GH #135 follow-up). Combinator keeps the ref in
	// WordlistPaths too, so this does not double its effect on the choice.
	speedTestPaths := append(append([]string{}, taskPayload.WordlistPaths...), taskPayload.ClientWordlistPaths...)
	testDuration, timeoutDuration, minStatusUpdates := ResolveSpeedTestParameters(
		dbIntSettingReader(ctx, database), speedTestPaths, agentStorageTier)

	req := &wsservice.BenchmarkRequestPayload{
		RequestID:               uuid.New().String(),
		JobExecutionID:          unit.ParentJobID.String(),
		AttackMode:              g.AttackMode,
		HashType:                g.HashType,
		BinaryPath:              binaryPath,
		BinaryName:              binaryName,
		BinaryMD5:               binaryMD5,
		HashlistID:              hashlistID,
		HashlistPath:            hashlistPath,
		WordlistPaths:           taskPayload.WordlistPaths,
		RulePaths:               taskPayload.RulePaths,
		Mask:                    taskPayload.Mask,
		ClientWordlistPaths:     taskPayload.ClientWordlistPaths,
		ClientWordlistIDs:       taskPayload.ClientWordlistIDs,
		ClientPotfilePath:       taskPayload.ClientPotfilePath,
		ClientID:                taskPayload.ClientID,
		CustomCharsets:          map[string]string(customCharsets),
		CharsetFiles:            convertCharsetFiles(charsetFiles),
		HexCharset:              hexCharset,
		AssociationWordlistPath: taskPayload.AssociationWordlistPath,
		ExtraParameters:         agentExtraParams,
		JobAdditionalArgs:       jobAdditionalArgs,
		TestDuration:            testDuration,
		TimeoutDuration:         timeoutDuration,
		MinStatusUpdates:        minStatusUpdates,
		// Stamp the unit's engine (from the gap's scope). JohnFormat below.
		Engine: string(models.NormalizeEngine(g.Scope.Engine)),
	}
	// John --format for a John-scope benchmark (from hash_types.john_format).
	// Gated on engine==john so a hashcat benchmark payload is byte-identical to
	// before. The OpenCL-format/compute choice is Package F; use john_format now.
	if models.NormalizeEngine(g.Scope.Engine) == models.BinaryTypeJohn && johnFormat.Valid {
		req.JohnFormat = johnFormat.String
	}
	// Scope the benchmark to the agent's ENABLED devices, exactly like a real
	// task (mirrors cycle.enabledDeviceIDsForAgent). A benchmark must never run
	// on a device a job won't use: otherwise a device-limited agent (e.g. an
	// iGPU disabled in favor of a discrete GPU) would benchmark on the excluded
	// device, AND the cached speed would reflect a device set that never runs
	// chunks. Only set -d when SOME device is disabled; with all enabled, leave
	// it nil so hashcat uses every device (unchanged behavior).
	if devs, derr := repository.NewAgentDeviceRepository(database).GetByAgentID(g.AgentID); derr != nil {
		debug.Warning("benchmark: enabled-device lookup for agent %d failed: %v (benchmarking all devices)", g.AgentID, derr)
	} else {
		var enabled []int
		hasDisabled := false
		for i := range devs {
			if devs[i].Enabled {
				enabled = append(enabled, devs[i].GetHashcatDeviceID())
			} else {
				hasDisabled = true
			}
		}
		if hasDisabled {
			req.EnabledDevices = enabled
		}
	}

	if unit.AttackMode == AttackModeAssociation && originalFilePath != "" {
		req.HashlistPath = originalFilePath
	}
	return req, nil
}

// BenchmarkPhaseTimeout is the hard ceiling on dispatch alone (not
// the wait for results). The new scheduler is fire-and-forget; this
// just bounds the cycle's per-iteration work.
const BenchmarkPhaseTimeout = 5 * time.Second

// WithBenchmarkTimeout returns a derived context with the dispatch
// timeout. Exported in case tests want to override.
func WithBenchmarkTimeout(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, BenchmarkPhaseTimeout)
}
