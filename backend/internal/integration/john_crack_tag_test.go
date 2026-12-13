package integration

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestTranslateJohnCrackTags covers the John crack-attribution reverse map used
// by processCrackedHashes: for a John task the crack "hash" field is the TAG
// (hashes.id) embedded in the John input file, so it must be translated back to
// the hash_value BEFORE the exact-match bulk lookup — leaving the hashcat path
// untouched. A tag that is not a UUID, or resolves to no row, is dropped (never
// mis-attributed).
func TestTranslateJohnCrackTags(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	hashRepo := repository.NewHashRepository(database)

	// Insert two hashes directly; only their ids (tags) and values matter here.
	insert := func(value string) uuid.UUID {
		var id uuid.UUID
		if err := database.QueryRow(`
			INSERT INTO hashes (hash_value, original_hash, hash_type_id, is_cracked)
			VALUES ($1, $1, 0, FALSE) RETURNING id
		`, value).Scan(&id); err != nil {
			t.Fatalf("insert hash %s: %v", value, err)
		}
		return id
	}
	id1 := insert("5f4dcc3b5aa765d61d8327deb882cf99")
	id2 := insert("8846f7eaee8fb117ad06bdd830b7586c")

	// Only hashRepo is needed by translateJohnCrackTags.
	s := &JobWebSocketIntegration{hashRepo: hashRepo}

	cracks := []models.CrackedHash{
		{Hash: id1.String(), Plain: "password"},         // valid tag -> hash_value
		{Hash: id2.String(), Plain: "pass:with:colons"}, // plaintext with colons preserved
		{Hash: uuid.NewString(), Plain: "ghost"},        // unknown id -> dropped
		{Hash: "not-a-uuid", Plain: "garbage"},          // unparseable tag -> dropped
	}

	out, err := s.translateJohnCrackTags(ctx, cracks)
	require.NoError(t, err)
	require.Len(t, out, 2, "only the two resolvable tags survive")

	byValue := make(map[string]string)
	for _, c := range out {
		byValue[c.Hash] = c.Plain
	}
	require.Equal(t, "password", byValue["5f4dcc3b5aa765d61d8327deb882cf99"])
	require.Equal(t, "pass:with:colons", byValue["8846f7eaee8fb117ad06bdd830b7586c"],
		"Plain is carried through untouched, including colons")

	// Empty input is a no-op.
	empty, err := s.translateJohnCrackTags(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, empty)
}
