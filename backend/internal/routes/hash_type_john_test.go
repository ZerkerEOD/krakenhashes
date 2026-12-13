package routes

import (
	"errors"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sp(s string) *string { return &s }

func TestDecodeHashTypeRequest_KeyPresence(t *testing.T) {
	// The admin edit dialog's body: no John keys at all.
	ht, keys, err := decodeHashTypeRequest([]byte(`{"id":1000,"name":"NTLM","description":"d","example":"e","is_enabled":true,"slow":false}`))
	require.NoError(t, err)
	assert.Equal(t, 1000, ht.ID)
	assert.Equal(t, "NTLM", ht.Name)
	assert.Equal(t, hashTypeJohnKeys{}, keys)

	// All keys, including explicit null/false/"".
	ht, keys, err = decodeHashTypeRequest([]byte(`{"id":1,"name":"x","john_format":null,"john_opencl_format":"","hashcat_supported":false,"john_input_kind":""}`))
	require.NoError(t, err)
	assert.Equal(t, hashTypeJohnKeys{JohnFormat: true, JohnOpenCLFormat: true, HashcatSupported: true, JohnInputKind: true}, keys)
	assert.Nil(t, ht.JohnFormat)
	require.NotNil(t, ht.JohnOpenCLFormat)
	assert.Equal(t, "", *ht.JohnOpenCLFormat)
	assert.False(t, ht.HashcatSupported)

	// Key matching follows encoding/json's case-insensitive struct matching.
	ht, keys, err = decodeHashTypeRequest([]byte(`{"id":1,"name":"x","John_Format":"nt"}`))
	require.NoError(t, err)
	assert.True(t, keys.JohnFormat)
	require.NotNil(t, ht.JohnFormat)
	assert.Equal(t, "nt", *ht.JohnFormat)
}

func TestDecodeHashTypeRequest_Errors(t *testing.T) {
	_, _, err := decodeHashTypeRequest([]byte(`{"id":1,"name":"x","hashcat_supported":null}`))
	require.Error(t, err)
	assert.True(t, errors.Is(err, errHashcatSupportedNull))

	_, _, err = decodeHashTypeRequest([]byte(`not json`))
	assert.Error(t, err)

	_, _, err = decodeHashTypeRequest([]byte(`{"id":"abc"}`))
	assert.Error(t, err)
}

func TestPrepareHashTypeJohnFields_CreateDefaults(t *testing.T) {
	// Body without John keys: hashcat_supported defaults to true, input kind to verbatim.
	ht, keys, err := decodeHashTypeRequest([]byte(`{"id":99999,"name":"New mode"}`))
	require.NoError(t, err)
	require.NoError(t, prepareHashTypeJohnFields(&ht, keys, nil))
	assert.True(t, ht.HashcatSupported)
	assert.Equal(t, models.JohnInputKindVerbatim, ht.JohnInputKind)
	assert.Nil(t, ht.JohnFormat)
	assert.Nil(t, ht.JohnOpenCLFormat)

	// Formats are trimmed; blank stored as NULL.
	ht, keys, err = decodeHashTypeRequest([]byte(`{"id":1000,"name":"NTLM","john_format":"  nt ","john_opencl_format":"  "}`))
	require.NoError(t, err)
	require.NoError(t, prepareHashTypeJohnFields(&ht, keys, nil))
	require.NotNil(t, ht.JohnFormat)
	assert.Equal(t, "nt", *ht.JohnFormat)
	assert.Nil(t, ht.JohnOpenCLFormat)

	// A valid John-only type.
	ht, keys, err = decodeHashTypeRequest([]byte(`{"id":1000001,"name":"John only","hashcat_supported":false,"john_format":"fmt"}`))
	require.NoError(t, err)
	require.NoError(t, prepareHashTypeJohnFields(&ht, keys, nil))
	assert.False(t, ht.HashcatSupported)
}

func TestPrepareHashTypeJohnFields_CreateValidation(t *testing.T) {
	bad := []string{
		// John-only id without hashcat_supported=false (absent defaults to true).
		`{"id":1000000,"name":"x","john_format":"fmt"}`,
		// hashcat_supported=false on a hashcat-range id.
		`{"id":1000,"name":"x","hashcat_supported":false,"john_format":"nt"}`,
		// hashcat_supported=false without a John format.
		`{"id":1000000,"name":"x","hashcat_supported":false}`,
		`{"id":1000000,"name":"x","hashcat_supported":false,"john_format":"   "}`,
		// Explicitly empty input kind.
		`{"id":1000,"name":"x","john_input_kind":"  "}`,
		`{"id":1000,"name":"x","john_input_kind":null}`,
	}
	for _, body := range bad {
		ht, keys, err := decodeHashTypeRequest([]byte(body))
		require.NoError(t, err, body)
		err = prepareHashTypeJohnFields(&ht, keys, nil)
		require.Error(t, err, body)
		assert.True(t, errors.Is(err, models.ErrInvalidInput), body)
	}
}

func TestPrepareHashTypeJohnFields_UpdatePreservesAbsentKeys(t *testing.T) {
	stored := &models.HashType{
		ID: 1000, Name: "NTLM", HashcatSupported: true,
		JohnFormat: sp("nt"), JohnOpenCLFormat: sp("nt-opencl"), JohnInputKind: "pwdump",
	}

	// Edit dialog body: none of the John keys. Stored values survive.
	ht, keys, err := decodeHashTypeRequest([]byte(`{"id":1000,"name":"NTLM (renamed)","is_enabled":true}`))
	require.NoError(t, err)
	require.NoError(t, prepareHashTypeJohnFields(&ht, keys, stored))
	require.NotNil(t, ht.JohnFormat)
	assert.Equal(t, "nt", *ht.JohnFormat)
	require.NotNil(t, ht.JohnOpenCLFormat)
	assert.Equal(t, "nt-opencl", *ht.JohnOpenCLFormat)
	assert.True(t, ht.HashcatSupported)
	assert.Equal(t, "pwdump", ht.JohnInputKind)
	assert.Equal(t, "NTLM (renamed)", ht.Name, "pre-existing fields still come from the body")

	// Explicit null clears a format; other absent keys are preserved.
	ht, keys, err = decodeHashTypeRequest([]byte(`{"id":1000,"name":"NTLM","john_opencl_format":null}`))
	require.NoError(t, err)
	require.NoError(t, prepareHashTypeJohnFields(&ht, keys, stored))
	require.NotNil(t, ht.JohnFormat)
	assert.Equal(t, "nt", *ht.JohnFormat)
	assert.Nil(t, ht.JohnOpenCLFormat, "explicit null clears")
	assert.Equal(t, "pwdump", ht.JohnInputKind)

	// Explicit empty string also clears (stored as NULL).
	ht, keys, err = decodeHashTypeRequest([]byte(`{"id":1000,"name":"NTLM","john_format":""}`))
	require.NoError(t, err)
	require.NoError(t, prepareHashTypeJohnFields(&ht, keys, stored))
	assert.Nil(t, ht.JohnFormat)

	// Explicit values replace stored ones.
	ht, keys, err = decodeHashTypeRequest([]byte(`{"id":1000,"name":"NTLM","john_format":"nt2","john_input_kind":"verbatim"}`))
	require.NoError(t, err)
	require.NoError(t, prepareHashTypeJohnFields(&ht, keys, stored))
	assert.Equal(t, "nt2", *ht.JohnFormat)
	assert.Equal(t, "verbatim", ht.JohnInputKind)
}

func TestPrepareHashTypeJohnFields_UpdateJohnOnly(t *testing.T) {
	stored := &models.HashType{
		ID: 1000005, Name: "John only", HashcatSupported: false,
		JohnFormat: sp("fmt"), JohnInputKind: "verbatim",
	}

	// Absent hashcat_supported keeps the stored false, so the edit stays valid.
	ht, keys, err := decodeHashTypeRequest([]byte(`{"id":1000005,"name":"John only v2"}`))
	require.NoError(t, err)
	require.NoError(t, prepareHashTypeJohnFields(&ht, keys, stored))
	assert.False(t, ht.HashcatSupported)

	// Explicit false is honoured (not mistaken for absent).
	ht, keys, err = decodeHashTypeRequest([]byte(`{"id":1000005,"name":"x","hashcat_supported":false}`))
	require.NoError(t, err)
	require.NoError(t, prepareHashTypeJohnFields(&ht, keys, stored))
	assert.False(t, ht.HashcatSupported)

	// Clearing the John format of a John-only type is rejected.
	ht, keys, err = decodeHashTypeRequest([]byte(`{"id":1000005,"name":"x","john_format":null}`))
	require.NoError(t, err)
	err = prepareHashTypeJohnFields(&ht, keys, stored)
	require.Error(t, err)
	assert.True(t, errors.Is(err, models.ErrInvalidInput))

	// Claiming hashcat support in the John-only range is rejected.
	ht, keys, err = decodeHashTypeRequest([]byte(`{"id":1000005,"name":"x","hashcat_supported":true}`))
	require.NoError(t, err)
	require.Error(t, prepareHashTypeJohnFields(&ht, keys, stored))
}

func TestPrepareHashTypeJohnFields_UpdateExplicitFalseOnHashcatType(t *testing.T) {
	stored := &models.HashType{ID: 1000, Name: "NTLM", HashcatSupported: true, JohnInputKind: "verbatim"}
	// Explicit false on a hashcat-range id is rejected rather than ignored.
	ht, keys, err := decodeHashTypeRequest([]byte(`{"id":1000,"name":"NTLM","hashcat_supported":false,"john_format":"nt"}`))
	require.NoError(t, err)
	require.Error(t, prepareHashTypeJohnFields(&ht, keys, stored))
}
