package jobs

import (
	"os"
	"path/filepath"
	"testing"
)

// TestJohnWordlistPath_GenericPreferred keeps the existing behavior honest:
// when a generic wordlist is assigned it wins, and ImmutableFileBase (the
// network_direct share mount) is honored for it.
func TestJohnWordlistPath_GenericPreferred(t *testing.T) {
	dataDir := t.TempDir()
	e := NewJohnExecutor(dataDir)

	assignment := &JobTaskAssignment{
		WordlistPaths:       []string{"wordlists/general/rockyou.txt"},
		ClientWordlistPaths: []string{"wordlists/clients/550e8400-e29b-41d4-a716-446655440000/client.txt"},
		ImmutableFileBase:   "/mnt/share",
	}

	got := e.johnWordlistPath(assignment)
	want := filepath.Join("/mnt/share", "wordlists/general/rockyou.txt")
	if got != want {
		t.Fatalf("johnWordlistPath = %q, want %q", got, want)
	}
}

// TestJohnWordlistPath_ClientWordlistFallback is the GH #135 guard: the backend
// routes client refs out of WordlistPaths into ClientWordlistPaths, so a John
// -a 0 job on a client wordlist arrives with an EMPTY generic list. The
// executor must fall back to the (already downloaded) client wordlist instead
// of failing with "john wordlist attack requires a wordlist".
func TestJohnWordlistPath_ClientWordlistFallback(t *testing.T) {
	dataDir := t.TempDir()
	e := NewJohnExecutor(dataDir)

	clientRef := "wordlists/clients/550e8400-e29b-41d4-a716-446655440000/client.txt"
	// ensureClientWordlists runs in the shared pre-flight, so the file exists
	// at the ref's location by the time the executor resolves it.
	full := filepath.Join(dataDir, clientRef)
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("password\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	assignment := &JobTaskAssignment{
		WordlistPaths:       nil, // routed away by the backend
		ClientWordlistPaths: []string{clientRef},
	}

	got := e.johnWordlistPath(assignment)
	if got != full {
		t.Fatalf("johnWordlistPath = %q, want %q", got, full)
	}
}

// TestJohnWordlistPath_ClientPotfileFallback checks the second fallback rung:
// no generic wordlist, no (existing) client wordlist, but a client potfile on
// disk — the potfile is used, mirroring hashcat's selectHybridWordlist order.
func TestJohnWordlistPath_ClientPotfileFallback(t *testing.T) {
	dataDir := t.TempDir()
	e := NewJohnExecutor(dataDir)

	potRef := "wordlists/clients/550e8400-e29b-41d4-a716-446655440000/potfile.txt"
	full := filepath.Join(dataDir, potRef)
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("password\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	assignment := &JobTaskAssignment{
		ClientWordlistPaths: []string{"wordlists/clients/550e8400-e29b-41d4-a716-446655440000/missing.txt"},
		ClientPotfilePath:   potRef,
	}

	got := e.johnWordlistPath(assignment)
	if got != full {
		t.Fatalf("johnWordlistPath = %q, want %q", got, full)
	}
}

// TestJohnWordlistPath_NothingAvailable proves the resolver still returns ""
// (and the caller rejects with "john wordlist attack requires a wordlist")
// when no candidate exists on disk.
func TestJohnWordlistPath_NothingAvailable(t *testing.T) {
	e := NewJohnExecutor(t.TempDir())

	assignment := &JobTaskAssignment{
		ClientWordlistPaths: []string{"wordlists/clients/550e8400-e29b-41d4-a716-446655440000/missing.txt"},
		ClientPotfilePath:   "wordlists/clients/550e8400-e29b-41d4-a716-446655440000/potfile.txt",
	}

	if got := e.johnWordlistPath(assignment); got != "" {
		t.Fatalf("johnWordlistPath = %q, want empty", got)
	}
}
