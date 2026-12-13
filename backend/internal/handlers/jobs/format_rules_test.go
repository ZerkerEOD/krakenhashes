package jobs

import (
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// formatRules must carry rule_type so the create form can filter the rule list
// by the selected engine (hashcat vs john), mirroring formatBinaries' "type".
func TestFormatRules_IncludesRuleType(t *testing.T) {
	rules := []*models.Rule{
		{ID: 1, Name: "best64", RuleCount: 64, RuleType: string(models.RuleTypeHashcat)},
		{ID: 2, Name: "jumbo", RuleCount: 100, RuleType: string(models.RuleTypeJohn)},
	}

	out := formatRules(rules)
	require.Len(t, out, 2)

	assert.Equal(t, 1, out[0]["id"])
	assert.Equal(t, "best64", out[0]["name"])
	assert.Equal(t, int64(64), out[0]["rule_count"])
	assert.Equal(t, "hashcat", out[0]["rule_type"])

	assert.Equal(t, "john", out[1]["rule_type"])
}
