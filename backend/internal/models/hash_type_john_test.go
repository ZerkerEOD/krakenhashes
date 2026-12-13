package models

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func strPtr(s string) *string { return &s }

func TestHashType_NormalizeJohnFields(t *testing.T) {
	h := HashType{
		JohnFormat:       strPtr("  nt \t"),
		JohnOpenCLFormat: strPtr("   "),
		JohnInputKind:    "  verbatim ",
	}
	h.NormalizeJohnFields()
	require.NotNil(t, h.JohnFormat)
	assert.Equal(t, "nt", *h.JohnFormat)
	assert.Nil(t, h.JohnOpenCLFormat, "blank format is stored as NULL")
	assert.Equal(t, "verbatim", h.JohnInputKind)

	h = HashType{}
	h.NormalizeJohnFields()
	assert.Nil(t, h.JohnFormat)
	assert.Nil(t, h.JohnOpenCLFormat)
	assert.Equal(t, "", h.JohnInputKind)
}

func TestHashType_ValidateJohnFields(t *testing.T) {
	cases := []struct {
		name    string
		ht      HashType
		wantErr bool
	}{
		{"hashcat mode, defaults", HashType{ID: 1000, HashcatSupported: true, JohnInputKind: "verbatim"}, false},
		{"hashcat mode with john formats", HashType{ID: 1000, HashcatSupported: true, JohnFormat: strPtr("nt"), JohnOpenCLFormat: strPtr("nt-opencl"), JohnInputKind: "verbatim"}, false},
		{"hashcat mode 0", HashType{ID: 0, HashcatSupported: true, JohnInputKind: "verbatim"}, false},
		{"john-only, valid", HashType{ID: JohnOnlyHashTypeIDBase, HashcatSupported: false, JohnFormat: strPtr("some-format"), JohnInputKind: "verbatim"}, false},
		{"john-only id above base, valid", HashType{ID: JohnOnlyHashTypeIDBase + 42, HashcatSupported: false, JohnFormat: strPtr("x"), JohnInputKind: "pwdump"}, false},
		{"not hashcat supported below base", HashType{ID: JohnOnlyHashTypeIDBase - 1, HashcatSupported: false, JohnFormat: strPtr("nt"), JohnInputKind: "verbatim"}, true},
		{"not hashcat supported without john format", HashType{ID: JohnOnlyHashTypeIDBase, HashcatSupported: false, JohnInputKind: "verbatim"}, true},
		{"not hashcat supported with empty john format", HashType{ID: JohnOnlyHashTypeIDBase, HashcatSupported: false, JohnFormat: strPtr(""), JohnInputKind: "verbatim"}, true},
		{"john-only range claiming hashcat", HashType{ID: JohnOnlyHashTypeIDBase, HashcatSupported: true, JohnFormat: strPtr("x"), JohnInputKind: "verbatim"}, true},
		{"empty input kind", HashType{ID: 1000, HashcatSupported: true, JohnInputKind: ""}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.ht.ValidateJohnFields()
			if tc.wantErr {
				require.Error(t, err)
				assert.True(t, errors.Is(err, ErrInvalidInput), "validation errors wrap ErrInvalidInput")
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestHashType_HasJohnFormat(t *testing.T) {
	assert.False(t, (&HashType{}).HasJohnFormat())
	assert.False(t, (&HashType{JohnFormat: strPtr("  ")}).HasJohnFormat())
	assert.True(t, (&HashType{JohnFormat: strPtr("nt")}).HasJohnFormat())
}
