package database

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// backfillStateName is the schema_backfill_state row key for the ref_count backfill.
const backfillStateName = "ref_count"

// DefaultBackfillBatchSize is the number of hashes processed per transaction
// during the ref_count backfill. Overridable via KH_REF_COUNT_BACKFILL_BATCH.
const DefaultBackfillBatchSize = 50000

// backfillStatusMu guards the in-process backfill snapshot exposed on /api/health.
var (
	backfillStatusMu sync.Mutex
	backfillStatus   BackfillStatus
)

// BackfillStatus is a point-in-time snapshot of ref_count backfill progress.
// The HTTP listeners bind after the startup backfill gate, so during the gate
// itself this snapshot is observable only via server logs; it remains populated
// for post-startup introspection (health endpoint) and future gating use.
type BackfillStatus struct {
	Running    bool   `json:"running"`
	Completed  bool   `json:"completed"`
	Processed  int64  `json:"processed"`
	BatchSize  int    `json:"batch_size"`
	LastID     string `json:"last_id,omitempty"`
	Error      string `json:"error,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
}

func setBackfillStatus(s BackfillStatus) {
	backfillStatusMu.Lock()
	backfillStatus = s
	backfillStatusMu.Unlock()
}

// GetBackfillStatus returns the current backfill snapshot.
func GetBackfillStatus() BackfillStatus {
	backfillStatusMu.Lock()
	defer backfillStatusMu.Unlock()
	return backfillStatus
}

// backfillBatchSize reads KH_REF_COUNT_BACKFILL_BATCH (default 50000), clamped
// to a sane minimum so a bad value cannot thrash the database with tiny txs.
func backfillBatchSize() int {
	raw := os.Getenv("KH_REF_COUNT_BACKFILL_BATCH")
	if raw == "" {
		return DefaultBackfillBatchSize
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		debug.Warning("[RefCountBackfill] Invalid KH_REF_COUNT_BACKFILL_BATCH %q, using default %d", raw, DefaultBackfillBatchSize)
		return DefaultBackfillBatchSize
	}
	if n < 1000 {
		debug.Warning("[RefCountBackfill] KH_REF_COUNT_BACKFILL_BATCH %d below minimum, clamping to 1000", n)
		n = 1000
	}
	return n
}

// isTransientBackfillError reports whether a backfill error is worth retrying
// (connection blips, deadlocks). Non-transient errors abort the backfill and
// fail startup, matching the migration error posture.
func isTransientBackfillError(err error) bool {
	if err == nil {
		return false
	}
	if pqErr, ok := err.(*pq.Error); ok {
		switch pqErr.Code {
		case "40P01": // deadlock_detected
			return true
		case "53300": // too_many_connections
			return true
		case "57P01": // admin_shutdown
			return true
		case "57P03": // cannot_connect_now
			return true
		}
	}
	return false
}

// runChunkTx executes fn inside a transaction with bounded retries on transient
// errors. Committed chunks are never undone by a later failure: retries happen
// per-chunk, so progress survives crashes and rollbacks alike.
func runChunkTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error {
	const maxAttempts = 4
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			lastErr = err
		} else {
			err = fn(tx)
			if err == nil {
				err = tx.Commit()
			}
			if err != nil {
				_ = tx.Rollback()
				lastErr = err
			} else {
				return nil
			}
		}
		if !isTransientBackfillError(lastErr) {
			return lastErr
		}
		// Exponential backoff with jitter, bounded by attempt count.
		sleep := time.Duration(100*(1<<uint(attempt-1))) * time.Millisecond
		sleep += time.Duration(rand.Int63n(int64(sleep/2 + 1)))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(sleep):
		}
	}
	return lastErr
}

/*
RunRefCountBackfill populates hashes.ref_count from hashlist_hashes in
keyset-chunked batches, resuming from schema_backfill_state. It must run after
migrations and before the HTTP listeners start (the app is gated meanwhile).

Resume/idempotence contract:
  - If schema_backfill_state says completed, return immediately.
  - Otherwise resume from last_id; every chunk recomputes BOTH arms:
    1. ref_count = junction count for ids in range that HAVE junction rows
    2. ref_count = 0 for ids in range that have NO junction rows
    (arm 2 heals rows touched by a partially-run earlier pass and keeps
    re-runs exact).
  - The cursor advances in the same transaction as the data update, so a
    crash can never leave a chunk committed without the cursor advanced.

Final invariant: for every hashes row, ref_count == number of hashlist_hashes
rows pointing at it.
*/
func RunRefCountBackfill(db *sql.DB) error {
	return RunRefCountBackfillContext(context.Background(), db)
}

// RunRefCountBackfillContext is RunRefCountBackfill with a caller-supplied
// context (allows shutdown hooks to interrupt cleanly).
func RunRefCountBackfillContext(ctx context.Context, db *sql.DB) error {
	batchSize := backfillBatchSize()
	started := time.Now()

	setBackfillStatus(BackfillStatus{
		Running:   true,
		BatchSize: batchSize,
		StartedAt: started.UTC().Format(time.RFC3339),
	})
	failStatus := func(err error) BackfillStatus {
		return BackfillStatus{
			BatchSize: batchSize,
			StartedAt: started.UTC().Format(time.RFC3339),
			Error:     err.Error(),
		}
	}
	defer func() {
		s := GetBackfillStatus()
		s.Running = false
		if s.FinishedAt == "" {
			s.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		}
		setBackfillStatus(s)
	}()

	// 1. Load resume state.
	var lastID *uuid.UUID
	var completed bool
	err := db.QueryRowContext(ctx,
		`SELECT last_id, completed FROM schema_backfill_state WHERE name = $1`,
		backfillStateName,
	).Scan(&lastID, &completed)
	switch {
	case err == nil:
		// Resume state loaded.
	case err == sql.ErrNoRows:
		// First run: seed the state row.
		if _, ierr := db.ExecContext(ctx,
			`INSERT INTO schema_backfill_state (name, last_id, completed) VALUES ($1, NULL, false)
			 ON CONFLICT (name) DO NOTHING`, backfillStateName); ierr != nil {
			setBackfillStatus(failStatus(ierr))
			return fmt.Errorf("ref_count backfill: failed to seed state row: %w", ierr)
		}
	default:
		setBackfillStatus(failStatus(err))
		return fmt.Errorf("ref_count backfill: failed to read state: %w", err)
	}

	if completed {
		debug.Info("[RefCountBackfill] Already completed; skipping")
		s := GetBackfillStatus()
		s.Completed = true
		setBackfillStatus(s)
		return nil
	}

	cursor := uuid.Nil
	if lastID != nil {
		cursor = *lastID
		debug.Info("[RefCountBackfill] Resuming from last_id=%s (batch=%d)", cursor, batchSize)
	} else {
		debug.Info("[RefCountBackfill] Starting fresh (batch=%d)", batchSize)
	}

	var totalProcessed int64
	chunkNo := 0

	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		chunkNo++

		// Upper bound of this chunk: keyset walk over the uuid PK.
		var bound *uuid.UUID
		err := db.QueryRowContext(ctx, `
			SELECT id FROM hashes WHERE id > $1 ORDER BY id LIMIT 1 OFFSET $2
		`, cursor, batchSize-1).Scan(&bound)
		if err != nil && err != sql.ErrNoRows {
			setBackfillStatus(failStatus(fmt.Errorf("chunk %d bound query: %w", chunkNo, err)))
			return fmt.Errorf("ref_count backfill: chunk %d bound query failed: %w", chunkNo, err)
		}

		if bound == nil {
			// Fewer than batchSize rows remain above the cursor (0 .. batchSize-1):
			// there is no batchSize-th row to bound a final full chunk. Process
			// this final OPEN-ENDED tail (h.id > cursor, no upper bound) with the
			// SAME two arms, then mark completed ATOMICALLY in the same tx. Without
			// this, the last (total mod batchSize) hashes would keep ref_count = 0
			// (the column default) and never be reconciled -- breaking the invariant
			// and leaving false orphan-delete candidates. Also covers the whole-table
			// case (first iteration on a table smaller than batchSize) and the exact-
			// multiple case (tail is empty, arms no-op).
			err = runChunkTx(ctx, db, func(tx *sql.Tx) error {
				// Arm 1: tail ids that have junction rows.
				if _, err := tx.ExecContext(ctx, `
					UPDATE hashes h
					SET ref_count = c.cnt
					FROM (
						SELECT hh.hash_id, COUNT(*) AS cnt
						FROM hashlist_hashes hh
						WHERE hh.hash_id > $1
						GROUP BY hh.hash_id
					) c
					WHERE h.id = c.hash_id
				`, cursor); err != nil {
					return fmt.Errorf("ref_count tail recount failed: %w", err)
				}

				// Arm 2: tail ids with NO junction rows reset to 0.
				if _, err := tx.ExecContext(ctx, `
					UPDATE hashes h
					SET ref_count = 0
					WHERE h.id > $1
					  AND h.ref_count <> 0
					  AND NOT EXISTS (
						SELECT 1 FROM hashlist_hashes hh WHERE hh.hash_id = h.id
					  )
				`, cursor); err != nil {
					return fmt.Errorf("ref_count tail zero-reset failed: %w", err)
				}

				// Mark completed in the SAME transaction as the tail data update,
				// so a crash can never leave completed=true with the tail unprocessed.
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO schema_backfill_state (name, last_id, completed, updated_at)
					VALUES ($1, $2, true, now())
					ON CONFLICT (name) DO UPDATE SET last_id = $2, completed = true, updated_at = now()
				`, backfillStateName, cursor); err != nil {
					return fmt.Errorf("failed to mark backfill completed: %w", err)
				}
				return nil
			})
			if err != nil {
				wrapped := fmt.Errorf("ref_count backfill: final tail chunk failed: %w", err)
				setBackfillStatus(failStatus(wrapped))
				return wrapped
			}
			debug.Info("[RefCountBackfill] Completed: ~%d hashes across %d chunks (+tail) in %s",
				totalProcessed, chunkNo, time.Since(started).Round(time.Millisecond))
			s := GetBackfillStatus()
			s.Completed = true
			s.Processed = totalProcessed
			s.LastID = cursor.String()
			setBackfillStatus(s)
			return nil
		}

		upper := *bound

		// Process the chunk (cursor, upper] in one transaction: recompute
		// ref_count for every hash in range from the junction table (both
		// the "has junction rows" and the "zero junction rows" arms), then
		// advance the resume cursor atomically with the data change.
		err = runChunkTx(ctx, db, func(tx *sql.Tx) error {
			// Arm 1: ids in range that have junction rows.
			if _, err := tx.ExecContext(ctx, `
				UPDATE hashes h
				SET ref_count = c.cnt
				FROM (
					SELECT hh.hash_id, COUNT(*) AS cnt
					FROM hashlist_hashes hh
					WHERE hh.hash_id > $1 AND hh.hash_id <= $2
					GROUP BY hh.hash_id
				) c
				WHERE h.id = c.hash_id
			`, cursor, upper); err != nil {
				return fmt.Errorf("ref_count recount failed: %w", err)
			}

			// Arm 2: ids in range with NO junction rows reset to 0
			// (heals partial earlier passes; no-op on fresh runs).
			if _, err := tx.ExecContext(ctx, `
				UPDATE hashes h
				SET ref_count = 0
				WHERE h.id > $1 AND h.id <= $2
				  AND h.ref_count <> 0
				  AND NOT EXISTS (
					SELECT 1 FROM hashlist_hashes hh WHERE hh.hash_id = h.id
				  )
			`, cursor, upper); err != nil {
				return fmt.Errorf("ref_count zero-reset failed: %w", err)
			}

			// Advance cursor in the SAME transaction.
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO schema_backfill_state (name, last_id, completed, updated_at)
				VALUES ($1, $2, false, now())
				ON CONFLICT (name) DO UPDATE SET last_id = $2, completed = false, updated_at = now()
			`, backfillStateName, upper); err != nil {
				return fmt.Errorf("cursor advance failed: %w", err)
			}
			return nil
		})
		if err != nil {
			setBackfillStatus(failStatus(fmt.Errorf("chunk %d: %w", chunkNo, err)))
			return fmt.Errorf("ref_count backfill: chunk %d failed: %w", chunkNo, err)
		}

		totalProcessed += int64(batchSize)
		cursor = upper

		if chunkNo == 1 || chunkNo%20 == 0 {
			debug.Info("[RefCountBackfill] Progress: cursor=%s chunks=%d (elapsed %s)",
				cursor, chunkNo, time.Since(started).Round(time.Millisecond))
		}
		setBackfillStatus(BackfillStatus{
			Running:   true,
			BatchSize: batchSize,
			Processed: totalProcessed,
			LastID:    cursor.String(),
			StartedAt: started.UTC().Format(time.RFC3339),
		})
	}
}
