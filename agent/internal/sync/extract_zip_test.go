package sync

import (
	"archive/zip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// writeJohnZipFixture builds a tiny .zip that mirrors an upstream John the
// Ripper (jumbo) layout: a single common top directory that must be stripped,
// the executable under a run/ subdirectory, plus a sibling config file. Built
// in-process so the test needs no binary testdata, network or hardware.
func writeJohnZipFixture(t *testing.T, archivePath string) {
	t.Helper()

	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	add := func(name string, mode os.FileMode, body string) {
		fh := &zip.FileHeader{Name: name, Method: zip.Deflate}
		fh.SetMode(mode)
		w, err := zw.CreateHeader(fh)
		if err != nil {
			t.Fatalf("add %s: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	add("john-jumbo/run/john", 0o755, "#!/bin/sh\necho john\n")
	add("john-jumbo/run/john.conf", 0o644, "[Options]\n")
	add("john-jumbo/doc/README", 0o644, "john the ripper\n")

	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
}

func TestEnsureBinaryExtracted_ZipStripsPrefixAndKeepsRunSubdir(t *testing.T) {
	fs := &FileSync{}
	binaryDir := t.TempDir()
	archivePath := filepath.Join(binaryDir, "john.zip")
	writeJohnZipFixture(t, archivePath)

	if IsBinaryExtracted(binaryDir) {
		t.Fatal("a directory holding only an archive must not report as extracted")
	}

	if err := fs.EnsureBinaryExtracted(archivePath, binaryDir); err != nil {
		t.Fatalf("EnsureBinaryExtracted (zip): %v", err)
	}

	// The common "john-jumbo/" prefix must be stripped, and the run/ subdirectory
	// preserved -- the John executable lives at run/john, not the top level.
	john := filepath.Join(binaryDir, "run", "john")
	info, err := os.Stat(john)
	if err != nil {
		t.Fatalf("run/john was not published: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		t.Errorf("run/john mode = %v, want the executable bit set", info.Mode())
	}
	if _, err := os.Stat(filepath.Join(binaryDir, "run", "john.conf")); err != nil {
		t.Errorf("run/john.conf not extracted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(binaryDir, "doc", "README")); err != nil {
		t.Errorf("nested doc/README not extracted: %v", err)
	}

	// The archive must survive, like the .7z path.
	if _, err := os.Stat(archivePath); err != nil {
		t.Errorf("the .zip was removed: %v", err)
	}

	if !hasJohnExecutable(binaryDir) {
		t.Error("hasJohnExecutable did not find run/john after extraction")
	}
	if !IsBinaryExtracted(binaryDir) {
		t.Error("after a successful zip extraction the directory must report as extracted")
	}
	for _, prefix := range []string{extractTempPrefix, extractOldPrefix} {
		if m, _ := filepath.Glob(filepath.Join(binaryDir, prefix+"*")); len(m) > 0 {
			t.Errorf("left %d %s* leftovers behind: %v", len(m), prefix, m)
		}
	}
}

func TestEngineExecutableDiscovery(t *testing.T) {
	// John lives under run/; a bare hashcat tree must not look like John and vice
	// versa, so the two discoveries stay independent.
	johnDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(johnDir, "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(johnDir, "run", "john"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !hasJohnExecutable(johnDir) {
		t.Error("hasJohnExecutable missed run/john")
	}
	if hasHashcatExecutable(johnDir) {
		t.Error("a John tree must not report a hashcat executable")
	}
	if !hasAnyEngineExecutable(johnDir) {
		t.Error("hasAnyEngineExecutable should accept a John tree")
	}

	hcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(hcDir, "hashcat.bin"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !hasHashcatExecutable(hcDir) {
		t.Error("hasHashcatExecutable missed hashcat.bin")
	}
	if hasJohnExecutable(hcDir) {
		t.Error("a hashcat tree must not report a John executable")
	}

	empty := t.TempDir()
	if hasAnyEngineExecutable(empty) {
		t.Error("an empty directory must have no engine executable")
	}
}

func TestIsBinaryArchiveName(t *testing.T) {
	cases := map[string]bool{
		"hashcat-6.2.6.7z": true,
		"john-1.9.0.zip":   true,
		"JOHN.ZIP":         true, // case-insensitive
		"hashcat.bin":      false,
		"readme.txt":       false,
	}
	for name, want := range cases {
		if got := isBinaryArchiveName(name); got != want {
			t.Errorf("isBinaryArchiveName(%q) = %v, want %v", name, got, want)
		}
	}
}
