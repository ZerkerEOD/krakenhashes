package models

import (
	"fmt"
	"strings"
)

// JohnInputKindVerbatim is the default John input converter: the stored hash
// value is passed to John unchanged.
const JohnInputKindVerbatim = "verbatim"

// NormalizeJohnFields trims whitespace from the John-related string fields and
// stores an empty format name as NULL.
func (h *HashType) NormalizeJohnFields() {
	h.JohnFormat = trimToNil(h.JohnFormat)
	h.JohnOpenCLFormat = trimToNil(h.JohnOpenCLFormat)
	h.JohnInputKind = strings.TrimSpace(h.JohnInputKind)
	h.JohnMinVersion = trimToNil(h.JohnMinVersion)
}

// ValidateJohnFields checks the John-related columns against the hash type id.
// Call NormalizeJohnFields first. Errors wrap ErrInvalidInput.
//
//   - A type that hashcat does not support must use an id in the John-only range
//     and must name a John format.
//   - An id in the John-only range must not claim hashcat support.
//   - john_input_kind must be set.
func (h *HashType) ValidateJohnFields() error {
	if !h.HashcatSupported {
		if h.ID < JohnOnlyHashTypeIDBase {
			return fmt.Errorf("%w: hash types without hashcat support must use an id of %d or higher", ErrInvalidInput, JohnOnlyHashTypeIDBase)
		}
		if h.JohnFormat == nil || *h.JohnFormat == "" {
			return fmt.Errorf("%w: hash types without hashcat support require john_format", ErrInvalidInput)
		}
	}
	if h.ID >= JohnOnlyHashTypeIDBase && h.HashcatSupported {
		return fmt.Errorf("%w: hash type ids of %d or higher are reserved for John-only types and require hashcat_supported = false", ErrInvalidInput, JohnOnlyHashTypeIDBase)
	}
	if h.JohnInputKind == "" {
		return fmt.Errorf("%w: john_input_kind must not be empty", ErrInvalidInput)
	}
	return nil
}

// HasJohnFormat reports whether John can crack this hash type (a non-empty
// john_format is set).
func (h *HashType) HasJohnFormat() bool {
	return h.JohnFormat != nil && strings.TrimSpace(*h.JohnFormat) != ""
}

// trimToNil trims s and returns nil when the result is empty.
func trimToNil(s *string) *string {
	if s == nil {
		return nil
	}
	t := strings.TrimSpace(*s)
	if t == "" {
		return nil
	}
	return &t
}
