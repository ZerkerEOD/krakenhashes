package scheduler

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestJohnVersionAtLeast is a pure table test of the conservative version
// comparator. It parses only the leading dotted numeric prefix, ignores the
// jumbo/suffix for ordering, and reports comparable=false whenever either side
// has no parseable numeric prefix (callers then ALLOW — fail open).
func TestJohnVersionAtLeast(t *testing.T) {
	cases := []struct {
		name           string
		have           string
		min            string
		wantOK         bool
		wantComparable bool
	}{
		{"jumbo suffix equals numeric floor", "1.9.0-jumbo-1", "1.9.0", true, true},
		{"jumbo suffix meets two-part floor", "1.9.0-jumbo-1", "1.9", true, true},
		{"below floor, clean compare", "1.8", "1.9", false, true},
		{"above floor, clean compare", "1.9", "1.8", true, true},
		{"equal two-part", "1.9", "1.9", true, true},
		{"equal across differing length", "1.9", "1.9.0", true, true},
		{"patch above floor", "1.9.1", "1.9.0", true, true},
		{"patch below floor", "1.9.0", "1.9.1", false, true},
		{"major above", "2.0", "1.9.0", true, true},
		{"both jumbo, have newer", "1.9.0-jumbo-2", "1.8.0-jumbo-1", true, true},
		{"have non-numeric", "jumbo", "1.9.0", false, false},
		{"min non-numeric", "1.9.0", "unknown", false, false},
		{"both empty", "", "", false, false},
		{"have empty", "", "1.9.0", false, false},
		{"leading v is non-numeric", "v1.9", "1.8", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, comparable := johnVersionAtLeast(tc.have, tc.min)
			require.Equal(t, tc.wantComparable, comparable, "comparable")
			if tc.wantComparable {
				require.Equal(t, tc.wantOK, ok, "ok")
			}
		})
	}
}

// TestEvalJohnGate covers the FAIL-OPEN decision over the format + version
// checks in isolation (the single source of truth both the predicate and the
// diagnostic reuse).
func TestEvalJohnGate(t *testing.T) {
	caps := func(version string, formats ...string) agentJohnCaps {
		set := map[string]bool{}
		for _, f := range formats {
			set[f] = true
		}
		return agentJohnCaps{Formats: set, Version: version}
	}

	cases := []struct {
		name string
		meta johnUnitMeta
		caps agentJohnCaps
		want bool
	}{
		// FORMAT.
		{"format present in set", johnUnitMeta{Format: "raw-md5"}, caps("", "nt", "raw-md5"), true},
		{"format absent from non-empty set → DENY", johnUnitMeta{Format: "raw-md5"}, caps("", "nt"), false},
		{"empty agent format set → allow (fail open)", johnUnitMeta{Format: "raw-md5"}, caps(""), true},
		{"case-insensitive format match", johnUnitMeta{Format: "RAW-MD5"}, caps("", "raw-md5"), true},

		// VERSION (format satisfied via empty set → fail open on format; version
		// then applies only with positive evidence).
		{"min unset → allow", johnUnitMeta{Format: "raw-md5", MinVersion: ""}, caps("1.8", "raw-md5"), true},
		{"agent below min, clean compare → DENY", johnUnitMeta{Format: "raw-md5", MinVersion: "1.9.0"}, caps("1.8.0", "raw-md5"), false},
		{"agent equal min → allow", johnUnitMeta{Format: "raw-md5", MinVersion: "1.9.0"}, caps("1.9.0-jumbo-1", "raw-md5"), true},
		{"agent above min → allow", johnUnitMeta{Format: "raw-md5", MinVersion: "1.9.0"}, caps("2.0", "raw-md5"), true},
		{"agent version empty → allow (fail open)", johnUnitMeta{Format: "raw-md5", MinVersion: "1.9.0"}, caps("", "raw-md5"), true},
		{"unparseable agent version → allow", johnUnitMeta{Format: "raw-md5", MinVersion: "1.9.0"}, caps("jumbo", "raw-md5"), true},
		{"unparseable min version → allow", johnUnitMeta{Format: "raw-md5", MinVersion: "latest"}, caps("1.0", "raw-md5"), true},

		// Both gates: format miss wins regardless of version.
		{"format miss beats version ok", johnUnitMeta{Format: "raw-md5", MinVersion: "1.9.0"}, caps("2.0", "nt"), false},

		// Empty unit format → never gated.
		{"empty unit format → allow", johnUnitMeta{Format: ""}, caps("", "nt"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			allow, detail := evalJohnGate(tc.meta, tc.caps)
			require.Equal(t, tc.want, allow)
			if !allow {
				require.NotEmpty(t, detail, "a denial must carry a human detail")
			}
		})
	}
}

// TestWithJohnCapabilityCompat is a pure, DB-free table test of the composed
// predicate. It proves: gated John units apply the fail-open checks, hashcat
// and ungated units delegate straight to base, the gate never upgrades a
// base=false to true, and the fast no-op returns base unchanged when there are
// no gated John units.
func TestWithJohnCapabilityCompat(t *testing.T) {
	johnMD5 := uuid.New()     // gated John unit, format raw-md5, min 1.9.0
	johnNT := uuid.New()      // gated John unit, format nt, no min version
	johnNoFmt := uuid.New()   // John unit with no format → NOT in unitJohn
	hashcatUnit := uuid.New() // hashcat unit → NOT in unitJohn

	unitJohn := map[uuid.UUID]johnUnitMeta{
		johnMD5: {Format: "raw-md5", MinVersion: "1.9.0"},
		johnNT:  {Format: "nt"},
	}

	const (
		agentModern     = 1 // john 1.9.0-jumbo-1, supports raw-md5 + nt
		agentOld        = 2 // john 1.8, supports raw-md5 + nt (version too old for md5 floor)
		agentNoMD5      = 3 // john 1.9.0, supports only nt (lacks raw-md5)
		agentUnreported = 4 // never reported: empty formats, empty version → fail open
		agentAbsent     = 5 // not in agentJohn at all → zero caps → fail open
	)
	agentJohn := map[int]agentJohnCaps{
		agentModern:     {Formats: map[string]bool{"raw-md5": true, "nt": true}, Version: "1.9.0-jumbo-1"},
		agentOld:        {Formats: map[string]bool{"raw-md5": true, "nt": true}, Version: "1.8"},
		agentNoMD5:      {Formats: map[string]bool{"nt": true}, Version: "1.9.0"},
		agentUnreported: {Formats: map[string]bool{}, Version: ""},
	}

	// base allows everything except one explicitly-denied pair, so we can prove
	// the gate both denies when it should AND never overrides a base=false.
	baseDenied := [2]interface{}{johnNT, agentModern}
	base := func(unitID uuid.UUID, agentID int) bool {
		return [2]interface{}{unitID, agentID} != baseDenied
	}

	gate := withJohnCapabilityCompat(base, unitJohn, agentJohn)

	cases := []struct {
		name    string
		unit    uuid.UUID
		agent   int
		want    bool
		comment string
	}{
		{"md5 unit, modern agent", johnMD5, agentModern, true, "format present, version ok"},
		{"md5 unit, old agent", johnMD5, agentOld, false, "version below floor → deny"},
		{"md5 unit, agent lacking md5", johnMD5, agentNoMD5, false, "format absent from non-empty set → deny"},
		{"md5 unit, unreported agent", johnMD5, agentUnreported, true, "empty caps → fail open → allow"},
		{"md5 unit, absent agent", johnMD5, agentAbsent, true, "zero caps → fail open → allow"},

		{"nt unit, modern agent (base denies)", johnNT, agentModern, false, "gate allows but base denies → stays false"},
		{"nt unit, old agent", johnNT, agentOld, true, "nt has no min version, format present → allow"},
		{"nt unit, agent lacking md5 but has nt", johnNT, agentNoMD5, true, "nt present → allow"},

		{"john unit with no format → not gated", johnNoFmt, agentNoMD5, true, "absent from unitJohn → delegate to base"},
		{"hashcat unit → not gated", hashcatUnit, agentNoMD5, true, "absent from unitJohn → delegate to base"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, gate(tc.unit, tc.agent), tc.comment)
		})
	}

	// Fast no-op: with no gated John units, withJohnCapabilityCompat returns the
	// SAME base pointer behavior — the all-hashcat path pays nothing.
	t.Run("empty unitJohn returns base unchanged", func(t *testing.T) {
		got := withJohnCapabilityCompat(base, map[uuid.UUID]johnUnitMeta{}, agentJohn)
		require.Equal(t, base(johnMD5, agentOld), got(johnMD5, agentOld))
		require.True(t, got(hashcatUnit, agentAbsent))
		// honors base=false
		require.Equal(t, base(johnNT, agentModern), got(johnNT, agentModern))
	})

	t.Run("nil unitJohn returns base unchanged", func(t *testing.T) {
		got := withJohnCapabilityCompat(base, nil, nil)
		require.True(t, got(johnMD5, agentOld))
	})
}

// TestJohnDenialDetail proves the idle-reason helper reports a John-specific
// reason only when a gated John unit actually denies the agent, and falls back
// (ok=false) otherwise.
func TestJohnDenialDetail(t *testing.T) {
	johnMD5 := uuid.New()
	hashcatUnit := uuid.New()

	unitInfos := []UnitInfo{{ID: johnMD5}, {ID: hashcatUnit}}
	unitJohn := map[uuid.UUID]johnUnitMeta{
		johnMD5: {Format: "raw-md5", MinVersion: "1.9.0"},
	}
	agentJohn := map[int]agentJohnCaps{
		1: {Formats: map[string]bool{"nt": true}, Version: "1.9.0"}, // lacks md5
		2: {Formats: map[string]bool{"raw-md5": true}, Version: "1.9.0-jumbo-1"},
		3: {Formats: map[string]bool{}, Version: ""}, // unreported → fail open
	}

	t.Run("format miss reported", func(t *testing.T) {
		detail, ok := johnDenialDetail(unitInfos, unitJohn, agentJohn, 1)
		require.True(t, ok)
		require.Contains(t, detail, "raw-md5")
	})
	t.Run("compatible agent not reported", func(t *testing.T) {
		_, ok := johnDenialDetail(unitInfos, unitJohn, agentJohn, 2)
		require.False(t, ok)
	})
	t.Run("unreported agent fails open, not reported", func(t *testing.T) {
		_, ok := johnDenialDetail(unitInfos, unitJohn, agentJohn, 3)
		require.False(t, ok)
	})
	t.Run("no gated units → not reported", func(t *testing.T) {
		_, ok := johnDenialDetail(unitInfos, map[uuid.UUID]johnUnitMeta{}, agentJohn, 1)
		require.False(t, ok)
	})
}
