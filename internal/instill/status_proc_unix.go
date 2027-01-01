//go:build !windows

package instill

import (
	"os/exec"
	"syscall"
)

// configureVersionProbe kills the probe's whole process group on timeout so
// a hanging wrapper (e.g. `#!/bin/sh` running `sleep`) cannot outlive the
// bounded probe.
func configureVersionProbe(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// cleanupVersionProbe unconditionally kills the probe's process group after
// Output returns. A wrapper that backgrounds `sleep` and exits 0 makes
// Wait return ErrWaitDelay without invoking Cancel, leaving the grandchild
// alive; this catches that path too.
func cleanupVersionProbe(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
