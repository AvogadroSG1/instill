package instill

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Contract for instill-ahq.1 (RED): APM >= 1.0.2 hard floor, no brew side
// effects, prompt type retired, SKILL_LIBRARY_PATH fallback removed.

func TestContractEnsureAPMRejectsBelowFloorWithoutBrew(t *testing.T) {
	calls := []string{}
	runner := func(name string, args ...string) ([]byte, error) {
		calls = append(calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
		return []byte("apm 1.0.1\n"), nil
	}
	err := EnsureAPM(runner)
	if err == nil {
		t.Fatal("EnsureAPM() error = nil, want ExitEnvironment for apm 1.0.1")
	}
	if got := ExitCode(err); got != ExitEnvironment {
		t.Fatalf("ExitCode = %v, want ExitEnvironment", got)
	}
	msg := ErrorMessage(err)
	if !strings.Contains(msg, "1.0.1") || !strings.Contains(msg, MinAPMVersion) {
		t.Fatalf("error %q must show detected 1.0.1 vs required %s", msg, MinAPMVersion)
	}
	for _, call := range calls {
		if strings.HasPrefix(call, "brew") {
			t.Fatalf("EnsureAPM invoked brew: %v", calls)
		}
	}
}

func TestContractEnsureAPMRejectsMissingWithoutBrew(t *testing.T) {
	calls := []string{}
	runner := func(name string, args ...string) ([]byte, error) {
		calls = append(calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
		return nil, exec.ErrNotFound
	}
	err := EnsureAPM(runner)
	if err == nil {
		t.Fatal("EnsureAPM() error = nil, want ExitEnvironment for missing apm")
	}
	if got := ExitCode(err); got != ExitEnvironment {
		t.Fatalf("ExitCode = %v, want ExitEnvironment", got)
	}
	if !strings.Contains(ErrorMessage(err), MinAPMVersion) {
		t.Fatalf("error %q must name required %s", ErrorMessage(err), MinAPMVersion)
	}
	for _, call := range calls {
		if strings.HasPrefix(call, "brew") {
			t.Fatalf("EnsureAPM invoked brew: %v", calls)
		}
	}
}

func TestContractEnsureAPMAcceptsFloor(t *testing.T) {
	calls := []string{}
	runner := func(name string, args ...string) ([]byte, error) {
		calls = append(calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
		return []byte("Agent Package Manager (APM) CLI version 1.0.2 (c4c9fcd)\n"), nil
	}
	if err := EnsureAPM(runner); err != nil {
		t.Fatalf("EnsureAPM() error = %v, want nil for apm 1.0.2", err)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %v, want only apm --version", calls)
	}
}

func TestContractMinAPMVersionIs102(t *testing.T) {
	if MinAPMVersion != "1.0.2" {
		t.Fatalf("MinAPMVersion = %q, want %q", MinAPMVersion, "1.0.2")
	}
}

func TestContractResolveLibraryPathIgnoresLegacyEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("INSTILL_LIBRARY_PATH", "")
	legacy := t.TempDir()
	if err := os.MkdirAll(filepath.Join(legacy, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SKILL_LIBRARY_PATH", legacy)
	_, err := ResolveLibraryPath(ConfigResolverOptions{})
	if err == nil {
		t.Fatal("ResolveLibraryPath() error = nil, want failure when only SKILL_LIBRARY_PATH is set")
	}
	if !strings.Contains(ErrorMessage(err), "INSTILL_LIBRARY_PATH") {
		t.Fatalf("error %q must direct to INSTILL_LIBRARY_PATH", ErrorMessage(err))
	}
}

func TestContractLibraryTypePromptRejected(t *testing.T) {
	if err := ValidateLibraryType(LibraryTypePrompt); err == nil {
		t.Fatal("ValidateLibraryType(prompt) = nil, want retirement error")
	} else if !strings.Contains(ErrorMessage(err), "retired") && !strings.Contains(strings.ToLower(ErrorMessage(err)), "prompt") {
		t.Fatalf("error %q must explain prompt retirement", ErrorMessage(err))
	}
	for _, typ := range []LibraryType{LibraryTypeSkill, LibraryTypePlugin, LibraryTypeMCP, LibraryTypeInstruction} {
		if err := ValidateLibraryType(typ); err != nil {
			t.Fatalf("ValidateLibraryType(%q) error = %v, want nil", typ, err)
		}
	}
	var _ = errors.New // keep errors import if unused in future edits
}
