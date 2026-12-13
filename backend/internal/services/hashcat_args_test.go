package services

import (
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
)

// TestValidateJohnAdditionalArgsRejectsSystemFlags proves every system-owned
// John flag is blocked on the john path, in each form john would accept it
// (double dash, single dash, =value, mixed case).
func TestValidateJohnAdditionalArgsRejectsSystemFlags(t *testing.T) {
	blocked := []string{
		"--format=raw-md5",
		"-format=raw-md5",
		"--wordlist=/x/rockyou.txt",
		"--mask=?a?a?a",
		"--rules=Jumbo",
		"--incremental",
		"--incremental=ASCII",
		"--node=1-2/4",
		"--fork=8",
		"--max-run-time=60",
		"--pot=/x/john.pot",
		"--session=mysession",
		"--restore",
		"--show",
		"--stdout",
		"--test",
		"--test=10",
		"--config=/x/john.conf",
		"--conf=/x/john.conf",
		"--Format=raw-md5", // case-insensitive
	}
	for _, arg := range blocked {
		if err := ValidateAdditionalArgsForEngine(arg, models.BinaryTypeJohn); err == nil {
			t.Errorf("john arg %q should be rejected, got nil", arg)
		}
	}
}

// TestValidateJohnAdditionalArgsAllowsBenign proves a benign John option that
// the system does not own passes validation.
func TestValidateJohnAdditionalArgsAllowsBenign(t *testing.T) {
	ok := []string{
		"",
		"--verbosity=2",
		"--min-length=4 --max-length=8",
		"--loopback",
	}
	for _, arg := range ok {
		if err := ValidateAdditionalArgsForEngine(arg, models.BinaryTypeJohn); err != nil {
			t.Errorf("john arg %q should pass, got %v", arg, err)
		}
	}
}

// TestValidateJohnAdditionalArgsShellGuard proves the shared shell-metacharacter
// guard still fires on the john path (it is reused, not forked).
func TestValidateJohnAdditionalArgsShellGuard(t *testing.T) {
	bad := []string{
		"--verbosity=2 ; rm -rf /",
		"--loopback && curl evil",
		"--min-length=$(whoami)",
		"--max-length=4 | nc x 1",
	}
	for _, arg := range bad {
		if err := ValidateAdditionalArgsForEngine(arg, models.BinaryTypeJohn); err == nil {
			t.Errorf("john arg %q should trip the shell guard, got nil", arg)
		}
	}
}

// TestValidateHashcatAdditionalArgsUnchanged proves the hashcat path is
// byte-identical: ValidateAdditionalArgs and ValidateAdditionalArgsForEngine
// with the hashcat engine (and with the empty default engine) return the same
// error for the same input, and the known accept/reject set is preserved.
func TestValidateHashcatAdditionalArgsUnchanged(t *testing.T) {
	inputs := []string{
		"",
		"-m 0",                 // blocked (hash type)
		"--hash-type=0",        // blocked
		"-r rules/best64.rule", // blocked
		"--session=x",          // blocked (hashcat owns session)
		"--loopback",           // allowed
		"-O -w 3",              // allowed (optimized kernel, workload)
		"--format=raw-md5",     // allowed under hashcat: not a hashcat flag
		"foo ; bar",            // shell metacharacter
	}
	for _, in := range inputs {
		legacy := ValidateAdditionalArgs(in)
		explicit := ValidateAdditionalArgsForEngine(in, models.BinaryTypeHashcat)
		empty := ValidateAdditionalArgsForEngine(in, "")
		if !sameErr(legacy, explicit) {
			t.Errorf("hashcat explicit mismatch for %q: legacy=%v explicit=%v", in, legacy, explicit)
		}
		if !sameErr(legacy, empty) {
			t.Errorf("empty-engine default must equal hashcat for %q: legacy=%v empty=%v", in, legacy, empty)
		}
	}

	// Spot-check the concrete accept/reject expectations.
	if err := ValidateAdditionalArgs("-m 0"); err == nil {
		t.Error(`"-m 0" must be rejected on the hashcat path`)
	}
	if err := ValidateAdditionalArgs("--loopback"); err != nil {
		t.Errorf(`"--loopback" must pass on the hashcat path, got %v`, err)
	}
	// The John-only blocklist must not leak into hashcat: "--format" is not a
	// hashcat system flag, so it passes under hashcat but is blocked under John.
	if err := ValidateAdditionalArgsForEngine("--format=raw-md5", models.BinaryTypeHashcat); err != nil {
		t.Errorf(`"--format" must pass under hashcat, got %v`, err)
	}
	if err := ValidateAdditionalArgsForEngine("--format=raw-md5", models.BinaryTypeJohn); err == nil {
		t.Error(`"--format" must be rejected under john`)
	}
}

func sameErr(a, b error) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	if a == nil {
		return true
	}
	return a.Error() == b.Error()
}
