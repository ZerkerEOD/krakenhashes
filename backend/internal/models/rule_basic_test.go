package models

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// RuleBasic must expose rule_type so the preset/job forms can filter the rule
// list by the selected engine.
func TestRuleBasic_CarriesRuleType(t *testing.T) {
	b, err := json.Marshal(RuleBasic{ID: 7, Name: "best64", RuleType: string(RuleTypeJohn)})
	require.NoError(t, err)

	var m map[string]interface{}
	require.NoError(t, json.Unmarshal(b, &m))

	require.Contains(t, m, "rule_type")
	assert.Equal(t, "john", m["rule_type"])
}
