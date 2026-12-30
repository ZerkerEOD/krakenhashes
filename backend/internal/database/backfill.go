package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/readiness"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"

	"github.com/lib/pq"
)

// backfillStateName is the schema_backfill_state row key for the ref_count populate.
const backfillStateName = "ref_count"

// readinessComponent is the readiness gate component name this migration clears.
const readinessComponent = "migration"

// Phases of the resumable ref_count populate (stored in schema_backfill_state.phase).
const (
	phasePending        = "pending"
	phaseIndexesDropped = "indexes_dropped"
	phaseBackfilling    = "backfilling"
	phaseBackfilled     = "backfilled"
	phaseRecreating     = "recreating_indexes"
	phaseCompleted      = "completed"
)

// Overall progress weighting across phases (0-100), so the migration page bar
// advances smoothly through drop -> backfill -> recreate -> finalize.
const (
	pctAfterDrop     = 8.0
	pctAfterBackfill = 70.0
	pctAfterRecreate = 98.0
)

// stagingTable holds hash_id -> junction count; built once, joined per chunk.
const stagingTable = "ref_count_staging"

// The acceleration index for orphan lookup. Created by this populate AFTER
// ref_count is set (so it covers only true orphans), not by the up migration.
const partialIndexName = "idx_hashes_ref_count_zero"
const partialIndexDef = `CREATE INDEX idx_hashes_ref_count_zero ON hashes (id) WHERE ref_count = 0`

// backfillBlockStep returns the heap-block span processed per backfill transaction
// (ctid keyset). Overridable via KH_REF_COUNT_BACKFILL_BLOCKS (floor 100).
func backfillBlockStep() int64 {
	if v := os.Getenv("KH_REF_COUNT_BACKFILL_BLOCKS"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 100 {
			return n
		}
		debug.Warning("[RefCountBackfill] Invalid KH_REF_COUNT_BACKFILL_BLOCKS %q, using default", v)
	}
	return 10000
}

type backfillState struct {
	phase       string
	cursorBlock int64
	totalBlocks int64
	indexDefs   map[string]string
	indexesDone []string
}

/*
RunRefCountBackfill populates hashes.ref_count from hashlist_hashes.

It is a RESUMABLE, failure-safe migration run asynchronously at startup (the app
binds and serves health probes meanwhile; the readiness gate keeps real traffic
out until this finishes). Strategy (approach B): hashes has ~10 indexes/11GB and
fillfactor 100, so an in-place UPDATE of 24M rows is non-HOT and maintains every
index -> hours of WAL. Instead we drop the 9 droppable indexes (hashes_pkey is
FK-pinned and kept), populate ref_count with heap-mostly writes in physical
(ctid) order, then rebuild the indexes. Every step records progress + a resume
point in schema_backfill_state, so a crash/kill at any phase resumes rather than
restarts, and the index definitions are captured BEFORE dropping so they can
always be rebuilt verbatim.

Final invariant: for every hashes row, ref_count == number of hashlist_hashes
rows pointing at it.
*/
func RunRefCountBackfill(db *sql.DB) error {
	return RunRefCountBackfillContext(context.Background(), db)
}

// RunRefCountBackfillContext is RunRefCountBackfill with a caller-supplied context.
func RunRefCountBackfillContext(ctx context.Context, db *sql.DB) error {
	st, err := loadOrSeedState(ctx, db)
	if err != nil {
		readiness.Fail(err)
		return fmt.Errorf("ref_count backfill: %w", err)
	}
	if st.phase == phaseCompleted {
		debug.Info("[RefCountBackfill] Already completed; skipping")
		readiness.MarkComponentDone(readinessComponent)
		return nil
	}

	readiness.Report(readiness.PhasePreparing, "Preparing database migration", 1, "")

	if st.phase == phasePending {
		if err := captureAndDropIndexes(ctx, db, &st); err != nil {
			readiness.Fail(err)
			return fmt.Errorf("ref_count backfill: capture/drop indexes: %w", err)
		}
	}

	if st.phase == phaseIndexesDropped || st.phase == phaseBackfilling {
		if err := populateRefCount(ctx, db, &st); err != nil {
			readiness.Fail(err)
			return fmt.Errorf("ref_count backfill: populate: %w", err)
		}
	}

	if st.phase == phaseBackfilled || st.phase == phaseRecreating {
		if err := recreateIndexes(ctx, db, &st); err != nil {
			readiness.Fail(err)
			return fmt.Errorf("ref_count backfill: recreate indexes: %w", err)
		}
	}

	readiness.Report(readiness.PhaseFinalizing, "Finalizing migration", 99, "")
	if err := setPhase(ctx, db, phaseCompleted); err != nil {
		readiness.Fail(err)
		return fmt.Errorf("ref_count backfill: finalize: %w", err)
	}
	_, _ = db.ExecContext(ctx, `DROP TABLE IF EXISTS `+stagingTable)

	debug.Info("[RefCountBackfill] Completed")
	readiness.MarkComponentDone(readinessComponent)
	return nil
}

func loadOrSeedState(ctx context.Context, db *sql.DB) (backfillState, error) {
	var st backfillState
	var defsJSON, doneJSON []byte
	err := db.QueryRowContext(ctx, `
		SELECT phase, cursor_block, total_blocks, index_defs, indexes_done
		FROM schema_backfill_state WHERE name = $1`, backfillStateName).
		Scan(&st.phase, &st.cursorBlock, &st.totalBlocks, &defsJSON, &doneJSON)
	switch {
	case err == nil:
		if len(defsJSON) > 0 {
			_ = json.Unmarshal(defsJSON, &st.indexDefs)
		}
		if len(doneJSON) > 0 {
			_ = json.Unmarshal(doneJSON, &st.indexesDone)
		}
		if st.indexDefs == nil {
			st.indexDefs = map[string]string{}
		}
		return st, nil
	case err == sql.ErrNoRows:
		st.phase = phasePending
		st.indexDefs = map[string]string{}
		if _, e := db.ExecContext(ctx, `
			INSERT INTO schema_backfill_state (name, phase, started_at)
			VALUES ($1, $2, now()) ON CONFLICT (name) DO NOTHING`,
			backfillStateName, phasePending); e != nil {
			return st, fmt.Errorf("seed state row: %w", e)
		}
		return st, nil
	default:
		return st, fmt.Errorf("read state: %w", err)
	}
}

// captureAndDropIndexes records every hashes index definition except the
// FK-pinned primary key, then drops those indexes - all in one transaction, so
// the definitions are durably stored before anything is removed.
func captureAndDropIndexes(ctx context.Context, db *sql.DB, st *backfillState) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT indexname, indexdef FROM pg_indexes
		WHERE schemaname = 'public' AND tablename = 'hashes'
		  AND indexname <> 'hashes_pkey'`)
	if err != nil {
		return err
	}
	defs := map[string]string{}
	for rows.Next() {
		var name, def string
		if err := rows.Scan(&name, &def); err != nil {
			rows.Close()
			return err
		}
		// The partial orphan index is (re)created by this populate at the end,
		// not carried through the drop/recreate set.
		if name == partialIndexName {
			continue
		}
		defs[name] = def
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	defsJSON, _ := json.Marshal(defs)
	if _, err := tx.ExecContext(ctx, `
		UPDATE schema_backfill_state
		SET index_defs = $2::jsonb, phase = $3, updated_at = now()
		WHERE name = $1`, backfillStateName, string(defsJSON), phaseIndexesDropped); err != nil {
		return err
	}

	for name := range defs {
		if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS public.`+pq.QuoteIdentifier(name)); err != nil {
			return fmt.Errorf("drop index %s: %w", name, err)
		}
	}
	// The partial index should not exist yet (the migration no longer creates it),
	// but drop defensively so a re-run from an older state is clean.
	_, _ = tx.ExecContext(ctx, `DROP INDEX IF EXISTS public.`+partialIndexName)

	if err := tx.Commit(); err != nil {
		return err
	}
	st.phase = phaseIndexesDropped
	st.indexDefs = defs
	debug.Info("[RefCountBackfill] Captured + dropped %d indexes", len(defs))
	readiness.Report(readiness.PhaseDroppingIndexes, "Optimizing indexes for migration",
		pctAfterDrop, fmt.Sprintf("dropped %d indexes", len(defs)))
	return nil
}

// populateRefCount sets ref_count from a staging count table, one ctid block
// range per transaction, committing a resume cursor after each.
func populateRefCount(ctx context.Context, db *sql.DB, st *backfillState) error {
	if st.phase != phaseBackfilling || st.totalBlocks == 0 {
		var relpages int64
		if err := db.QueryRowContext(ctx,
			`SELECT relpages FROM pg_class WHERE relname = 'hashes'`).Scan(&relpages); err != nil {
			return fmt.Errorf("read relpages: %w", err)
		}
		if relpages < 1 {
			relpages = 1
		}
		st.totalBlocks = relpages
		if _, err := db.ExecContext(ctx, `
			UPDATE schema_backfill_state SET phase = $2, total_blocks = $3, updated_at = now()
			WHERE name = $1`, backfillStateName, phaseBackfilling, relpages); err != nil {
			return err
		}
		st.phase = phaseBackfilling
	}

	// Build the count staging table (idempotent; UNLOGGED for speed, rebuilt on
	// resume since UNLOGGED tables are truncated by crash recovery).
	debug.Info("[RefCountBackfill] Building ref_count staging table...")
	readiness.Report(readiness.PhaseBackfilling, "Preparing reference counts", pctAfterDrop, "building staging")
	if _, err := db.ExecContext(ctx, `DROP TABLE IF EXISTS `+stagingTable); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx,
		`CREATE UNLOGGED TABLE `+stagingTable+` (hash_id uuid PRIMARY KEY, cnt integer NOT NULL)`); err != nil {
		return fmt.Errorf("create staging: %w", err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO `+stagingTable+` (hash_id, cnt)
		SELECT hash_id, count(*)::int FROM hashlist_hashes GROUP BY hash_id`); err != nil {
		return fmt.Errorf("fill staging: %w", err)
	}

	step := backfillBlockStep()
	start := st.cursorBlock
	for start < st.totalBlocks {
		end := start + step
		chunkStart, chunkEnd := start, end
		if err := func() error {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			// ref_count <> cnt guard: on the fresh pass every referenced row (0 ->
			// cnt) is written once; a tuple that a non-HOT update moved ahead of
			// the cursor is already correct and skipped on re-encounter.
			q := fmt.Sprintf(`
				UPDATE hashes h SET ref_count = s.cnt
				FROM %s s
				WHERE h.ctid >= '(%d,0)'::tid AND h.ctid < '(%d,0)'::tid
				  AND h.id = s.hash_id
				  AND h.ref_count <> s.cnt`, stagingTable, chunkStart, chunkEnd)
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE schema_backfill_state SET cursor_block = $2, updated_at = now()
				WHERE name = $1`, backfillStateName, chunkEnd); err != nil {
				return err
			}
			return tx.Commit()
		}(); err != nil {
			return fmt.Errorf("backfill chunk [%d,%d): %w", chunkStart, chunkEnd, err)
		}
		start = end
		st.cursorBlock = start

		frac := float64(start) / float64(st.totalBlocks)
		if frac > 1 {
			frac = 1
		}
		pct := pctAfterDrop + (pctAfterBackfill-pctAfterDrop)*frac
		readiness.Report(readiness.PhaseBackfilling, "Backfilling cracked-hash reference counts",
			pct, fmt.Sprintf("%d%% of table scanned", int(frac*100)))
	}

	if _, err := db.ExecContext(ctx, `
		UPDATE schema_backfill_state SET phase = $2, updated_at = now()
		WHERE name = $1`, backfillStateName, phaseBackfilled); err != nil {
		return err
	}
	st.phase = phaseBackfilled
	_, _ = db.ExecContext(ctx, `DROP TABLE IF EXISTS `+stagingTable)
	debug.Info("[RefCountBackfill] ref_count populated across %d blocks", st.totalBlocks)
	return nil
}

// recreateIndexes rebuilds the captured indexes, then creates the orphan partial
// index. Each creation is its own statement + persisted to indexes_done, so a
// crash resumes at the next missing index.
func recreateIndexes(ctx context.Context, db *sql.DB, st *backfillState) error {
	if st.phase != phaseRecreating {
		if _, err := db.ExecContext(ctx, `
			UPDATE schema_backfill_state SET phase = $2, updated_at = now()
			WHERE name = $1`, backfillStateName, phaseRecreating); err != nil {
			return err
		}
		st.phase = phaseRecreating
	}

	type idxJob struct{ name, def string }
	jobs := make([]idxJob, 0, len(st.indexDefs)+1)
	for name, def := range st.indexDefs {
		jobs = append(jobs, idxJob{name, def})
	}
	jobs = append(jobs, idxJob{partialIndexName, partialIndexDef})

	done := map[string]bool{}
	for _, n := range st.indexesDone {
		done[n] = true
	}

	total := len(jobs)
	built := len(done)
	for _, j := range jobs {
		if done[j.name] {
			continue
		}
		var exists bool
		if err := db.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM pg_class WHERE relname = $1 AND relkind = 'i')`,
			j.name).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			debug.Info("[RefCountBackfill] Rebuilding index %s", j.name)
			if _, err := db.ExecContext(ctx, j.def); err != nil {
				return fmt.Errorf("recreate index %s: %w", j.name, err)
			}
		}
		done[j.name] = true
		built++

		doneList := make([]string, 0, len(done))
		for n := range done {
			doneList = append(doneList, n)
		}
		doneJSON, _ := json.Marshal(doneList)
		if _, err := db.ExecContext(ctx, `
			UPDATE schema_backfill_state SET indexes_done = $2::jsonb, updated_at = now()
			WHERE name = $1`, backfillStateName, string(doneJSON)); err != nil {
			return err
		}

		frac := float64(built) / float64(total)
		pct := pctAfterBackfill + (pctAfterRecreate-pctAfterBackfill)*frac
		readiness.Report(readiness.PhaseRecreatingIndexes, "Rebuilding indexes",
			pct, fmt.Sprintf("index %d/%d", built, total))
	}
	debug.Info("[RefCountBackfill] Rebuilt %d indexes", total)
	return nil
}

func setPhase(ctx context.Context, db *sql.DB, phase string) error {
	_, err := db.ExecContext(ctx, `
		UPDATE schema_backfill_state SET phase = $2, completed = $3, updated_at = now()
		WHERE name = $1`, backfillStateName, phase, phase == phaseCompleted)
	return err
}

// ---- Compatibility shim for the legacy /api/health/backfill endpoint ----

// BackfillStatus is a thin view kept so the existing health endpoint compiles;
// the authoritative snapshot now lives in the readiness package.
type BackfillStatus struct {
	Running   bool    `json:"running"`
	Completed bool    `json:"completed"`
	Phase     string  `json:"phase"`
	Percent   float64 `json:"percent"`
	Error     string  `json:"error,omitempty"`
}

// GetBackfillStatus adapts the readiness snapshot to the legacy shape.
func GetBackfillStatus() BackfillStatus {
	s := readiness.Snapshot()
	return BackfillStatus{
		Running:   !s.Ready,
		Completed: s.Ready,
		Phase:     string(s.Phase),
		Percent:   s.Percent,
		Error:     s.Error,
	}
}
