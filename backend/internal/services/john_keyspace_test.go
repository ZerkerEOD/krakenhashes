package services

import (
	"context"
	"errors"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/john"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
)

// TestCalculateKeyspaceDetailed_JohnMaskBypassesHashcat proves the John branch in
// calculateKeyspaceDetailed sizes a mask (-a 3) job with NO hashcat machinery:
// the service has a nil binaryManager and nil repositories, so if the call fell
// through to the hashcat --keyspace path it would panic resolving the binary.
// A clean, correct result is therefore proof that John bypassed it entirely.
func TestCalculateKeyspaceDetailed_JohnMaskBypassesHashcat(t *testing.T) {
	s := &JobExecutionService{} // no binaryManager, no repos
	preset := &models.PresetJob{
		Name:             "john-mask",
		Engine:           models.BinaryTypeJohn,
		AttackMode:       models.AttackModeBruteForce,
		Mask:             "?d?d?d?d", // 10^4 candidates
		ChunkSizeSeconds: 900,        // resolveChunkSize returns this without touching any repo
	}

	res, err := s.calculateKeyspaceDetailed(context.Background(), preset, &models.HashList{ID: 1})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.isAccurate {
		t.Fatalf("John keyspace must be marked accurate at creation (forced-benchmark gate)")
	}
	if res.base == nil || res.effective == nil {
		t.Fatalf("base/effective must be set, got base=%v effective=%v", res.base, res.effective)
	}
	if res.effective.String() != "10000" {
		t.Fatalf("effective candidates = %s, want 10000 (10^4)", res.effective.String())
	}
	// base is the virtual-node TOTAL. 10^4 candidates fall below the node floor,
	// so TOTAL clamps up to MinVirtualNodes — but must stay strictly below
	// effective to keep the dispatcher's effective>base invariant.
	if *res.base != john.MinVirtualNodes {
		t.Fatalf("base (virtual nodes) = %d, want floor %d", *res.base, john.MinVirtualNodes)
	}
	if res.effective.CmpInt64(*res.base) <= 0 {
		t.Fatalf("effective (%s) must be strictly greater than base (%d)", res.effective.String(), *res.base)
	}
	if res.baseEstimated {
		t.Fatalf("John base is a sized node count, not a timed-out estimate; baseEstimated must be false")
	}
}

// TestCalculateKeyspaceDetailed_JohnWordlistSizing is not run here because the
// wordlist (-a 0) path needs DB-backed line/rule counts; the pure wordlist×rules
// math is covered in the john package's unit tests. The mask path above exercises
// the full services wiring without a database.

// TestCalculateKeyspaceDetailed_JohnBigMaskNodeTotal checks a mask large enough to
// exceed the node floor gets a proportionally larger node TOTAL (distribution
// granularity scales with the job), still with no execution.
func TestCalculateKeyspaceDetailed_JohnBigMaskNodeTotal(t *testing.T) {
	s := &JobExecutionService{}
	preset := &models.PresetJob{
		Name:             "john-big-mask",
		Engine:           models.BinaryTypeJohn,
		AttackMode:       models.AttackModeBruteForce,
		Mask:             "?a?a?a?a?a?a", // 95^6 = 735,091,890,625
		ChunkSizeSeconds: 900,
	}
	res, err := s.calculateKeyspaceDetailed(context.Background(), preset, &models.HashList{ID: 1})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.effective.String() != "735091890625" {
		t.Fatalf("effective = %s, want 735091890625", res.effective.String())
	}
	// perNode = 1e6*900/4 = 2.25e8; floor(735091890625 / 2.25e8) = 3267.
	if *res.base != 3267 {
		t.Fatalf("base (virtual nodes) = %d, want 3267", *res.base)
	}
	if *res.base <= 1 {
		t.Fatalf("node TOTAL must be >1 for distribution, got %d", *res.base)
	}
}

// TestCalculateKeyspaceDetailed_JohnUnsupportedMode confirms a John attack mode
// outside Phase 4's scope (wordlist/mask) is rejected with a clear error rather
// than silently sized.
func TestCalculateKeyspaceDetailed_JohnUnsupportedMode(t *testing.T) {
	s := &JobExecutionService{}
	preset := &models.PresetJob{
		Name:             "john-hybrid",
		Engine:           models.BinaryTypeJohn,
		AttackMode:       models.AttackModeHybridWordlistMask, // -a 6, not supported in phase 4
		Mask:             "?d",
		ChunkSizeSeconds: 900,
	}
	_, err := s.calculateKeyspaceDetailed(context.Background(), preset, &models.HashList{ID: 1})
	if err == nil {
		t.Fatalf("expected an unsupported-mode error, got nil")
	}
	if !errors.Is(err, john.ErrUnsupportedAttackMode) {
		t.Fatalf("expected ErrUnsupportedAttackMode, got %v", err)
	}
}
