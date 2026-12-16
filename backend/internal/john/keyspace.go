// Package john holds the engine-specific, pure-Go helpers for running John the
// Ripper jobs alongside hashcat. Nothing here executes a john or hashcat process
// or touches the database: these functions turn already-resolved inputs (line
// counts, rule counts, masks) into the keyspace numbers the scheduler needs, so
// a John job can be sized at creation time with no benchmark and no subprocess.
//
// Distribution model. A John job is split across agents as VIRTUAL NODES. Its
// base_keyspace is a node-count TOTAL, and a dispatched chunk is a contiguous
// range of those nodes, sent to the agent later (Package B) as
// `--node=a-b/TOTAL`. The existing unit-agnostic interval/chunk math is reused
// unchanged; the only John-specific step is choosing TOTAL (VirtualNodeTotal)
// and the candidate count it indexes (CandidateCount).
package john

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
)

// ErrUnsupportedAttackMode is returned by CandidateCount for a John attack mode
// that Phase 4 does not size. Only wordlist (-a 0) and mask (-a 3) are covered;
// bounded-incremental/brute-force is deferred to Phase 6. John job creation is
// also rejected before this point for unsupported attack modes
// (ValidateEngineAttackMode), so this is a defense-in-depth guard, not a
// user-reachable path.
var ErrUnsupportedAttackMode = errors.New("john: unsupported attack mode for phase 4 keyspace sizing")

const (
	// ReferenceCandidatesPerSecond is a STATIC, generic John candidate rate used
	// ONLY to size the virtual-node coordinate space at job creation, where no
	// real benchmark exists yet. It is deliberately a middle-of-the-road figure:
	// fast CPU formats (raw-md5, NT) run well above it and slow ones (bcrypt,
	// sha512crypt) well below. This is a TUNABLE FIRST CUT, not a measured speed.
	// Correctness does not depend on its accuracy — the dispatcher re-sizes every
	// chunk from the agent's real benchmark speed (sizeChunk), so an imprecise
	// value here only changes the granularity of the node space, not the work
	// that ultimately runs.
	ReferenceCandidatesPerSecond int64 = 1_000_000

	// VirtualNodeHeadroom makes the node space finer than strictly necessary (it
	// divides the per-node candidate budget), giving the allocator room to spread
	// a job across several agents and to carve sub-chunks without hitting the node
	// floor. Also tunable.
	VirtualNodeHeadroom int64 = 4

	// MinVirtualNodes / MaxVirtualNodes clamp the node TOTAL to a sane range.
	//   - The floor keeps enough nodes that a job can actually be distributed; a
	//     TOTAL of 1 is the whole job on one node and defeats the point. (For a
	//     job with fewer candidates than the floor, the effective>base invariant
	//     in VirtualNodeTotal lowers TOTAL below the floor — there is genuinely
	//     nothing more to split.)
	//   - The ceiling keeps the coordinate space small enough for the int64 chunk
	//     math and avoids an absurd number of micro-nodes on enormous masks.
	MinVirtualNodes int64 = 1_024
	MaxVirtualNodes int64 = 100_000_000

	// DefaultChunkDurationSeconds is the fallback target chunk wall-time used only
	// when the caller passes a non-positive duration. It mirrors the server's
	// default_chunk_duration fallback (resolveChunkSize) so John sizing lines up
	// with the hashcat sizer.
	DefaultChunkDurationSeconds = 900
)

// CandidateCount returns the total number of candidates a John job will try — the
// effective keyspace. It is pure Go: no john/hashcat process is run.
//
//   - wordlist (-a 0): wordlistLines × ruleCount. ruleCount may be an estimate
//     (the stored per-file rule_count; John rule expansion is not evaluated here).
//   - mask (-a 3): the mask's cardinality (see MaskKeyspace). wordlistLines and
//     ruleCount are ignored.
//
// Any other mode returns ErrUnsupportedAttackMode.
func CandidateCount(mode models.AttackMode, wordlistLines, ruleCount int64, mask string) (models.BigInt, error) {
	switch mode {
	case models.AttackModeStraight:
		return WordlistCandidates(wordlistLines, ruleCount), nil
	case models.AttackModeBruteForce:
		return MaskKeyspace(mask), nil
	default:
		return models.BigInt{}, fmt.Errorf("%w: got -a %d (only -a 0 wordlist and -a 3 mask are supported)", ErrUnsupportedAttackMode, int(mode))
	}
}

// WordlistCandidates returns lines × rules as the candidate count for a wordlist
// attack. A missing rule count collapses to the 1× (no-rules) multiplier, and a
// negative line count is treated as zero. The product is computed in big.Int
// because lines × rules can exceed int64 for large inputs.
func WordlistCandidates(lines, rules int64) models.BigInt {
	if lines < 0 {
		lines = 0
	}
	if rules < 1 {
		rules = 1
	}
	return models.NewBigInt(lines).MulInt64(rules)
}

// MaskKeyspace returns the number of candidates a mask enumerates. It mirrors the
// metachar→cardinality mapping of utils mask keyspace handling (getCharsetSize:
// ?l/?u = 26, ?d = 10, ?s = 33, ?a = 95, ?h/?H = 16 — matching hashcat), with
// one deliberate divergence: ?b. John's byte charset excludes NUL
// (0x01–0xff = 255) where hashcat's is 0x00–0xff = 256. Unlike that int64
// helper it accumulates in big.Int, so a long
// mask (e.g. ?a×10 = 95^10) cannot silently overflow into a negative/garbage
// keyspace before it feeds node sizing. Unknown metachars (custom charsets
// ?1-?4, …) and literal characters contribute no multiplier — a first-cut
// estimate, refined by the agent benchmark downstream.
func MaskKeyspace(mask string) models.BigInt {
	keyspace := big.NewInt(1)
	for i := 0; i < len(mask); {
		if mask[i] == '?' && i+1 < len(mask) {
			var mult int64
			switch mask[i+1] {
			case 'l', 'u': // lowercase / uppercase
				mult = 26
			case 'd': // digits
				mult = 10
			case 's': // special
				mult = 33
			case 'a': // all printable ASCII
				mult = 95
			case 'b': // all bytes; John excludes NUL (0x01-0xff) => 255, unlike hashcat's 256
				mult = 255
			case 'h', 'H': // hex (lower/upper)
				mult = 16
			}
			if mult > 0 {
				keyspace.Mul(keyspace, big.NewInt(mult))
			}
			i += 2
		} else {
			i++
		}
	}
	return models.BigIntFromBig(keyspace)
}

// VirtualNodeTotal maps an effective candidate count to the virtual-node TOTAL
// (the job's base_keyspace, and the denominator of every `--node=a-b/TOTAL`).
//
// TOTAL = effective / perNode, where perNode = ReferenceCandidatesPerSecond ×
// chunkDurationSeconds / VirtualNodeHeadroom is the candidate budget one node
// represents at the static reference speed. The result is clamped to
// [MinVirtualNodes, MaxVirtualNodes] so distribution stays possible and the
// coordinate space stays int64-sane.
//
// Invariant: TOTAL is always kept strictly below effective (when effective ≥ 2).
// The dispatcher treats effective ≤ base as corruption — it drives the
// proportional progress-bar coordinates and trips a loud warning — and a node
// space can never index more positions than there are candidates. For a job with
// fewer candidates than MinVirtualNodes this invariant overrides the floor.
func VirtualNodeTotal(effective models.BigInt, chunkDurationSeconds int) int64 {
	if chunkDurationSeconds <= 0 {
		chunkDurationSeconds = DefaultChunkDurationSeconds
	}
	if !effective.IsPositive() {
		// Nothing to distribute; a single node keeps base_keyspace valid (> 0)
		// without tripping the effective>base guard (which only fires for base>1).
		return 1
	}

	perNode := ReferenceCandidatesPerSecond * int64(chunkDurationSeconds) / VirtualNodeHeadroom
	if perNode < 1 {
		perNode = 1
	}

	// total = floor(effective / perNode), in big.Int (effective can be huge).
	totalBig := effective.DivInt64(perNode)

	total, ok := totalBig.Int64Checked()
	if !ok || total > MaxVirtualNodes {
		total = MaxVirtualNodes
	}
	if total < MinVirtualNodes {
		total = MinVirtualNodes
	}

	// Keep base strictly below effective. Here total ≤ MaxVirtualNodes, so if
	// effective ≤ total then effective also fits in int64 and the subtraction is
	// safe.
	if effective.CmpInt64(total) <= 0 {
		total = effective.Int64() - 1
		if total < 1 {
			total = 1
		}
	}
	return total
}
