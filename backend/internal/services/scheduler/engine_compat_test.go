package scheduler

import (
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestWithEngineCompat is a pure, DB-free table test of the engine capability
// gate (Phase 1D). It constructs a synthetic `base` predicate and asserts the
// decorator's fail-closed semantics: hashcat always delegates to base; a
// non-hashcat engine runs only on an agent that advertised it; and the fast
// no-op path returns base unchanged when no unit uses a non-hashcat engine.
func TestWithEngineCompat(t *testing.T) {
	hcUnit := uuid.New()
	johnUnit := uuid.New()
	emptyEngineUnit := uuid.New() // engine "" normalizes to hashcat

	unitEngines := map[uuid.UUID]models.BinaryType{
		hcUnit:          models.BinaryTypeHashcat,
		johnUnit:        models.BinaryTypeJohn,
		emptyEngineUnit: "", // treated as hashcat
	}

	const (
		agentJohnCapable = 1 // advertises hashcat + john
		agentHashcatOnly = 2 // advertises hashcat only
		agentNilCaps     = 3 // present in map with a nil set
		agentAbsent      = 4 // not in the map at all
	)
	agentEngines := map[int]map[models.BinaryType]bool{
		agentJohnCapable: {models.BinaryTypeHashcat: true, models.BinaryTypeJohn: true},
		agentHashcatOnly: {models.BinaryTypeHashcat: true},
		agentNilCaps:     nil,
	}

	// base returns true for everything EXCEPT the explicitly-denied pair, so the
	// tests can prove both that the gate denies when it should and that it never
	// upgrades a base=false to true.
	baseDenied := [2]interface{}{johnUnit, agentJohnCapable}
	base := func(unitID uuid.UUID, agentID int) bool {
		return [2]interface{}{unitID, agentID} != baseDenied
	}

	gate := withEngineCompat(base, unitEngines, agentEngines)

	cases := []struct {
		name    string
		unit    uuid.UUID
		agent   int
		want    bool
		comment string
	}{
		{"hashcat unit, john-capable agent", hcUnit, agentJohnCapable, true, "hashcat delegates to base"},
		{"hashcat unit, hashcat-only agent", hcUnit, agentHashcatOnly, true, "hashcat never gated"},
		{"hashcat unit, nil-caps agent", hcUnit, agentNilCaps, true, "hashcat never gated even with nil caps"},
		{"hashcat unit, absent agent", hcUnit, agentAbsent, true, "hashcat never gated even when agent absent from map"},
		{"empty-engine unit = hashcat", emptyEngineUnit, agentHashcatOnly, true, "empty engine normalizes to hashcat, not gated"},

		{"john unit, john-capable agent", johnUnit, agentHashcatOnly + 100, false, "unknown agent id absent from map → denied"},
		{"john unit, hashcat-only agent", johnUnit, agentHashcatOnly, false, "john not advertised → denied"},
		{"john unit, nil-caps agent", johnUnit, agentNilCaps, false, "nil caps → denied"},
		{"john unit, absent agent", johnUnit, agentAbsent, false, "agent absent from map → denied"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, gate(tc.unit, tc.agent), tc.comment)
		})
	}

	// A John-capable agent whose base predicate returns false stays false: the
	// gate only ever restricts, never grants.
	t.Run("john-capable agent still bound by base=false", func(t *testing.T) {
		require.False(t, gate(johnUnit, agentJohnCapable), "base denied this pair; the gate must not override it")
	})

	// Fast no-op path: when every unit is hashcat (or empty), withEngineCompat
	// returns the SAME base function pointer, and nil agent caps cannot matter.
	t.Run("all-hashcat returns base unchanged", func(t *testing.T) {
		allHashcat := map[uuid.UUID]models.BinaryType{
			hcUnit:          models.BinaryTypeHashcat,
			emptyEngineUnit: "",
		}
		got := withEngineCompat(base, allHashcat, nil)
		// Same behavior as base for every pair, including an agent with no caps.
		require.Equal(t, base(hcUnit, agentAbsent), got(hcUnit, agentAbsent))
		require.Equal(t, base(emptyEngineUnit, agentAbsent), got(emptyEngineUnit, agentAbsent))
		require.True(t, got(hcUnit, agentAbsent))
		// And it still honors base=false.
		require.Equal(t, base(hcUnit, agentJohnCapable), got(hcUnit, agentJohnCapable))
	})
}
