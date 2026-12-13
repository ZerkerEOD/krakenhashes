package jobs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestJohnExecutor_EndToEnd_RealBinary drives a full ExecuteTask lifecycle
// against a REAL john binary: a one-hash raw-md5 list cracked by a two-word
// wordlist. It proves command build, spawn, exit-0 completion, and crack
// capture via `john --show` into the outfile — end to end, on the real path.
//
// It is gated on KH_JOHN_TEST_BINARY (absolute path to a runnable `john`, e.g.
// the Phase 0 spike's scratchpad .../john-repo/run/john). Without it, or if the
// binary will not start, the test SKIPS so CI with no john stays green.
func TestJohnExecutor_EndToEnd_RealBinary(t *testing.T) {
	bin := os.Getenv("KH_JOHN_TEST_BINARY")
	if bin == "" {
		t.Skip("set KH_JOHN_TEST_BINARY to a runnable john binary to run the end-to-end John test")
	}
	if fi, err := os.Stat(bin); err != nil || fi.IsDir() {
		t.Skipf("KH_JOHN_TEST_BINARY=%q is not a file: %v", bin, err)
	}
	// Runnability probe: `john --help` exits 0 on a working build.
	if err := exec.Command(bin, "--help").Run(); err != nil {
		t.Skipf("KH_JOHN_TEST_BINARY=%q is not runnable: %v", bin, err)
	}

	dataDir := t.TempDir()

	// raw-md5("password") — matches the Phase 0 capture's pot entry.
	const md5Password = "5f4dcc3b5aa765d61d8327deb882cf99"
	if err := os.WriteFile(filepath.Join(dataDir, "hashlist.txt"), []byte(md5Password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "wl.txt"), []byte("password\nhunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	const taskID = "11111111-1111-1111-1111-111111111111"
	assignment := &JobTaskAssignment{
		TaskID:         taskID,
		AttackMode:     int(AttackModeStraight),
		Engine:         engineJohn,
		JohnFormat:     "raw-md5",
		HashlistPath:   "hashlist.txt",
		WordlistPaths:  []string{"wl.txt"},
		BinaryPath:     bin, // absolute => resolveJohnBinary's direct-path branch
		ReportInterval: 1,
		KeyspaceStart:  0,
		KeyspaceEnd:    2,
	}

	e := NewJohnExecutor(dataDir)
	proc, err := e.ExecuteTask(context.Background(), assignment)
	if err != nil {
		t.Fatalf("ExecuteTask: %v", err)
	}

	final := drainToTerminal(t, proc, 60*time.Second)
	if final != "completed" {
		t.Fatalf("final status = %q; want completed", final)
	}

	cracks, err := e.RetransmitOutfile(taskID)
	if err != nil {
		t.Fatalf("RetransmitOutfile: %v", err)
	}
	if len(cracks) != 1 || cracks[0].Plain != "password" {
		t.Fatalf("outfile cracks = %+v; want one crack with plain \"password\"", cracks)
	}

	if n, err := e.GetOutfileLineCount(taskID); err != nil || n != 1 {
		t.Fatalf("GetOutfileLineCount = %d, %v; want 1, nil", n, err)
	}
}

// TestJohnExecutor_RunSpeedTest_RealBinary benchmarks raw-md5 against a REAL
// john binary and asserts a plausible nonzero c/s, exercising the full
// RunSpeedTest path (command build, `john --test` exec, c/s-real parse). Gated
// on KH_JOHN_TEST_BINARY like the end-to-end test; SKIPs without it so CI with
// no john stays green.
func TestJohnExecutor_RunSpeedTest_RealBinary(t *testing.T) {
	bin := os.Getenv("KH_JOHN_TEST_BINARY")
	if bin == "" {
		t.Skip("set KH_JOHN_TEST_BINARY to a runnable john binary to run the John speed-test")
	}
	if fi, err := os.Stat(bin); err != nil || fi.IsDir() {
		t.Skipf("KH_JOHN_TEST_BINARY=%q is not a file: %v", bin, err)
	}
	if err := exec.Command(bin, "--help").Run(); err != nil {
		t.Skipf("KH_JOHN_TEST_BINARY=%q is not runnable: %v", bin, err)
	}

	e := NewJohnExecutor(t.TempDir())
	assignment := &JobTaskAssignment{
		TaskID:     "22222222-2222-2222-2222-222222222222",
		Engine:     engineJohn,
		JohnFormat: "raw-md5",
		BinaryPath: bin, // absolute => resolveJohnBinary's direct-path branch
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// testDuration=1: a one-second-per-cost measurement is plenty for raw-md5.
	speed, devices, effKeyspace, baseKeyspace, err := e.RunSpeedTest(ctx, assignment, 1, 0)
	if err != nil {
		t.Fatalf("RunSpeedTest: %v", err)
	}
	if speed <= 0 {
		t.Fatalf("RunSpeedTest speed = %d; want a plausible nonzero c/s", speed)
	}
	// John keyspace is sized by the backend, not this benchmark (parity with
	// hashcat's now-always-0 agentBaseKeyspace).
	if effKeyspace != 0 || baseKeyspace != 0 {
		t.Errorf("RunSpeedTest keyspaces = (%d, %d); want (0, 0)", effKeyspace, baseKeyspace)
	}
	if len(devices) != 1 || devices[0].Speed != speed {
		t.Errorf("RunSpeedTest devices = %+v; want one device carrying the total speed %d", devices, speed)
	}
	t.Logf("john raw-md5 speed test: %d c/s real", speed)
}

// TestJohnExecutor_RunSpeedTest_EmptyFormatRefuses proves the executor refuses
// (does not fabricate a speed) when no John format is set — no binary needed.
func TestJohnExecutor_RunSpeedTest_EmptyFormatRefuses(t *testing.T) {
	e := NewJohnExecutor(t.TempDir())
	_, _, _, _, err := e.RunSpeedTest(context.Background(),
		&JobTaskAssignment{TaskID: "x", Engine: engineJohn}, 1, 0)
	if err == nil {
		t.Fatal("RunSpeedTest with empty JohnFormat returned nil error; want a refusal")
	}
}

// drainToTerminal consumes a process's ProgressChannel until it closes or a
// terminal status (completed/failed/stopped) is seen, and returns that status.
// Any crack batches seen along the way are ignored here (asserted via the
// outfile instead).
func drainToTerminal(t *testing.T, proc *HashcatProcess, timeout time.Duration) string {
	t.Helper()
	deadline := time.After(timeout)
	var last string
	for {
		select {
		case p, ok := <-proc.ProgressChannel:
			if !ok {
				return last
			}
			switch p.Status {
			case "completed", "failed", "stopped":
				last = p.Status
				// Keep draining until the channel closes so the run goroutine
				// finishes its teardown, but remember the terminal status.
			}
		case <-deadline:
			t.Fatalf("timed out after %s waiting for john task to finish (last status %q)", timeout, last)
			return last
		}
	}
}
