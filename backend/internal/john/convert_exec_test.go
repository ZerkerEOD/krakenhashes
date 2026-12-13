package john

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
)

// loadedRe matches John's load banner: "Loaded 1 password hash (raw-MD5 ...)".
var loadedRe = regexp.MustCompile(`Loaded (\d+) password hash`)

// TestVerbatimConverterLoadsInRealJohn proves that a verbatim-converted raw-md5
// line — "<tag>:<ciphertext>" with tag = a hashes.id placeholder and ciphertext
// = the stored hash_value — actually LOADS in a real John binary under
// --format=raw-md5. This is the end-to-end contract for the backend-built input
// file: John must parse the TAG as a login and the ciphertext as a valid hash.
//
// Gated on KH_JOHN_TEST_BINARY (absolute path to a runnable `john`, e.g. the
// Phase 0 spike's scratchpad .../john-repo/run/john). Without it the test SKIPS
// so CI with no john stays green.
func TestVerbatimConverterLoadsInRealJohn(t *testing.T) {
	bin := os.Getenv("KH_JOHN_TEST_BINARY")
	if bin == "" {
		t.Skip("set KH_JOHN_TEST_BINARY to a runnable john binary to run the real-john load test")
	}
	if fi, err := os.Stat(bin); err != nil || fi.IsDir() {
		t.Skipf("KH_JOHN_TEST_BINARY=%q is not a file: %v", bin, err)
	}
	if err := exec.Command(bin, "--help").Run(); err != nil {
		t.Skipf("KH_JOHN_TEST_BINARY=%q is not runnable: %v", bin, err)
	}

	// raw-md5("password"); the UUID tag mirrors a real hashes.id (colon-free).
	const tag = "11111111-2222-3333-4444-555555555555"
	ciphertext, err := Ciphertext(models.JohnInputKindVerbatim, HashRow{
		HashValue: "5f4dcc3b5aa765d61d8327deb882cf99",
	})
	if err != nil {
		t.Fatalf("Ciphertext: %v", err)
	}

	dir := t.TempDir()
	inputPath := filepath.Join(dir, "input.john")
	line := tag + ":" + ciphertext + "\n"
	if err := os.WriteFile(inputPath, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	// `john --show` loads the hashes without cracking; combined output carries the
	// "Loaded N password hash(es)" banner. Run from the binary's dir so john finds
	// its run/ relatives. Use an isolated per-test pot so prior runs don't taint it.
	cmd := exec.Command(bin, "--format=raw-md5", "--pot="+filepath.Join(dir, "test.pot"), inputPath)
	cmd.Dir = filepath.Dir(bin)
	out, _ := cmd.CombinedOutput() // john may exit non-zero on "no hashes left"; parse output regardless

	m := loadedRe.FindSubmatch(out)
	if m == nil {
		t.Fatalf("john did not report loading any hashes for a verbatim raw-md5 line.\ninput: %q\noutput:\n%s", line, out)
	}
	n, _ := strconv.Atoi(string(m[1]))
	if n < 1 {
		t.Fatalf("john loaded %d hashes, want >= 1.\noutput:\n%s", n, out)
	}
}
