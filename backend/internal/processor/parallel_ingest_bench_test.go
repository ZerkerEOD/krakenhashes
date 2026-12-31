package processor

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
)

// TestBenchParallelIngest measures parallel hashlist-upload throughput by driving the
// real dispatcher + BulkImportHashes against the dev-local 24M DB. Gated on BENCH_DSN.
//
//	BENCH_DSN='postgres://krakenhashes:krakenhashes@localhost:5432/krakenhashes?sslmode=disable' \
//	  BENCH_N=500000 BENCH_WORKERS=4 go test ./internal/processor/ -run TestBenchParallelIngest -count=1 -v -timeout 20m
//
// Run with BENCH_WORKERS=1 and =4 to compare sequential vs parallel.
func TestBenchParallelIngest(t *testing.T) {
	dsn := os.Getenv("BENCH_DSN")
	if dsn == "" {
		t.Skip("BENCH_DSN not set; skipping parallel ingest benchmark")
	}
	n := 500000
	if v := os.Getenv("BENCH_N"); v != "" {
		fmt.Sscan(v, &n)
	}
	workers := 4
	if v := os.Getenv("BENCH_WORKERS"); v != "" {
		fmt.Sscan(v, &workers)
	}

	sqlDB, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(workers + 2)
	if err := sqlDB.Ping(); err != nil {
		t.Fatalf("ping: %v", err)
	}
	database := &db.DB{DB: sqlDB}
	hr := repository.NewHashRepository(database)
	ctx := context.Background()

	suffix := uuid.NewString()[:8]
	var userID uuid.UUID
	if err := database.QueryRowContext(ctx, `SELECT id FROM users LIMIT 1`).Scan(&userID); err != nil {
		t.Fatalf("need a user: %v", err)
	}
	var hlID int64
	if err := database.QueryRowContext(ctx, `
		INSERT INTO hashlists (name, user_id, hash_type_id, status)
		VALUES ('pbench-'||$2, $1, 0, 'ready') RETURNING id
	`, userID, suffix).Scan(&hlID); err != nil {
		t.Fatalf("create hashlist: %v", err)
	}

	d, dctx := newHashBatchDispatcher(ctx, hr, hlID, workers, 100000)
	start := time.Now()
	for i := 0; i < n; i++ {
		v := fmt.Sprintf("pbench-%s-%d", suffix, i)
		if err := d.add(dctx, &models.Hash{HashValue: v, OriginalHash: v, HashTypeID: 0}); err != nil {
			t.Fatalf("add at %d: %v", i, err)
		}
	}
	_, ferr := d.finish()
	dur := time.Since(start)
	if ferr != nil {
		t.Fatalf("finish: %v", ferr)
	}

	t.Logf("PARALLEL UPLOAD: %d new hashes, %d worker(s), in %v -> %.0f hashes/s",
		n, workers, dur.Round(time.Millisecond), float64(n)/dur.Seconds())

	// Verify the invariant on a sample and the member count, then clean up.
	var members, drift int
	_ = database.QueryRowContext(ctx, `SELECT count(*) FROM hashlist_hashes WHERE hashlist_id=$1`, hlID).Scan(&members)
	_ = database.QueryRowContext(ctx, `
		SELECT count(*) FROM hashes h WHERE h.id IN (SELECT hash_id FROM hashlist_hashes WHERE hashlist_id=$1)
		  AND h.ref_count <> (SELECT count(*) FROM hashlist_hashes hh WHERE hh.hash_id = h.id)`, hlID).Scan(&drift)
	t.Logf("  members=%d (want %d), ref_count drift=%d (want 0)", members, n, drift)

	_, _ = database.ExecContext(ctx, `DELETE FROM hashes WHERE id IN (SELECT hash_id FROM hashlist_hashes WHERE hashlist_id=$1)`, hlID)
	_, _ = database.ExecContext(ctx, `DELETE FROM hashlists WHERE id=$1`, hlID)

	if members != n || drift != 0 {
		t.Errorf("post-import check failed: members=%d want %d, drift=%d want 0", members, n, drift)
	}
}
