package scheduler

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

var compatPatterns = []string{"", "default", "6.x", "7.x", "7.1.x", "7.1.2", "1.x", "1.9.0"}

// TestCompatibleVersions_HashcatUnitIgnoresJohnPattern: for a hashcat unit
// (engine "hashcat" or unset) the decision is exactly the pre-engine
// comparison of the hashcat pattern with the unit pattern, whatever the
// agent's John pattern is.
func TestCompatibleVersions_HashcatUnitIgnoresJohnPattern(t *testing.T) {
	for _, engine := range []models.BinaryType{"", models.BinaryTypeHashcat} {
		for _, agentHC := range compatPatterns {
			for _, agentJohn := range compatPatterns {
				for _, unitVer := range compatPatterns {
					got := compatibleVersions(agentPatterns{hashcat: agentHC, john: agentJohn}, unitPattern{engine: engine, ver: unitVer})
					want := compatiblePatterns(agentHC, unitVer)
					require.Equal(t, want, got, "engine=%q agentHC=%q agentJohn=%q unit=%q", engine, agentHC, agentJohn, unitVer)
				}
			}
		}
	}
}

// TestCompatibleVersions_JohnUnitUsesJohnPattern: a John unit is compared
// with the agent's John pattern only.
func TestCompatibleVersions_JohnUnitUsesJohnPattern(t *testing.T) {
	for _, agentHC := range compatPatterns {
		for _, agentJohn := range compatPatterns {
			for _, unitVer := range compatPatterns {
				got := compatibleVersions(agentPatterns{hashcat: agentHC, john: agentJohn}, unitPattern{engine: models.BinaryTypeJohn, ver: unitVer})
				want := compatiblePatterns(agentJohn, unitVer)
				require.Equal(t, want, got, "agentHC=%q agentJohn=%q unit=%q", agentHC, agentJohn, unitVer)
			}
		}
	}
	// Concrete cases: the hashcat pattern does not leak into a John decision.
	require.False(t, compatibleVersions(agentPatterns{hashcat: "default", john: "2.x"}, unitPattern{engine: models.BinaryTypeJohn, ver: "1.x"}))
	require.True(t, compatibleVersions(agentPatterns{hashcat: "6.x", john: "1.x"}, unitPattern{engine: models.BinaryTypeJohn, ver: "1.9.0"}))
}

func TestCompatibleVersions_UnknownEngineFailsClosed(t *testing.T) {
	require.False(t, compatibleVersions(agentPatterns{hashcat: "default", john: "default"}, unitPattern{engine: "bogus", ver: ""}))
	_, ok := AgentPatternForEngine("a", "b", "bogus")
	require.False(t, ok)
	p, ok := AgentPatternForEngine("a", "b", "")
	require.True(t, ok)
	require.Equal(t, "a", p)
	p, ok = AgentPatternForEngine("a", "b", models.BinaryTypeJohn)
	require.True(t, ok)
	require.Equal(t, "b", p)
}

// TestCompatCache_EngineAware drives the real cache against the database:
// WarmAll, EvaluatePair and OnAgentChanged all compare the agent's pattern
// for the unit's engine.
func TestCompatCache_EngineAware(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()

	hashcatJob := createTestJobExecution(t, database)
	johnJob := createTestJobExecution(t, database)
	_, err := database.ExecContext(ctx, `UPDATE job_executions SET binary_version = '7.x' WHERE id = $1`, hashcatJob)
	require.NoError(t, err)
	_, err = database.ExecContext(ctx, `UPDATE job_executions SET binary_version = '1.x', engine = 'john' WHERE id = $1`, johnJob)
	require.NoError(t, err)
	hashcatUnit := createTestUnit(t, database, hashcatJob, 1000)
	johnUnit := createTestUnit(t, database, johnJob, 1000)

	// Agents need an owner; createTestJobExecution created a user.
	var ownerID uuid.UUID
	require.NoError(t, database.QueryRowContext(ctx, `SELECT id FROM users LIMIT 1`).Scan(&ownerID))
	newAgent := func(hc, john string) int {
		id := testutil.CreateTestAgent(t, database, ownerID, nil)
		_, err := database.ExecContext(ctx,
			`UPDATE agents SET binary_version = $2, john_binary_version = $3, is_enabled = true WHERE id = $1`, id, hc, john)
		require.NoError(t, err)
		return id
	}
	// hashcat 7.x / john 2.x: compatible with the hashcat unit only.
	agentHCOnly := newAgent("7.x", "2.x")
	// hashcat 6.x / john 1.x: compatible with the John unit only.
	agentJohnOnly := newAgent("6.x", "1.x")

	expect := map[[2]interface{}]bool{
		{agentHCOnly, hashcatUnit}:   true,
		{agentHCOnly, johnUnit}:      false,
		{agentJohnOnly, hashcatUnit}: false,
		{agentJohnOnly, johnUnit}:    true,
	}
	check := func(stage string, c *CompatCache) {
		fn := c.CompatFn(ctx)
		for k, want := range expect {
			require.Equal(t, want, fn(k[1].(uuid.UUID), k[0].(int)), "%s: agent %v unit %v", stage, k[0], k[1])
		}
	}

	warm := NewCompatCache(database)
	require.NoError(t, warm.WarmAll(ctx))
	check("WarmAll", warm)

	cold := NewCompatCache(database) // every lookup goes through EvaluatePair
	check("EvaluatePair", cold)

	// Changing only the John pattern flips only the John decision.
	_, err = database.ExecContext(ctx, `UPDATE agents SET john_binary_version = '1.x' WHERE id = $1`, agentHCOnly)
	require.NoError(t, err)
	warm.OnAgentChanged(ctx, agentHCOnly)
	expect[[2]interface{}{agentHCOnly, johnUnit}] = true
	check("OnAgentChanged", warm)
}
