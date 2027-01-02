//go:build !windows

package instill

import "syscall"

func killTestDaemon(pid int) {
	_ = syscall.Kill(pid, syscall.SIGTERM) //nolint:errcheck // best-effort cleanup
}
