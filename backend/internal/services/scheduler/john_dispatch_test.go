package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/john"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	wsservice "github.com/ZerkerEOD/krakenhashes/backend/internal/services/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestFormatJohnNodeSpec is the off-by-one guard for the ONE place the
// scheduler's 0-indexed HALF-OPEN base interval [start,end) is translated into
// John's 1-indexed INCLUSIVE "--node=MIN-MAX/TOTAL". Pure + DB-free.
func TestFormatJohnNodeSpec(t *testing.T) {
	cases := []struct {
		name              string
		start, end, total int64
		want              string
	}{
		// a = start+1, b = end. A PARTIAL first chunk [0,n)/TOTAL (n<TOTAL) becomes "1-n/TOTAL".
		{"partial first chunk [0,4)/16", 0, 4, 16, "1-4/16"},
		{"partial single node [0,1)/4", 0, 1, 4, "1-1/4"},
		{"middle chunk [4,8)/16", 4, 8, 16, "5-8/16"},
		{"tail chunk [96,100)/100", 96, 100, 100, "97-100/100"},
		// Whole-range chunks omit --node: John rejects a node span covering the
		// entire set ("node numbers can't span the whole range"), and one agent
		// taking all the work needs no split.
		{"full span [0,100)/100 omits", 0, 100, 100, ""},
		{"full span [0,4)/4 omits", 0, 4, 4, ""},
		{"single whole [0,1)/1 omits", 0, 1, 1, ""},
		{"end at/over total [0,120)/100 omits", 0, 120, 100, ""},
		// Degenerate inputs omit --node rather than ship a string John rejects.
		{"zero total omits", 0, 4, 0, ""},
		{"negative total omits", 0, 4, -1, ""},
		{"empty interval omits", 4, 4, 8, ""},
		{"inverted interval omits", 8, 4, 8, ""},
		{"negative start omits", -1, 4, 8, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatJohnNodeSpec(tc.start, tc.end, tc.total)
			if got != tc.want {
				t.Errorf("formatJohnNodeSpec(%d,%d,%d) = %q, want %q",
					tc.start, tc.end, tc.total, got, tc.want)
			}
		})
	}
}

// captureSender records the last task assignment sent so a test can inspect the
// marshaled wire payload. Everything else is the permissive answer, matching the
// shape sendAssignment needs from a WSSender.
type captureSender struct {
	lastAgentID int
	lastMsg     *wsservice.Message
}

func (s *captureSender) SendMessage(agentID int, msg *wsservice.Message) error {
	s.lastAgentID = agentID
	s.lastMsg = msg
	return nil
}
func (s *captureSender) GetConnectedAgents() []int          { return nil }
func (s *captureSender) IsShuttingDown(int) bool            { return false }
func (s *captureSender) WasRecentlyRejected(int) bool       { return false }
func (s *captureSender) IsFileMapReady(int) bool            { return true }
func (s *captureSender) IsShareReady(int) bool              { return true }
func (s *captureSender) AgentHeldFiles(int) map[string]bool { return nil }

// insertJohnHashType inserts a John-only hash type (id >= JohnOnlyHashTypeIDBase)
// with a known john_format and points the job's hashlist at it. Returns the
// hashlist id so the test can assert the input path. Deterministic and isolated:
// it never mutates a shared/seeded hashcat hash type.
func insertJohnHashType(t *testing.T, database *db.DB, jobID uuid.UUID, htID int, johnFormat string) int64 {
	t.Helper()
	ctx := context.Background()

	_, err := database.ExecContext(ctx, `
		INSERT INTO hash_types (id, name, hashcat_supported, john_format, john_input_kind, is_enabled)
		VALUES ($1, $2, FALSE, $3, 'verbatim', TRUE)
		ON CONFLICT (id) DO UPDATE SET john_format = EXCLUDED.john_format
	`, htID, "john-test-"+uuid.NewString()[:8], johnFormat)
	require.NoError(t, err)

	var hashlistID int64
	require.NoError(t, database.QueryRowContext(ctx, `
		UPDATE hashlists SET hash_type_id = $2
		WHERE id = (SELECT hashlist_id FROM job_executions WHERE id = $1)
		RETURNING id
	`, jobID, htID).Scan(&hashlistID))
	return hashlistID
}

func johnTestCycle(database *db.DB, sender *captureSender) *Cycle {
	// deviceRepo/agentRepo left nil: the per-agent lookups in sendAssignment are
	// non-fatal (logged) and the device lookup short-circuits on a nil repo.
	return &Cycle{db: database, wsSender: sender, binaryResolver: fakeBinaryResolver{}}
}

// TestSendAssignment_JohnCarriesDispatchArgs proves a dispatched John chunk's
// wire payload carries engine=john, a correctly-formatted node_spec, the hash
// type's john_format, and the input path — while an otherwise-identical hashcat
// dispatch carries NONE of them (byte-identical to pre-John behavior).
func TestSendAssignment_JohnCarriesDispatchArgs(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()

	mask := "?d?d?d?d"

	t.Run("john", func(t *testing.T) {
		jobID := createTestJobExecution(t, database)
		hashlistID := insertJohnHashType(t, database, jobID, models.JohnOnlyHashTypeIDBase+777, "nt")

		// Use a PARTIAL chunk ([0,4) of 8) so NodeSpec is a real split and
		// non-empty — a whole-range chunk would (correctly) omit --node.
		total := int64(8)
		unit := &models.SchedulingUnit{
			ID:           uuid.New(),
			ParentJobID:  jobID,
			AttackMode:   AttackModeMask, // 3 => John mask
			MaskString:   &mask,
			BaseKeyspace: &total, // virtual-node TOTAL (Package A)
		}
		dt := DispatchedTask{
			TaskID:     uuid.New(),
			UnitID:     unit.ID,
			AgentID:    987654, // no agent row — device/extra-param lookups are non-fatal
			RangeStart: 0,
			RangeEnd:   4,
		}

		sender := &captureSender{}
		c := johnTestCycle(database, sender)
		require.NoError(t, c.sendAssignment(ctx, dt, unit, models.BinaryTypeJohn, 60))
		require.NotNil(t, sender.lastMsg, "an assignment must have been sent")

		var p wsservice.TaskAssignmentPayload
		require.NoError(t, json.Unmarshal(sender.lastMsg.Payload, &p))

		require.Equal(t, "john", p.Engine)
		require.Equal(t, "nt", p.JohnFormat, "john_format must come from hash_types.john_format")
		require.Equal(t, "1-4/8", p.NodeSpec, "[0,4)+TOTAL=8 => 1-indexed inclusive 1-4/8 (partial split)")
		require.Equal(t, fmt.Sprintf("hashlists/%d.john", hashlistID), p.JohnInputPath,
			"Package E points the input path at the distinct tag-embedded <id>.john file")
		require.Equal(t, 0, p.MaxRunTime, "no max-run-time this package")
		require.Equal(t, "", p.JohnRulesSection, "John rule sections are not wired yet")
	})

	t.Run("hashcat carries none", func(t *testing.T) {
		jobID := createTestJobExecution(t, database) // hash_type 0, no john_format

		total := int64(4)
		unit := &models.SchedulingUnit{
			ID:           uuid.New(),
			ParentJobID:  jobID,
			AttackMode:   AttackModeMask,
			MaskString:   &mask,
			BaseKeyspace: &total,
		}
		dt := DispatchedTask{
			TaskID:     uuid.New(),
			UnitID:     unit.ID,
			AgentID:    987655,
			RangeStart: 0,
			RangeEnd:   4,
		}

		sender := &captureSender{}
		c := johnTestCycle(database, sender)
		require.NoError(t, c.sendAssignment(ctx, dt, unit, models.BinaryTypeHashcat, 60))
		require.NotNil(t, sender.lastMsg)

		var p wsservice.TaskAssignmentPayload
		require.NoError(t, json.Unmarshal(sender.lastMsg.Payload, &p))

		require.Equal(t, "hashcat", p.Engine)
		require.Equal(t, "", p.JohnFormat)
		require.Equal(t, "", p.NodeSpec)
		require.Equal(t, "", p.JohnInputPath)
		require.Equal(t, 0, p.MaxRunTime)
		require.Equal(t, "", p.JohnRulesSection)
	})
}

// TestBuildBenchmarkRequest_ForwardsJohnFormat is the benchmark-path twin of the
// GH #132 charset test: a John-scope benchmark must carry engine=john and the
// hash type's john_format, while a hashcat-scope benchmark carries neither.
func TestBuildBenchmarkRequest_ForwardsJohnFormat(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()

	mask := "?d?d?d?d"

	t.Run("john scope", func(t *testing.T) {
		jobID := createTestJobExecution(t, database)
		insertJohnHashType(t, database, jobID, models.JohnOnlyHashTypeIDBase+778, "raw-md5")

		unit := &models.SchedulingUnit{
			ParentJobID: jobID,
			AttackMode:  AttackModeMask,
			MaskString:  &mask,
		}
		gap := BenchmarkGap{
			AgentID:    987654,
			UnitID:     uuid.New(),
			AttackMode: AttackModeMask,
			Scope:      models.BenchmarkScope{Engine: models.BinaryTypeJohn, Compute: models.ComputeCPU},
		}

		req, err := buildBenchmarkRequest(ctx, database, fakeBinaryResolver{}, unit, gap)
		require.NoError(t, err)
		require.NotNil(t, req)
		require.Equal(t, "john", req.Engine)
		require.Equal(t, "raw-md5", req.JohnFormat)
	})

	t.Run("hashcat scope carries none", func(t *testing.T) {
		jobID := createTestJobExecution(t, database) // hash_type 0, no john_format

		unit := &models.SchedulingUnit{
			ParentJobID: jobID,
			AttackMode:  AttackModeMask,
			MaskString:  &mask,
		}
		gap := BenchmarkGap{
			AgentID:    987655,
			UnitID:     uuid.New(),
			AttackMode: AttackModeMask,
			Scope:      models.HashcatScope(),
		}

		req, err := buildBenchmarkRequest(ctx, database, fakeBinaryResolver{}, unit, gap)
		require.NoError(t, err)
		require.NotNil(t, req)
		require.Equal(t, "hashcat", req.Engine)
		require.Equal(t, "", req.JohnFormat)
	})
}

// TestConservativeSpeedForEngine guards the no-benchmark speed floor: John gets
// the CPU reference rate (~1e6), everything else the GPU-shaped 1 GH/s. A John
// unit floored at 1 GH/s oversizes the first chunk AND inflates the endgame
// window math (the Phase 0 john-tiling churn), so the engine split matters.
// Pure + DB-free.
func TestConservativeSpeedForEngine(t *testing.T) {
	require.Equal(t, john.ReferenceCandidatesPerSecond, conservativeSpeedForEngine(models.BinaryTypeJohn),
		"John must fall back to the CPU reference rate, not the GPU floor")
	require.Equal(t, ConservativeAgentSpeed, conservativeSpeedForEngine(models.BinaryTypeHashcat),
		"hashcat keeps the 1 GH/s GPU floor")
	// Empty/unknown engine normalizes to the hashcat default (not John), so it
	// must NOT get the tiny John floor.
	require.Equal(t, ConservativeAgentSpeed, conservativeSpeedForEngine(""),
		"unknown engine must not get John's low floor")
}

// TestReserveJohnTerminalNode guards the john-jumbo terminal-node workaround: a
// MULTI-node John chunk must never end exactly at base (b == TOTAL hangs john),
// but every other shape — the whole range, a single terminal node, a mid chunk,
// and any hashcat chunk — passes through untouched. Pure + DB-free.
func TestReserveJohnTerminalNode(t *testing.T) {
	const base = int64(3466)
	cases := []struct {
		name                 string
		engine               models.BinaryType
		rangeStart, rangeEnd int64
		want                 int64
	}{
		// The real hang case: a multi-node chunk reaching base is capped one short.
		{"john multi-node ending at base [3331,3466)", models.BinaryTypeJohn, 3331, 3466, 3465},
		// Width-2 chunk ending at base: still >= 2 nodes, so capped (conservative;
		// leaves a harmless single-node tail for the next dispatch).
		{"john width-2 ending at base [3464,3466)", models.BinaryTypeJohn, 3464, 3466, 3465},
		// Whole [0,base) range: emits no --node and runs fine, so left unchanged.
		{"john whole range [0,3466)", models.BinaryTypeJohn, 0, 3466, 3466},
		// Single terminal node (width 1): the "base-base/base" tail itself completes.
		{"john single terminal node [3465,3466)", models.BinaryTypeJohn, 3465, 3466, 3466},
		// Mid chunk not ending at base: untouched.
		{"john mid chunk [1000,2000)", models.BinaryTypeJohn, 1000, 2000, 2000},
		// Non-John engine: never adjusted, even when it ends at base.
		{"hashcat ending at base [3331,3466)", models.BinaryTypeHashcat, 3331, 3466, 3466},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := reserveJohnTerminalNode(tc.engine, tc.rangeStart, tc.rangeEnd, base)
			if got != tc.want {
				t.Errorf("reserveJohnTerminalNode(%q, %d, %d, %d) = %d, want %d",
					tc.engine, tc.rangeStart, tc.rangeEnd, base, got, tc.want)
			}
		})
	}
}
