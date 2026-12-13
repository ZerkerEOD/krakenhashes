package jobs

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestResolveJohnBinary_RejectsEmptyPath(t *testing.T) {
	for _, p := range []string{"", "   "} {
		got, err := resolveJohnBinary(t.TempDir(), p)
		if !errors.Is(err, errNoJohnBinaryAssigned) {
			t.Errorf("resolveJohnBinary(%q) = %q, %v; want errNoJohnBinaryAssigned", p, got, err)
		}
	}
}

// John's executable sits under run/, unlike hashcat. The resolver must find it
// there and return that path.
func TestResolveJohnBinary_FindsRunSubdirExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("executable bit check is Unix-specific")
	}
	dataDir := t.TempDir()
	binDir := filepath.Join(dataDir, "binaries", "7")
	runDir := filepath.Join(binDir, "run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	john := filepath.Join(runDir, "john")
	if err := os.WriteFile(john, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// No archive on disk, so IsBinaryExtracted falls back to the executable's
	// presence -- the same adoption path hashcat uses.

	got, err := resolveJohnBinary(dataDir, "binaries/7")
	if err != nil || got != john {
		t.Fatalf("resolveJohnBinary = %q, %v; want %q", got, err, john)
	}
}

func TestResolveJohnBinary_RefusesUnextractedArchive(t *testing.T) {
	dataDir := t.TempDir()
	binDir := filepath.Join(dataDir, "binaries", "9")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A .zip present but nothing extracted: must refuse with the substring
	// errorclass keys on, not resolve to a phantom path.
	if err := os.WriteFile(filepath.Join(binDir, "john.zip"), []byte("PK\x03\x04"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveJohnBinary(dataDir, "binaries/9"); err == nil {
		t.Fatal("resolveJohnBinary accepted an unextracted archive directory")
	}
}
