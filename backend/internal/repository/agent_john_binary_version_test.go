package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestAgentRepository_JohnBinaryVersion guards migration 20261117120300: the
// column mirrors agents.binary_version, and every agents SELECT that carries
// binary_version also scans john_binary_version.
func TestAgentRepository_JohnBinaryVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()

	// Column definition matches binary_version exactly.
	type colDef struct {
		dataType  string
		maxLen    sql.NullInt64
		nullable  string
		defaultTx sql.NullString
	}
	readCol := func(name string) colDef {
		var c colDef
		require.NoError(t, database.QueryRowContext(ctx, `
			SELECT data_type, character_maximum_length, is_nullable, column_default
			  FROM information_schema.columns
			 WHERE table_name = 'agents' AND column_name = $1`, name).
			Scan(&c.dataType, &c.maxLen, &c.nullable, &c.defaultTx))
		return c
	}
	require.Equal(t, readCol("binary_version"), readCol("john_binary_version"))

	suffix := uuid.NewString()[:8]
	user := testutil.CreateTestUser(t, database, "agjohnrepo-"+suffix, "agjohnrepo-"+suffix+"@test.local", testutil.DefaultTestPassword, "user")
	agentID := testutil.CreateTestAgent(t, database, user.ID, nil)
	// Columns CreateTestAgent leaves NULL that the full-row scans need.
	_, err := database.ExecContext(ctx, `
		UPDATE agents
		   SET last_heartbeat = NOW(), os_info = '{}'::jsonb,
		       api_key_created_at = NOW(), api_key_last_used = NOW()
		 WHERE id = $1`, agentID)
	require.NoError(t, err)

	repo := NewAgentRepository(database)

	got, err := repo.GetByID(ctx, agentID)
	require.NoError(t, err)
	require.Equal(t, "default", got.JohnBinaryVersion, "existing/new rows default to 'default'")

	require.NoError(t, repo.UpdateAgentSettings(ctx, agentID, true, nil, "", "7.x", "1.9.x", "full_cache", ""))

	got, err = repo.GetByID(ctx, agentID)
	require.NoError(t, err)
	require.Equal(t, "7.x", got.BinaryVersion)
	require.Equal(t, "1.9.x", got.JohnBinaryVersion)

	list, err := repo.List(ctx, map[string]interface{}{})
	require.NoError(t, err)
	found := false
	for _, a := range list {
		if a.ID == agentID {
			found = true
			require.Equal(t, "7.x", a.BinaryVersion)
			require.Equal(t, "1.9.x", a.JohnBinaryVersion)
		}
	}
	require.True(t, found, "agent missing from List")

	var apiKey string
	require.NoError(t, database.QueryRowContext(ctx, `SELECT api_key FROM agents WHERE id = $1`, agentID).Scan(&apiKey))
	byKey, err := repo.GetByAPIKey(ctx, apiKey)
	require.NoError(t, err)
	require.Equal(t, "7.x", byKey.BinaryVersion)
	require.Equal(t, "1.9.x", byKey.JohnBinaryVersion)

	// A NULL John pattern (the column is nullable, like binary_version) reads
	// back as "default" rather than failing the scan.
	_, err = database.ExecContext(ctx, `UPDATE agents SET john_binary_version = NULL WHERE id = $1`, agentID)
	require.NoError(t, err)
	got, err = repo.GetByID(ctx, agentID)
	require.NoError(t, err)
	require.Equal(t, "default", got.JohnBinaryVersion)
}
