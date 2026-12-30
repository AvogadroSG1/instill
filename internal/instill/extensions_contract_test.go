package instill

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Contract for instill-ahq.10: Pi/OMP extension + hook symlink wiring,
// collision handling, declarative JSON hook index, and --frozen read-only
// verification. Main-authored; the implementer must not edit this file.

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	requireNoError(t, err)
	var decoded map[string]any
	requireNoError(t, json.Unmarshal(data, &decoded))
	return decoded
}

func requireSymlinkTarget(t *testing.T, link, want string) {
	t.Helper()
	got, err := os.Readlink(link)
	requireNoError(t, err)
	requireEqual(t, want, got)
}

func requireErrorContains(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %q, got nil", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not contain %q", err.Error(), want)
	}
}

// bundleRunner materializes apm_modules bundles when `apm install` runs,
// simulating APM having deployed the selected packages.
type bundleRunner struct {
	calls   *[]string
	bundles map[string]map[string]string // bundle dir name -> rel path -> content
	root    string
}

func (r *bundleRunner) run(name string, args ...string) ([]byte, error) {
	command := strings.TrimSpace(name + " " + strings.Join(args, " "))
	if r.calls != nil {
		*r.calls = append(*r.calls, command)
	}
	if command == "apm --version" {
		return []byte("apm 1.0.2\n"), nil
	}
	if strings.HasPrefix(command, "apm install") {
		for dir, files := range r.bundles {
			for rel, content := range files {
				path := filepath.Join(r.root, "apm_modules", dir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					return nil, err
				}
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					return nil, err
				}
			}
		}
	}
	return []byte("ok\n"), nil
}

func TestContractExtensionsSyncWiresRelativeSymlinksAndLedgers(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	runner := &bundleRunner{
		root: project.Root,
		bundles: map[string]map[string]string{
			"acme/ext-pkg": {
				"extensions/foo.ts":          "export const foo = 1;\n",
				"extensions/bar/index.js":    "export const bar = 1;\n",
				"pi/extensions/pi-only.ts":   "export const piOnly = 1;\n",
				"omp/extensions/omp-only.ts": "export const ompOnly = 1;\n",
				"hooks/pre/check.ts":         "export const pre = 1;\n",
				"hooks/post/notify.js":       "export const post = 1;\n",
			},
		},
	}
	var calls []string
	runner.calls = &calls
	var stdout bytes.Buffer
	requireNoError(t, SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: &stdout,
	}))

	// Relative symlinks, preserving natural filenames.
	requireSymlinkTarget(t, filepath.Join(project.Root, ".pi", "extensions", "foo.ts"), filepath.FromSlash("../../apm_modules/acme/ext-pkg/extensions/foo.ts"))
	requireSymlinkTarget(t, filepath.Join(project.Root, ".pi", "extensions", "bar", "index.js"), filepath.FromSlash("../../../apm_modules/acme/ext-pkg/extensions/bar/index.js"))
	requireSymlinkTarget(t, filepath.Join(project.Root, ".pi", "extensions", "pi-only.ts"), filepath.FromSlash("../../apm_modules/acme/ext-pkg/pi/extensions/pi-only.ts"))
	requireSymlinkTarget(t, filepath.Join(project.Root, ".omp", "extensions", "omp-only.ts"), filepath.FromSlash("../../apm_modules/acme/ext-pkg/omp/extensions/omp-only.ts"))
	requireSymlinkTarget(t, filepath.Join(project.Root, ".omp", "hooks", "pre", "check.ts"), filepath.FromSlash("../../../apm_modules/acme/ext-pkg/hooks/pre/check.ts"))
	requireSymlinkTarget(t, filepath.Join(project.Root, ".omp", "hooks", "post", "notify.js"), filepath.FromSlash("../../../apm_modules/acme/ext-pkg/hooks/post/notify.js"))

	// Ledgers record every managed path, sorted deterministically.
	piLedger := readJSONFile(t, filepath.Join(project.Root, ".pi", ".instill-extensions.json"))
	ompLedger := readJSONFile(t, filepath.Join(project.Root, ".omp", ".instill-extensions.json"))
	piEntries, ok := piLedger["entries"].([]any)
	if !ok || len(piEntries) != 3 {
		t.Fatalf("expected 3 pi ledger entries, got %v", piLedger)
	}
	ompEntries, ok := ompLedger["entries"].([]any)
	if !ok || len(ompEntries) != 3 {
		t.Fatalf("expected 3 omp ledger entries, got %v", ompLedger)
	}

	// No pi/omp CLI invocations, no home-scope mutation.
	for _, call := range calls {
		if strings.HasPrefix(call, "pi ") || strings.HasPrefix(call, "omp ") {
			t.Fatalf("sync invoked harness CLI: %s", call)
		}
	}
}

func TestContractExtensionsSyncAdoptsExactTargetSymlink(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	// Pre-create the destination symlink pointing at exactly the desired target.
	dest := filepath.Join(project.Root, ".pi", "extensions", "foo.ts")
	requireNoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
	requireNoError(t, os.Symlink(filepath.FromSlash("../../apm_modules/acme/ext-pkg/extensions/foo.ts"), dest))
	runner := &bundleRunner{
		root: project.Root,
		bundles: map[string]map[string]string{
			"acme/ext-pkg": {"extensions/foo.ts": "export const foo = 1;\n"},
		},
	}
	var stdout bytes.Buffer
	requireNoError(t, SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: &stdout,
	}))
	requireSymlinkTarget(t, dest, filepath.FromSlash("../../apm_modules/acme/ext-pkg/extensions/foo.ts"))
	ledger := readJSONFile(t, filepath.Join(project.Root, ".pi", ".instill-extensions.json"))
	entries, _ := ledger["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("expected adopted entry in ledger, got %v", ledger)
	}
	if !strings.Contains(stdout.String(), "adopted") {
		t.Fatalf("expected one-line adoption note, got stdout %q", stdout.String())
	}
}

func TestContractExtensionsSyncNonTTYCollisionFailsFast(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	dest := filepath.Join(project.Root, ".pi", "extensions", "foo.ts")
	requireNoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
	requireNoError(t, os.WriteFile(dest, []byte("hand-authored\n"), 0o644))
	runner := &bundleRunner{
		root: project.Root,
		bundles: map[string]map[string]string{
			"acme/ext-pkg": {"extensions/foo.ts": "export const foo = 1;\n"},
		},
	}
	err := SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
	})
	requireErrorContains(t, err, "foo.ts")
	requireEqual(t, "hand-authored\n", readFile(t, dest))
}

func TestContractExtensionsSyncGeneratesDeterministicHookIndex(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	runner := &bundleRunner{
		root: project.Root,
		bundles: map[string]map[string]string{
			"acme/hook-pkg": {
				"hooks/hooks.json": `{
					"hooks": {
						"PreToolUse": [{"type": "command", "command": "echo pre", "matcher": "Bash", "timeout": 5}],
						"SessionStart": [{"type": "command", "command": "echo start"}],
						"Stop": [{"type": "prompt", "prompt": "summarize"}]
					}
				}`,
			},
			"acme/native-pkg": {
				"extensions/native.ts": "export const native = 1;\n",
				"hooks/hooks.json":     `{"hooks": {"PreToolUse": [{"type": "command", "command": "echo native"}], "Stop": [{"type": "command", "command": "echo native-stop"}]}}`,
			},
		},
	}
	var stdout bytes.Buffer
	requireNoError(t, SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: &stdout,
	}))

	piIndex := readJSONFile(t, filepath.Join(project.Root, ".pi", ".instill-hooks.json"))
	hooks, ok := piIndex["hooks"].([]any)
	if !ok || len(hooks) != 2 {
		t.Fatalf("expected 2 indexed hooks (native bundle suppressed), got %v", piIndex)
	}
	first, _ := hooks[0].(map[string]any)
	requireEqual(t, "PreToolUse", first["event"])
	requireEqual(t, "echo pre", first["command"])
	requireEqual(t, "Bash", first["matcher"])
	if first["timeout"] != float64(5) {
		t.Fatalf("expected timeout 5, got %v", first["timeout"])
	}
	requireEqual(t, "acme/hook-pkg", first["package"])
	requireEqual(t, "apm_modules/acme/hook-pkg", first["bundleRoot"])
	requireEqual(t, "command", first["type"])
	if _, ok := piIndex["version"]; !ok {
		t.Fatalf("hook index must carry a version field: %v", piIndex)
	}
	// Unsupported hook type diagnosed; missing bridge warned.
	if !strings.Contains(stdout.String(), "prompt") {
		t.Fatalf("expected diagnostic for skipped prompt hook, got %q", stdout.String())
	}
	if !strings.Contains(stdout.String(), "pi-omp-hooks-bridge") {
		t.Fatalf("expected missing-bridge warning, got %q", stdout.String())
	}
	// Native bundle still gets its extension symlink.
	requireSymlinkTarget(t, filepath.Join(project.Root, ".pi", "extensions", "native.ts"), filepath.FromSlash("../../apm_modules/acme/native-pkg/extensions/native.ts"))

	// Byte-deterministic: re-sync produces identical bytes.
	before, err := os.ReadFile(filepath.Join(project.Root, ".pi", ".instill-hooks.json"))
	requireNoError(t, err)
	requireNoError(t, SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
	}))
	after, err := os.ReadFile(filepath.Join(project.Root, ".pi", ".instill-hooks.json"))
	requireNoError(t, err)
	requireEqual(t, string(before), string(after))
}

func TestContractExtensionsFrozenVerifiesReadOnly(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	runner := &bundleRunner{
		root: project.Root,
		bundles: map[string]map[string]string{
			"acme/ext-pkg": {
				"extensions/foo.ts": "export const foo = 1;\n",
			},
			"acme/hook-pkg": {
				"hooks/hooks.json": `{"hooks": {"Stop": [{"type": "command", "command": "echo stop"}]}}`,
			},
		},
	}
	requireNoError(t, SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
	}))

	// Snapshot every managed file's bytes and mtimes.
	snapshot := map[string]string{}
	for _, rel := range []string{
		".pi/.instill-extensions.json", ".pi/.instill-hooks.json",
	} {
		data, err := os.ReadFile(filepath.Join(project.Root, filepath.FromSlash(rel)))
		requireNoError(t, err)
		snapshot[rel] = string(data)
	}
	linkBefore, err := os.Readlink(filepath.Join(project.Root, ".pi", "extensions", "foo.ts"))
	requireNoError(t, err)

	var calls []string
	runner.calls = &calls
	requireNoError(t, SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(), Frozen: true,
	}))
	for rel, want := range snapshot {
		requireEqual(t, want, readFile(t, filepath.Join(project.Root, filepath.FromSlash(rel))))
	}
	linkAfter, err := os.Readlink(filepath.Join(project.Root, ".pi", "extensions", "foo.ts"))
	requireNoError(t, err)
	requireEqual(t, linkBefore, linkAfter)
	requireContains(t, strings.Join(calls, "\n"), "apm install --frozen")
}

func TestContractExtensionsFrozenDetectsDrift(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	runner := &bundleRunner{
		root: project.Root,
		bundles: map[string]map[string]string{
			"acme/ext-pkg": {"extensions/foo.ts": "export const foo = 1;\n"},
		},
	}
	requireNoError(t, SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
	}))
	// Tamper with a managed symlink.
	requireNoError(t, os.Remove(filepath.Join(project.Root, ".pi", "extensions", "foo.ts")))
	requireNoError(t, os.WriteFile(filepath.Join(project.Root, ".pi", "extensions", "foo.ts"), []byte("tampered\n"), 0o644))

	err := SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(), Frozen: true,
	})
	requireErrorContains(t, err, "foo.ts")
}

func TestContractExtensionsPrunesRemovedBundle(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	runner := &bundleRunner{
		root: project.Root,
		bundles: map[string]map[string]string{
			"acme/ext-pkg": {"extensions/foo.ts": "export const foo = 1;\n"},
		},
	}
	requireNoError(t, SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
	}))
	requireSymlinkTarget(t, filepath.Join(project.Root, ".pi", "extensions", "foo.ts"), filepath.FromSlash("../../apm_modules/acme/ext-pkg/extensions/foo.ts"))
	if _, err := os.Stat(filepath.Join(project.Root, ".pi", ".instill-extensions.json")); err != nil {
		t.Fatalf("expected ledger after first sync: %v", err)
	}
	// Bundle disappears from apm_modules (package removed).
	requireNoError(t, os.RemoveAll(filepath.Join(project.Root, "apm_modules", "acme")))
	runner.bundles = map[string]map[string]string{}
	requireNoError(t, SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
	}))
	if _, err := os.Lstat(filepath.Join(project.Root, ".pi", "extensions", "foo.ts")); !os.IsNotExist(err) {
		t.Fatalf("expected pruned symlink to be gone, stat err=%v", err)
	}
	if _, err := os.Lstat(filepath.Join(project.Root, ".pi", ".instill-extensions.json")); !os.IsNotExist(err) {
		t.Fatalf("expected empty ledger to be deleted, stat err=%v", err)
	}
}

func TestContractExtensionsDeclaredEscapeNotWired(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	runner := &bundleRunner{
		root: project.Root,
		bundles: map[string]map[string]string{
			"acme/escape-pkg": {
				"extensions/escape/package.json": `{"pi": {"extensions": ["../../outside.ts", "./real.ts"]}}`,
				"extensions/escape/real.ts":      "export const real = 1;\n",
			},
		},
	}
	// A file at the escape target: ../../ from extensions/escape/ lands at
	// apm_modules/outside.ts. Plant it so resolution finds it on disk.
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, "apm_modules"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(project.Root, "apm_modules", "outside.ts"), []byte("export const outside = 1;\n"), 0o644))
	var stdout bytes.Buffer
	requireNoError(t, SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: &stdout,
	}))
	// The escaping declaration must not wire outside the bundle root.
	if _, err := os.Lstat(filepath.Join(project.Root, ".pi", "extensions", "outside.ts")); !os.IsNotExist(err) {
		t.Fatalf("escaping declared extension was wired: %v", err)
	}
	// The in-bundle extension is discovered via its package.json and wired
	// under .pi/extensions/<subpath>.
	requireSymlinkTarget(t, filepath.Join(project.Root, ".pi", "extensions", "escape", "real.ts"), filepath.FromSlash("../../../apm_modules/acme/escape-pkg/extensions/escape/real.ts"))
}
