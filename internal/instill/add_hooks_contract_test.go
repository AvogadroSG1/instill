package instill

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Contract for instill-ahq.11: Pi/OMP-only instill add-hooks. Replaces the
// legacy .claude/settings.json SessionStart hook with managed, ledger-tracked
// zero-dependency instill-sync.ts session_start extensions in .pi/extensions
// and/or .omp/extensions. Main-authored; the implementer must not edit this
// file.

func ahq11Project(t *testing.T, manifest APMManifest) Project {
	t.Helper()
	return createAPMProject(t, manifest)
}

func ahq11Read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // Test fixture path.
	requireNoError(t, err)
	return string(data)
}

func ahq11MustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to not exist, err = %v", path, err)
	}
}

func ahq11Ledger(t *testing.T, root, harness string) extensionLedger {
	t.Helper()
	ledger, err := loadLedger(ledgerPath(root, harness))
	requireNoError(t, err)
	return ledger
}

func ahq11LedgerPaths(t *testing.T, root, harness string) []string {
	t.Helper()
	var paths []string
	for _, entry := range ahq11Ledger(t, root, harness).Entries {
		paths = append(paths, entry.Path)
	}
	return paths
}

func ahq11SyncOpts(project Project, runner CommandRunner, stdout *bytes.Buffer, frozen bool) SyncOptions {
	return SyncOptions{
		Project: project,
		Runner:  runner,
		Stdout:  stdout,
		Frozen:  frozen,
	}
}

func TestContractAddHooksPiGeneratesManagedExtension(t *testing.T) {
	t.Parallel()

	project := ahq11Project(t, APMManifest{Targets: []string{"pi"}})
	var stdout bytes.Buffer
	requireNoError(t, AddHooks(project, &stdout))

	content := ahq11Read(t, filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts"))
	requireContains(t, content, "session_start")
	requireContains(t, content, "instill sync")
	requireContains(t, content, "ctx.ui.notify")
	requireContains(t, content, "pi --approve")
	requireContains(t, content, "/trust")
	requireContains(t, content, "timeout")
	requireContains(t, content, `import { spawn } from "node:child_process"`)
	requireNotContains(t, content, "Bun.spawn")
	requireNotContains(t, content, "require(")

	paths := ahq11LedgerPaths(t, project.Root, "pi")
	requireEqual(t, 1, len(paths))
	requireEqual(t, ".pi/extensions/instill-sync.ts", paths[0])
	ahq11MustNotExist(t, filepath.Join(project.Root, ".omp", "extensions", "instill-sync.ts"))
	ahq11MustNotExist(t, filepath.Join(project.Root, ".claude", "settings.json"))
}

func TestContractAddHooksOMPGeneratesManagedExtension(t *testing.T) {
	t.Parallel()

	project := ahq11Project(t, APMManifest{XInstill: &XInstillManifest{Targets: []string{"omp"}}})
	var stdout bytes.Buffer
	requireNoError(t, AddHooks(project, &stdout))

	content := ahq11Read(t, filepath.Join(project.Root, ".omp", "extensions", "instill-sync.ts"))
	requireContains(t, content, "session_start")
	requireContains(t, content, "instill sync")
	requireContains(t, content, "ctx.ui.notify")
	requireContains(t, content, "timeout")
	requireNotContains(t, content, "pi --approve")

	paths := ahq11LedgerPaths(t, project.Root, "omp")
	requireEqual(t, 1, len(paths))
	requireEqual(t, ".omp/extensions/instill-sync.ts", paths[0])
	ahq11MustNotExist(t, filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts"))
	ahq11MustNotExist(t, filepath.Join(project.Root, ".claude", "settings.json"))
}

func TestContractAddHooksBothTargetsGenerateBothExtensions(t *testing.T) {
	t.Parallel()

	project := ahq11Project(t, APMManifest{
		Targets:  []string{"pi"},
		XInstill: &XInstillManifest{Targets: []string{"omp"}},
	})
	var stdout bytes.Buffer
	requireNoError(t, AddHooks(project, &stdout))

	ahq11MustNotExist(t, filepath.Join(project.Root, ".claude", "settings.json"))
	requireEqual(t, []string{".pi/extensions/instill-sync.ts"}, ahq11LedgerPaths(t, project.Root, "pi"))
	requireEqual(t, []string{".omp/extensions/instill-sync.ts"}, ahq11LedgerPaths(t, project.Root, "omp"))
}

func TestContractAddHooksIdempotent(t *testing.T) {
	t.Parallel()

	project := ahq11Project(t, APMManifest{Targets: []string{"pi"}})
	var first, second bytes.Buffer
	requireNoError(t, AddHooks(project, &first))
	before := ahq11Read(t, filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts"))
	beforeLedger := ahq11Read(t, ledgerPath(project.Root, "pi"))

	requireNoError(t, AddHooks(project, &second))
	requireEqual(t, before, ahq11Read(t, filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts")))
	requireEqual(t, beforeLedger, ahq11Read(t, ledgerPath(project.Root, "pi")))
}

func TestContractAddHooksNoTargetFailsAndTouchesNothing(t *testing.T) {
	t.Parallel()

	project := ahq11Project(t, APMManifest{})
	var stdout bytes.Buffer
	err := AddHooks(project, &stdout)
	if err == nil {
		t.Fatal("expected error for project targeting neither pi nor omp")
	}
	requireContains(t, err.Error(), "pi")
	requireContains(t, err.Error(), "omp")
	ahq11MustNotExist(t, filepath.Join(project.Root, ".pi"))
	ahq11MustNotExist(t, filepath.Join(project.Root, ".omp"))
	ahq11MustNotExist(t, filepath.Join(project.Root, ".claude", "settings.json"))
}

func TestContractAddHooksLeavesPreExistingClaudeSettingsUntouched(t *testing.T) {
	t.Parallel()

	project := ahq11Project(t, APMManifest{Targets: []string{"pi"}})
	claudeDir := filepath.Join(project.Root, ".claude")
	requireNoError(t, os.MkdirAll(claudeDir, 0o750))
	settings := filepath.Join(claudeDir, "settings.json")
	requireNoError(t, os.WriteFile(settings, []byte("{\"hooks\":{}}\n"), 0o644))

	var stdout bytes.Buffer
	requireNoError(t, AddHooks(project, &stdout))
	requireEqual(t, "{\"hooks\":{}}\n", ahq11Read(t, settings))
}

func TestContractAddHooksSurvivesSyncAndFrozen(t *testing.T) {
	t.Parallel()

	project := ahq11Project(t, APMManifest{Targets: []string{"pi"}})
	var stdout bytes.Buffer
	requireNoError(t, AddHooks(project, &stdout))
	before := ahq11Read(t, filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts"))
	beforeLedger := ahq11Read(t, ledgerPath(project.Root, "pi"))

	runner := recordingRunner(nil, nil)
	var syncOut bytes.Buffer
	requireNoError(t, SyncProject(ahq11SyncOpts(project, runner, &syncOut, false)))
	requireEqual(t, before, ahq11Read(t, filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts")))
	requireEqual(t, beforeLedger, ahq11Read(t, ledgerPath(project.Root, "pi")))

	var frozenOut bytes.Buffer
	requireNoError(t, SyncProject(ahq11SyncOpts(project, runner, &frozenOut, true)))
	requireEqual(t, before, ahq11Read(t, filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts")))
}

func TestContractAddHooksSurvivesSyncWithDiscoveredExtensions(t *testing.T) {
	t.Parallel()

	project := ahq11Project(t, APMManifest{Targets: []string{"pi"}})
	var stdout bytes.Buffer
	requireNoError(t, AddHooks(project, &stdout))

	// A discovered bundle extension must coexist with the generated hook:
	// sync wires the bundle symlink and preserves the generated entry.
	bundleDir := filepath.Join(project.Root, ".agents", "skills", "demo")
	requireNoError(t, os.MkdirAll(filepath.Join(bundleDir, "extensions"), 0o750))
	requireNoError(t, os.WriteFile(filepath.Join(bundleDir, "extensions", "demo.ts"), []byte("export const demo = true;\n"), 0o644))

	runner := recordingRunner(nil, nil)
	var syncOut bytes.Buffer
	requireNoError(t, SyncProject(ahq11SyncOpts(project, runner, &syncOut, false)))
	requireContains(t, ahq11Read(t, filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts")), "session_start")
	if _, err := os.Lstat(filepath.Join(project.Root, ".pi", "extensions", "demo.ts")); err != nil {
		t.Fatalf("expected discovered demo.ts to be wired: %v", err)
	}
	paths := ahq11LedgerPaths(t, project.Root, "pi")
	requireEqual(t, 2, len(paths))
	requireContains(t, strings.Join(paths, "\n"), ".pi/extensions/instill-sync.ts")
	requireContains(t, strings.Join(paths, "\n"), ".pi/extensions/demo.ts")

	var frozenOut bytes.Buffer
	requireNoError(t, SyncProject(ahq11SyncOpts(project, runner, &frozenOut, true)))
}

func TestContractAddHooksFrozenFailsClosedWhenGeneratedExtensionMissing(t *testing.T) {
	t.Parallel()

	project := ahq11Project(t, APMManifest{Targets: []string{"pi"}})
	var stdout bytes.Buffer
	requireNoError(t, AddHooks(project, &stdout))
	requireNoError(t, os.Remove(filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts")))

	runner := recordingRunner(nil, nil)
	var frozenOut bytes.Buffer
	if err := SyncProject(ahq11SyncOpts(project, runner, &frozenOut, true)); err == nil {
		t.Fatal("expected frozen sync to fail when the generated extension is missing")
	}
}

func TestContractAddHooksGeneratedContentBoundedTimeoutAndFailSoft(t *testing.T) {
	t.Parallel()

	project := ahq11Project(t, APMManifest{Targets: []string{"pi"}})
	var stdout bytes.Buffer
	requireNoError(t, AddHooks(project, &stdout))

	content := ahq11Read(t, filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts"))
	requireContains(t, content, "spawn")
	requireContains(t, content, "instill")
	lower := strings.ToLower(content)
	requireContains(t, lower, "offline")
	requireContains(t, lower, "not installed")
	requireContains(t, lower, "path")
}
