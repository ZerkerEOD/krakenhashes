//go:build !windows

package jobs

import (
	"fmt"
	"os/exec"
	"syscall"
)

// This file holds the Unix process-group handling for the John executor. John's
// status mechanism is SIGUSR1 (it has no --status-json), and --fork spawns child
// processes that must all receive the signal and all be killed on stop. We put
// john in its own process group (Setpgid) so a single group-directed signal
// reaches the parent and every fork child at once — the same idiom the agent's
// launcher uses for its own child tree (internal/launcher/proc_unix.go).
//
// SIGUSR1 does not exist on Windows, so all of this lives behind a build tag; see
// john_proc_windows.go for the stubbed counterparts.

// configureJohnSysProcAttr puts the john process in a new process group so the
// executor can signal the whole group (parent + --fork children).
func configureJohnSysProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// signalJohnStatus pokes john to emit a status line by sending SIGUSR1 to its
// process group. With Setpgid the group id equals the leader's pid, so the
// negative-pid form reaches the parent and all fork children. Falls back to
// signalling just the leader if the group send fails.
func signalJohnStatus(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return fmt.Errorf("john status signal: no process")
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGUSR1); err != nil {
		return cmd.Process.Signal(syscall.SIGUSR1)
	}
	return nil
}

// terminateJohnProcess stops john and any --fork children. It sends SIGTERM to
// the process group first (graceful), then the caller's defer/kill path SIGKILLs
// if the process has not exited. Group-directed so no fork child is orphaned.
func terminateJohnProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
}

// killJohnProcess hard-kills john and any --fork children (SIGKILL to the group,
// falling back to the single process).
func killJohnProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		_ = cmd.Process.Kill()
	}
}
