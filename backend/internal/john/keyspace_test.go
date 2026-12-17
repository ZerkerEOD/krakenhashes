package john

import (
	"errors"
	"math/big"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
)

func bi(i int64) models.BigInt { return models.NewBigInt(i) }

func TestWordlistCandidates(t *testing.T) {
	cases := []struct {
		name  string
		lines int64
		rules int64
		want  string
	}{
		{"no rules collapses to 1x", 1000, 0, "1000"},
		{"negative rules collapses to 1x", 1000, -5, "1000"},
		{"negative lines treated as zero", -3, 4, "0"},
		{"lines times rules", 1000, 64, "64000"},
		{"single line single rule", 1, 1, "1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := WordlistCandidates(c.lines, c.rules)
			if got.String() != c.want {
				t.Fatalf("WordlistCandidates(%d,%d)=%s want %s", c.lines, c.rules, got.String(), c.want)
			}
		})
	}
}

func TestWordlistCandidatesExceedsInt64(t *testing.T) {
	// 10^10 lines × 10^10 rules = 10^20, well beyond int64 (~9.2*10^18).
	got := WordlistCandidates(10_000_000_000, 10_000_000_000)
	want, _ := new(big.Int).SetString("100000000000000000000", 10)
	if got.Big().Cmp(want) != 0 {
		t.Fatalf("got %s want %s", got.String(), want.String())
	}
}

func TestMaskKeyspace(t *testing.T) {
	cases := []struct {
		mask string
		want string
	}{
		{"", "1"},
		{"?l", "26"},
		{"?u", "26"},
		{"?d", "10"},
		{"?s", "33"},
		{"?a", "95"},
		{"?b", "255"},              // John byte charset excludes NUL (0x01-0xff)
		{"?h", "16"},               // lowercase hex
		{"?H", "16"},               // uppercase hex
		{"?b?b?b?b", "4228250625"}, // 255^4
		{"?l?l?l", "17576"},        // 26^3
		{"?d?d?d?d", "10000"},      // 10^4
		{"?u?l?l?d?d", "1757600"},  // 26*26*26*10*10
		{"abc?d", "10"},            // literal chars contribute nothing
		{"?1?2", "1"},              // unknown custom-charset metachars contribute nothing
		{"?", "1"},                 // trailing '?' with no following char
	}
	for _, c := range cases {
		t.Run(c.mask, func(t *testing.T) {
			got := MaskKeyspace(c.mask)
			if got.String() != c.want {
				t.Fatalf("MaskKeyspace(%q)=%s want %s", c.mask, got.String(), c.want)
			}
		})
	}
}

func TestMaskKeyspaceNoOverflow(t *testing.T) {
	// 95^10 overflows int64; big.Int must carry it exactly.
	got := MaskKeyspace("?a?a?a?a?a?a?a?a?a?a")
	want := new(big.Int).Exp(big.NewInt(95), big.NewInt(10), nil)
	if got.Big().Cmp(want) != 0 {
		t.Fatalf("got %s want %s", got.String(), want.String())
	}
	if got.Big().Sign() <= 0 {
		t.Fatalf("overflowed to non-positive: %s", got.String())
	}
}

func TestCandidateCount(t *testing.T) {
	// Wordlist mode: lines × rules.
	got, err := CandidateCount(models.AttackModeStraight, 5000, 10, "ignored")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got.String() != "50000" {
		t.Fatalf("wordlist got %s want 50000", got.String())
	}

	// Mask mode: mask cardinality, line/rule args ignored.
	got, err = CandidateCount(models.AttackModeBruteForce, 999, 999, "?d?d?d")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got.String() != "1000" {
		t.Fatalf("mask got %s want 1000", got.String())
	}
}

func TestCandidateCountUnsupportedModes(t *testing.T) {
	for _, mode := range []models.AttackMode{
		models.AttackModeCombination,
		models.AttackModeHybridWordlistMask,
		models.AttackModeHybridMaskWordlist,
		models.AttackModeAssociation,
	} {
		if _, err := CandidateCount(mode, 1, 1, "?d"); !errors.Is(err, ErrUnsupportedAttackMode) {
			t.Fatalf("mode %d: want ErrUnsupportedAttackMode, got %v", mode, err)
		}
	}
}

func TestVirtualNodeTotalInvariants(t *testing.T) {
	// For a spread of effective counts, TOTAL must be in a sane range and keep
	// effective > base whenever effective >= 2.
	effs := []int64{1, 2, 3, 100, 1000, 1024, 5000, 1_000_000, 1_000_000_000}
	for _, e := range effs {
		total := VirtualNodeTotal(bi(e), 900)
		if total < 1 {
			t.Fatalf("effective=%d: total=%d must be >= 1", e, total)
		}
		if total > MaxVirtualNodes {
			t.Fatalf("effective=%d: total=%d exceeds max", e, total)
		}
		if e >= 2 && total >= e {
			t.Fatalf("effective=%d: total=%d must be strictly below effective", e, total)
		}
	}
}

func TestVirtualNodeTotalNeverOneForDistributableJob(t *testing.T) {
	// A job with plenty of candidates must get a node space big enough to
	// distribute — never collapsed to 1.
	total := VirtualNodeTotal(bi(1_000_000_000), 900)
	if total <= 1 {
		t.Fatalf("got total=%d, want a distributable node count (>1)", total)
	}
}

func TestVirtualNodeTotalClampsToFloor(t *testing.T) {
	// A medium job (effective above the floor but below floor×perNode) pins to
	// the Min floor.
	total := VirtualNodeTotal(bi(5_000_000), 900)
	if total != MinVirtualNodes {
		t.Fatalf("got total=%d, want floor %d", total, MinVirtualNodes)
	}
}

func TestVirtualNodeTotalClampsToCeiling(t *testing.T) {
	// A huge mask (95^12) must clamp at the ceiling, not blow up the coordinate
	// space.
	huge := models.BigIntFromBig(new(big.Int).Exp(big.NewInt(95), big.NewInt(12), nil))
	total := VirtualNodeTotal(huge, 900)
	if total != MaxVirtualNodes {
		t.Fatalf("got total=%d, want ceiling %d", total, MaxVirtualNodes)
	}
}

func TestVirtualNodeTotalTinyJobs(t *testing.T) {
	// effective=1 -> base must be 1 (nothing to split) and must NOT exceed it.
	if got := VirtualNodeTotal(bi(1), 900); got != 1 {
		t.Fatalf("effective=1: got %d want 1", got)
	}
	// effective=2 -> base=1 (strictly below effective, tripwire silent).
	if got := VirtualNodeTotal(bi(2), 900); got != 1 {
		t.Fatalf("effective=2: got %d want 1", got)
	}
	// Non-positive effective -> 1 (valid base, no distribution).
	if got := VirtualNodeTotal(bi(0), 900); got != 1 {
		t.Fatalf("effective=0: got %d want 1", got)
	}
}

func TestVirtualNodeTotalZeroChunkDurationFallsBack(t *testing.T) {
	// A non-positive chunk duration must not divide by zero; it falls back to the
	// default and still returns a valid total.
	a := VirtualNodeTotal(bi(1_000_000_000), 0)
	b := VirtualNodeTotal(bi(1_000_000_000), DefaultChunkDurationSeconds)
	if a != b {
		t.Fatalf("zero chunk duration (%d) should match default (%d)", a, b)
	}
}
