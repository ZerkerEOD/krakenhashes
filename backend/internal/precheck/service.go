package precheck

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// corpusBatchDefault is the number of DISTINCT passwords pulled per population
// chunk. Overridable via KH_PRECHECK_CORPUS_BATCH (floor 1000).
const corpusBatchDefault = 20000

// reconcileBatchDefault is the number of uncracked-hash candidates probed per
// reconciler batch (F4). Fixed: batches are cheap by construction (PK probes
// via the partial uncracked-last_updated index), and the per-tick TIME budget
// below is the real knob.
const reconcileBatchDefault = 50000

// reconcileBudget caps how long one reconciler tick spends walking candidate
// batches (F4: never seq-scan the world; amortized progressive catch-up).
const reconcileBudget = 30 * time.Second

// reconcileOverlap rewinds the watermark slightly on completion so rows
// committed concurrently with the sweep (timestamps inside the drained
// window) are re-probed rather than skipped. Probe-misses are free.
const reconcileOverlap = 60 * time.Second

func corpusBatchSize() int {
	raw := os.Getenv("KH_PRECHECK_CORPUS_BATCH")
	if raw == "" {
		return corpusBatchDefault
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return corpusBatchDefault
	}
	if n < 1000 {
		n = 1000
	}
	return n
}

// isTransient reports whether err is worth retrying during population
// (deadlocks and connection turbulence). Population runs alongside live
// traffic now, so politeness matters.
func isTransient(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, frag := range []string{"deadlock detected", "connection refused", "connection reset", "broken pipe", "too many clients"} {
		if strings.Contains(msg, frag) {
			return true
		}
	}
	return false
}

// State-row names in precheck_state. Each tracks an independent resumable
// cursor; precheck_state.last_position/last_id semantics per row:
//
//	corpus_bootstrap       last_position = last hashes.id folded into staging
//	corpus_main            last_position = last precheck_corpus.password digested
//	corpus_type_<id>       last_position = last precheck_corpus.password digested FOR that type
//	reconcile_watermark    last_position = "<RFC3339Nano>|<uuid>" composite cursor
const (
	stateBootstrap = "corpus_bootstrap"
	stateMain      = "corpus_main"
	stateWatermark = "reconcile_watermark"
	stateTypePfx   = "corpus_type_"
)

// Service maintains the cracked_digests lookup.
type Service struct {
	db        *sql.DB
	readyOnce sync.Once
	ready     chan struct{}

	mu sync.Mutex // serializes population/supplement chunks + reconciliation

	// inProgress tracks running supplemental passes by precheck_state name.
	inProgress map[string]bool
}

// NewService constructs the precheck service over the database handle.
func NewService(db *sql.DB) *Service {
	return &Service{db: db, ready: make(chan struct{}), inProgress: map[string]bool{}}
}

// Ready closes when the MAIN population (staging -> digests) has completed.
// Deliberately NOT wired into the server readiness gate (F0): the server must
// serve during population. Consumers that need a populated lookup guard
// themselves: InheritForList skips (deferred to the reconciler) until ready.
func (s *Service) Ready() <-chan struct{} { return s.ready }

// markReady is idempotent.
func (s *Service) markReady() {
	s.readyOnce.Do(func() { close(s.ready) })
}

// loadState reads/creates one precheck_state row, returning (last_position,
// completed).
func (s *Service) loadState(ctx context.Context, name string) (*string, bool, error) {
	var lastPos *string
	var completed bool
	err := s.db.QueryRowContext(ctx,
		`SELECT last_position, completed FROM precheck_state WHERE name = $1`, name,
	).Scan(&lastPos, &completed)
	switch {
	case err == nil:
		return lastPos, completed, nil
	case err == sql.ErrNoRows:
		if _, ierr := s.db.ExecContext(ctx,
			`INSERT INTO precheck_state (name, completed) VALUES ($1, FALSE) ON CONFLICT (name) DO NOTHING`,
			name); ierr != nil {
			return nil, false, fmt.Errorf("seed state row %s: %w", name, ierr)
		}
		return nil, false, nil
	default:
		return nil, false, fmt.Errorf("read state %s: %w", name, err)
	}
}

// setState writes last_position/completed for one state row.
func (s *Service) setState(ctx context.Context, name string, lastPos *string, completed bool) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO precheck_state (name, last_position, completed, updated_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (name) DO UPDATE SET last_position = $2, completed = $3, updated_at = now()
	`, name, lastPos, completed)
	return err
}

// activeTypes intersects the registry with types ACTUALLY USED by hashlists
// (F3): building digests for types no list employs wasted rows, time and
// storage. Recomputed per run/call — hashlists is tiny.
func (s *Service) activeTypes(ctx context.Context) []DigestSpec {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT hash_type_id FROM hashlists`)
	if err != nil {
		// Conservative fallback: build everything rather than nothing.
		debug.Warning("[Precheck] active-types query failed (%v); building all registered types", err)
		return Precheckable()
	}
	defer rows.Close()
	used := make(map[int]struct{})
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			continue
		}
		used[id] = struct{}{}
	}
	var out []DigestSpec
	for _, spec := range Precheckable() {
		if _, ok := used[spec.ID]; ok {
			out = append(out, spec)
		}
	}
	return out
}

// setStateTx is setState bound to a transaction: used where the cursor must
// commit ATOMICALLY with the data it describes (RA fix — the pool-based
// setState allowed a crash window with cursor-ahead-of-data).
func setStateTx(ctx context.Context, tx *sql.Tx, name string, lastPos *string, completed bool) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO precheck_state (name, last_position, completed, updated_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (name) DO UPDATE SET last_position = $2, completed = $3, updated_at = now()
	`, name, lastPos, completed)
	return err
}

// bootstrapStagingChunk folds the next id-keyset window of cracked passwords
// into precheck_corpus, resumably (F1): ONE pass over hashes ever, then all
// population chunks are index-only scans of the small staging PK.
//
// Both statements compare NATIVE uuids (RA fix: id::text ranges are
// non-sargable — a 24M-row seq scan per window — and their collation order is
// not provably the binary uuid order). The fold GUARDS its lower bound (RA
// fix): on the first window cursor is NULL, and an unguarded `id > NULL`
// evaluates false everywhere — silently folding zero rows while reporting
// success.
func (s *Service) bootstrapStagingChunk(ctx context.Context, cursor *string, batch int) (*string, bool, error) {
	// Transport: precheck_state stores canonical uuid text; the queries bind
	// native uuids.
	var lowerID *uuid.UUID
	if cursor != nil && *cursor != "" {
		if id, perr := uuid.Parse(*cursor); perr == nil {
			lowerID = &id
		}
	}

	// Window upper bound via SCALAR SUBQUERY, not MAX(): PostgreSQL has no
	// builtin max()/min() aggregate over uuid (SQLSTATE 42883 — found live on
	// the 24M copy), so MAX(id) aborted every bootstrap call before a single
	// row folded, starving Ready() and dead-ending F2/F3/F4 behind it. The
	// ORDER BY id DESC LIMIT 1 inside the scalar wrapper preserves MAX()'s
	// exact contract — ONE row, NULL when the window is empty — so the
	// exhausted-window branch below works unchanged (a bare top-level
	// ORDER BY ... LIMIT 1 would return ZERO rows on an empty window and
	// surface sql.ErrNoRows as a hard error instead).
	var upper *string
	err := s.db.QueryRowContext(ctx, `
		SELECT (
			SELECT id::text FROM (
				SELECT id FROM hashes
				WHERE is_cracked = TRUE AND password IS NOT NULL AND password <> ''
				  AND ($1::uuid IS NULL OR id > $1::uuid)
				ORDER BY id
				LIMIT $2
			) w
			ORDER BY id DESC
			LIMIT 1
		)
	`, lowerID, batch).Scan(&upper)
	if err != nil {
		return nil, false, fmt.Errorf("bootstrap window: %w", err)
	}
	if upper == nil {
		// Exhausted. A first-window NULL would also land here on an EMPTY
		// corpus; that is a legitimate completion (nothing to stage).
		return cursor, false, nil
	}

	var upperID *uuid.UUID
	if uid, perr := uuid.Parse(*upper); perr == nil {
		upperID = &uid
	} else {
		return nil, false, fmt.Errorf("bootstrap window: unparsable upper id %q: %w", *upper, perr)
	}

	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO precheck_corpus (password)
		SELECT DISTINCT password
		FROM hashes
		WHERE is_cracked = TRUE AND password IS NOT NULL AND password <> ''
		  AND ($1::uuid IS NULL OR id > $1::uuid)
		  AND id <= $2::uuid
		ON CONFLICT (password) DO NOTHING
	`, lowerID, upperID); err != nil {
		return nil, false, fmt.Errorf("bootstrap fold: %w", err)
	}
	return upper, true, nil
}

// populateFromCorpus walks precheck_corpus by PK keyset, computing the given
// types' digests per chunk into cracked_digests. Resumable per state row;
// advances the cursor in the same tx as the data. Returns when completed.
func (s *Service) populateFromCorpus(ctx context.Context, stateName string, specs []DigestSpec, batch int) error {
	if len(specs) == 0 {
		// Nothing to do: mark complete so the pass never spins.
		return s.setState(ctx, stateName, nil, true)
	}
	lastPos, completed, err := s.loadState(ctx, stateName)
	if err != nil {
		return err
	}
	if completed {
		// Fast path: a previous run already finished this pass (RA fix — the
		// zero-active shortcut persists completed BEFORE ready can ever close,
		// so observing completed here MUST open the gate too, or a zero-active
		// first boot leaves precheck permanently inert across restarts).
		if stateName == stateMain {
			s.markReady()
		}
		return nil
	}

	var pos *string
	if lastPos != nil {
		pos = lastPos
		debug.Info("[Precheck] resuming %s from %q (batch=%d)", stateName, *pos, batch)
	} else {
		debug.Info("[Precheck] starting %s for %d types (batch=%d)", stateName, len(specs), batch)
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		done, nextPos, err := s.chunkWithRetry(ctx, stateName, pos, specs, batch)
		if err != nil {
			return err
		}
		pos = nextPos
		if done {
			return nil
		}
	}
}

// chunkWithRetry runs one corpusChunk with bounded transient retries.
func (s *Service) chunkWithRetry(ctx context.Context, stateName string, pos *string, specs []DigestSpec, batch int) (exhausted bool, newPos *string, err error) {
	for attempt := 1; ; attempt++ {
		newPos, exhausted, err = s.corpusChunk(ctx, stateName, pos, specs, batch)
		if err == nil {
			return exhausted, newPos, nil
		}
		if !isTransient(err) || attempt >= 3 {
			return false, pos, fmt.Errorf("%s chunk failed: %w", stateName, err)
		}
		select {
		case <-ctx.Done():
			return false, pos, ctx.Err()
		case <-time.After(time.Duration(100*(1<<attempt)) * time.Millisecond):
		}
	}
}

// corpusChunk processes one keyset window of staging passwords. Returns
// (exhausted, error).
func (s *Service) corpusChunk(ctx context.Context, stateName string, pos *string, specs []DigestSpec, batch int) (*string, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT password FROM precheck_corpus
		WHERE ($1::text IS NULL OR password > $1)
		ORDER BY password
		LIMIT $2
	`, pos, batch)
	if err != nil {
		return nil, false, fmt.Errorf("corpus query: %w", err)
	}
	var passwords [][]byte
	for rows.Next() {
		var pw string
		if err := rows.Scan(&pw); err != nil {
			rows.Close()
			return nil, false, fmt.Errorf("scan password: %w", err)
		}
		passwords = append(passwords, []byte(pw))
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, false, fmt.Errorf("iterate passwords: %w", err)
	}
	rows.Close()

	if len(passwords) == 0 {
		// Exhausted: finalize this pass (completion marked in-tx for
		// consistency with the cursor invariant).
		if err := setStateTx(ctx, tx, stateName, pos, true); err != nil {
			return nil, false, fmt.Errorf("finalize state: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return nil, false, err
		}
		if stateName == stateMain {
			debug.Info("[Precheck] corpus population complete")
			s.markReady()
		} else {
			debug.Info("[Precheck] supplemental pass %s complete", stateName)
		}
		return pos, true, nil
	}

	// Compute digests for the chunk, COPY-stage, upsert set-based (plaintext
	// transits the temp table only for this transaction - ON COMMIT DROP).
	type row struct {
		typeID int
		digest string
		pw     string
	}
	out := make([]row, 0, len(passwords)*len(specs))
	for _, pw := range passwords {
		for _, spec := range specs {
			d := spec.Compute(pw)
			if d == "" {
				continue
			}
			out = append(out, row{spec.ID, d, string(pw)})
		}
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE TEMP TABLE tmp_cd_stage (
			hash_type_id INT NOT NULL,
			digest TEXT NOT NULL,
			password TEXT NOT NULL
		) ON COMMIT DROP
	`); err != nil {
		return nil, false, fmt.Errorf("create stage table: %w", err)
	}
	copyStmt, err := tx.PrepareContext(ctx, pq.CopyIn("tmp_cd_stage", "hash_type_id", "digest", "password"))
	if err != nil {
		return nil, false, fmt.Errorf("prepare copy: %w", err)
	}
	for _, r := range out {
		if _, err := copyStmt.ExecContext(ctx, r.typeID, r.digest, r.pw); err != nil {
			_ = copyStmt.Close()
			return nil, false, fmt.Errorf("copy digest: %w", err)
		}
	}
	if err := copyStmt.Close(); err != nil {
		return nil, false, fmt.Errorf("finalize copy: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO cracked_digests (hash_type_id, digest, password)
		SELECT hash_type_id, digest, password FROM tmp_cd_stage
		ON CONFLICT (hash_type_id, digest) DO NOTHING
	`); err != nil {
		return nil, false, fmt.Errorf("stage upsert: %w", err)
	}

	// Advance the cursor INSIDE the data tx (RA fix): a crash or commit
	// failure can no longer leave an advanced cursor whose digest rows rolled
	// back (permanent holes in the lookup).
	newPos := string(passwords[len(passwords)-1])
	if err := setStateTx(ctx, tx, stateName, &newPos, false); err != nil {
		return nil, false, fmt.Errorf("advance cursor: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return &newPos, false, nil
}

// RunPopulate performs the staged, resumable corpus->digest population,
// blocking until complete. Deliberately NOT a server readiness gate (F0): run
// it from a background goroutine; failures are logged and retried by the
// caller, and the next boot resumes from precheck_state.
func (s *Service) RunPopulate(ctx context.Context) error {
	batch := corpusBatchSize()

	// Phase 1: bootstrap the staging table (one resumable pass over hashes).
	cur, bootDone, err := s.loadState(ctx, stateBootstrap)
	if err != nil {
		return err
	}
	if bootDone {
		debug.Info("[Precheck] corpus staging already built")
	} else {
		start := time.Now()
		debug.Info("[Precheck] bootstrapping corpus staging (batch=%d)", batch)
		cursor := cur
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			next, more, err := s.bootstrapStagingChunk(ctx, cursor, batch*4)
			if err != nil {
				if !isTransient(err) {
					return fmt.Errorf("precheck: staging bootstrap failed: %w", err)
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(500 * time.Millisecond):
				}
				continue
			}
			cursor = next
			if err := s.setState(ctx, stateBootstrap, cursor, !more && cursor != nil); err != nil {
				return fmt.Errorf("precheck: bootstrap cursor: %w", err)
			}
			if !more {
				break
			}
		}
		debug.Info("[Precheck] corpus staging built in %s", time.Since(start).Round(time.Second))
	}

	// Phase 2: digest population over staging, restricted to ACTIVE types (F3).
	specs := s.activeTypes(ctx)
	if len(specs) == 0 {
		debug.Info("[Precheck] no active precheckable types (no hashlists yet); marking main pass complete - supplemental passes will cover late types")
		// Types can arrive later; supplemental passes triggered by InheritForList
		// fill their digests. Completing main here is safe: ready only unlocks
		// ingest inheritance, which is registry+lookup double-gated anyway.
		// MUST markReady (RA fix): otherwise the reconciler parks forever and
		// InheritForList defers before its supplement trigger can ever fire.
		if err := s.setState(ctx, stateMain, nil, true); err != nil {
			return err
		}
		s.markReady()
		return nil
	}
	return s.populateFromCorpus(ctx, stateMain, specs, batch)
}

// supplementType back-fills ONE registry type whose digests are missing from
// the lookup (F3 late-arrival rule: a hashlist of a new precheckable type
// showed up after the main pass). Full-corpus single-type walk, resumable,
// background; never blocks the caller.
func (s *Service) supplementType(ctx context.Context, spec DigestSpec) {
	state := stateTypePfx + fmt.Sprint(spec.ID)

	s.mu.Lock()
	if s.inProgress[state] {
		// A walker is already covering this type; its ON CONFLICT upserts and
		// resumable cursor make redundant triggers no-ops.
		s.mu.Unlock()
		return
	}
	_, completed, err := s.loadState(ctx, state)
	if err != nil || completed {
		s.mu.Unlock()
		return
	}
	s.inProgress[state] = true
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.inProgress, state)
		s.mu.Unlock()
	}()

	if err := s.populateFromCorpus(ctx, state, []DigestSpec{spec}, corpusBatchSize()); err != nil {
		debug.Warning("[Precheck] supplemental pass for type %d failed (retries on next trigger): %v", spec.ID, err)
		return
	}
	debug.Info("[Precheck] supplemental digest pass for type %d complete", spec.ID)
}

// pruneCursorState tracks the cyclic full-sweep position of PruneOrphans so
// consecutive ticks never re-examine the same live window forever.
const statePruneCursor = "prune_cursor"

// pruneBatchRows is the number of precheck_corpus entries examined per prune
// transaction (each entry costs one index probe into
// idx_hashes_cracked_password).
const pruneBatchRows = 20000

// PruneOrphans is the RETENTION BACKSTOP (convergent full-cycle sweep):
// removes precheck plaintext entries whose password is no longer held by ANY
// live cracked hash. Covers what inline prunes cannot:
//   - crash windows between hash deletion and the delete-path prune batches,
//   - cascade paths that never run repository delete code (e.g. user deletion
//     cascading hashlists, client data lifecycle).
//
// One call examines at most maxRows staging entries (keyset via the
// prune_cursor state row), deleting matched rows from BOTH caches in the same
// transaction. The budget counts EXAMINED rows (RS fix: capping on deletes
// instead made steady-state ticks — where victims are sparse — sweep the full
// corpus every 15 minutes). When a cycle completes (short window scanned) the
// cursor resets so the next call starts from the beginning. Idempotent and
// resumable; call it from the reconciler tick before GrowRecentCorpus.
func (s *Service) PruneOrphans(ctx context.Context, maxRows int) (pruned, examined int64, err error) {
	var cursor *string
	raw, _, err := s.loadState(ctx, statePruneCursor)
	if err != nil {
		return 0, 0, err
	}
	cursor = raw

	for examined < int64(maxRows) {
		if err := ctx.Err(); err != nil {
			return pruned, examined, err
		}

		s.mu.Lock()
		for attempt := 1; ; attempt++ {
			tx, terr := s.db.BeginTx(ctx, nil)
			if terr != nil {
				s.mu.Unlock()
				return pruned, examined, terr
			}

			var corpusPruned, windowCount int64
			var tail *string
			// CTE named pw_window (RG fix): "window" is a RESERVED keyword in
			// PostgreSQL (kwlist.h) and cannot name a CTE - the first backstop
			// statement failed to parse, leaving retention layer 3 a no-op.
			qerr := tx.QueryRowContext(ctx, `
				WITH pw_window AS (
					SELECT password FROM precheck_corpus
					WHERE ($1::text IS NULL OR password > $1)
					ORDER BY password
					LIMIT $2
				),
				victims AS (
					SELECT w.password
					FROM pw_window w
					WHERE NOT EXISTS (
						SELECT 1 FROM hashes h
						WHERE h.is_cracked = TRUE AND h.password = w.password
					)
				),
				dcorp AS (
					DELETE FROM precheck_corpus c
					USING victims v WHERE c.password = v.password
					RETURNING 1
				),
				ddig AS (
					DELETE FROM cracked_digests cd
					USING victims v WHERE cd.password = v.password
					RETURNING 1
				),
				tailrow AS (
					SELECT max(password) AS tail_password FROM pw_window
				)
				-- ddig is side-effect-only in the projection: its DELETED rows are
				-- the deliverable; only dcorp feeds the caller's prune tally
				-- (corpus rows are what the cycle cursor tracks). Both tables
				-- are pruned by the same victims set in one statement.
				SELECT COALESCE((SELECT COUNT(*) FROM dcorp), 0),
				       (SELECT COUNT(*) FROM pw_window),
				       (SELECT tail_password FROM tailrow)
			`, cursor, pruneBatchRows).Scan(&corpusPruned, &windowCount, &tail)
			if qerr == nil {
				// Cursor write rides the SAME tx as the deletes (atomic with
				// the prune - a crash cannot re-examine or skip a window).
				if windowCount < pruneBatchRows {
					qerr = setStateTx(ctx, tx, statePruneCursor, nil, false)
				} else {
					qerr = setStateTx(ctx, tx, statePruneCursor, tail, false)
				}
			}
			if qerr == nil {
				if cerr := tx.Commit(); cerr != nil {
					_ = tx.Rollback()
					qerr = cerr
				}
			} else {
				_ = tx.Rollback()
			}

			if qerr != nil {
				if isTransient(qerr) && attempt < 3 {
					s.mu.Unlock()
					select {
					case <-ctx.Done():
						return pruned, examined, ctx.Err()
					case <-time.After(time.Duration(200*attempt) * time.Millisecond):
					}
					s.mu.Lock()
					continue
				}
				s.mu.Unlock()
				return pruned, examined, fmt.Errorf("precheck prune batch: %w", qerr)
			}

			pruned += corpusPruned
			examined += windowCount
			cycleDone := windowCount < pruneBatchRows
			if cycleDone {
				cursor = nil
			} else {
				cursor = tail
			}
			s.mu.Unlock()

			if cycleDone {
				return pruned, examined, nil
			}
			break
		}
	}
	return pruned, examined, nil
}

// GrowRecentCorpus ingests passwords cracked within the lookback window into
// BOTH the staging table (keeps it fresh for future passes) and the digest
// lookup. Rides idx_hashes_cracked_recent (last_updated) instead of the old
// cracked_at scan. Called from the reconciler tick. Errors are logged, never
// propagated.
func (s *Service) GrowRecentCorpus(ctx context.Context, lookback time.Duration, limit int) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT password
		FROM hashes
		WHERE is_cracked = TRUE AND password IS NOT NULL AND password <> ''
		  AND last_updated > $1
		LIMIT $2
	`, time.Now().Add(-lookback), limit)
	if err != nil {
		debug.Warning("[Precheck] recent-corpus query: %v", err)
		return
	}
	var passwords []string
	for rows.Next() {
		var pw string
		if err := rows.Scan(&pw); err != nil {
			rows.Close()
			debug.Warning("[Precheck] recent-corpus scan: %v", err)
			return
		}
		passwords = append(passwords, pw)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		debug.Warning("[Precheck] recent-corpus iterate: %v", err)
		return
	}
	if len(passwords) > 0 {
		debug.Info("[Precheck] growing corpus with %d recently cracked passwords", len(passwords))
	}
	s.GrowCorpus(ctx, passwords)
}

// GrowCorpus incremental refresh (F3-scoped): computes digests for the given
// passwords over ACTIVE types only, keeping staging fresh too. Idempotent
// (ON CONFLICT DO NOTHING). Never blocks the caller: failures are logged.
func (s *Service) GrowCorpus(ctx context.Context, passwords []string) {
	if len(passwords) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	specs := s.activeTypes(ctx)
	if len(specs) == 0 {
		return
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		debug.Warning("[Precheck] grow-corpus begin: %v", err)
		return
	}
	defer tx.Rollback()

	stageStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO precheck_corpus (password) VALUES ($1)
		ON CONFLICT (password) DO NOTHING
	`)
	if err != nil {
		debug.Warning("[Precheck] grow-corpus prepare stage: %v", err)
		return
	}
	digestStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO cracked_digests (hash_type_id, digest, password)
		VALUES ($1, $2, $3)
		ON CONFLICT (hash_type_id, digest) DO NOTHING
	`)
	if err != nil {
		debug.Warning("[Precheck] grow-corpus prepare digest: %v", err)
		return
	}
	count := 0
	for _, pw := range passwords {
		if pw == "" {
			continue
		}
		if _, err := stageStmt.ExecContext(ctx, pw); err != nil {
			debug.Warning("[Precheck] grow-corpus stage: %v", err)
			return
		}
		for _, spec := range specs {
			d := spec.Compute([]byte(pw))
			if d == "" {
				continue
			}
			if _, err := digestStmt.ExecContext(ctx, spec.ID, d, pw); err != nil {
				debug.Warning("[Precheck] grow-corpus upsert: %v", err)
				return
			}
			count++
		}
	}
	_ = stageStmt.Close()
	_ = digestStmt.Close()
	if err := tx.Commit(); err != nil {
		debug.Warning("[Precheck] grow-corpus commit: %v", err)
		return
	}
	if count > 0 {
		debug.Debug("[Precheck] grew corpus by %d digest rows", count)
	}
}

// ReconcileLists runs one reconciler TICK (F4): a TIME-BUDGETED loop of
// watermark-batches. Each batch picks the oldest uncracked hashes via the
// partial (last_updated,id) index, probes cracked_digests by PK, inherits
// matches, bumps affected hashlists' counters in the same tx, and advances a
// persisted composite watermark. First run after deploy progressively sweeps
// history from the epoch; steady-state ticks only touch rows changed since
// the previous watermark. Deadlock/transient retries per batch.
// ReconcileLists runs one reconciler TICK (F4): a TIME-BUDGETED loop of
// watermark-batches. Each batch picks the oldest uncracked hashes via the
// partial (last_updated,id) index, probes cracked_digests by PK, inherits
// matches, bumps affected hashlists' counters in the same tx, and advances a
// persisted composite watermark. First run after deploy progressively sweeps
// history from the epoch; steady-state ticks only touch rows changed since
// the previous watermark. Batch drain-exit is keyed on WINDOW FILLED (not
// inherited count) so the match-heavy first sweep still walks many batches
// per tick; transient retries are attempt-capped (a poison window bails and
// the next 15-min tick resumes from the persisted watermark).
func (s *Service) ReconcileLists(ctx context.Context) (inherited int64, err error) {
	deadline := time.Now().Add(reconcileBudget)
	for attempt := 1; ; attempt++ {
		windowFilled, n, batchErr := s.reconcileBatch(ctx)
		if batchErr != nil {
			if isTransient(batchErr) && attempt < 3 {
				select {
				case <-ctx.Done():
					return inherited, ctx.Err()
				case <-time.After(500 * time.Millisecond):
				}
				continue // bounded retry of the same window
			}
			return inherited, batchErr
		}
		attempt = 1 // successes reset the retry cap for the next window
		inherited += n
		if !windowFilled {
			return inherited, nil // drained
		}
		if time.Now().After(deadline) {
			debug.Info("[Precheck] reconciler tick budget reached (%d inherited so far); continues next tick", inherited)
			return inherited, nil
		}
		if err := ctx.Err(); err != nil {
			return inherited, err
		}
	}
}

// reconcileBatch inherits matches for one watermark window. Returns
// (windowFilled, inherited). The window bound is a SENTINEL (epoch + zero
// uuid) instead of a NULL-or disjunction so the composite row-comparison is a
// genuine index RANGE condition on the partial (last_updated,id) index (RB
// item 2 fix). The watermark is derived from the CANDIDATE SNAPSHOT via
// WITH cand AS MATERIALIZED (RB item 1 fix): matched rows flip is_cracked to
// TRUE inside the same statement and vanish from the partial index, so
// re-deriving the tail from the live table would jump the watermark past
// unprocessed candidates and PERMANENTLY SKIP them (the RB ship-blocker).
// The watermark persists INSIDE the batch tx (atomic with the inherits).
func (s *Service) reconcileBatch(ctx context.Context) (bool, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Sentinel lower bound: nothing sorts before these.
	sentinelTS := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	sentinelID := uuid.Nil

	// Watermark serialization: "<RFC3339Nano>|<uuid>". BOTH halves must parse
	// or we fall back to the full initial sweep (a half-valid watermark whose
	// uuid half is NULL would filter everything and abandon a band).
	raw, _, err := s.loadState(ctx, stateWatermark)
	if err != nil {
		return false, 0, err
	}
	wmTS, wmID := sentinelTS, sentinelID
	if raw != nil && *raw != "" {
		parts := strings.SplitN(*raw, "|", 2)
		if len(parts) == 2 {
			ts, terr := time.Parse(time.RFC3339Nano, parts[0])
			id, uerr := uuid.Parse(parts[1])
			if terr == nil && uerr == nil {
				wmTS, wmID = ts, id
			} else {
				debug.Warning("[Precheck] unparsable reconcile watermark %q; re-sweeping from epoch", *raw)
			}
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback()

	// cand: MATERIALIZED - the window (and thus the watermark tail) reflects
	// the PRE-UPDATE snapshot. matched: PK-probe cracked_digests per
	// candidate. bumped: per-hashlist counter deltas in the SAME tx (the
	// reconciler owns its counter arithmetic; SyncCrackedCount plays no role
	// on this path).
	var inherited, listsBumped, windowCount int64
	var wmTailTS *time.Time
	var wmTailID *string
	err = tx.QueryRowContext(ctx, `
		WITH cand AS MATERIALIZED (
			SELECT h.id, h.original_hash, h.hash_type_id, h.last_updated
			FROM hashes h
			WHERE h.is_cracked = FALSE
			  AND (h.last_updated, h.id) > ($1::timestamptz, $2::uuid)
			ORDER BY h.last_updated, h.id
			LIMIT $3
		),
		precheckable AS (
			SELECT id FROM hash_types ht
			WHERE ht.is_enabled = TRUE AND ht.slow = FALSE AND ht.is_salted = FALSE
		),
		matched AS (
			UPDATE hashes h
			SET is_cracked  = TRUE,
			    password    = cd.password,
			    last_updated = NOW(),
			    cracked_at  = COALESCE(h.cracked_at, NOW())
			FROM cand c
			JOIN cracked_digests cd
			     ON cd.hash_type_id = c.hash_type_id
			    AND cd.digest       = c.original_hash
			JOIN precheckable p ON p.id = cd.hash_type_id
			WHERE h.id = c.id
			  AND h.is_cracked = FALSE
			RETURNING h.id
		),
		affected AS (
			SELECT hh.hashlist_id, COUNT(*) AS cnt
			FROM matched m
			JOIN hashlist_hashes hh ON hh.hash_id = m.id
			GROUP BY hh.hashlist_id
		),
		bumped AS (
			UPDATE hashlists hl
			SET cracked_hashes = LEAST(cracked_hashes + a.cnt, GREATEST(hl.total_hashes, cracked_hashes + a.cnt))
			FROM affected a
			WHERE a.hashlist_id = hl.id
			RETURNING 1
		),
		lastrow AS (
			SELECT last_updated, id::text AS id_text FROM cand
			ORDER BY last_updated DESC, id DESC
			LIMIT 1
		)
		SELECT COALESCE((SELECT COUNT(*) FROM matched), 0),
		       COALESCE((SELECT COUNT(*) FROM bumped), 0),
		       (SELECT COUNT(*) FROM cand),
		       (SELECT last_updated FROM lastrow),
		       (SELECT id_text  FROM lastrow)
	`, wmTS, wmID, reconcileBatchDefault).Scan(&inherited, &listsBumped, &windowCount, &wmTailTS, &wmTailID)
	if err != nil {
		return false, 0, fmt.Errorf("precheck reconcile batch: %w", err)
	}

	// Persist the watermark INSIDE the batch tx (RB item 4 atomicity fix):
	// a crash can no longer persist an advanced watermark whose flips rolled
	// back.
	var wm string
	if wmTailTS != nil && wmTailID != nil {
		wm = fmt.Sprintf("%s|%s", wmTailTS.UTC().Format(time.RFC3339Nano), *wmTailID)
	} else {
		// Empty window: jump to (now - overlap) so rows committed concurrently
		// with the sweep are re-probed rather than skipped.
		ts := time.Now().Add(-reconcileOverlap).UTC().Format(time.RFC3339Nano)
		wm = ts + "|" + sentinelID.String()
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO precheck_state (name, last_position, completed, updated_at)
		VALUES ($1, $2, FALSE, now())
		ON CONFLICT (name) DO UPDATE SET last_position = $2, updated_at = now()
	`, stateWatermark, wm); err != nil {
		return false, 0, fmt.Errorf("persist watermark: %w", err)
	}

	if inherited > 0 || listsBumped > 0 {
		debug.Info("[Precheck] reconciler batch: %d inherited across %d hashlists", inherited, listsBumped)
	}

	if err := tx.Commit(); err != nil {
		return false, 0, err
	}
	return windowCount >= reconcileBatchDefault, inherited, nil
}

// InheritForList is the upload-time cross-type inheritance (F2): runs ONCE
// per hashlist after the dispatcher drains (NOT per worker batch), updating
// only this list's rows via the hashlist_hashes scope. Deliberately does NOT
// bump hashlists.cracked_hashes: the processor's SyncCrackedCount (authoritative
// recount) runs immediately afterwards. Skips silently while the lookup is
// still populating (F0: the server serves during population) - the reconciler
// back-fills those lists later. Deadlock-retried.
func (s *Service) InheritForList(ctx context.Context, hashlistID int64) (int64, error) {
	select {
	case <-s.ready:
	default:
		debug.Debug("[Precheck] lookup not ready; deferring inheritance for hashlist %d to reconciler", hashlistID)
		return 0, nil
	}

	var hashTypeID int
	err := s.db.QueryRowContext(ctx, `SELECT hash_type_id FROM hashlists WHERE id = $1`, hashlistID).Scan(&hashTypeID)
	if err != nil {
		if err == sql.ErrNoRows {
			return 0, nil
		}
		return 0, fmt.Errorf("read hash type for precheck (hashlist %d): %w", hashlistID, err)
	}
	spec := SpecFor(hashTypeID)
	if spec == nil {
		return 0, nil // not precheckable
	}

	for attempt := 1; ; attempt++ {
		var inherited int64
		err = s.withRetryTx(ctx, func(tx *sql.Tx) error {
			result, terr := tx.ExecContext(ctx, `
				UPDATE hashes h
				SET is_cracked  = TRUE,
				    password    = cd.password,
				    last_updated = NOW(),
				    cracked_at  = COALESCE(h.cracked_at, NOW())
				FROM cracked_digests cd
				WHERE cd.hash_type_id = $2
				  AND cd.digest = h.original_hash
				  AND h.is_cracked = FALSE
				  AND EXISTS (
				      SELECT 1 FROM hashlist_hashes hh
				      WHERE hh.hash_id = h.id AND hh.hashlist_id = $1
				  )
			`, hashlistID, hashTypeID)
			if terr != nil {
				return terr
			}
			inherited, _ = result.RowsAffected()
			return nil
		})
		if err == nil {
			if inherited > 0 {
				debug.Info("[Precheck] inherited %d cross-type cracks for hashlist %d (type %d)", inherited, hashlistID, hashTypeID)
			}
			// F3 late-arrival: type is registry-covered but the lookup has no
			// rows for it yet -> kick a background supplemental pass.
			var any bool
			if cerr := s.db.QueryRowContext(ctx,
				`SELECT EXISTS (SELECT 1 FROM cracked_digests WHERE hash_type_id = $1 LIMIT 1)`,
				hashTypeID).Scan(&any); cerr == nil && !any {
				go s.supplementType(context.Background(), *spec)
			}
			return inherited, nil
		}
		if !isTransient(err) || attempt >= 3 {
			return 0, fmt.Errorf("cross-type precheck inherit failed (hashlist %d, type %d): %w", hashlistID, hashTypeID, err)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(time.Duration(200*attempt) * time.Millisecond):
		}
	}
}

// withRetryTx wraps one tx of work with bounded deadlock/transient retries
// (commit-on-success, rollback otherwise).
func (s *Service) withRetryTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	for attempt := 1; ; attempt++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if err = fn(tx); err == nil {
			if err = tx.Commit(); err == nil {
				return nil
			}
		}
		_ = tx.Rollback()
		if !isTransient(err) || attempt >= 3 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(200*attempt) * time.Millisecond):
		}
	}
}
