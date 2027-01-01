//go:build !windows

package instill

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// verifyGrandchildDead polls until the pid recorded by the fake binary is
// gone, failing if it survives the probe timeout.
func verifyGrandchildDead(t *testing.T, pidFile string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		data, err := os.ReadFile(pidFile) //nolint:gosec // test temp file
		pid, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
		if err == nil && convErr == nil && pid > 0 && pidAlive(pid) {
			// still running (or a zombie not yet reaped)
		} else if err == nil && convErr == nil && pid > 0 {
			return // process gone or zombie
		}
		if time.Now().After(deadline) {
			t.Fatalf("sleep grandchild pid %d still alive after probe timeout", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// pidAlive reports whether pid is a live (non-zombie) process. A killed
// grandchild may linger as a zombie when no init reaps it, so a bare
// Kill(pid, 0) would falsely report it alive.
func pidAlive(pid int) bool {
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output() //nolint:gosec // pid read from test temp file
	if err != nil {
		return false
	}
	stat := strings.TrimSpace(string(out))
	return stat != "" && !strings.HasPrefix(stat, "Z")
}
