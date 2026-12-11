package instill

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

const (
	APMBrewFormula = "apm"
	MinAPMVersion  = "0.22.0"
)

type CommandRunner func(name string, args ...string) ([]byte, error)

func EnsureAPM(runner CommandRunner) error {
	if runner == nil {
		runner = defaultCommandRunner
	}

	version, err := apmVersion(runner)
	if err == nil {
		if versionAtLeast(version, MinAPMVersion) {
			return nil
		}
		if err := runCommand(runner, "brew", "upgrade", APMBrewFormula); err != nil {
			return wrapCommandError("brew", err)
		}
		version, err = apmVersion(runner)
		if err != nil {
			return wrapAPMEnvironmentError(err)
		}
		if !versionAtLeast(version, MinAPMVersion) {
			return NewExitError(ExitEnvironment, fmt.Sprintf("error: apm %s is below required minimum %s; upgrade apm manually", version, MinAPMVersion))
		}
		return nil
	}
	if !isCommandMissing(err) {
		return wrapAPMEnvironmentError(err)
	}

	if err := ensureBrew(runner); err != nil {
		return err
	}
	if err := runCommand(runner, "brew", "install", APMBrewFormula); err != nil {
		return wrapCommandError("brew", err)
	}
	_, err = apmVersion(runner)
	return wrapAPMEnvironmentError(err)
}

func RunAPMInstall(runner CommandRunner, root string) error {
	return withRootLocks(context.Background(), []string{root}, func(ctx context.Context, held *heldLocks) error {
		manifest, err := prepareStandaloneAPMManifest(root)
		if err != nil {
			return err
		}
		return runAPMInstallLocked(ctx, held, runner, root, newMCPInstallPolicy(nil, manifest.Dependencies.MCP, false), nil)
	})
}

func runAPMInstallLocked(ctx context.Context, held *heldLocks, runner CommandRunner, root string, policy mcpInstallPolicy, rollback *manifestRollback) error {
	if err := held.requireContext(ctx, root); err != nil {
		return err
	}
	before, err := captureMCPEnableState(root)
	if err != nil {
		return err
	}
	if policy.ManagePi {
		if err := validatePiMCPPolicy(root, before, policy); err != nil {
			return err
		}
	}
	if runner == nil {
		runner = defaultCommandRunner
	}
	args := []string{"install", "--root", root}
	targets := policy.Targets
	if len(targets) == 0 {
		targets = DetectHarnessTargets(root)
	}
	// agent-skills has no MCP adapter. Pi definitions are deployed by Instill,
	// while APM's package-only mode still owns native skill deployment.
	if policy.ManagePi && projectHasPi(root) && len(policy.Dependencies) > 0 && len(targets) == 1 && targets[0] == "agent-skills" {
		args = append(args, "--only", "apm")
	}
	if err := runCommand(runner, "apm", args...); err != nil {
		installErr := wrapCommandError("apm", err)
		if restoration := reconcileMCPEnableState(ctx, held, root, before, policy, false); restoration != nil {
			installErr = filesystemError("error: APM install failed and MCP enable state restoration failed", installErr, restoration)
		}
		if rollback == nil {
			return installErr
		}
		if restoreErr := rollback.restore(ctx, held, root); restoreErr != nil {
			return filesystemError("error: cannot restore apm.yml after APM install failed; review the manifest before retrying", installErr, restoreErr)
		}
		notice := "error: restored apm.yml after APM install failed"
		if !rollback.existed {
			notice = "error: removed newly created apm.yml after APM install failed"
		}
		return newExitErrorWithCause(ExitCode(installErr), ErrorMessage(installErr)+"\n"+notice, installErr)
	}
	if err := reconcileMCPEnableState(ctx, held, root, before, policy, true); err != nil {
		return err
	}
	if policy.ManagePi {
		return reconcilePiMCPConfig(ctx, held, root, before, policy, true)
	}
	return nil
}

func RunAPMCompile(runner CommandRunner, root string) error {
	return withRootLocks(context.Background(), []string{root}, func(ctx context.Context, held *heldLocks) error {
		if _, err := prepareStandaloneAPMManifest(root); err != nil {
			return err
		}
		return runAPMCompileLocked(ctx, held, runner, root)
	})
}

func runAPMCompileLocked(ctx context.Context, held *heldLocks, runner CommandRunner, root string) error {
	if err := held.requireContext(ctx, root); err != nil {
		return err
	}
	if runner == nil {
		runner = defaultCommandRunner
	}
	if err := runCommand(runner, "apm", "compile", "--root", root); err != nil {
		return wrapCommandError("apm", err)
	}
	return nil
}

func RunAPMPrune(runner CommandRunner, root string) error {
	return withRootLocks(context.Background(), []string{root}, func(ctx context.Context, held *heldLocks) error {
		return runAPMPruneLocked(ctx, held, runner, root)
	})
}

func runAPMPruneLocked(ctx context.Context, held *heldLocks, runner CommandRunner, root string) error {
	if err := held.requireContext(ctx, root); err != nil {
		return err
	}
	var err error
	if runner == nil {
		err = runCommandInDir(root, "apm", "prune")
	} else {
		err = runCommand(runner, "apm", "prune")
	}
	if err != nil {
		return wrapCommandError("apm", err)
	}
	return nil
}

func defaultCommandRunner(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).CombinedOutput() //nolint:gosec // Command names are fixed and args are controlled by the caller.
}

func runCommandInDir(root string, name string, args ...string) error {
	command := exec.Command(name, args...) //nolint:gosec // Command names are fixed and args are controlled by the caller.
	command.Dir = root
	output, err := command.CombinedOutput()
	if err != nil {
		return &commandError{name: name, err: err, output: output}
	}
	return nil
}

func ensureBrew(runner CommandRunner) error {
	if err := runCommand(runner, "brew", "--version"); err != nil {
		if isCommandMissing(err) {
			return NewExitError(ExitEnvironment, "error: brew required to install apm; install from https://brew.sh")
		}
		return wrapCommandError("brew", err)
	}
	return nil
}

func apmVersion(runner CommandRunner) (string, error) {
	output, err := runner("apm", "--version")
	if err != nil {
		return "", err
	}

	fields := strings.Fields(strings.TrimSpace(string(output)))
	if len(fields) == 0 {
		return "", NewExitError(ExitGeneral, "error: apm --version returned empty output")
	}

	for idx := len(fields) - 1; idx >= 0; idx-- {
		candidate := strings.TrimPrefix(fields[idx], "v")
		if isDottedNumericVersion(candidate) {
			return candidate, nil
		}
	}

	return "", NewExitError(ExitGeneral, "error: apm --version did not contain a semantic version")
}

func isDottedNumericVersion(value string) bool {
	parts := strings.Split(value, ".")
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if _, err := strconv.Atoi(part); err != nil {
			return false
		}
	}
	return true
}

func runCommand(runner CommandRunner, name string, args ...string) error {
	output, err := runner(name, args...)
	if err != nil {
		return &commandError{name: name, err: err, output: output}
	}
	return nil
}

type commandError struct {
	name   string
	err    error
	output []byte
}

func (e *commandError) Error() string { return e.err.Error() }
func (e *commandError) Unwrap() error { return e.err }

func wrapCommandError(name string, err error) error {
	if err == nil {
		return nil
	}
	if isCommandMissing(err) && name == "brew" {
		return NewExitError(ExitEnvironment, "error: brew required to install apm; install from https://brew.sh")
	}
	msg := fmt.Sprintf("error: %s command failed: %v", name, err)
	if cmdErr, ok := errors.AsType[*commandError](err); ok {
		if trimmed := strings.TrimSpace(string(cmdErr.output)); trimmed != "" {
			msg += "\n" + trimmed
		}
	}
	return NewExitError(ExitGeneral, msg)
}

func wrapAPMEnvironmentError(err error) error {
	if err == nil {
		return nil
	}
	return NewExitError(ExitEnvironment, fmt.Sprintf("error: apm command failed: %v", err))
}

func isCommandMissing(err error) bool {
	return err == exec.ErrNotFound || errors.Is(err, exec.ErrNotFound)
}

func versionAtLeast(actual string, minimum string) bool {
	actualParts := parseVersion(actual)
	minimumParts := parseVersion(minimum)
	maxLen := len(actualParts)
	if len(minimumParts) > maxLen {
		maxLen = len(minimumParts)
	}

	for idx := 0; idx < maxLen; idx++ {
		actualValue := versionPart(actualParts, idx)
		minimumValue := versionPart(minimumParts, idx)
		if actualValue > minimumValue {
			return true
		}
		if actualValue < minimumValue {
			return false
		}
	}

	return true
}

func parseVersion(value string) []int {
	parts := strings.Split(value, ".")
	parsed := make([]int, 0, len(parts))
	for _, part := range parts {
		number, err := strconv.Atoi(part)
		if err != nil {
			return []int{0}
		}
		parsed = append(parsed, number)
	}
	return parsed
}

func versionPart(parts []int, idx int) int {
	if idx >= len(parts) {
		return 0
	}
	return parts[idx]
}
