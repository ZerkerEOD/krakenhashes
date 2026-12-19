package fsutil

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestJoinUnderBase_Contained(t *testing.T) {
	base := t.TempDir()

	cases := []struct {
		elems []string
	}{
		{[]string{"file.txt"}},
		{[]string{"sub", "dir", "file.txt"}},
		{[]string{filepath.Join("sub", "..", "file.txt")}}, // interior .. resolves inside
		{[]string{}},                                       // base itself
	}
	for _, tc := range cases {
		got, err := JoinUnderBase(base, tc.elems...)
		if err != nil {
			t.Errorf("JoinUnderBase(%q): unexpected error %v", tc.elems, err)
			continue
		}
		if !strings.HasPrefix(got, base) {
			t.Errorf("JoinUnderBase(%q) = %q, outside base %q", tc.elems, got, base)
		}
	}
}

func TestJoinUnderBase_RejectsEscape(t *testing.T) {
	base := t.TempDir()

	cases := [][]string{
		{".."},
		{filepath.Join("..", "..", "etc", "passwd")},
		{filepath.Join("sub", "..", "..", "..", "tmp", "evil")},
	}
	for _, elems := range cases {
		got, err := JoinUnderBase(base, elems...)
		if err == nil {
			t.Errorf("JoinUnderBase(%q) = %q, want an escape rejection", elems, got)
		}
	}
}

func TestJoinUnderBase_AbsoluteElementIsNested(t *testing.T) {
	// filepath.Join treats an absolute second element as relative, so an
	// absolute name lands INSIDE base rather than replacing it -- but that is
	// exactly the containment contract, so assert it explicitly.
	base := t.TempDir()
	got, err := JoinUnderBase(base, string(filepath.Separator)+filepath.Join("etc", "passwd"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(got, base) {
		t.Errorf("absolute element escaped base: %q not under %q", got, base)
	}
}
