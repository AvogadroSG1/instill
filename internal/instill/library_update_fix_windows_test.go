//go:build windows

package instill

import "os"

func killTestDaemon(pid int) {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	_ = proc.Kill()
}
