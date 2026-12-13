package repository

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/john"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestStreamUncrackedHashesForJohn_Verbatim verifies the John input stream emits
// "<hashes.id>:<hash_value>" for each UNCRACKED hash under the verbatim kind,
// skips cracked hashes, and that each tag reverse-maps to its hash_value via
// GetHashValuesByIDs (the crack-attribution primitive).
func TestStreamUncrackedHashesForJohn_Verbatim(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	repo := NewHashRepository(database)

	user := testutil.CreateTestUser(t, database, "john-stream-user", "john-stream@kraken.local", "pw-123456789012", "admin")

	var hashlistID int64
	if err := database.QueryRow(`
		INSERT INTO hashlists (name, user_id, hash_type_id, status)
		VALUES ('john-stream-test', $1, 0, $2)
		RETURNING id
	`, user.ID, models.HashListStatusReady).Scan(&hashlistID); err != nil {
		t.Fatalf("create hashlist: %v", err)
	}

	type fixture struct {
		value   string
		cracked bool
	}
	fixtures := []fixture{
		{"5f4dcc3b5aa765d61d8327deb882cf99", false}, // "password" raw-md5
		{"8846f7eaee8fb117ad06bdd830b7586c", false}, // NT
		{"deadbeefdeadbeefdeadbeefdeadbeef", true},  // cracked -> excluded
		{"0cc175b9c0f1b6a831c399e269772661", false},
	}

	idByValue := make(map[string]uuid.UUID)
	wantUncracked := make(map[string]string) // id-string -> hash_value
	for _, f := range fixtures {
		var id uuid.UUID
		if err := database.QueryRow(`
			INSERT INTO hashes (hash_value, original_hash, hash_type_id, is_cracked, password)
			VALUES ($1, $1, 0, $2, CASE WHEN $2 THEN 'pw' ELSE NULL END)
			RETURNING id
		`, f.value, f.cracked).Scan(&id); err != nil {
			t.Fatalf("insert hash %s: %v", f.value, err)
		}
		if _, err := database.Exec(`
			INSERT INTO hashlist_hashes (hashlist_id, hash_id) VALUES ($1, $2)
		`, hashlistID, id); err != nil {
			t.Fatalf("link hash %s: %v", f.value, err)
		}
		idByValue[f.value] = id
		if !f.cracked {
			wantUncracked[id.String()] = f.value
		}
	}

	// --- Stream the verbatim John input and check each "<id>:<hash_value>" line.
	var lines []string
	err := repo.StreamUncrackedHashesForJohn(ctx, hashlistID, models.JohnInputKindVerbatim, func(line string) error {
		lines = append(lines, line)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, lines, len(wantUncracked), "one line per uncracked hash (cracked hash excluded)")

	gotTags := make([]uuid.UUID, 0, len(lines))
	for _, line := range lines {
		idx := strings.IndexByte(line, ':')
		require.GreaterOrEqual(t, idx, 0, "line must contain a colon separator: %q", line)
		tag := line[:idx]
		ciphertext := line[idx+1:]

		// tag must be a valid UUID (colon-free) that maps to the right hash_value,
		// and for verbatim the ciphertext IS the hash_value unchanged.
		id, perr := uuid.Parse(tag)
		require.NoError(t, perr, "tag must be a UUID: %q", tag)
		wantValue, ok := wantUncracked[tag]
		require.True(t, ok, "tag %q should be one of the uncracked hash ids", tag)
		require.Equal(t, wantValue, ciphertext, "verbatim ciphertext must equal hash_value")
		gotTags = append(gotTags, id)
	}

	// --- GetHashValuesByIDs reverse-maps every tag back to its hash_value.
	idToValue, err := repo.GetHashValuesByIDs(ctx, gotTags)
	require.NoError(t, err)
	require.Len(t, idToValue, len(wantUncracked))
	for idStr, wantValue := range wantUncracked {
		id := uuid.MustParse(idStr)
		require.Equal(t, wantValue, idToValue[id], "reverse map for %s", idStr)
	}

	// The cracked hash's id must NOT appear in the stream, but GetHashValuesByIDs
	// (used by crack ingest, which has no notion of cracked-state) still resolves
	// it — matching the real flow where a crack arrives for a not-yet-marked hash.
	crackedID := idByValue["deadbeefdeadbeefdeadbeefdeadbeef"]
	m, err := repo.GetHashValuesByIDs(ctx, []uuid.UUID{crackedID})
	require.NoError(t, err)
	require.Equal(t, "deadbeefdeadbeefdeadbeefdeadbeef", m[crackedID])

	// Deterministic ordering sanity: the stream orders by h.id, so sorting the
	// returned tags by their string form is stable across runs.
	sort.Slice(gotTags, func(i, j int) bool { return gotTags[i].String() < gotTags[j].String() })
}

// TestStreamUncrackedHashesForJohn_NotImplementedKindAborts verifies that a
// recognized-but-unimplemented input kind (phase 4E2) makes the stream fail
// loudly instead of emitting wrong lines.
func TestStreamUncrackedHashesForJohn_NotImplementedKindAborts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	repo := NewHashRepository(database)

	user := testutil.CreateTestUser(t, database, "john-stream-user2", "john-stream2@kraken.local", "pw-123456789012", "admin")

	var hashlistID int64
	if err := database.QueryRow(`
		INSERT INTO hashlists (name, user_id, hash_type_id, status)
		VALUES ('john-stream-test2', $1, 0, $2)
		RETURNING id
	`, user.ID, models.HashListStatusReady).Scan(&hashlistID); err != nil {
		t.Fatalf("create hashlist: %v", err)
	}
	var id uuid.UUID
	if err := database.QueryRow(`
		INSERT INTO hashes (hash_value, original_hash, hash_type_id, is_cracked)
		VALUES ('abc', 'abc', 0, FALSE) RETURNING id
	`).Scan(&id); err != nil {
		t.Fatalf("insert hash: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO hashlist_hashes (hashlist_id, hash_id) VALUES ($1, $2)`, hashlistID, id); err != nil {
		t.Fatalf("link hash: %v", err)
	}

	emitted := 0
	// hash_salt is still a recognized-but-unimplemented kind; netntlm became
	// implemented in phase 4E2, so use hash_salt to exercise the abort path.
	err := repo.StreamUncrackedHashesForJohn(ctx, hashlistID, john.InputKindHashSalt, func(string) error {
		emitted++
		return nil
	})
	require.Error(t, err, "unimplemented kind must abort the stream")
	require.Contains(t, err.Error(), "not implemented")
	require.Equal(t, 0, emitted, "no line should be emitted for an unimplemented kind")
}

// TestGetHashValuesByIDs_Empty guards the empty-input fast path.
func TestGetHashValuesByIDs_Empty(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	repo := NewHashRepository(database)
	m, err := repo.GetHashValuesByIDs(context.Background(), nil)
	require.NoError(t, err)
	require.Empty(t, m)
}
