package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestGetCrackedHashes_OrderedByCrackedAt guards the /pot ordering fix: the cracked
// hashes list must come back newest-cracked first by cracked_at, not by last_updated
// (which a BEFORE UPDATE trigger rewrites on every row change). cracked_at is inserted
// out of order, and last_updated is set to the OPPOSITE order, so a query that ordered
// by last_updated would fail this test.
func TestGetCrackedHashes_OrderedByCrackedAt(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	testutil.TruncateAll(t, database)
	testutil.SeedDefaults(t, database)
	ctx := context.Background()
	repo := NewHashRepository(database)

	rows := []struct {
		hashVal     string
		crackedAt   string
		lastUpdated string
	}{
		{"aaaa", "2026-01-01T00:00:00Z", "2026-03-03T00:00:00Z"}, // oldest crack, newest last_updated
		{"bbbb", "2026-02-02T00:00:00Z", "2026-02-02T00:00:00Z"},
		{"cccc", "2026-03-03T00:00:00Z", "2026-01-01T00:00:00Z"}, // newest crack, oldest last_updated
	}
	for _, r := range rows {
		if _, err := database.Exec(`
			INSERT INTO hashes (hash_value, original_hash, hash_type_id, is_cracked, password, last_updated, cracked_at)
			VALUES ($1, $1, 0, true, 'pw', $2, $3)`, r.hashVal, r.lastUpdated, r.crackedAt); err != nil {
			t.Fatalf("insert %s: %v", r.hashVal, err)
		}
	}

	got, total, err := repo.GetCrackedHashes(ctx, CrackedHashParams{Limit: 10, Offset: 0})
	require.NoError(t, err)
	require.Equal(t, int64(3), total)
	require.Len(t, got, 3)
	// Newest cracked_at first, regardless of last_updated.
	require.Equal(t, "cccc", got[0].HashValue)
	require.Equal(t, "bbbb", got[1].HashValue)
	require.Equal(t, "aaaa", got[2].HashValue)

	// cracked_at is now exposed on the model (scanned from the query), so the
	// /pot DTO can render a "Cracked At" column.
	require.NotNil(t, got[0].CrackedAt, "CrackedAt should be populated")
	require.Equal(t, "2026-03-03T00:00:00Z", got[0].CrackedAt.UTC().Format(time.RFC3339))
}

// TestGetCrackedHashesByClientIDs_Executes guards the wrapped DISTINCT ON team-path
// query: both the search and no-search branches must be valid SQL that execute
// (the cracked_at ordering wrap is easy to break syntactically).
func TestGetCrackedHashesByClientIDs_Executes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	testutil.TruncateAll(t, database)
	testutil.SeedDefaults(t, database)
	ctx := context.Background()
	repo := NewHashRepository(database)

	clientIDs := []uuid.UUID{uuid.New()}

	got, total, err := repo.GetCrackedHashesByClientIDs(ctx, clientIDs, CrackedHashParams{Limit: 10})
	require.NoError(t, err)
	require.Equal(t, int64(0), total)
	require.Len(t, got, 0)

	got, total, err = repo.GetCrackedHashesByClientIDs(ctx, clientIDs, CrackedHashParams{Limit: 10, Search: "abc"})
	require.NoError(t, err)
	require.Equal(t, int64(0), total)
	require.Len(t, got, 0)
}

// TestGetCrackedHashes_LimitZeroReturnsAllRows guards the download uncap: CrackedHashParams
// with Limit <= 0 must emit no LIMIT/OFFSET clause at all, so downloads of hashlists with
// more than a million cracks are no longer silently truncated at the old hardcoded 999,999
// ceiling. Positive limits must keep behaving as before (paginated table view).
func TestGetCrackedHashes_LimitZeroReturnsAllRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	testutil.TruncateAll(t, database)
	testutil.SeedDefaults(t, database)
	ctx := context.Background()
	repo := NewHashRepository(database)

	const totalRows = 2500

	user := testutil.CreateTestUser(t, database, "unbounded-cap-user", "unbounded-cap@kraken.local", "pw-123456789012", "admin")

	var hashlistID int64
	if err := database.QueryRow(`
		INSERT INTO hashlists (name, user_id, hash_type_id, status)
		VALUES ('unbounded-cap-test', $1, 0, $2)
		RETURNING id
	`, user.ID, models.HashListStatusReady).Scan(&hashlistID); err != nil {
		t.Fatalf("create hashlist: %v", err)
	}

	// Bulk-seed cracked hashes and link them all to the hashlist.
	if _, err := database.Exec(`
		INSERT INTO hashes (hash_value, original_hash, hash_type_id, is_cracked, password, cracked_at)
		SELECT 'unbounded-cap-' || g, 'unbounded-cap-' || g, 0, true, 'pw-' || g, NOW()
		FROM generate_series(1, $1) g
	`, totalRows); err != nil {
		t.Fatalf("bulk insert hashes: %v", err)
	}
	if _, err := database.Exec(`
		INSERT INTO hashlist_hashes (hashlist_id, hash_id)
		SELECT $1, id FROM hashes WHERE hash_value LIKE 'unbounded-cap-%'
	`, hashlistID); err != nil {
		t.Fatalf("link hashes to hashlist: %v", err)
	}

	t.Run("by hashlist, no search, Limit 0 returns everything", func(t *testing.T) {
		got, total, err := repo.GetCrackedHashesByHashlist(ctx, hashlistID, CrackedHashParams{Limit: 0})
		require.NoError(t, err)
		require.Equal(t, int64(totalRows), total)
		require.Len(t, got, totalRows)
	})

	t.Run("by hashlist, search branch, Limit 0 returns everything", func(t *testing.T) {
		got, total, err := repo.GetCrackedHashesByHashlist(ctx, hashlistID, CrackedHashParams{Limit: 0, Search: "unbounded-cap-"})

		require.NoError(t, err)
		require.Equal(t, int64(totalRows), total)
		require.Len(t, got, totalRows)
	})

	t.Run("by hashlist, positive limit still paginates", func(t *testing.T) {
		got, total, err := repo.GetCrackedHashesByHashlist(ctx, hashlistID, CrackedHashParams{Limit: 1000})
		require.NoError(t, err)
		require.Equal(t, int64(totalRows), total)
		require.Len(t, got, 1000)
	})

	t.Run("master, Limit 0 returns everything", func(t *testing.T) {
		got, total, err := repo.GetCrackedHashes(ctx, CrackedHashParams{Limit: 0})
		require.NoError(t, err)
		require.Equal(t, int64(totalRows), total)
		require.Len(t, got, totalRows)
	})

	t.Run("master, search branch, Limit 0 returns everything", func(t *testing.T) {
		got, total, err := repo.GetCrackedHashes(ctx, CrackedHashParams{Limit: 0, Search: fmt.Sprintf("unbounded-cap-%d", totalRows)})
		require.NoError(t, err)
		require.Equal(t, int64(1), total)
		require.Len(t, got, 1)
	})
}

// collectStream drains a Stream* method into a slice, mirroring how the old
// Get* slice was built, so the two can be compared row-for-row.
func collectStream(t *testing.T, stream func(emit func(*models.Hash) error) error) []*models.Hash {
	t.Helper()
	var out []*models.Hash
	require.NoError(t, stream(func(h *models.Hash) error {
		out = append(out, h)
		return nil
	}))
	return out
}

// TestStreamCrackedHashes_MatchesGet guards the download-streaming refactor: each
// Stream* method must emit exactly the same rows, in the same order, with the same
// field values, as its Get* twin (which the paginated /pot list view still uses).
// The download path streams row-by-row for O(1) memory, so any drift between the
// Get* and Stream* queries would silently change download output.
func TestStreamCrackedHashes_MatchesGet(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	testutil.TruncateAll(t, database)
	testutil.SeedDefaults(t, database)
	ctx := context.Background()
	repo := NewHashRepository(database)

	user := testutil.CreateTestUser(t, database, "stream-match-user", "stream-match@kraken.local", "pw-123456789012", "admin")

	var hashlistID int64
	if err := database.QueryRow(`
		INSERT INTO hashlists (name, user_id, hash_type_id, status)
		VALUES ('stream-match-test', $1, 0, $2)
		RETURNING id
	`, user.ID, models.HashListStatusReady).Scan(&hashlistID); err != nil {
		t.Fatalf("create hashlist: %v", err)
	}

	// Seed a mix: plain cracks, cracks with username, cracks with username+domain,
	// out-of-order cracked_at vs last_updated so ordering parity is exercised.
	seed := []struct {
		hashVal     string
		username    interface{}
		domain      interface{}
		crackedAt   string
		lastUpdated string
	}{
		{"sm-aaaa", nil, nil, "2026-01-01T00:00:00Z", "2026-05-05T00:00:00Z"},
		{"sm-bbbb", "alice", nil, "2026-02-02T00:00:00Z", "2026-02-02T00:00:00Z"},
		{"sm-cccc", "bob", "CORP", "2026-03-03T00:00:00Z", "2026-01-01T00:00:00Z"},
		{"sm-dddd", "carol", "CORP", "2026-04-04T00:00:00Z", "2026-04-04T00:00:00Z"},
	}
	for _, s := range seed {
		var hashID uuid.UUID
		if err := database.QueryRow(`
			INSERT INTO hashes (hash_value, original_hash, username, domain, hash_type_id, is_cracked, password, last_updated, cracked_at)
			VALUES ($1, $1, $2, $3, 0, true, 'pw-'||$1, $4, $5)
			RETURNING id`, s.hashVal, s.username, s.domain, s.lastUpdated, s.crackedAt).Scan(&hashID); err != nil {
			t.Fatalf("insert %s: %v", s.hashVal, err)
		}
		if _, err := database.Exec(`INSERT INTO hashlist_hashes (hashlist_id, hash_id) VALUES ($1, $2)`, hashlistID, hashID); err != nil {
			t.Fatalf("link %s: %v", s.hashVal, err)
		}
	}

	// Master path: GetCrackedHashes vs StreamCrackedHashes.
	t.Run("master no-search", func(t *testing.T) {
		got, _, err := repo.GetCrackedHashes(ctx, CrackedHashParams{Limit: 0})
		require.NoError(t, err)
		streamed := collectStream(t, func(emit func(*models.Hash) error) error {
			return repo.StreamCrackedHashes(ctx, CrackedHashParams{Limit: 0}, emit)
		})
		requireHashesEqual(t, got, streamed)
	})

	t.Run("master search", func(t *testing.T) {
		got, _, err := repo.GetCrackedHashes(ctx, CrackedHashParams{Limit: 0, Search: "sm-"})
		require.NoError(t, err)
		streamed := collectStream(t, func(emit func(*models.Hash) error) error {
			return repo.StreamCrackedHashes(ctx, CrackedHashParams{Limit: 0, Search: "sm-"}, emit)
		})
		requireHashesEqual(t, got, streamed)
	})

	// Hashlist path: GetCrackedHashesByHashlist vs StreamCrackedHashesByHashlist.
	t.Run("by hashlist no-search", func(t *testing.T) {
		got, _, err := repo.GetCrackedHashesByHashlist(ctx, hashlistID, CrackedHashParams{Limit: 0})
		require.NoError(t, err)
		streamed := collectStream(t, func(emit func(*models.Hash) error) error {
			return repo.StreamCrackedHashesByHashlist(ctx, hashlistID, CrackedHashParams{Limit: 0}, emit)
		})
		require.Len(t, streamed, len(seed))
		requireHashesEqual(t, got, streamed)
	})

	t.Run("by hashlist search", func(t *testing.T) {
		got, _, err := repo.GetCrackedHashesByHashlist(ctx, hashlistID, CrackedHashParams{Limit: 0, Search: "alice"})
		require.NoError(t, err)
		streamed := collectStream(t, func(emit func(*models.Hash) error) error {
			return repo.StreamCrackedHashesByHashlist(ctx, hashlistID, CrackedHashParams{Limit: 0, Search: "alice"}, emit)
		})
		requireHashesEqual(t, got, streamed)
	})

	// Empty-client-IDs guard must emit nothing (mirrors Get returning empty slice).
	t.Run("by client IDs empty slice emits nothing", func(t *testing.T) {
		streamed := collectStream(t, func(emit func(*models.Hash) error) error {
			return repo.StreamCrackedHashesByClientIDs(ctx, nil, CrackedHashParams{Limit: 0}, emit)
		})
		require.Len(t, streamed, 0)
	})
}

// requireHashesEqual asserts two cracked-hash slices are row-for-row identical on
// the columns the download formatters read.
func requireHashesEqual(t *testing.T, want, got []*models.Hash) {
	t.Helper()
	require.Equal(t, len(want), len(got), "row count")
	for i := range want {
		require.Equal(t, want[i].ID, got[i].ID, "row %d id", i)
		require.Equal(t, want[i].HashValue, got[i].HashValue, "row %d hash_value", i)
		require.Equal(t, want[i].OriginalHash, got[i].OriginalHash, "row %d original_hash", i)
		require.Equal(t, want[i].Username, got[i].Username, "row %d username", i)
		require.Equal(t, want[i].Domain, got[i].Domain, "row %d domain", i)
		require.Equal(t, want[i].HashTypeID, got[i].HashTypeID, "row %d hash_type_id", i)
		require.Equal(t, want[i].IsCracked, got[i].IsCracked, "row %d is_cracked", i)
		require.Equal(t, want[i].Password, got[i].Password, "row %d password", i)
		require.Equal(t, want[i].CrackedAt, got[i].CrackedAt, "row %d cracked_at", i)
	}
}
