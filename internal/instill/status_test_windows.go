//go:build windows

package instill

import "testing"

// verifyGrandchildDead is a no-op on Windows; the hanging-binary test
// skips there because its fixture is a POSIX shell script.
func verifyGrandchildDead(t *testing.T, pidFile string) { t.Helper() }
