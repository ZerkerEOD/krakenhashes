package repository

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
)

// These are manual, opt-in benchmarks run against the DEV-LOCAL 24M database (not
// a fresh test DB). They are gated on BENCH_DSN so a normal `go test` skips them.
//
//   BENCH_DSN='postgres://krakenhashes:krakenhashes@localhost:5432/krakenhashes?sslmode=disable' \
//     go test ./internal/repository/ -run 'TestBenchIngestPrefetch' -count=1 -v -timeout 30m
//   BENCH_DSN='...' BENCH_HASHLIST_ID=203 \
//     go test ./internal/repository/ -run 'TestBenchDelete' -count=1 -v -timeout 60m

func benchDB(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv("BENCH_DSN")
	if dsn == "" {
		t.Skip("BENCH_DSN not set; skipping largelist benchmark")
	}
	sqlDB, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	sqlDB.SetMaxOpenConns(8)
	if err := sqlDB.Ping(); err != nil {
		t.Fatalf("ping: %v", err)
	}
	return &db.DB{DB: sqlDB}
}

// TestBenchIngestPrefetch measures P2's headline change: the OLD per-crack N+1
// (GetHashlistIDsForHash on every crack) vs the NEW single batch prefetch
// (GetHashlistMemberships) at the current table scale. This is the exact work the
// crack-ingest loop does per batch; everything else in ingest is identical
// between master and branch, so this ratio IS the ingest speed-up at scale.
func TestBenchIngestPrefetch(t *testing.T) {
	database := benchDB(t)
	defer database.Close()
	ctx := context.Background()
	hr := NewHashRepository(database)

	n := 50000
	if v := os.Getenv("BENCH_N"); v != "" {
		fmt.Sscan(v, &n)
	}

	ids := make([]uuid.UUID, 0, n)
	rows, err := database.QueryContext(ctx, `SELECT id FROM hashes LIMIT $1`, n)
	if err != nil {
		t.Fatalf("select ids: %v", err)
	}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatalf("scan: %v", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) == 0 {
		t.Skip("no hashes in table")
	}

	// OLD: one GetHashlistIDsForHash per hash (the N+1 the ingest loop used to do).
	startOld := time.Now()
	for _, id := range ids {
		if _, err := hr.GetHashlistIDsForHash(ctx, id); err != nil {
			t.Fatalf("GetHashlistIDsForHash: %v", err)
		}
	}
	oldDur := time.Since(startOld)

	// NEW: a single batched prefetch for the whole set.
	startNew := time.Now()
	if _, err := hr.GetHashlistMemberships(ctx, ids); err != nil {
		t.Fatalf("GetHashlistMemberships: %v", err)
	}
	newDur := time.Since(startNew)

	t.Logf("INGEST PREFETCH @ %d hashes: OLD per-row=%v (%.0f/s) | NEW batch=%v (%.0f/s) | speedup=%.1fx",
		len(ids), oldDur.Round(time.Millisecond), float64(len(ids))/oldDur.Seconds(),
		newDur.Round(time.Millisecond), float64(len(ids))/newDur.Seconds(),
		oldDur.Seconds()/newDur.Seconds())
}

// TestBenchUploadBulkImport measures hashlist UPLOAD throughput: adding a NEW
// large hashlist via the real BulkImportHashes (COPY -> dedup -> insert new ->
// junction + ref_count bump), in the processor's 100k batches, against the live
// 24M table. This is the exact path that runs when an operator uploads a new
// hashlist. The only master->branch change here is step 6's ref_count UPDATE, so
// this is the branch ("after") rate; the master ("before") rate is this minus
// that one statement's cost (measured separately).
func TestBenchUploadBulkImport(t *testing.T) {
	database := benchDB(t)
	defer database.Close()
	ctx := context.Background()
	hr := NewHashRepository(database)

	n := 500000
	if v := os.Getenv("BENCH_N"); v != "" {
		fmt.Sscan(v, &n)
	}
	const batch = 100000 // mirrors the processor's default bulkBatchSize

	suffix := uuid.NewString()[:8]
	var userID uuid.UUID
	if err := database.QueryRowContext(ctx,
		`SELECT id FROM users LIMIT 1`).Scan(&userID); err != nil {
		t.Fatalf("need a user: %v", err)
	}
	var hlID int64
	if err := database.QueryRowContext(ctx, `
		INSERT INTO hashlists (name, user_id, hash_type_id, status)
		VALUES ('uplbench-'||$2, $1, 0, 'ready') RETURNING id
	`, userID, suffix).Scan(&hlID); err != nil {
		t.Fatalf("create hashlist: %v", err)
	}

	// Build N brand-new unique hashes (nothing in the DB dedups against them).
	mk := func(off, count int) []*models.Hash {
		out := make([]*models.Hash, count)
		for i := 0; i < count; i++ {
			v := fmt.Sprintf("uplbench-%s-%d", suffix, off+i)
			h := &models.Hash{HashValue: v, OriginalHash: v, HashTypeID: 0, IsCracked: false}
			out[i] = h
		}
		return out
	}

	start := time.Now()
	var newTotal int64
	for off := 0; off < n; off += batch {
		c := batch
		if off+c > n {
			c = n - off
		}
		res, err := hr.BulkImportHashes(ctx, mk(off, c), hlID)
		if err != nil {
			t.Fatalf("BulkImportHashes: %v", err)
		}
		newTotal += res.NewHashes
	}
	dur := time.Since(start)

	t.Logf("UPLOAD (NEW branch): added %d new hashes (%d batches of %d) in %v -> %.0f hashes/s",
		newTotal, (n+batch-1)/batch, batch, dur.Round(time.Millisecond), float64(n)/dur.Seconds())

	// Cleanup: delete the seeded hashes (exclusive to this hashlist) then the hashlist.
	_, _ = database.ExecContext(ctx, `DELETE FROM hashes WHERE id IN (SELECT hash_id FROM hashlist_hashes WHERE hashlist_id=$1)`, hlID)
	_, _ = database.ExecContext(ctx, `DELETE FROM hashlists WHERE id=$1`, hlID)
	if newTotal != int64(n) {
		t.Errorf("expected %d new hashes, got %d", n, newTotal)
	}
}

// TestBenchDelete times DeleteWithProgressStreaming (the production streaming
// delete) on a real hashlist and verifies the ref_count invariant afterward.
func TestBenchDelete(t *testing.T) {
	database := benchDB(t)
	defer database.Close()
	ctx := context.Background()
	hlr := NewHashListRepository(database)

	idStr := os.Getenv("BENCH_HASHLIST_ID")
	if idStr == "" {
		t.Skip("BENCH_HASHLIST_ID not set")
	}
	var hlID int64
	fmt.Sscan(idStr, &hlID)

	var total int64
	if err := database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM hashlist_hashes WHERE hashlist_id=$1`, hlID).Scan(&total); err != nil {
		t.Fatalf("count: %v", err)
	}
	if total == 0 {
		t.Fatalf("hashlist %d has no junction rows (gone already?)", hlID)
	}
	t.Logf("deleting hashlist %d: %d junction rows", hlID, total)

	var lastDeleted, lastShared int64
	cb := func(status, phase string, checked, tot, deleted, refsCleared, refsTotal int64) {
		lastDeleted = deleted
		lastShared = refsTotal // sharedPreserved is passed as the 7th arg by the new code
	}

	start := time.Now()
	if err := hlr.DeleteWithProgressStreaming(ctx, hlID, cb); err != nil {
		t.Fatalf("DeleteWithProgressStreaming: %v", err)
	}
	dur := time.Since(start)

	t.Logf("DELETE hashlist %d: %d junction rows, %d hashes deleted, %d shared preserved | wall=%v | rate=%.0f/s",
		hlID, total, lastDeleted, lastShared, dur.Round(time.Millisecond), float64(total)/dur.Seconds())

	// Invariant: the hashlist row is gone, and no orphan (ref_count=0) hash leaked.
	var stillThere int64
	database.QueryRowContext(ctx, `SELECT COUNT(*) FROM hashlists WHERE id=$1`, hlID).Scan(&stillThere)
	var orphans int64
	database.QueryRowContext(ctx, `SELECT COUNT(*) FROM hashes WHERE ref_count=0`).Scan(&orphans)
	t.Logf("post-delete: hashlist_row_present=%d (want 0), global orphan hashes=%d (want 0)", stillThere, orphans)
	if stillThere != 0 {
		t.Errorf("hashlist row %d still present after delete", hlID)
	}
	if orphans != 0 {
		t.Errorf("orphan hashes leaked: %d", orphans)
	}
}
