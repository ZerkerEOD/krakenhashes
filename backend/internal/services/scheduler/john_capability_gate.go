package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

/*
 * John the Ripper FORMAT + minimum-VERSION dispatch gate.
 *
 * PASS 1 of this feature collects the raw facts: agents.john_formats (JSONB) and
 * agents.john_version (TEXT) are agent-probed and persisted, and
 * hash_types.john_min_version (nullable TEXT) ships NULL. None of it gates
 * anything on its own. This file is PASS 2: it consumes those facts to keep a
 * John unit off an agent whose John build genuinely cannot run it.
 *
 * It is a SECOND, composable layer on top of withEngineCompat. The engine gate
 * answers "does this agent have John at all"; this gate answers "can this
 * agent's John build run THIS hash type's format, at a new-enough version".
 *
 * ── THE MOST IMPORTANT RULE: FAIL OPEN on missing/empty data ──────────────────
 * The backend is upgraded before agents. An agent that has not yet reported its
 * formats/version (an older agent, or a probe that returned nothing) MUST keep
 * receiving John work exactly as it does today, or the upgrade breaks a working
 * John deployment. So this gate DENIES a John unit to an agent ONLY on POSITIVE
 * evidence of incompatibility, and ALLOWS in every ambiguous case. See
 * evalJohnGate for the exact conditions.
 *
 * Hashcat units are never touched by this gate.
 */

// johnUnitMeta is the per-unit John gating metadata derived from the unit's
// hash type: the John format name and its optional minimum build version. Only
// a John unit WITH a non-empty john_format ever gets an entry; everything else
// (hashcat units, John units without a format) is deliberately absent, which the
// gate reads as "not gated → allow".
type johnUnitMeta struct {
	Format     string // hash_types.john_format, e.g. "raw-md5" (never empty in the map)
	MinVersion string // hash_types.john_min_version, e.g. "1.9.0-jumbo-1"; "" = no floor
}

// agentJohnCaps is one agent's probed John build capabilities: the set of
// supported format names (lowercased) and the build version string. An agent
// that never reported has an empty Formats set and/or an empty Version — which
// the gate reads as "no evidence" and therefore ALLOWS.
type agentJohnCaps struct {
	Formats map[string]bool // lowercased john format names the build supports
	Version string          // agents.john_version, trimmed; "" when unknown
}

/*
 * evalJohnGate is the SINGLE source of truth for the gate's decision on one
 * (John unit, agent) pair. Both the composed predicate (withJohnCapabilityCompat)
 * and the idle-reason diagnostic call it, so the reason an operator is shown
 * always matches the reason the agent was actually denied.
 *
 * FAIL OPEN — deny only on positive evidence:
 *   - FORMAT: deny only when the agent's format set is NON-EMPTY and does NOT
 *     contain the unit's john_format. An empty/absent set (never reported)
 *     allows.
 *   - VERSION: deny only when the unit's john_min_version is set AND the agent's
 *     john_version is non-empty AND a clean numeric comparison PROVES the agent
 *     older than the floor. An empty or unparseable version on either side
 *     allows.
 *
 * A unit with no john_format is never gated (callers only pass gated units).
 */
func evalJohnGate(meta johnUnitMeta, caps agentJohnCaps) (allow bool, detail string) {
	if meta.Format == "" {
		return true, ""
	}
	// FORMAT gate — positive evidence only. An empty agent format set means the
	// agent never reported, so we have no proof of incompatibility: allow.
	if len(caps.Formats) > 0 && !caps.Formats[strings.ToLower(meta.Format)] {
		return false, fmt.Sprintf("John build lacks format %q", meta.Format)
	}
	// VERSION gate — positive, clean-comparison evidence only.
	if meta.MinVersion != "" && caps.Version != "" {
		if ok, comparable := johnVersionAtLeast(caps.Version, meta.MinVersion); comparable && !ok {
			return false, fmt.Sprintf("John %s < required %s for format %q", caps.Version, meta.MinVersion, meta.Format)
		}
	}
	return true, ""
}

/*
 * withJohnCapabilityCompat enforces the John FORMAT + minimum-VERSION gate on
 * top of an existing compatibility predicate. It is composed AROUND
 * withEngineCompat at the RunOnce call site, in the same layering style as
 * withCloudIsolation / withEngineCompat.
 *
 * Fast no-op: when no unit this cycle is a gated John unit (unitJohn is empty),
 * base is returned UNCHANGED, so the all-hashcat production path pays nothing
 * and the gate is wholly inert.
 *
 * For a hashcat unit, an unknown unit, or a John unit without a gating format,
 * it delegates straight to base. For a gated John unit it applies the FAIL-OPEN
 * checks in evalJohnGate and, only on positive evidence, denies; otherwise it
 * delegates to base. It never upgrades a base=false to true.
 */
func withJohnCapabilityCompat(
	base func(unitID uuid.UUID, agentID int) bool,
	unitJohn map[uuid.UUID]johnUnitMeta,
	agentJohn map[int]agentJohnCaps,
) func(unitID uuid.UUID, agentID int) bool {
	if len(unitJohn) == 0 {
		return base
	}
	return func(unitID uuid.UUID, agentID int) bool {
		meta, gated := unitJohn[unitID]
		if !gated {
			// hashcat, unknown, or a John unit with no known format → not gated.
			return base(unitID, agentID)
		}
		if allow, _ := evalJohnGate(meta, agentJohn[agentID]); !allow {
			return false
		}
		return base(unitID, agentID)
	}
}

// johnDenialDetail returns a human-readable reason when a John format/version
// mismatch is why the given agent has no runnable John unit this cycle, for the
// idle-agent diagnostics. It returns ok=false when no gated John unit denies
// this agent, so the caller falls back to the generic binary-version message.
// Reuses evalJohnGate so the reported reason always matches the gate decision.
func johnDenialDetail(unitInfos []UnitInfo, unitJohn map[uuid.UUID]johnUnitMeta, agentJohn map[int]agentJohnCaps, agentID int) (string, bool) {
	if len(unitJohn) == 0 {
		return "", false
	}
	caps := agentJohn[agentID]
	for _, u := range unitInfos {
		meta, gated := unitJohn[u.ID]
		if !gated {
			continue
		}
		if allow, detail := evalJohnGate(meta, caps); !allow {
			return detail, true
		}
	}
	return "", false
}

/*
 * johnVersionAtLeast reports whether build version `have` is at least `min`,
 * comparing ONLY the leading dotted numeric prefix of each. "1.9.0-jumbo-1"
 * parses to [1 9 0]; the "-jumbo-1" suffix is non-decisive and ignored.
 *
 * It is deliberately conservative:
 *   - comparable is false when EITHER side has no parseable leading numeric
 *     component. Callers treat not-comparable as ALLOW (fail open), so an
 *     unexpected version shape never blocks John work.
 *   - when both parse, components compare left to right; a missing trailing
 *     component is treated as 0, so "1.9" and "1.9.0" compare equal.
 */
func johnVersionAtLeast(have, min string) (ok, comparable bool) {
	h, okH := parseJohnNumericPrefix(have)
	m, okM := parseJohnNumericPrefix(min)
	if !okH || !okM {
		return false, false
	}
	n := len(h)
	if len(m) > n {
		n = len(m)
	}
	for i := 0; i < n; i++ {
		var hv, mv int
		if i < len(h) {
			hv = h[i]
		}
		if i < len(m) {
			mv = m[i]
		}
		if hv != mv {
			return hv > mv, true
		}
	}
	return true, true // all compared components equal → have >= min
}

// parseJohnNumericPrefix extracts the leading dot-separated run of integer
// components from a version string: "1.9.0-jumbo-1" → [1 9 0], "1.8" → [1 8],
// "1.9.0" → [1 9 0]. It stops at the first component that is not a pure run of
// digits (dropping a suffix like "-jumbo-1"). Returns ok=false when there is no
// leading numeric component at all (e.g. "", "jumbo", "v1.9").
func parseJohnNumericPrefix(v string) ([]int, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, false
	}
	var out []int
	for _, part := range strings.Split(v, ".") {
		digits := leadingDigits(part)
		if digits == "" {
			break
		}
		n, err := strconv.Atoi(digits)
		if err != nil {
			break
		}
		out = append(out, n)
		if digits != part {
			// This component carried a trailing non-numeric remainder (e.g.
			// "0-jumbo-1"): the numeric prefix ends here.
			break
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

// leadingDigits returns the maximal leading run of ASCII digits in s.
func leadingDigits(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i]
}

/*
 * loadAgentJohnCaps reads every enabled, non-retired agent's probed John build
 * capabilities — the supported format set (agents.john_formats JSONB) and the
 * build version (agents.john_version) — keyed by agent id. Formats are
 * lowercased into a set for case-insensitive matching against a hash type's
 * john_format.
 *
 * Mirrors loadAgentEngineCaps: ONE query over enabled, non-retired agents, and
 * it MUST cover busy agents too (preemption asks about a victim's holder). A
 * NULL/empty column yields an empty set / empty version, which the gate reads as
 * "no evidence" and ALLOWS — the fail-open default that keeps an un-upgraded
 * agent receiving John work.
 */
func (c *Cycle) loadAgentJohnCaps(ctx context.Context) (map[int]agentJohnCaps, error) {
	out := make(map[int]agentJohnCaps)
	rows, err := c.db.QueryContext(ctx, `
		SELECT id, COALESCE(john_version, ''), COALESCE(john_formats, '[]'::jsonb)
		FROM agents
		WHERE is_enabled = true AND retired_at IS NULL`)
	if err != nil {
		return nil, fmt.Errorf("load agent john capabilities: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var agentID int
		var version string
		var formatsJSON []byte
		if err := rows.Scan(&agentID, &version, &formatsJSON); err != nil {
			return nil, fmt.Errorf("scan agent john capabilities: %w", err)
		}
		var formats []string
		if len(formatsJSON) > 0 {
			if err := json.Unmarshal(formatsJSON, &formats); err != nil {
				return nil, fmt.Errorf("unmarshal john_formats for agent %d: %w", agentID, err)
			}
		}
		set := make(map[string]bool, len(formats))
		for _, f := range formats {
			f = strings.ToLower(strings.TrimSpace(f))
			if f != "" {
				set[f] = true
			}
		}
		out[agentID] = agentJohnCaps{Formats: set, Version: strings.TrimSpace(version)}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent john capabilities: %w", err)
	}
	return out, nil
}

/*
 * loadUnitJohnMeta loads the John gating metadata (hash-type john_format +
 * john_min_version) for the given John scheduling units in ONE query, joining
 * scheduling_units → job_executions → hashlists → hash_types — the same chain
 * the benchmark payload builder uses to read john_format.
 *
 * Only a unit whose hash type has a NON-EMPTY john_format gets an entry; a unit
 * with no format, or a missing/unknown hash type (LEFT JOIN → NULL), is left out
 * so the gate never touches it (fail open). Leaving un-gated units out of the
 * map also keeps withJohnCapabilityCompat's fast no-op honest.
 */
func (c *Cycle) loadUnitJohnMeta(ctx context.Context, johnUnitIDs []uuid.UUID) (map[uuid.UUID]johnUnitMeta, error) {
	out := make(map[uuid.UUID]johnUnitMeta)
	if len(johnUnitIDs) == 0 {
		return out, nil
	}
	rows, err := c.db.QueryContext(ctx, `
		SELECT u.id,
		       COALESCE(ht.john_format, ''),
		       COALESCE(ht.john_min_version, '')
		FROM scheduling_units u
		JOIN job_executions je ON je.id = u.parent_job_id
		JOIN hashlists h ON h.id = je.hashlist_id
		LEFT JOIN hash_types ht ON ht.id = h.hash_type_id
		WHERE u.id = ANY($1::uuid[])
	`, uuidSliceToTextArray(johnUnitIDs))
	if err != nil {
		return nil, fmt.Errorf("load unit john metadata: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var id uuid.UUID
		var format, minVersion string
		if err := rows.Scan(&id, &format, &minVersion); err != nil {
			return nil, fmt.Errorf("scan unit john metadata: %w", err)
		}
		format = strings.TrimSpace(format)
		if format == "" {
			// No john_format → never gated (fail open); skip.
			continue
		}
		out[id] = johnUnitMeta{Format: format, MinVersion: strings.TrimSpace(minVersion)}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate unit john metadata: %w", err)
	}
	return out, nil
}
