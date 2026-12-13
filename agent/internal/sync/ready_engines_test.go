package sync

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/agent/internal/config"
)

// writeEngineExecutable creates, under binaries/<id>/, the first OS-appropriate
// executable name the matching engine probe looks for. Using the probe's own
// name list keeps the fixture valid on every platform (e.g. run/john vs
// run/john.exe) without the test second-guessing hasHashcatExecutable /
// hasJohnExecutable. hasExecutableNamed only requires a non-directory file, not
// the executable bit, so the contents are irrelevant.
func writeEngineExecutable(t *testing.T, binariesRoot, id string, names []string) {
	t.Helper()
	dir := filepath.Join(binariesRoot, id)
	full := filepath.Join(dir, names[0])
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(full), err)
	}
	if err := os.WriteFile(full, []byte("binary"), 0o755); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}

func TestReadyEngines(t *testing.T) {
	t.Run("hashcat executable only", func(t *testing.T) {
		root := t.TempDir()
		writeEngineExecutable(t, root, "1", hashcatExecutableNames())
		got := ReadyEngines(root)
		want := []string{"hashcat"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ReadyEngines = %v, want %v", got, want)
		}
	})

	t.Run("john run/ executable only", func(t *testing.T) {
		root := t.TempDir()
		// johnExecutableNames()[0] is run/john (run/john.exe on Windows): this
		// proves the run/ subdirectory layout is recognised, not just a bare
		// john in the version directory.
		writeEngineExecutable(t, root, "2", johnExecutableNames())
		got := ReadyEngines(root)
		want := []string{"john"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ReadyEngines = %v, want %v", got, want)
		}
	})

	t.Run("both engines in different id subdirs", func(t *testing.T) {
		root := t.TempDir()
		writeEngineExecutable(t, root, "1", hashcatExecutableNames())
		writeEngineExecutable(t, root, "2", johnExecutableNames())
		got := ReadyEngines(root)
		// Stable order: hashcat first, then john -- regardless of the order the
		// subdirectories happen to be read in.
		want := []string{"hashcat", "john"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ReadyEngines = %v, want %v", got, want)
		}
	})

	t.Run("neither engine present", func(t *testing.T) {
		root := t.TempDir()
		// A version directory that holds only an unextracted archive -- no
		// executable -- must advertise nothing.
		idDir := filepath.Join(root, "3")
		if err := os.MkdirAll(idDir, 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(idDir, "hashcat.7z"), []byte("archive"), 0o640); err != nil {
			t.Fatalf("write archive: %v", err)
		}
		got := ReadyEngines(root)
		if len(got) != 0 {
			t.Errorf("ReadyEngines = %v, want empty", got)
		}
		// Must be non-nil so it marshals to [] rather than null.
		if got == nil {
			t.Error("ReadyEngines returned nil; want a non-nil empty slice")
		}
	})

	t.Run("missing binaries root fails closed", func(t *testing.T) {
		got := ReadyEngines(filepath.Join(t.TempDir(), "does-not-exist"))
		if len(got) != 0 {
			t.Errorf("ReadyEngines on a missing dir = %v, want empty", got)
		}
		if got == nil {
			t.Error("ReadyEngines returned nil; want a non-nil empty slice")
		}
	})

	t.Run("two john builds dedupe to one entry", func(t *testing.T) {
		root := t.TempDir()
		writeEngineExecutable(t, root, "7", johnExecutableNames())
		writeEngineExecutable(t, root, "8", johnExecutableNames())
		got := ReadyEngines(root)
		want := []string{"john"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ReadyEngines = %v, want %v", got, want)
		}
	})
}

// TestScanDirectoryInventoryIncludesZip proves the binary-inventory scan now
// reports a John .zip archive alongside a hashcat .7z. Before the glob was
// widened it listed only *.7z, so a synced John .zip was never reported back to
// the backend and would be re-pushed on every sync cycle.
func TestScanDirectoryInventoryIncludesZip(t *testing.T) {
	tempDir := t.TempDir()
	binaries := filepath.Join(tempDir, "binaries")

	// Binary versions live in id-named subdirectories (getBinaryIDFromPath parses
	// the directory name as the id).
	hashcatDir := filepath.Join(binaries, "4")
	johnDir := filepath.Join(binaries, "5")
	for _, d := range []string{hashcatDir, johnDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(hashcatDir, "hashcat-6.2.7z"), []byte("7z-bytes"), 0o640); err != nil {
		t.Fatalf("write hashcat archive: %v", err)
	}
	if err := os.WriteFile(filepath.Join(johnDir, "john-jumbo.zip"), []byte("zip-bytes"), 0o640); err != nil {
		t.Fatalf("write john archive: %v", err)
	}

	fs := &FileSync{dataDirs: &config.DataDirs{Binaries: binaries}}

	files, err := fs.ScanDirectory("binary")
	if err != nil {
		t.Fatalf("ScanDirectory(binary): %v", err)
	}

	var sawHashcat7z, sawJohnZip bool
	for _, f := range files {
		switch f.Name {
		case "hashcat-6.2.7z":
			sawHashcat7z = true
		case "john-jumbo.zip":
			sawJohnZip = true
		}
	}
	if !sawHashcat7z {
		t.Error("inventory omitted the hashcat .7z archive")
	}
	if !sawJohnZip {
		t.Error("inventory omitted the John .zip archive; the backend would re-push it every sync")
	}
}
