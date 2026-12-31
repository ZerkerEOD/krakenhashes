package processor

import (
	"context"
	"fmt"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestHashBatchDispatcher_ParallelRefCount is the correctness guard for parallel
// hashlist ingestion. With 4 workers and small batches it ingests a stream that
// contains brand-new hashes, hashes already present in another hashlist (shared),
// AND duplicates of both, in mixed order. Because hashes are partitioned by
// original_hash, each hash is owned by exactly one worker, so ref_count must stay
// exact: new hashes = 1, shared hashes = 2, duplicates never inflate, and
// ref_count == junction-row count for every hash.
func TestHashBatchDispatcher_ParallelRefCount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	hr := repository.NewHashRepository(database)

	suffix := uuid.NewString()[:8]
	user := testutil.CreateTestUser(t, database, "disp-"+suffix,
		"disp-"+suffix+"@test.local", testutil.DefaultTestPassword, "user")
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
		return &models.Hash{HashValue: val, OriginalHash: val, HashTypeID: 0}
	}

	// Hashlist B is pre-populated so its 100 hashes are "existing" when A imports them.
	hlB := mkHashlist("B")
	shared := make([]*models.Hash, 100)
	for i := range shared {
		shared[i] = mkHash(fmt.Sprintf("sh%d", i))
	}
	_, err := hr.BulkImportHashes(ctx, shared, hlB)
	require.NoError(t, err)

	// Hashlist A: 300 new + the 100 shared, plus duplicates of some of each.
	hlA := mkHashlist("A")
	newHashes := make([]*models.Hash, 300)
	for i := range newHashes {
		newHashes[i] = mkHash(fmt.Sprintf("nw%d", i))
	}
	var stream []*models.Hash
	stream = append(stream, newHashes...)
	stream = append(stream, shared...)         // shared with B
	stream = append(stream, newHashes[:50]...) // duplicate new hashes
	stream = append(stream, shared[:30]...)    // duplicate shared hashes

	// 4 workers, small batches so each worker flushes several times.
	d, dctx := newHashBatchDispatcher(ctx, hr, hlA, 4, 64)
	for _, h := range stream {
		require.NoError(t, d.add(dctx, h))
	}
	_, ferr := d.finish()
	require.NoError(t, ferr)

	check := func(h *models.Hash, wantRef int) {
		var rc, jc int
		require.NoError(t, database.QueryRowContext(ctx,
			`SELECT ref_count FROM hashes WHERE original_hash=$1`, h.OriginalHash).Scan(&rc))
		require.NoError(t, database.QueryRowContext(ctx, `
			SELECT count(*) FROM hashlist_hashes hh JOIN hashes x ON x.id = hh.hash_id
			WHERE x.original_hash=$1`, h.OriginalHash).Scan(&jc))
		require.Equal(t, wantRef, rc, "ref_count for %s", h.OriginalHash)
		require.Equal(t, rc, jc, "ref_count must equal junction count for %s", h.OriginalHash)
	}
	for _, h := range newHashes {
		check(h, 1) // only in A
	}
	for _, h := range shared {
		check(h, 2) // in A and B
	}

	// A has exactly 400 distinct members (300 new + 100 shared), no duplicate junction rows.
	var aMembers int
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT count(*) FROM hashlist_hashes WHERE hashlist_id=$1`, hlA).Scan(&aMembers))
	require.Equal(t, 400, aMembers)
}
