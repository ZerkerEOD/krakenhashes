//go:build unit
// +build unit

package services

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestCalculateMaskKeyspace pins the hashcat-convention cardinalities used by
// the mask analysis estimator (?s=33, ?b=256, ?h/?H=16, matching
// utils.getCharsetSize). Issue 158 follow-up: ?s was 32 and ?b/?h/?H were
// missing. Note this is the hashcat-convention estimator; John's ?b is 255
// (NUL excluded) and lives in internal/john/keyspace.go. The product saturates
// at math.MaxInt64 rather than overflowing into a negative value.
func TestCalculateMaskKeyspace(t *testing.T) {
	tests := []struct {
		name string
		mask string
		want int64
	}{
		{"empty mask", "", 1},
		{"lowercase", "?l", 26},
		{"special uses hashcat 33", "?s", 33},
		{"all printable", "?a", 95},
		{"byte charset hashcat 256", "?b", 256},
		{"byte mask four positions", "?b?b?b?b", 256 * 256 * 256 * 256},
		{"hex lower and upper", "?h?H", 16 * 16},
		{"mixed", "?u?l?l?d?d", 26 * 26 * 26 * 10 * 10},
		{"literals do not multiply", "pass?l?d", 26 * 10},
		{"unknown placeholders contribute nothing", "?1?z", 1},
		{"trailing lone question mark", "?l?", 26},
		// Regression (issue 158 follow-up): with ?s=33 the LM->NTLM case
		// 26^7 x 33^6 exceeds int64 (was negative before saturation). Must cap.
		{"LM pattern 7 letters 6 specials saturates", "?u?u?u?u?u?u?u?s?s?s?s?s?s", math.MaxInt64},
		{"long special mask saturates", "?s?s?s?s?s?s?s?s?s?s?s?s?s", math.MaxInt64},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, calculateMaskKeyspace(tt.mask))
		})
	}
}
