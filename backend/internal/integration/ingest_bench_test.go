package integration

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
)

// TestBenchIngestEndToEnd drives the REAL processCrackedHashes pipeline (bulk
// lookup -> batch membership/linked prefetch -> batched set-based crack write)
// against the dev-local DB and reports end-to-end cracks/sec for the NEW (branch)
// code. It is gated on BENCH_DSN so a normal `go test` skips it.
//
//	BENCH_DSN='postgres://krakenhashes:krakenhashes@localhost:5432/krakenhashes?sslmode=disable' \
//	  BENCH_N=200000 go test ./internal/integration/ -run TestBenchIngestEndToEnd -count=1 -v -timeout 20m
//
// master's processCrackedHashes calls GetHashlistIDsForHash per crack (and
// GetLinkedHash per NTLM crack), so its end-to-end rate is hard-capped by that
// per-crack N+1 (measured separately at ~1,535 cracks/s); everything else in the
// pipeline is identical between master and branch.
func TestBenchIngestEndToEnd(t *testing.T) {
	dsn := os.Getenv("BENCH_DSN")
	if dsn == "" {
		t.Skip("BENCH_DSN not set; skipping end-to-end ingest benchmark")
	}
	n := 200000
	if v := os.Getenv("BENCH_N"); v != "" {
		fmt.Sscan(v, &n)
	}

	sqlDB, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(8)
	if err := sqlDB.Ping(); err != nil {
		t.Fatalf("ping: %v", err)
	}
	database := &db.DB{DB: sqlDB}
	s, _ := retransmitHarness(database)
	// The ingest path updates per-hashlist cracked counters after the write, so
	// wire the hashlist repo (potfile/notification deps stay nil and are guarded).
	s.hashlistRepo = repository.NewHashListRepository(database)
	ctx := context.Background()

	suffix := uuid.NewString()[:8]

	// Dedicated user + hashlist so this is repeatable and isolated.
	user := testutil.CreateTestUser(t, database, "ingbench-"+suffix,
		"ingbench-"+suffix+"@test.local", testutil.DefaultTestPassword, "user")
	userID := user.ID
	var hlID int64
	if err := database.QueryRowContext(ctx, `
		INSERT INTO hashlists (name, user_id, hash_type_id, status)
		VALUES ('ingbench-'||$2, $1, 0, $3) RETURNING id
	`, userID, suffix, models.HashListStatusReady).Scan(&hlID); err != nil {
		t.Fatalf("create hashlist: %v", err)
	}
	jobID := uuid.New()
	if _, err := database.ExecContext(ctx, `
		INSERT INTO job_executions (id, name, hashlist_id, attack_mode, priority, status, engine, hash_type, mask)
		VALUES ($1, 'ingbench-job', $2, 0, 0, 'running', 'hashcat', 0, '')
	`, jobID, hlID); err != nil {
		t.Fatalf("create job_execution: %v", err)
	}
	taskID := uuid.New()
	if _, err := database.ExecContext(ctx, `
		INSERT INTO job_tasks (id, job_execution_id, agent_id, status, detailed_status,
		    keyspace_start, keyspace_end, range_start, range_end, restore_point, chunk_duration)
		VALUES ($1, $2, NULL, 'processing', 'processing', 0, 100, 0, 100, 50, 60)
	`, taskID, jobID); err != nil {
		t.Fatalf("create job_task: %v", err)
	}

	// Insert N fresh uncracked hashes (hash_value = md5(g||suffix), matching the
	// Go-side crack values below) and link them to the hashlist, in one statement.
	t.Logf("seeding %d uncracked hashes for hashlist %d ...", n, hlID)
	if _, err := database.ExecContext(ctx, `
		WITH ins AS (
			INSERT INTO hashes (hash_value, original_hash, hash_type_id, is_cracked, ref_count)
			SELECT md5(g::text || $1), md5(g::text || $1), 0, FALSE, 1
			FROM generate_series(1, $2) g
			RETURNING id
		)
		INSERT INTO hashlist_hashes (hashlist_id, hash_id) SELECT $3, id FROM ins
	`, suffix, n, hlID); err != nil {
		t.Fatalf("seed hashes: %v", err)
	}

	// Build the crack batch in Go with the SAME md5(g||suffix) values.
	cracks := make([]models.CrackedHash, n)
	for i := 0; i < n; i++ {
		sum := md5.Sum([]byte(fmt.Sprintf("%d%s", i+1, suffix)))
		cracks[i] = models.CrackedHash{Hash: hex.EncodeToString(sum[:]), Plain: "p"}
	}

	// Measure the real pipeline end-to-end.
	start := time.Now()
	stored, err := s.processCrackedHashes(ctx, taskID, cracks)
	dur := time.Since(start)
	if err != nil {
		t.Fatalf("processCrackedHashes: %v", err)
	}

	t.Logf("INGEST END-TO-END (NEW): %d cracks stored=%d in %v -> %.0f cracks/s",
		n, stored, dur.Round(time.Millisecond), float64(n)/dur.Seconds())
	t.Logf("  (master/OLD is capped by the per-crack prefetch N+1 at ~1,535 cracks/s)")

	// Cleanup (best-effort; throwaway benchmark DB): delete the seeded hashes
	// (exclusive to this hashlist; CASCADE removes their junction), then the
	// hashlist, job and user.
	_, _ = database.ExecContext(ctx, `DELETE FROM hashes WHERE id IN (SELECT hash_id FROM hashlist_hashes WHERE hashlist_id=$1)`, hlID)
	_, _ = database.ExecContext(ctx, `DELETE FROM hashlists WHERE id=$1`, hlID)
	_, _ = database.ExecContext(ctx, `DELETE FROM users WHERE id=$1`, userID)
	if stored == 0 {
		t.Errorf("expected cracks to be stored, got 0 (hash seeding/lookup mismatch?)")
	}
}
