package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEngineOptions_ValueScanRoundTrip(t *testing.T) {
	cases := []EngineOptions{
		{},
		{JohnCompute: JohnComputeOpenCL},
		{JohnCompute: JohnComputeCPU},
	}
	for _, in := range cases {
		v, err := in.Value()
		require.NoError(t, err)

		// lib/pq hands JSONB back as []byte; also accept string.
		var fromBytes EngineOptions
		require.NoError(t, fromBytes.Scan(v))
		assert.Equal(t, in, fromBytes)

		var fromString EngineOptions
		require.NoError(t, fromString.Scan(string(v.([]byte))))
		assert.Equal(t, in, fromString)
	}
}

func TestEngineOptions_ValueEmptyIsObject(t *testing.T) {
	// The column is NOT NULL DEFAULT '{}', so empty options must serialize to
	// an empty JSON object, never to NULL.
	v, err := EngineOptions{}.Value()
	require.NoError(t, err)
	assert.Equal(t, []byte("{}"), v)

	v, err = EngineOptions{JohnCompute: "cpu"}.Value()
	require.NoError(t, err)
	assert.JSONEq(t, `{"john_compute":"cpu"}`, string(v.([]byte)))
}

func TestEngineOptions_ScanNullAndEmpty(t *testing.T) {
	o := EngineOptions{JohnCompute: "cpu"}
	require.NoError(t, o.Scan(nil))
	assert.True(t, o.IsEmpty(), "NULL scans as empty and clears previous contents")

	o = EngineOptions{JohnCompute: "cpu"}
	require.NoError(t, o.Scan([]byte{}))
	assert.True(t, o.IsEmpty(), "empty bytes scan as empty")

	o = EngineOptions{JohnCompute: "cpu"}
	require.NoError(t, o.Scan([]byte(`{"john_compute":"opencl"}`)))
	assert.Equal(t, EngineOptions{JohnCompute: "opencl"}, o, "scan replaces, does not merge")
}

func TestEngineOptions_ScanErrors(t *testing.T) {
	var o EngineOptions
	assert.Error(t, o.Scan(42), "unsupported source type")
	assert.Error(t, o.Scan([]byte(`not json`)), "malformed JSON")
}

func TestEngineOptions_IsEmpty(t *testing.T) {
	assert.True(t, EngineOptions{}.IsEmpty())
	assert.False(t, EngineOptions{JohnCompute: "auto"}.IsEmpty())
}

func TestNormalizeEngine(t *testing.T) {
	assert.Equal(t, BinaryTypeHashcat, NormalizeEngine(""))
	assert.Equal(t, BinaryTypeHashcat, NormalizeEngine(BinaryTypeHashcat))
	assert.Equal(t, BinaryTypeJohn, NormalizeEngine(BinaryTypeJohn))
	assert.Equal(t, BinaryType("bogus"), NormalizeEngine("bogus"), "only empty is rewritten; validation rejects the rest")
}
