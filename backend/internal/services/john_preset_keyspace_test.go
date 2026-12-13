package services

import (
	"context"
	"strconv"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCalculateKeyspaceForPresetJob_JohnMaskBypassesHashcat proves the John branch
// in CalculateKeyspaceForPresetJob sizes a mask (-a 3) preset with NO hashcat
// machinery: the service has a nil binaryManager and nil repositories, so if the
// call fell through to the hashcat --keyspace path it would panic resolving the
// binary. A clean, correct result is therefore proof that John bypassed it entirely
// (mask mode needs no DB-backed line/rule counts, and ChunkSizeSeconds=900 makes
// resolveChunkSize return without touching systemSettingsRepo).
func TestCalculateKeyspaceForPresetJob_JohnMaskBypassesHashcat(t *testing.T) {
	s := &adminPresetJobService{} // no binaryManager, no repos
	preset := &models.PresetJob{
		Name:             "john-mask-preset",
		Engine:           models.BinaryTypeJohn,
		AttackMode:       models.AttackModeBruteForce,
		Mask:             "?d?d?d?d", // 10^4 candidates
		ChunkSizeSeconds: 900,
	}

	base, err := s.CalculateKeyspaceForPresetJob(context.Background(), preset)
	require.NoError(t, err)
	require.NotNil(t, base, "John preset must return a non-nil base keyspace")
	assert.Greater(t, *base, int64(0), "base (virtual-node total) must be positive")
	assert.True(t, preset.IsAccurateKeyspace, "John keyspace is flagged accurate at creation (forced-benchmark gate)")
	require.NotNil(t, preset.EffectiveKeyspace, "effective keyspace must be set")
	assert.Equal(t, "10000", preset.EffectiveKeyspace.String(), "effective = 10^4 for ?d?d?d?d")
	assert.GreaterOrEqual(t, preset.MultiplicationFactor, int64(1), "multiplication factor is clamped to >= 1")
}

// TestCalculateKeyspaceForPresetJob_JohnWordlistSizing exercises the wordlist (-a 0)
// John branch, which needs DB-backed line and rule counts. It seeds a verified
// wordlist (1000 words) and a verified rule (5 rules) and asserts the branch sizes
// the preset without a hashcat binary: effective = 1000 x 5 = 5000, a positive base,
// accurate flag set, and a multiplier >= 1. Skipped in -short mode / when no test
// database is reachable, like the other DB-backed services tests.
func TestCalculateKeyspaceForPresetJob_JohnWordlistSizing(t *testing.T) {
	database := requireCompletionTestDB(t) // skips in -short mode or without a DB
	ctx := context.Background()

	owner := testutil.CreateTestUser(t, database,
		"johnks-"+uuid.NewString()[:8], "johnks-"+uuid.NewString()[:8]+"@test.local",
		testutil.DefaultTestPassword, "user").ID

	var wlID int
	if err := database.QueryRowContext(ctx, `
		INSERT INTO wordlists (name, description, wordlist_type, format, file_name, md5_hash,
			file_size, word_count, created_by, verification_status)
		VALUES ($1, '', 'general', 'plaintext', $2, $3, 1, 1000, $4, 'verified')
		RETURNING id`,
		"wl-"+uuid.NewString()[:8], "general/john-ks.txt", uuid.NewString()[:32], owner,
	).Scan(&wlID); err != nil {
		t.Fatalf("seed wordlist: %v", err)
	}
	t.Cleanup(func() { _, _ = database.ExecContext(ctx, `DELETE FROM wordlists WHERE id = $1`, wlID) })

	var ruleID int
	if err := database.QueryRowContext(ctx, `
		INSERT INTO rules (name, rule_type, file_name, md5_hash, file_size, rule_count,
			created_by, verification_status)
		VALUES ($1, 'hashcat', $2, $3, 1, 5, $4, 'verified')
		RETURNING id`,
		"rule-"+uuid.NewString()[:8], "hashcat/john-ks.rule", uuid.NewString()[:32], owner,
	).Scan(&ruleID); err != nil {
		t.Fatalf("seed rule: %v", err)
	}
	t.Cleanup(func() { _, _ = database.ExecContext(ctx, `DELETE FROM rules WHERE id = $1`, ruleID) })

	s := &adminPresetJobService{
		systemSettingsRepo: repository.NewSystemSettingsRepository(database),
		fileRepo:           repository.NewFileRepository(database, t.TempDir()),
		dataDirectory:      t.TempDir(),
	}

	preset := &models.PresetJob{
		Name:             "john-wordlist-preset",
		Engine:           models.BinaryTypeJohn,
		AttackMode:       models.AttackModeStraight,
		WordlistIDs:      []string{strconv.Itoa(wlID)},
		RuleIDs:          []string{strconv.Itoa(ruleID)},
		ChunkSizeSeconds: 900,
	}

	base, err := s.CalculateKeyspaceForPresetJob(ctx, preset)
	require.NoError(t, err)
	require.NotNil(t, base, "John wordlist preset must return a non-nil base keyspace")
	assert.Greater(t, *base, int64(0), "base (virtual-node total) must be positive")
	assert.True(t, preset.IsAccurateKeyspace, "John keyspace is flagged accurate at creation")
	require.NotNil(t, preset.EffectiveKeyspace, "effective keyspace must be set")
	assert.Equal(t, "5000", preset.EffectiveKeyspace.String(), "effective = 1000 words x 5 rules")
	assert.GreaterOrEqual(t, preset.MultiplicationFactor, int64(1), "multiplication factor is clamped to >= 1")
}
