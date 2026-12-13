package v1

import (
	"encoding/json"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The v1 job responses must carry engine + engine_options so clients can tell a
// john job from a hashcat one. The fields are additive; a hashcat job serializes
// engine:"hashcat" with empty ({}) engine_options.
func TestJobSummary_CarriesEngineFields(t *testing.T) {
	b, err := json.Marshal(JobSummary{Engine: "hashcat"})
	require.NoError(t, err)

	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(b, &m))

	require.Contains(t, m, "engine")
	require.Contains(t, m, "engine_options")
	assert.JSONEq(t, `"hashcat"`, string(m["engine"]))
	assert.JSONEq(t, `{}`, string(m["engine_options"]))
}

func TestJobStatusResponse_CarriesEngineFields(t *testing.T) {
	b, err := json.Marshal(JobStatusResponse{
		Engine:        "john",
		EngineOptions: models.EngineOptions{JohnCompute: "opencl"},
	})
	require.NoError(t, err)

	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(b, &m))

	require.Contains(t, m, "engine")
	require.Contains(t, m, "engine_options")
	assert.JSONEq(t, `"john"`, string(m["engine"]))
	assert.JSONEq(t, `{"john_compute":"opencl"}`, string(m["engine_options"]))
}
