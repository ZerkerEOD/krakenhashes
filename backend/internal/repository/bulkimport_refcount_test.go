package repository

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestBulkImportHashes_RefCountNewAndExisting guards the upload fix: a NEW hash is
// stored at ref_count=1 (inserted at 1, never bumped), a hash re-imported into a
// SECOND hashlist is bumped to 2, re-importing an already-linked hash does not
// bump (ON CONFLICT skip), and ref_count == junction-row count holds throughout.
func TestBulkImportHashes_RefCountNewAndExisting(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	hr := NewHashRepository(database)

	suffix := uuid.NewString()[:8]
	user := testutil.CreateTestUser(t, database, "upl-"+suffix,
		"upl-"+suffix+"@test.local", testutil.DefaultTestPassword, "user")

	mkHashlist := func(name string) int64 {
		var id int64
		require.NoError(t, database.QueryRowContext(ctx, `
			INSERT INTO hashlists (name, user_id, hash_type_id, status)
			VALUES ($1, $2, 0, $3) RETURNING id
		`, name+"-"+suffix, user.ID, models.HashListStatusReady).Scan(&id))
		return id
	}
	mkHash := func(v string) *models.Hash {
		val := v + "-" + suffix
		return &models.Hash{HashValue: val, OriginalHash: val, HashTypeID: 0, IsCracked: false}
	}
	refCount := func(originalHash string) int {
		var rc int
		require.NoError(t, database.QueryRowContext(ctx,
			`SELECT ref_count FROM hashes WHERE original_hash = $1`, originalHash+"-"+suffix).Scan(&rc))
		return rc
	}
	junctionCount := func(originalHash string) int {
		var jc int
		require.NoError(t, database.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM hashlist_hashes hh JOIN hashes h ON h.id = hh.hash_id
			WHERE h.original_hash = $1`, originalHash+"-"+suffix).Scan(&jc))
		return jc
	}

	hlA := mkHashlist("A")
	hlB := mkHashlist("B")

	// Import 3 NEW hashes into A.
	resA, err := hr.BulkImportHashes(ctx, []*models.Hash{mkHash("h1"), mkHash("h2"), mkHash("h3")}, hlA)
	require.NoError(t, err)
	require.Equal(t, int64(3), resA.NewHashes)
	for _, h := range []string{"h1", "h2", "h3"} {
		require.Equal(t, 1, refCount(h), "new hash %s should be ref_count=1", h)
		require.Equal(t, 1, junctionCount(h), "new hash %s should have 1 junction", h)
	}

	// Import into B: h1,h2 already exist (bump to 2), h4,h5 are new (stay 1).
	resB, err := hr.BulkImportHashes(ctx, []*models.Hash{mkHash("h1"), mkHash("h2"), mkHash("h4"), mkHash("h5")}, hlB)
	require.NoError(t, err)
	require.Equal(t, int64(2), resB.NewHashes, "only h4,h5 are new")
	require.Equal(t, 2, refCount("h1"), "h1 is now in A and B")
	require.Equal(t, 2, refCount("h2"), "h2 is now in A and B")
	require.Equal(t, 1, refCount("h3"), "h3 only in A")
	require.Equal(t, 1, refCount("h4"), "h4 only in B")
	require.Equal(t, 1, refCount("h5"), "h5 only in B")

	// Re-import h1 into A (already linked) must NOT bump (ON CONFLICT skip).
	_, err = hr.BulkImportHashes(ctx, []*models.Hash{mkHash("h1")}, hlA)
	require.NoError(t, err)
	require.Equal(t, 2, refCount("h1"), "re-importing an already-linked hash must not bump ref_count")

	// Invariant: ref_count == junction-row count for every hash.
	for _, h := range []string{"h1", "h2", "h3", "h4", "h5"} {
		require.Equal(t, junctionCount(h), refCount(h), "ref_count must equal junction count for %s", h)
	}
}
