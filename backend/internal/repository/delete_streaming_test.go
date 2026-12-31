package repository

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// TestDeleteWithProgressStreaming_SharedPreservedExclusiveDeleted is the
// correctness guard for the single-pass delete rewrite. Deleting hashlist A must:
//   - delete every hash EXCLUSIVE to A (ref_count went to 0),
//   - PRESERVE a hash SHARED with hashlist B (ref_count decremented, not deleted,
//     still a member of B),
//   - leave zero orphan hashes and keep ref_count == junction-count exact.
func TestDeleteWithProgressStreaming_SharedPreservedExclusiveDeleted(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	hlr := NewHashListRepository(database)

	suffix := uuid.NewString()[:8]
	user := testutil.CreateTestUser(t, database, "del-"+suffix,
		"del-"+suffix+"@test.local", testutil.DefaultTestPassword, "user")

	mkHashlist := func(name string) int64 {
		var id int64
		require.NoError(t, database.QueryRowContext(ctx, `
			INSERT INTO hashlists (name, user_id, hash_type_id, status)
			VALUES ($1, $2, 0, $3) RETURNING id
		`, name+"-"+suffix, user.ID, models.HashListStatusReady).Scan(&id))
		return id
	}
	hlA := mkHashlist("A-delete")
	hlB := mkHashlist("B-keep")

	mkHash := func(val string, refCount int) uuid.UUID {
		var id uuid.UUID
		require.NoError(t, database.QueryRowContext(ctx, `
			INSERT INTO hashes (hash_value, original_hash, hash_type_id, is_cracked, ref_count)
			VALUES ($1, $1, 0, FALSE, $2) RETURNING id
		`, val+"-"+suffix, refCount).Scan(&id))
		return id
	}
	link := func(hlID int64, hashID uuid.UUID) {
		_, err := database.ExecContext(ctx, `
			INSERT INTO hashlist_hashes (hashlist_id, hash_id) VALUES ($1, $2)
		`, hlID, hashID)
		require.NoError(t, err)
	}

	// Three hashes exclusive to A (ref_count=1), one shared across A and B (ref_count=2).
	excl := []uuid.UUID{mkHash("ex1", 1), mkHash("ex2", 1), mkHash("ex3", 1)}
	for _, h := range excl {
		link(hlA, h)
	}
	shared := mkHash("shared", 2)
	link(hlA, shared)
	link(hlB, shared)

	// Delete A.
	require.NoError(t, hlr.DeleteWithProgressStreaming(ctx, hlA, func(_, _ string, _, _, _, _, _ int64) {}))

	// Hashlist A is gone.
	var aCount int
	require.NoError(t, database.QueryRowContext(ctx, `SELECT COUNT(*) FROM hashlists WHERE id=$1`, hlA).Scan(&aCount))
	require.Equal(t, 0, aCount, "hashlist A should be deleted")

	// Exclusive hashes are gone.
	exclStrs := make([]string, len(excl))
	for i, h := range excl {
		exclStrs[i] = h.String()
	}
	var exclLeft int
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM hashes WHERE id = ANY($1)`, pq.Array(exclStrs)).Scan(&exclLeft))
	require.Equal(t, 0, exclLeft, "exclusive hashes should be deleted")

	// Shared hash is PRESERVED, ref_count decremented to 1, still a member of B.
	var sharedRef int
	require.NoError(t, database.QueryRowContext(ctx, `SELECT ref_count FROM hashes WHERE id=$1`, shared).Scan(&sharedRef))
	require.Equal(t, 1, sharedRef, "shared hash ref_count should drop 2->1")
	var sharedInB int
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM hashlist_hashes WHERE hashlist_id=$1 AND hash_id=$2`, hlB, shared).Scan(&sharedInB))
	require.Equal(t, 1, sharedInB, "shared hash should still be a member of hashlist B")

	// No junction rows remain for A; no orphan hashes anywhere.
	var aJunction, orphans, drift int
	require.NoError(t, database.QueryRowContext(ctx, `SELECT COUNT(*) FROM hashlist_hashes WHERE hashlist_id=$1`, hlA).Scan(&aJunction))
	require.Equal(t, 0, aJunction)
	require.NoError(t, database.QueryRowContext(ctx, `SELECT COUNT(*) FROM hashes WHERE ref_count=0`).Scan(&orphans))
	require.Equal(t, 0, orphans, "no orphan hashes should remain")
	require.NoError(t, database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM hashes h
		WHERE h.ref_count <> (SELECT COUNT(*) FROM hashlist_hashes hh WHERE hh.hash_id = h.id)
	`).Scan(&drift))
	require.Equal(t, 0, drift, "ref_count must equal junction count for every hash")
}
