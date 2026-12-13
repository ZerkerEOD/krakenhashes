package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestAgentRepository_Capabilities guards migration 20261117120400 (the
// agents.capabilities JSONB column) and its repository plumbing: the column is
// a NOT NULL JSONB defaulting to '[]', every agents SELECT that scans
// binary_version also scans capabilities, and UpdateAgentCapabilities round-
// trips through GetByID / List / GetByAPIKey.
func TestAgentRepository_Capabilities(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()

	// Column definition: JSONB, NOT NULL, default '[]'.
	var dataType, nullable string
	var defaultTx sql.NullString
	require.NoError(t, database.QueryRowContext(ctx, `
		SELECT data_type, is_nullable, column_default
		  FROM information_schema.columns
		 WHERE table_name = 'agents' AND column_name = 'capabilities'`).
		Scan(&dataType, &nullable, &defaultTx))
	require.Equal(t, "jsonb", dataType)
	require.Equal(t, "NO", nullable, "capabilities must be NOT NULL (fail-closed default)")
	require.True(t, defaultTx.Valid)
	require.Contains(t, defaultTx.String, "[]", "default must be an empty JSON array")

	suffix := uuid.NewString()[:8]
	user := testutil.CreateTestUser(t, database, "agcaps-"+suffix, "agcaps-"+suffix+"@test.local", testutil.DefaultTestPassword, "user")
	agentID := testutil.CreateTestAgent(t, database, user.ID, nil)
	// Columns CreateTestAgent leaves NULL that the full-row scans need.
	_, err := database.ExecContext(ctx, `
		UPDATE agents
		   SET last_heartbeat = NOW(), os_info = '{}'::jsonb,
		       api_key_created_at = NOW(), api_key_last_used = NOW()
		 WHERE id = $1`, agentID)
	require.NoError(t, err)

	repo := NewAgentRepository(database)

	// Default row: an agent that never advertised reads back as an empty set.
	got, err := repo.GetByID(ctx, agentID)
	require.NoError(t, err)
	require.Empty(t, got.Capabilities, "default row scans as an empty capability set")

	// Round-trip a concrete set through every read path.
	require.NoError(t, repo.UpdateAgentCapabilities(ctx, agentID, []string{"hashcat", "john"}))

	got, err = repo.GetByID(ctx, agentID)
	require.NoError(t, err)
	require.Equal(t, []string{"hashcat", "john"}, got.Capabilities)

	list, err := repo.List(ctx, map[string]interface{}{})
	require.NoError(t, err)
	found := false
	for _, a := range list {
		if a.ID == agentID {
			found = true
			require.Equal(t, []string{"hashcat", "john"}, a.Capabilities)
		}
	}
	require.True(t, found, "agent missing from List")

	var apiKey string
	require.NoError(t, database.QueryRowContext(ctx, `SELECT api_key FROM agents WHERE id = $1`, agentID).Scan(&apiKey))
	byKey, err := repo.GetByAPIKey(ctx, apiKey)
	require.NoError(t, err)
	require.Equal(t, []string{"hashcat", "john"}, byKey.Capabilities)

	// Resetting to an empty set stores '[]' (not null) and reads back empty.
	require.NoError(t, repo.UpdateAgentCapabilities(ctx, agentID, nil))
	got, err = repo.GetByID(ctx, agentID)
	require.NoError(t, err)
	require.Empty(t, got.Capabilities)

	var stored string
	require.NoError(t, database.QueryRowContext(ctx, `SELECT capabilities::text FROM agents WHERE id = $1`, agentID).Scan(&stored))
	require.Equal(t, "[]", stored, "nil slice must persist as an empty JSON array, never null")
}
