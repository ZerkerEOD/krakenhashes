package scheduler

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestLoadAgentEngineCaps is the DB-backed companion to TestWithEngineCompat
// (Phase 1D). TestWithEngineCompat proves the gate's decision logic over a
// synthetic agentEngines map; this proves the OTHER half of the path — that
// loadAgentEngineCaps reads the persisted agents.capabilities JSONB column into
// that map correctly, and that it honors the is_enabled / retired_at filter.
// Together they cover column -> snapshot -> gate decision end to end, which is
// the one seam a pure test cannot reach, without having to drive a full RunOnce.
func TestLoadAgentEngineCaps(t *testing.T) {
	requireSchedulerTestDB(t)
	database := testutil.SetupTestDB(t)
	ctx := context.Background()

	var ownerID uuid.UUID
	require.NoError(t, database.QueryRowContext(ctx, `SELECT id FROM users LIMIT 1`).Scan(&ownerID))

	// seed makes an enabled, non-retired agent and sets its capabilities column
	// to the given JSONB literal verbatim.
	seed := func(caps string) int {
		id := testutil.CreateTestAgent(t, database, ownerID, nil)
		_, err := database.Exec(
			`UPDATE agents SET capabilities = $2::jsonb, is_enabled = true, retired_at = NULL WHERE id = $1`,
			id, caps)
		require.NoError(t, err)
		return id
	}

	// An untouched agent keeps the column default ('[]'::jsonb). It still needs
	// is_enabled = true to appear in the snapshot.
	defaultAgent := testutil.CreateTestAgent(t, database, ownerID, nil)
	_, err := database.Exec(`UPDATE agents SET is_enabled = true WHERE id = $1`, defaultAgent)
	require.NoError(t, err)

	hashcatOnly := seed(`["hashcat"]`)
	johnCapable := seed(`["hashcat","john"]`)
	emptyArray := seed(`[]`)

	// A john-capable agent that is disabled, and one that is retired, must both
	// be excluded from the snapshot — otherwise a retired/disabled agent could
	// still be considered a John preemption victim.
	disabled := seed(`["hashcat","john"]`)
	_, err = database.Exec(`UPDATE agents SET is_enabled = false WHERE id = $1`, disabled)
	require.NoError(t, err)
	retired := seed(`["hashcat","john"]`)
	_, err = database.Exec(`UPDATE agents SET retired_at = CURRENT_TIMESTAMP WHERE id = $1`, retired)
	require.NoError(t, err)

	caps, err := (&Cycle{db: database}).loadAgentEngineCaps(ctx)
	require.NoError(t, err)

	// Default row ('[]') and an explicit '[]' are present with an empty set, and
	// crucially never advertise john — this is the fail-closed default that stops
	// an un-upgraded agent from being handed a John task.
	require.Contains(t, caps, defaultAgent, "default-capability agent must be in the snapshot")
	require.False(t, caps[defaultAgent][models.BinaryTypeJohn], "default '[]' agent must not advertise john")
	require.Contains(t, caps, emptyArray)
	require.False(t, caps[emptyArray][models.BinaryTypeJohn], "explicit '[]' agent must not advertise john")

	// hashcat-only: hashcat recorded, john absent.
	require.True(t, caps[hashcatOnly][models.BinaryTypeHashcat], "hashcat capability must be recorded")
	require.False(t, caps[hashcatOnly][models.BinaryTypeJohn], "hashcat-only agent must not pass the john gate")

	// john-capable: both engines recorded.
	require.True(t, caps[johnCapable][models.BinaryTypeHashcat])
	require.True(t, caps[johnCapable][models.BinaryTypeJohn], "advertised john must be recorded")

	// Disabled / retired john-capable agents are excluded from the snapshot entirely.
	require.NotContains(t, caps, disabled, "disabled agent must not appear in the snapshot")
	require.NotContains(t, caps, retired, "retired agent must not appear in the snapshot")
}
