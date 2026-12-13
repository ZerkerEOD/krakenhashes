//go:build windows

package jobs

import (
	"fmt"
	"os/exec"
)

// Windows counterparts of the Unix John process helpers. John's SIGUSR1 status
// mechanism is POSIX-only, so status-via-signal is unsupported here: on Windows
// John exposes status through other means (keyboard/stdin) that the CPU Phase-3
// executor does not drive. The executor treats a signal error as "no live status
// available" and still reports completion/failure from the exit code, which is
// cross-platform. See john_proc_unix.go for the real implementations.
//
// NOTE(phase 4): if Windows John agents become a target, wire a Windows-native
// status source here (e.g. stdin poke) instead of SIGUSR1.

func configureJohnSysProcAttr(cmd *exec.Cmd) {
	// No process-group setup needed; Kill terminates the child directly.
}

func signalJohnStatus(cmd *exec.Cmd) error {
	return fmt.Errorf("john status signal: SIGUSR1 unsupported on windows")
}

func terminateJohnProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}

func killJohnProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
