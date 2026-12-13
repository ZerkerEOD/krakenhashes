package services

import (
	"context"
	"errors"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// johnAvailableFunc returns a JohnAvailabilityFunc that always reports the given
// availability and no error, standing in for the binary-presence check.
func johnAvailableFunc(available bool) JohnAvailabilityFunc {
	return func(context.Context) (bool, error) { return available, nil }
}

func TestValidateJobEngine(t *testing.T) {
	ntFormat := "nt"
	empty := ""
	hashcatType := &models.HashType{ID: 1000, Name: "NTLM", HashcatSupported: true, JohnFormat: &ntFormat}
	hashcatNoJohn := &models.HashType{ID: 0, Name: "MD5", HashcatSupported: true}
	hashcatEmptyJohn := &models.HashType{ID: 0, Name: "MD5", HashcatSupported: true, JohnFormat: &empty}
	johnOnlyType := &models.HashType{ID: models.JohnOnlyHashTypeIDBase, Name: "John-only", HashcatSupported: false, JohnFormat: &ntFormat}

	cases := []struct {
		name          string
		johnAvailable bool // whether a verified John binary is registered
		engine        models.BinaryType
		opts          models.EngineOptions
		hashType      *models.HashType
		wantErr       string // substring; empty means no error
	}{
		// hashcat
		{"empty engine is hashcat", false, "", models.EngineOptions{}, hashcatType, ""},
		{"hashcat, no hash type", false, models.BinaryTypeHashcat, models.EngineOptions{}, nil, ""},
		{"hashcat, supported type", false, models.BinaryTypeHashcat, models.EngineOptions{}, hashcatNoJohn, ""},
		{"hashcat with options", false, models.BinaryTypeHashcat, models.EngineOptions{JohnCompute: "cpu"}, hashcatType, "engine_options must be empty"},
		{"empty engine with options", false, "", models.EngineOptions{JohnCompute: "cpu"}, nil, "engine_options must be empty"},
		{"hashcat on john-only type", false, models.BinaryTypeHashcat, models.EngineOptions{}, johnOnlyType, "not supported by hashcat"},
		{"hashcat on john-only type, john enabled", true, "", models.EngineOptions{}, johnOnlyType, "not supported by hashcat"},

		// invalid engine
		{"unknown engine", false, "mdxfind", models.EngineOptions{}, nil, "invalid engine"},
		{"engine is case-sensitive", true, "John", models.EngineOptions{}, nil, "invalid engine"},

		// john, no binary registered (unavailable)
		{"john unavailable", false, models.BinaryTypeJohn, models.EngineOptions{}, hashcatType, "no John binary has been registered"},
		{"john unavailable, no hash type", false, models.BinaryTypeJohn, models.EngineOptions{JohnCompute: "opencl"}, nil, "no John binary has been registered"},
		{"john unavailable, bad compute reported first", false, models.BinaryTypeJohn, models.EngineOptions{JohnCompute: "gpu"}, nil, "invalid john_compute"},

		// john, verified binary registered (available)
		{"john enabled, type with format", true, models.BinaryTypeJohn, models.EngineOptions{}, hashcatType, ""},
		{"john enabled, john-only type", true, models.BinaryTypeJohn, models.EngineOptions{}, johnOnlyType, ""},
		{"john enabled, no hash type (preset)", true, models.BinaryTypeJohn, models.EngineOptions{}, nil, ""},
		{"john enabled, compute auto", true, models.BinaryTypeJohn, models.EngineOptions{JohnCompute: "auto"}, hashcatType, ""},
		{"john enabled, compute cpu", true, models.BinaryTypeJohn, models.EngineOptions{JohnCompute: "cpu"}, hashcatType, ""},
		{"john enabled, compute opencl", true, models.BinaryTypeJohn, models.EngineOptions{JohnCompute: "opencl"}, hashcatType, ""},
		{"john enabled, bad compute", true, models.BinaryTypeJohn, models.EngineOptions{JohnCompute: "OpenCL"}, hashcatType, "invalid john_compute"},
		{"john enabled, type without format", true, models.BinaryTypeJohn, models.EngineOptions{}, hashcatNoJohn, "has no John format"},
		{"john enabled, type with empty format", true, models.BinaryTypeJohn, models.EngineOptions{}, hashcatEmptyJohn, "has no John format"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateJobEngine(context.Background(), tc.engine, tc.opts, tc.hashType, johnAvailableFunc(tc.johnAvailable))
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			assert.True(t, errors.Is(err, models.ErrInvalidInput), "engine errors wrap models.ErrInvalidInput so handlers answer 400")
		})
	}
}

func TestValidateEngineAttackMode(t *testing.T) {
	cases := []struct {
		name    string
		engine  models.BinaryType
		mode    models.AttackMode
		wantErr bool
	}{
		// hashcat: every attack mode is allowed, exactly as today.
		{"hashcat wordlist", models.BinaryTypeHashcat, models.AttackModeStraight, false},
		{"hashcat combinator", models.BinaryTypeHashcat, models.AttackModeCombination, false},
		{"hashcat mask", models.BinaryTypeHashcat, models.AttackModeBruteForce, false},
		{"hashcat hybrid wl+mask", models.BinaryTypeHashcat, models.AttackModeHybridWordlistMask, false},
		{"hashcat hybrid mask+wl", models.BinaryTypeHashcat, models.AttackModeHybridMaskWordlist, false},
		{"hashcat association", models.BinaryTypeHashcat, models.AttackModeAssociation, false},
		// empty engine normalizes to hashcat: also unrestricted.
		{"empty engine combinator", "", models.AttackModeCombination, false},
		{"empty engine association", "", models.AttackModeAssociation, false},

		// john: only wordlist (0) and mask (3) are accepted.
		{"john wordlist", models.BinaryTypeJohn, models.AttackModeStraight, false},
		{"john mask", models.BinaryTypeJohn, models.AttackModeBruteForce, false},
		{"john combinator rejected", models.BinaryTypeJohn, models.AttackModeCombination, true},
		{"john hybrid wl+mask rejected", models.BinaryTypeJohn, models.AttackModeHybridWordlistMask, true},
		{"john hybrid mask+wl rejected", models.BinaryTypeJohn, models.AttackModeHybridMaskWordlist, true},
		{"john association rejected", models.BinaryTypeJohn, models.AttackModeAssociation, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateEngineAttackMode(tc.engine, tc.mode)
			if !tc.wantErr {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.True(t, errors.Is(err, models.ErrInvalidInput), "attack-mode errors wrap models.ErrInvalidInput so handlers answer 400")
		})
	}
}

func TestValidateEngineIncrement(t *testing.T) {
	cases := []struct {
		name          string
		engine        models.BinaryType
		incrementMode string
		wantErr       bool
	}{
		// hashcat: every increment mode is allowed, exactly as today.
		{"hashcat off", models.BinaryTypeHashcat, "off", false},
		{"hashcat increment", models.BinaryTypeHashcat, "increment", false},
		{"hashcat increment_inverse", models.BinaryTypeHashcat, "increment_inverse", false},
		{"hashcat empty", models.BinaryTypeHashcat, "", false},
		// empty engine normalizes to hashcat: also unrestricted.
		{"empty engine increment", "", "increment", false},
		{"empty engine increment_inverse", "", "increment_inverse", false},

		// john: only "" and "off" are accepted; increment is unsupported this release.
		{"john empty", models.BinaryTypeJohn, "", false},
		{"john off", models.BinaryTypeJohn, "off", false},
		{"john increment rejected", models.BinaryTypeJohn, "increment", true},
		{"john increment_inverse rejected", models.BinaryTypeJohn, "increment_inverse", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateEngineIncrement(tc.engine, tc.incrementMode)
			if !tc.wantErr {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.True(t, errors.Is(err, models.ErrInvalidInput), "increment errors wrap models.ErrInvalidInput so handlers answer 400")
		})
	}
}

// The attack-mode gate is a pure capability check on what the John executor can
// run; it does not depend on whether John is currently available (binary
// presence). An unsupported mode is rejected and a supported one accepted
// regardless, since ValidateEngineAttackMode never consults the binary store.
func TestValidateEngineAttackMode_IndependentOfAvailability(t *testing.T) {
	assert.NoError(t, ValidateEngineAttackMode(models.BinaryTypeJohn, models.AttackModeStraight))
	assert.Error(t, ValidateEngineAttackMode(models.BinaryTypeJohn, models.AttackModeCombination))
}

// A failure to determine John availability is returned as an internal error,
// not as invalid input, so the caller answers 500 rather than 400. The
// compute-option check still runs first (it does not touch the store).
func TestValidateJobEngine_AvailabilityLookupError(t *testing.T) {
	boom := errors.New("binary store unavailable")
	failing := JohnAvailabilityFunc(func(context.Context) (bool, error) { return false, boom })

	err := ValidateJobEngine(context.Background(), models.BinaryTypeJohn, models.EngineOptions{}, nil, failing)
	require.Error(t, err)
	assert.ErrorIs(t, err, boom)
	assert.False(t, errors.Is(err, models.ErrInvalidInput), "a lookup failure is internal, not invalid input")
}

// A nil availability check fails closed: the John engine is reported
// unavailable rather than panicking.
func TestValidateJobEngine_NilAvailabilityFailsClosed(t *testing.T) {
	err := ValidateJobEngine(context.Background(), models.BinaryTypeJohn, models.EngineOptions{}, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no John binary has been registered")
	assert.True(t, errors.Is(err, models.ErrInvalidInput))
}
