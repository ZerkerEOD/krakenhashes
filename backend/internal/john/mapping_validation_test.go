package john

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// mappingCandidate is one row of the John hash-type mapping under test: the
// hashcat mode (0 for a John-only type), the John format name, the input kind
// that selects the converter, and the stored hash_value (hashcat example for a
// both-engine type, John's own example for a John-only type). It mirrors the
// columns the migration writes, so this test is the load-validation gate that
// stands behind every john_format the migration enables.
type mappingCandidate struct {
	Mode       int    `json:"mode"`
	Name       string `json:"name"`
	NthName    string `json:"nth_name"`
	JohnFormat string `json:"john_format"`
	InputKind  string `json:"input_kind"`
	Example    string `json:"example"`
	Cat        string `json:"cat"` // "both" | "johnonly"
}

// mappingResult is the per-candidate outcome recorded during a discovery run
// (KH_JOHN_MAPPING_REPORT set). Bucket is "" on success.
type mappingResult struct {
	mappingCandidate
	Loaded int    `json:"loaded"`
	Bucket string `json:"bucket"` // "", "converter-error", "format-not-found", "no-hashes-loaded", "other"
	Detail string `json:"detail"`
}

// validateCandidate runs the real John binary against a single candidate exactly
// as the backend input stream would build it: convert the stored hash_value into
// the John ciphertext, write "<tag>:<ciphertext>", and load it under
// --format=<john_format>. An empty wordlist makes John load and exit without
// cracking, so the run is bounded even for slow formats. It returns the number
// of hashes John reported loading and a failure bucket ("" on success).
func validateCandidate(bin, emptyWordlist, workdir string, c mappingCandidate, idx int) mappingResult {
	res := mappingResult{mappingCandidate: c}

	ciphertext, err := Ciphertext(c.InputKind, HashRow{HashValue: c.Example})
	if err != nil {
		res.Bucket = "converter-error"
		res.Detail = err.Error()
		return res
	}

	// The tag mirrors a real hashes.id (a colon-free UUID); John treats the
	// first colon-field as the login, so every converter emits a ciphertext
	// that still loads behind a tag login.
	const tag = "11111111-2222-3333-4444-555555555555"
	inputPath := filepath.Join(workdir, "input_"+strconv.Itoa(idx)+".john")
	if werr := os.WriteFile(inputPath, []byte(tag+":"+ciphertext+"\n"), 0o600); werr != nil {
		res.Bucket = "other"
		res.Detail = "write input: " + werr.Error()
		return res
	}

	cmd := exec.Command(bin,
		"--format="+c.JohnFormat,
		"--wordlist="+emptyWordlist,
		"--pot="+filepath.Join(workdir, "pot_"+strconv.Itoa(idx)+".pot"),
		"--max-run-time=60",
		inputPath,
	)
	cmd.Dir = filepath.Dir(bin) // so John finds its run/ relatives
	out, _ := cmd.CombinedOutput()
	outStr := string(out)
	res.Detail = strings.TrimSpace(outStr)

	if m := loadedRe.FindStringSubmatch(outStr); m != nil {
		n, _ := strconv.Atoi(m[1])
		res.Loaded = n
		if n >= 1 {
			return res // success
		}
		res.Bucket = "no-hashes-loaded"
		return res
	}

	lower := strings.ToLower(outStr)
	switch {
	case strings.Contains(lower, "no password hashes loaded"):
		res.Bucket = "no-hashes-loaded"
	case strings.Contains(lower, "unknown ciphertext format") ||
		strings.Contains(lower, "no such format") ||
		strings.Contains(lower, "format(s) requested") ||
		strings.Contains(lower, "no format matches"):
		res.Bucket = "format-not-found"
	default:
		res.Bucket = "other"
	}
	return res
}

// TestJohnHashTypeMappingsLoad is the load-validation gate behind the John
// hash-type mapping migration. For every candidate it converts the stored
// hash_value through the production converter (john.Ciphertext) and confirms the
// resulting line LOADS in a real John binary under the mapped format. A mapping
// that does not load here must NOT ship a john_format.
//
// Modes:
//   - Regression (default): reads testdata/john_mapping_validation.json — the
//     exact set of mappings the migration enabled — and fails if any no longer
//     loads. This guards convert.go and the mapping together.
//   - Discovery: set KH_JOHN_MAPPING_FILE to a candidate file and
//     KH_JOHN_MAPPING_REPORT to an output path; the test writes every result
//     (with failure buckets) and does not fail, so the full candidate set can be
//     triaged into what the migration should enable.
//
// Gated on KH_JOHN_TEST_BINARY (absolute path to a runnable `john`); without it
// the test SKIPS so CI with no john stays green.
func TestJohnHashTypeMappingsLoad(t *testing.T) {
	bin := os.Getenv("KH_JOHN_TEST_BINARY")
	if bin == "" {
		t.Skip("set KH_JOHN_TEST_BINARY to a runnable john binary to run the John mapping load-validation gate")
	}
	if fi, err := os.Stat(bin); err != nil || fi.IsDir() {
		t.Skipf("KH_JOHN_TEST_BINARY=%q is not a file: %v", bin, err)
	}
	if err := exec.Command(bin, "--help").Run(); err != nil {
		t.Skipf("KH_JOHN_TEST_BINARY=%q is not runnable: %v", bin, err)
	}

	mappingFile := os.Getenv("KH_JOHN_MAPPING_FILE")
	if mappingFile == "" {
		mappingFile = filepath.Join("testdata", "john_mapping_validation.json")
	}
	raw, err := os.ReadFile(mappingFile)
	if err != nil {
		t.Fatalf("read mapping file %q: %v", mappingFile, err)
	}
	var candidates []mappingCandidate
	if err := json.Unmarshal(raw, &candidates); err != nil {
		t.Fatalf("parse mapping file %q: %v", mappingFile, err)
	}
	if len(candidates) == 0 {
		t.Fatalf("mapping file %q has no candidates", mappingFile)
	}

	dir := t.TempDir()
	emptyWordlist := filepath.Join(dir, "empty.lst")
	if err := os.WriteFile(emptyWordlist, []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}

	reportPath := os.Getenv("KH_JOHN_MAPPING_REPORT")
	results := make([]mappingResult, 0, len(candidates))
	for i, c := range candidates {
		results = append(results, validateCandidate(bin, emptyWordlist, dir, c, i))
	}

	if reportPath != "" {
		buf, _ := json.MarshalIndent(results, "", " ")
		if err := os.WriteFile(reportPath, buf, 0o600); err != nil {
			t.Fatalf("write report %q: %v", reportPath, err)
		}
		pass := 0
		for _, r := range results {
			if r.Bucket == "" {
				pass++
			}
		}
		t.Logf("discovery: %d/%d candidates loaded; report written to %s", pass, len(results), reportPath)
		return
	}

	// Regression mode: every checked-in mapping must still load.
	for _, r := range results {
		if r.Bucket != "" {
			t.Errorf("mode=%d format=%q kind=%q (%s) did NOT load: bucket=%s\n%s",
				r.Mode, r.JohnFormat, r.InputKind, r.Name, r.Bucket, r.Detail)
		}
	}
}
