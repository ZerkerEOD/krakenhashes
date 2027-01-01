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

	"github.com/lib/pq"
)

// corpusBatchSize is the number of DISTINCT passwords pulled per population
// chunk. Overridable via KH_PRECHECK_CORPUS_BATCH (floor 1000).
const corpusBatchDefault = 20000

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
// (deadlocks and connection turbulence). Population runs under the readiness
// gate alongside the ref_count migration, so politeness matters.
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

// Service maintains the cracked_digests lookup.
type Service struct {
	db        *sql.DB
	readyOnce sync.Once
	ready     chan struct{}

	mu        sync.Mutex // serializes population + reconciliation passes
	populated bool
}

// NewService constructs the precheck service over the database handle.
func NewService(db *sql.DB) *Service {
	return &Service{db: db, ready: make(chan struct{})}
}

// Ready closes when the INITIAL population has completed (or found the
// completed flag set). Readiness gates on this, exactly like the potfile
// bloom filter's BloomReady, so ingest hooks only join against a fully
// populated lookup.
func (s *Service) Ready() <-chan struct{} { return s.ready }

// RunPopulate performs the resumable corpus->digest population, blocking
// until complete. Call it from a readiness-gated goroutine at startup
// (mirroring the ref_count migration's error posture: log + surface, never
// crash-loop; rerun on next boot resumes from precheck_state).
func (s *Service) RunPopulate(ctx context.Context) error {
	const stateName = "cracked_digests_corpus"
	batch := corpusBatchSize()

	s.mu.Lock()
	defer s.mu.Unlock()

	// Resume state.
	var lastPos *string
	var completed bool
	err := s.db.QueryRowContext(ctx,
		`SELECT last_position, completed FROM precheck_state WHERE name = $1`, stateName,
	).Scan(&lastPos, &completed)
	switch {
	case err == nil:
	case err == sql.ErrNoRows:
		if _, ierr := s.db.ExecContext(ctx,
			`INSERT INTO precheck_state (name, completed) VALUES ($1, FALSE) ON CONFLICT (name) DO NOTHING`,
			stateName); ierr != nil {
			return fmt.Errorf("precheck: seed state row: %w", ierr)
		}
	default:
		return fmt.Errorf("precheck: read state: %w", err)
	}
	if completed {
		s.populated = true
		s.readyOnce.Do(func() { close(s.ready) })
		debug.Info("[Precheck] corpus population already complete; skipped")
		return nil
	}

	if lastPos != nil {
		debug.Info("[Precheck] resuming corpus population from %q (batch=%d)", *lastPos, batch)
	} else {
		debug.Info("[Precheck] starting corpus population (batch=%d)", batch)
	}

	registered := Precheckable()
	var pos string
	if lastPos != nil {
		pos = *lastPos
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		err := s.populateChunk(ctx, stateName, &pos, registered, batch)
		if err == nil {
			continue // chunk committed, cursor advanced; loop
		}
		if !isTransient(err) {
			return fmt.Errorf("precheck: population chunk failed: %w", err)
		}
		// Bounded transient retry with backoff; keep app up on exhaustion
		// (readiness stays not-ready; next boot resumes).
		retryOK := false
		for attempt := 1; attempt <= 3; attempt++ {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(100*(1<<attempt)) * time.Millisecond):
			}
			if err = s.populateChunk(ctx, stateName, &pos, registered, batch); err == nil {
				retryOK = true
				break
			}
			if !isTransient(err) {
				return fmt.Errorf("precheck: population chunk failed: %w", err)
			}
		}
		if !retryOK {
			return fmt.Errorf("precheck: population chunk failed after retries: %w", err)
		}
	}
}

// populateChunk pulls the next keyset window of distinct cracked passwords,
// computes every registered digest in Go, and upserts them, advancing the
// resume cursor in the SAME transaction.
func (s *Service) populateChunk(ctx context.Context, stateName string, pos *string, registered []DigestSpec, batch int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT password
		FROM hashes
		WHERE is_cracked = TRUE AND password IS NOT NULL AND password <> ''
		  AND ($1::text IS NULL OR password > $1)
		ORDER BY password
		LIMIT $2
	`, pos, batch)
	if err != nil {
		return fmt.Errorf("corpus query: %w", err)
	}
	var passwords [][]byte
	for rows.Next() {
		var pw string
		if err := rows.Scan(&pw); err != nil {
			rows.Close()
			return fmt.Errorf("scan password: %w", err)
		}
		passwords = append(passwords, []byte(pw))
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate passwords: %w", err)
	}
	rows.Close()

	if len(passwords) == 0 {
		// Corpus exhausted: finalize.
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO precheck_state (name, completed, updated_at) VALUES ($1, TRUE, now())
			ON CONFLICT (name) DO UPDATE SET completed = TRUE, updated_at = now()
		`, stateName); err != nil {
			return fmt.Errorf("finalize state: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		debug.Info("[Precheck] corpus population complete")
		s.readyOnce.Do(func() { close(s.ready) })
		s.populated = true
		return nil
	}

	// Compute all digests for the chunk, stage via COPY, then one set-based
	// upsert (mirrors BulkImportHashes' temp-table pattern; plaintext exists
	// only for this transaction — the temp table is ON COMMIT DROP).
	type row struct {
		typeID int
		digest string
		pw     string
	}
	out := make([]row, 0, len(passwords)*len(registered))
	for _, pw := range passwords {
		for _, spec := range registered {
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
		return fmt.Errorf("create stage table: %w", err)
	}
	copyStmt, err := tx.PrepareContext(ctx, pq.CopyIn("tmp_cd_stage", "hash_type_id", "digest", "password"))
	if err != nil {
		return fmt.Errorf("prepare copy: %w", err)
	}
	for _, r := range out {
		if _, err := copyStmt.ExecContext(ctx, r.typeID, r.digest, r.pw); err != nil {
			_ = copyStmt.Close()
			return fmt.Errorf("copy digest: %w", err)
		}
	}
	if err := copyStmt.Close(); err != nil {
		return fmt.Errorf("finalize copy: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO cracked_digests (hash_type_id, digest, password)
		SELECT hash_type_id, digest, password FROM tmp_cd_stage
		ON CONFLICT (hash_type_id, digest) DO NOTHING
	`); err != nil {
		return fmt.Errorf("stage upsert: %w", err)
	}

	newPos := string(passwords[len(passwords)-1])
	if _, err := tx.ExecContext(ctx, `
		UPDATE precheck_state SET last_position = $2, updated_at = now() WHERE name = $1
	`, stateName, newPos); err != nil {
		return fmt.Errorf("advance cursor: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	*pos = newPos
	return nil
}

// GrowRecentCorpus ingests passwords cracked within the lookback window into
// the digest lookup (idempotent). Called from the reconciler tick so corpus
// growth is covered without a dedicated crack-path hook. Errors are logged,
// never propagated.
func (s *Service) GrowRecentCorpus(ctx context.Context, lookback time.Duration, limit int) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT password
		FROM hashes
		WHERE is_cracked = TRUE AND password IS NOT NULL AND password <> ''
		  AND cracked_at > $1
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

// GrowCorpus incremental refresh: computes digests for corpus passwords not
// yet represented for each type. Called after crack batches ingest (cheaper
// than full re-population; idempotent by the ON CONFLICT upsert). Never
// blocks the caller: failures are logged.
func (s *Service) GrowCorpus(ctx context.Context, passwords []string) {
	if len(passwords) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	registered := Precheckable()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		debug.Warning("[Precheck] grow-corpus begin: %v", err)
		return
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO cracked_digests (hash_type_id, digest, password)
		VALUES ($1, $2, $3)
		ON CONFLICT (hash_type_id, digest) DO NOTHING
	`)
	if err != nil {
		debug.Warning("[Precheck] grow-corpus prepare: %v", err)
		return
	}
	count := 0
	for _, pw := range passwords {
		if pw == "" {
			continue
		}
		for _, spec := range registered {
			d := spec.Compute([]byte(pw))
			if d == "" {
				continue
			}
			if _, err := stmt.ExecContext(ctx, spec.ID, d, pw); err != nil {
				debug.Warning("[Precheck] grow-corpus upsert: %v", err)
				return
			}
			count++
		}
	}
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		debug.Warning("[Precheck] grow-corpus commit: %v", err)
		return
	}
	if count > 0 {
		debug.Debug("[Precheck] grew corpus by %d digest rows", count)
	}
}

// ReconcileLists inherits cross-type precheck matches across ALL hashlists of
// precheckable types: any uncracked stored original_hash whose (type, digest)
// appears in cracked_digests gains the corpus password, and affected
// hashlists' cracked counts are repaired by the same delta. Readiness-gated:
// callers wait on Ready() first. Runs on a timer after startup (wired in
// main.go), and is chunk-safe because the UPDATE is set-based; bounded
// deadlock retries keep it polite under ingest load.
func (s *Service) ReconcileLists(ctx context.Context) (inherited int64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for attempt := 0; attempt < 3; attempt++ {
		inherited, err = s.reconcileOnce(ctx)
		if err == nil {
			return inherited, nil
		}
		if !isTransient(err) {
			return 0, err
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(time.Duration(200*(attempt+1)) * time.Millisecond):
		}
	}
	return 0, err
}

func (s *Service) reconcileOnce(ctx context.Context) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	// One set-based inheritance: any uncracked hash row of a PRECHECKABLE type
	// whose stored original_hash equals a corpus digest for the same type
	// adopts the corpus password. Affected hashlists' cracked counts are
	// bumped by the same delta inside the same transaction.
	var inherited, listsBumped int64
	err = tx.QueryRowContext(ctx, `
		WITH precheckable AS (
			SELECT id FROM hash_types ht
			WHERE ht.is_enabled = TRUE AND ht.slow = FALSE AND ht.is_salted = FALSE
		),
		matched AS (
			UPDATE hashes h
			SET is_cracked = TRUE,
			    password  = cd.password,
			    last_updated = NOW(),
			    cracked_at = COALESCE(h.cracked_at, NOW())
			FROM cracked_digests cd
			JOIN precheckable p ON p.id = cd.hash_type_id
			WHERE cd.digest = h.original_hash
			  AND cd.hash_type_id = h.hash_type_id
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
		)
		SELECT COALESCE((SELECT COUNT(*) FROM matched), 0),
		       COALESCE((SELECT COUNT(*) FROM bumped), 0)
	`).Scan(&inherited, &listsBumped)
	if err != nil {
		return 0, fmt.Errorf("precheck reconcile update: %w", err)
	}
	if listsBumped > 0 {
		debug.Info("[Precheck] reconciler inherited %d cracks across %d hashlists", inherited, listsBumped)
	}
	return inherited, tx.Commit()
}
