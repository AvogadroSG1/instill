//go:build windows

package instill

import "os/exec"

// configureVersionProbe keeps default cancellation on Windows.
func configureVersionProbe(cmd *exec.Cmd) {}

// cleanupVersionProbe is a no-op on Windows.
func cleanupVersionProbe(cmd *exec.Cmd) {}
