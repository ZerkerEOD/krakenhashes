package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

// writeTempRuleFile writes content to a temp file and returns its path.
func writeTempRuleFile(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "rule.txt")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("failed to write temp rule file: %v", err)
	}
	return path
}

func TestCountJohnRules(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		expected int64
	}{
		{
			name:     "simple rules",
			content:  "c\nu\nl\n",
			expected: 3,
		},
		{
			name:     "skips blank lines",
			content:  "c\n\nu\n\n\nl\n",
			expected: 3,
		},
		{
			name:     "skips comment lines",
			content:  "# this is a comment\nc\n# another comment\nu\n",
			expected: 2,
		},
		{
			name:     "skips comments with leading whitespace",
			content:  "   # indented comment\nc\n\t#tab comment\nu\n",
			expected: 2,
		},
		{
			name:     "trailing content without newline is counted",
			content:  "c\nu\nl",
			expected: 3,
		},
		{
			name:     "empty file counts zero",
			content:  "",
			expected: 0,
		},
		{
			name:     "only comments and blanks counts zero",
			content:  "# header\n\n   \n# footer\n",
			expected: 0,
		},
		{
			name:     "realistic john rule body",
			content:  "# best64-style subset\n:\nc\nu\nl\nr\nAz\"[0-9]\"\n",
			expected: 6,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeTempRuleFile(t, tt.content)
			got, err := CountJohnRules(path)
			if err != nil {
				t.Fatalf("CountJohnRules returned error: %v", err)
			}
			if got != tt.expected {
				t.Errorf("CountJohnRules(%q) = %d, want %d", tt.content, got, tt.expected)
			}
		})
	}
}

func TestCountJohnRulesMissingFile(t *testing.T) {
	if _, err := CountJohnRules(filepath.Join(t.TempDir(), "does-not-exist.rule")); err == nil {
		t.Error("expected error for missing file, got nil")
	}
}

func TestRuleFileHasSectionHeader(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		expected bool
	}{
		{
			name:     "no section header",
			content:  "c\nu\nl\n",
			expected: false,
		},
		{
			name:     "plain section header",
			content:  "[List.Rules:Wordlist]\nc\nu\n",
			expected: true,
		},
		{
			name:     "section header mid file",
			content:  "c\nu\n[List.Rules:Single]\nl\n",
			expected: true,
		},
		{
			name:     "section header with leading/trailing whitespace",
			content:  "c\n   [List.Rules:Wordlist]   \nu\n",
			expected: true,
		},
		{
			name:     "comment line is not a section header",
			content:  "# [not a section]\nc\n",
			expected: false,
		},
		{
			name:     "bracket not spanning whole line is not a header",
			content:  "Az\"[0-9]\"\nc\n",
			expected: false,
		},
		{
			name:     "empty file has no section header",
			content:  "",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeTempRuleFile(t, tt.content)
			got, err := RuleFileHasSectionHeader(path)
			if err != nil {
				t.Fatalf("RuleFileHasSectionHeader returned error: %v", err)
			}
			if got != tt.expected {
				t.Errorf("RuleFileHasSectionHeader(%q) = %v, want %v", tt.content, got, tt.expected)
			}
		})
	}
}

func TestRuleFileHasSectionHeaderMissingFile(t *testing.T) {
	if _, err := RuleFileHasSectionHeader(filepath.Join(t.TempDir(), "does-not-exist.rule")); err == nil {
		t.Error("expected error for missing file, got nil")
	}
}
