package services

import "testing"

// TestValidateMaskPattern guards the preset-job mask whitelist. Issue 158: the
// hashcat built-in byte charset ?b must be accepted alongside ?l/?u/?d/?s/?a,
// since presets with masks like ?b?b?b?b are valid hashcat brute-force attacks.
func TestValidateMaskPattern(t *testing.T) {
	cases := []struct {
		name string
		mask string
		want bool
	}{
		{"empty", "", false},
		{"plain wordlist literal", "password", true},
		{"lowercase", "?l", true},
		{"standard builtins", "?u?l?d?s", true},
		{"all printable", "?a", true},
		{"byte charset", "?b", true},
		{"byte mask four positions", "?b?b?b?b", true},
		{"lowercase hex", "?h", true},
		{"uppercase hex", "?H", true},
		{"custom charset slot", "?1?2?3?4", true},
		{"mixed builtin and custom", "?1?b?l?4", true},
		{"trailing lone ?", "?l?", false},
		{"unknown charset", "?z", false},
		{"unknown charset in mask", "?l?z?d", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := validateMaskPattern(c.mask); got != c.want {
				t.Fatalf("validateMaskPattern(%q)=%v want %v", c.mask, got, c.want)
			}
		})
	}
}
