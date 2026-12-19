package sync

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSafeArchivePath_AcceptsOrdinaryEntries(t *testing.T) {
	target := string(filepath.Separator) + filepath.Join("opt", "krakenhashes", "binaries")

	cases := []struct {
		rel  string
		want string
	}{
		{"run/john", filepath.Join(target, "run", "john")},
		{"run/../doc/README", filepath.Join(target, "doc", "README")},
		{filepath.Join("hashcat"), filepath.Join(target, "hashcat")},
	}
	for _, tc := range cases {
		got, err := safeArchivePath(target, tc.rel)
		if err != nil {
			t.Errorf("safeArchivePath(%q): unexpected error %v", tc.rel, err)
			continue
		}
		if got != tc.want {
			t.Errorf("safeArchivePath(%q) = %q, want %q", tc.rel, got, tc.want)
		}
	}
}

func TestSafeArchivePath_RejectsEscapes(t *testing.T) {
	target := filepath.Join(string(filepath.Separator), "opt", "krakenhashes", "binaries")

	cases := []string{
		"../../etc/cron.d/evil",
		"..",
		"legit/../../../../etc/passwd",
	}
	for _, rel := range cases {
		got, err := safeArchivePath(target, rel)
		if err == nil {
			t.Errorf("safeArchivePath(%q) = %q, want an escape rejection", rel, got)
		}
	}
}

func TestSafeArchivePath_RejectsAbsolutePaths(t *testing.T) {
	abs := filepath.Join(string(filepath.Separator), "etc", "passwd")
	if _, err := safeArchivePath(t.TempDir(), abs); err == nil {
		t.Errorf("safeArchivePath accepted absolute entry %q", abs)
	}
}

// writeMaliciousZip builds a zip whose entries try to escape the extraction
// target. Pass one entry for a ../ traversal test, or several absolute paths
// with different roots so no common prefix is stripped and the names survive
// archiveRelPath verbatim.
func writeMaliciousZip(t *testing.T, archivePath string, entryNames ...string) {
	t.Helper()

	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	for _, entryName := range entryNames {
		w, err := zw.Create(entryName)
		if err != nil {
			t.Fatalf("add %s: %v", entryName, err)
		}
		if _, err := w.Write([]byte("evil")); err != nil {
			t.Fatalf("write %s: %v", entryName, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
}

func TestExtractZipTo_ContainsTraversalEntries(t *testing.T) {
	fs := &FileSync{}
	target := t.TempDir()

	// The directory the entry tries to escape into, seeded with a canary file
	// so a successful write outside the target is detectable.
	outside := t.TempDir()
	canary := filepath.Join(outside, "canary.txt")
	if err := os.WriteFile(canary, []byte("original"), 0o644); err != nil {
		t.Fatalf("seed canary: %v", err)
	}

	archivePath := filepath.Join(target, "evil.zip")
	// A ../ chain deep enough to climb out of any plausible target depth.
	depth := strings.Count(target, string(filepath.Separator)) + 2
	writeMaliciousZip(t, archivePath, strings.Repeat("../", depth)+filepath.Base(canary))

	if err := fs.extractZipTo(archivePath, target); err == nil {
		t.Fatal("extractZipTo accepted a traversal entry; zip-slip protection is not wired in")
	}

	after, err := os.ReadFile(canary)
	if err != nil {
		t.Fatalf("canary vanished: %v", err)
	}
	if string(after) != "original" {
		t.Errorf("canary was overwritten outside the extraction target: %q", after)
	}
}

