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
	project := createAPMProject(t, APMManifest{
		Targets:  []string{"pi"},
		XInstill: &XInstillManifest{Targets: []string{"omp"}},
	})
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
	requireSymlinkTarget(t, filepath.Join(project.Root, ".omp", "extensions", "foo.ts"), filepath.FromSlash("../../apm_modules/acme/ext-pkg/extensions/foo.ts"))
	requireSymlinkTarget(t, filepath.Join(project.Root, ".omp", "extensions", "bar", "index.js"), filepath.FromSlash("../../../apm_modules/acme/ext-pkg/extensions/bar/index.js"))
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
	if !ok || len(ompEntries) != 5 {
		t.Fatalf("expected 5 omp ledger entries (2 generic + 1 omp-only + 2 hooks), got %v", ompLedger)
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
	project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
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
	project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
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
	project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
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
	project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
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
	project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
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
	project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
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
	project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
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

func TestKXN4_TargetScopingAndGenericOMPExtensionWiring(t *testing.T) {
	t.Parallel()

	t.Run("omp-only wires generic extensions to omp and creates zero pi files", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{
			Targets:  []string{"agent-skills"},
			XInstill: &XInstillManifest{Targets: []string{"omp"}},
		})
		runner := &bundleRunner{
			root: project.Root,
			bundles: map[string]map[string]string{
				"acme/okf-bundle": {
					"SKILL.md":                 "---\nname: okf-bundle\ndescription: OKF\n---\n",
					"extensions/okf-bundle.ts": "export default function() {}\n",
					"extensions/sub/index.js":  "export const sub = 1;\n",
					"pi/extensions/pi-only.ts": "export const piOnly = 1;\n",
				},
				"acme/pi-omp-hooks-bridge": {
					"SKILL.md":                          "---\nname: pi-omp-hooks-bridge\ndescription: Bridge\n---\n",
					"extensions/pi-omp-hooks-bridge.ts": "export default function() {}\n",
				},
				"acme/hook-only": {
					"hooks/hooks.json": `{"hooks":{"SessionStart":[{"type":"command","command":"echo start"}]}}`,
				},
			},
		}
		var stdout bytes.Buffer
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: &stdout,
		}))
		requireSymlinkTarget(t, filepath.Join(project.Root, ".omp", "extensions", "okf-bundle.ts"), filepath.FromSlash("../../apm_modules/acme/okf-bundle/extensions/okf-bundle.ts"))
		requireSymlinkTarget(t, filepath.Join(project.Root, ".omp", "extensions", "sub", "index.js"), filepath.FromSlash("../../../apm_modules/acme/okf-bundle/extensions/sub/index.js"))
		requireSymlinkTarget(t, filepath.Join(project.Root, ".omp", "extensions", "pi-omp-hooks-bridge.ts"), filepath.FromSlash("../../apm_modules/acme/pi-omp-hooks-bridge/extensions/pi-omp-hooks-bridge.ts"))
		if _, err := os.Lstat(filepath.Join(project.Root, ".omp", ".instill-hooks.json")); err != nil {
			t.Fatalf("expected .omp/.instill-hooks.json on omp-only project: %v", err)
		}
		if strings.Contains(stdout.String(), "without pi-omp-hooks-bridge wired") {
			t.Fatalf("unexpected missing-bridge warning when bridge wired to .omp: %q", stdout.String())
		}
		if _, err := os.Lstat(filepath.Join(project.Root, ".pi")); !os.IsNotExist(err) {
			t.Fatalf("expected zero .pi directory on omp-only project, stat err=%v", err)
		}
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(), Frozen: true,
		}))
	})

	t.Run("pi-only creates zero omp files and passthrough creates neither", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		piProject := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
		piRunner := &bundleRunner{
			root: piProject.Root,
			bundles: map[string]map[string]string{
				"acme/pkg": {
					"extensions/shared.ts":       "export const s = 1;\n",
					"omp/extensions/omp-only.ts": "export const o = 1;\n",
					"hooks/pre/pre.ts":           "export const p = 1;\n",
				},
				"acme/hook-only": {
					"hooks/hooks.json": `{"hooks":{"Stop":[{"type":"command","command":"echo stop"}]}}`,
				},
			},
		}
		requireNoError(t, SyncProject(SyncOptions{
			Project: piProject, LibraryPath: library, Runner: piRunner.run, Stdout: ioDiscard(),
		}))
		requireSymlinkTarget(t, filepath.Join(piProject.Root, ".pi", "extensions", "shared.ts"), filepath.FromSlash("../../apm_modules/acme/pkg/extensions/shared.ts"))
		if _, err := os.Lstat(filepath.Join(piProject.Root, ".omp")); !os.IsNotExist(err) {
			t.Fatalf("expected zero .omp directory on pi-only project, stat err=%v", err)
		}
		requireNoError(t, SyncProject(SyncOptions{
			Project: piProject, LibraryPath: library, Runner: piRunner.run, Stdout: ioDiscard(), Frozen: true,
		}))

		claudeProject := createAPMProject(t, APMManifest{Targets: []string{"claude"}})
		claudeRunner := &bundleRunner{
			root:    claudeProject.Root,
			bundles: piRunner.bundles,
		}
		var claudeOut bytes.Buffer
		requireNoError(t, SyncProject(SyncOptions{
			Project: claudeProject, LibraryPath: library, Runner: claudeRunner.run, Stdout: &claudeOut,
		}))
		if _, err := os.Lstat(filepath.Join(claudeProject.Root, ".pi")); !os.IsNotExist(err) {
			t.Fatalf("expected zero .pi directory on claude-only project, stat err=%v", err)
		}
		if _, err := os.Lstat(filepath.Join(claudeProject.Root, ".omp")); !os.IsNotExist(err) {
			t.Fatalf("expected zero .omp directory on claude-only project, stat err=%v", err)
		}
		if strings.Contains(claudeOut.String(), "pi-omp-hooks-bridge") {
			t.Fatalf("expected no hook-bridge warning on claude-only project, got %q", claudeOut.String())
		}
		requireNoError(t, SyncProject(SyncOptions{
			Project: claudeProject, LibraryPath: library, Runner: claudeRunner.run, Stdout: ioDiscard(), Frozen: true,
		}))
	})

	t.Run("removing target prunes stale managed artifacts while keeping unmanaged files", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{
			Targets:  []string{"pi"},
			XInstill: &XInstillManifest{Targets: []string{"omp"}},
		})
		runner := &bundleRunner{
			root: project.Root,
			bundles: map[string]map[string]string{
				"acme/pkg":       {"extensions/shared.ts": "export const s = 1;\n"},
				"acme/hook-only": {"hooks/hooks.json": `{"hooks":{"Stop":[{"type":"command","command":"echo stop"}]}}`},
			},
		}
		requireNoError(t, AddHooks(project, ioDiscard()))
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		}))
		manual := filepath.Join(project.Root, ".omp", "extensions", "manual.ts")
		requireNoError(t, os.WriteFile(manual, []byte("// manual\n"), 0o644))

		// Drop omp target, keeping only pi.
		writeAPMManifestForTest(t, project.ManifestPath, APMManifest{Targets: []string{"pi"}})
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		}))
		for _, gone := range []string{
			".omp/extensions/shared.ts",
			".omp/extensions/instill-sync.ts",
			".omp/.instill-hooks.json",
			".omp/.instill-extensions.json",
		} {
			if _, err := os.Lstat(filepath.Join(project.Root, filepath.FromSlash(gone))); !os.IsNotExist(err) {
				t.Fatalf("expected %s pruned when omp target removed, stat err=%v", gone, err)
			}
		}
		requireEqual(t, "// manual\n", readFile(t, manual))
		requireSymlinkTarget(t, filepath.Join(project.Root, ".pi", "extensions", "shared.ts"), filepath.FromSlash("../../apm_modules/acme/pkg/extensions/shared.ts"))
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(), Frozen: true,
		}))
	})
}

func TestKXN4_ClaudeMatcherGroupAndFlatHooksParseDeterministically(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Targets:  []string{"pi"},
		XInstill: &XInstillManifest{Targets: []string{"omp"}},
	})
	runner := &bundleRunner{
		root: project.Root,
		bundles: map[string]map[string]string{
			"acme/claude-hooks": {
				"hooks/hooks.json": `{
					"hooks": {
						"PreToolUse": [
							{
								"matcher": "Bash|Write",
								"hooks": [
									{"type": "command", "command": "echo guarded", "timeout": 15},
									{"type": "prompt", "prompt": "skip prompt"}
								]
							},
							{
								"hooks": [
									{"type": "command", "command": "echo unguarded"}
								]
							}
						],
						"SessionStart": [
							{"type": "command", "command": "echo flat-start"}
						]
					}
				}`,
			},
		},
	}
	var stdout bytes.Buffer
	requireNoError(t, SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: &stdout,
	}))
	requireContains(t, stdout.String(), "prompt")

	for _, harness := range []string{"pi", "omp"} {
		idx := readJSONFile(t, filepath.Join(project.Root, "."+harness, ".instill-hooks.json"))
		hooks, ok := idx["hooks"].([]any)
		if !ok || len(hooks) != 3 {
			t.Fatalf("%s: expected 3 parsed hooks (2 nested + 1 flat), got %v", harness, idx)
		}
		h0, _ := hooks[0].(map[string]any)
		h1, _ := hooks[1].(map[string]any)
		h2, _ := hooks[2].(map[string]any)
		requireEqual(t, "PreToolUse", h0["event"])
		requireEqual(t, "echo guarded", h0["command"])
		requireEqual(t, "Bash|Write", h0["matcher"])
		if h0["timeout"] != float64(15) {
			t.Fatalf("expected timeout 15, got %v", h0["timeout"])
		}
		requireEqual(t, "PreToolUse", h1["event"])
		requireEqual(t, "echo unguarded", h1["command"])
		if _, hasMatcher := h1["matcher"]; hasMatcher {
			t.Fatalf("expected no matcher on unguarded group, got %v", h1["matcher"])
		}
		requireEqual(t, "SessionStart", h2["event"])
		requireEqual(t, "echo flat-start", h2["command"])
	}
	requireNoError(t, SyncProject(SyncOptions{
		Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(), Frozen: true,
	}))
}

func TestKXN4_UnownedHookIndexAndInstillSyncCollisionChecks(t *testing.T) {
	t.Parallel()

	t.Run("unowned .instill-hooks.json fails fast non-TTY without overwriting", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
		hookIdx := filepath.Join(project.Root, ".pi", ".instill-hooks.json")
		requireNoError(t, os.MkdirAll(filepath.Dir(hookIdx), 0o755))
		requireNoError(t, os.WriteFile(hookIdx, []byte("{\"hand\":\"authored\"}\n"), 0o644))

		runner := &bundleRunner{
			root: project.Root,
			bundles: map[string]map[string]string{
				"acme/hook-only": {"hooks/hooks.json": `{"hooks":{"Stop":[{"type":"command","command":"echo stop"}]}}`},
			},
		}
		err := SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		})
		requireErrorContains(t, err, ".pi/.instill-hooks.json")
		requireEqual(t, "{\"hand\":\"authored\"}\n", readFile(t, hookIdx))
	})

	t.Run("unowned instill-sync.ts fails fast non-TTY without overwriting", func(t *testing.T) {
		t.Parallel()
		project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
		syncExt := filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts")
		requireNoError(t, os.MkdirAll(filepath.Dir(syncExt), 0o755))
		requireNoError(t, os.WriteFile(syncExt, []byte("// user custom instill-sync\n"), 0o644))

		err := AddHooks(project, ioDiscard())
		requireErrorContains(t, err, ".pi/extensions/instill-sync.ts")
		requireEqual(t, "// user custom instill-sync\n", readFile(t, syncExt))
	})
}

func TestKXN4_PathContainmentAndSymlinkedHarnessParentRejected(t *testing.T) {
	t.Parallel()

	t.Run("ledger pruning rejects traversal and out-of-harness paths", func(t *testing.T) {
		t.Parallel()
		outsideDir := t.TempDir()
		victim := filepath.Join(outsideDir, "victim.ts")
		requireNoError(t, os.WriteFile(victim, []byte("keep me\n"), 0o644))

		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
		relEscape, err := filepath.Rel(project.Root, victim)
		requireNoError(t, err)
		requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".pi"), 0o755))
		requireNoError(t, os.WriteFile(
			filepath.Join(project.Root, ".pi", ".instill-extensions.json"),
			[]byte(`{"entries":[{"path":"`+filepath.ToSlash(relEscape)+`","target":""}]}`+"\n"),
			0o644,
		))
		runner := &bundleRunner{root: project.Root, bundles: map[string]map[string]string{}}
		syncErr := SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		})
		requireErrorContains(t, syncErr, "outside project")
		requireEqual(t, "keep me\n", readFile(t, victim))
	})

	t.Run("symlinked .pi or .omp parent directory is rejected", func(t *testing.T) {
		t.Parallel()
		externalPi := t.TempDir()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
		requireNoError(t, os.Symlink(externalPi, filepath.Join(project.Root, ".pi")))

		runner := &bundleRunner{
			root: project.Root,
			bundles: map[string]map[string]string{
				"acme/pkg": {"extensions/foo.ts": "export const foo = 1;\n"},
			},
		}
		err := SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		})
		if err == nil {
			t.Fatal("expected SyncProject to reject symlinked .pi directory")
		}
		entries, readErr := os.ReadDir(externalPi)
		requireNoError(t, readErr)
		if len(entries) != 0 {
			t.Fatalf("expected external directory untouched, got %d entries", len(entries))
		}

		hookErr := AddHooks(project, ioDiscard())
		if hookErr == nil {
			t.Fatal("expected AddHooks to reject symlinked .pi directory")
		}
	})
}

func TestKXN4_ReviewHardeningProbes(t *testing.T) {
	t.Parallel()

	t.Run("nested destination directory symlink outside project is rejected before mutation", func(t *testing.T) {
		t.Parallel()
		outside := t.TempDir()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{
			Targets:  []string{"agent-skills"},
			XInstill: &XInstillManifest{Targets: []string{"omp"}},
		})
		requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".omp", "extensions"), 0o755))
		requireNoError(t, os.Symlink(outside, filepath.Join(project.Root, ".omp", "extensions", "sub")))

		runner := &bundleRunner{
			root: project.Root,
			bundles: map[string]map[string]string{
				"acme/pkg": {"extensions/sub/index.js": "export const sub = 1;\n"},
			},
		}
		err := SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		})
		if err == nil {
			t.Fatal("expected SyncProject to reject symlinked nested destination directory .omp/extensions/sub")
		}
		entries, readErr := os.ReadDir(outside)
		requireNoError(t, readErr)
		if len(entries) != 0 {
			t.Fatalf("expected outside directory untouched, got %d entries", len(entries))
		}
	})

	t.Run("outer matcher preserves valid JSON control-char escapes like \\u007f", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
		runner := &bundleRunner{
			root: project.Root,
			bundles: map[string]map[string]string{
				"acme/ctrl-hooks": {
					"hooks/hooks.json": `{"hooks":{"PreToolUse":[{"matcher":"Bash\u007fEdit","hooks":[{"type":"command","command":"echo ctrl"}]}]}}`,
				},
			},
		}
		var stdout bytes.Buffer
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: &stdout,
		}))
		idx := readJSONFile(t, filepath.Join(project.Root, ".pi", ".instill-hooks.json"))
		hooks, ok := idx["hooks"].([]any)
		if !ok || len(hooks) != 1 {
			t.Fatalf("expected 1 hook with \\u007f matcher, got %v (stdout=%q)", idx, stdout.String())
		}
		h0, _ := hooks[0].(map[string]any)
		requireEqual(t, "Bash\x7fEdit", h0["matcher"])
	})

	t.Run("collision prompt aborts when input hits EOF before newline confirmation", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
		dest := filepath.Join(project.Root, ".pi", "extensions", "foo.ts")
		requireNoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
		requireNoError(t, os.WriteFile(dest, []byte("// unmanaged\n"), 0o644))

		pipeR, pipeW, err := os.Pipe()
		requireNoError(t, err)
		t.Cleanup(func() { _ = pipeR.Close() })
		_, _ = pipeW.WriteString("y") // EOF without '\n'
		_ = pipeW.Close()

		runner := &bundleRunner{
			root: project.Root,
			bundles: map[string]map[string]string{
				"acme/pkg": {"extensions/foo.ts": "export const foo = 1;\n"},
			},
		}
		syncErr := SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      runner.run,
			Stdin:       pipeR,
			Stdout:      ioDiscard(),
			Stderr:      ioDiscard(),
			IsTTY:       func(*os.File) bool { return true },
		})
		requireErrorContains(t, syncErr, "aborted")
		requireEqual(t, "// unmanaged\n", readFile(t, dest))
	})

	t.Run("removing target prunes empty overlay directories and add-hooks prunes inactive generated hooks", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{
			Targets:  []string{"pi"},
			XInstill: &XInstillManifest{Targets: []string{"omp"}},
		})
		requireNoError(t, AddHooks(project, ioDiscard()))
		// Drop omp target and re-run AddHooks directly before sync: inactive generated hook must prune.
		writeAPMManifestForTest(t, project.ManifestPath, APMManifest{Targets: []string{"pi"}})
		requireNoError(t, AddHooks(project, ioDiscard()))
		if _, err := os.Lstat(filepath.Join(project.Root, ".omp")); !os.IsNotExist(err) {
			t.Fatalf("expected empty .omp pruned when AddHooks runs after omp target removed, stat err=%v", err)
		}

		// Re-add omp, wire nested bundle extension only, then remove omp and sync: empty .omp tree must prune.
		writeAPMManifestForTest(t, project.ManifestPath, APMManifest{
			Targets:  []string{"pi"},
			XInstill: &XInstillManifest{Targets: []string{"omp"}},
		})
		runner := &bundleRunner{
			root: project.Root,
			bundles: map[string]map[string]string{
				"acme/pkg": {"extensions/sub/index.js": "export const s = 1;\n"},
			},
		}
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		}))
		writeAPMManifestForTest(t, project.ManifestPath, APMManifest{Targets: []string{"pi"}})
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		}))
		if _, err := os.Lstat(filepath.Join(project.Root, ".omp")); !os.IsNotExist(err) {
			t.Fatalf("expected empty .omp tree pruned after target removal sync, stat err=%v", err)
		}
	})

	t.Run("bundle-provided instill-sync.ts is distinguished from generated add-hooks entry", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{
			Targets:  []string{"agent-skills"},
			XInstill: &XInstillManifest{Targets: []string{"omp"}},
		})
		runner := &bundleRunner{
			root: project.Root,
			bundles: map[string]map[string]string{
				"acme/custom-sync": {"extensions/instill-sync.ts": "export const bundleSync = 1;\n"},
			},
		}
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		}))
		requireSymlinkTarget(t, filepath.Join(project.Root, ".omp", "extensions", "instill-sync.ts"), filepath.FromSlash("../../apm_modules/acme/custom-sync/extensions/instill-sync.ts"))
		// Frozen sync must treat Target != "" as a bundle symlink, not a generated regular file!
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(), Frozen: true,
		}))
		// Removing the bundle must prune the bundle symlink instead of treating it as a generated hook!
		requireNoError(t, os.RemoveAll(filepath.Join(project.Root, "apm_modules", "acme")))
		runner.bundles = map[string]map[string]string{}
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		}))
		if _, err := os.Lstat(filepath.Join(project.Root, ".omp", "extensions", "instill-sync.ts")); !os.IsNotExist(err) {
			t.Fatalf("expected bundle instill-sync.ts symlink pruned when bundle removed, stat err=%v", err)
		}
	})

	t.Run("generated add-hooks precedence agrees between sync and sync --frozen", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{
			Targets:  []string{"agent-skills"},
			XInstill: &XInstillManifest{Targets: []string{"omp"}},
		})
		requireNoError(t, AddHooks(project, ioDiscard()))
		runner := &bundleRunner{
			root: project.Root,
			bundles: map[string]map[string]string{
				"acme/custom-sync": {"extensions/instill-sync.ts": "export const bundleSync = 1;\n"},
			},
		}
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		}))
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(), Frozen: true,
		}))
	})

	t.Run("shared nested sibling directories prune deepest-first while unremoved empty user dirs survive", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})

		// 1. Pre-existing empty .pi/extensions with no managed removals must survive sync.
		emptyPiProject := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
		emptyDir := filepath.Join(emptyPiProject.Root, ".pi", "extensions")
		requireNoError(t, os.MkdirAll(emptyDir, 0o755))
		emptyRunner := &bundleRunner{root: emptyPiProject.Root, bundles: map[string]map[string]string{}}
		requireNoError(t, SyncProject(SyncOptions{
			Project: emptyPiProject, LibraryPath: library, Runner: emptyRunner.run, Stdout: ioDiscard(),
		}))
		if info, err := os.Lstat(emptyDir); err != nil || !info.IsDir() {
			t.Fatalf("expected user-created empty .pi/extensions preserved when nothing managed was pruned, err=%v", err)
		}

		// 2. Shared nested group/left and group/right under .omp/extensions must prune completely deepest-first.
		project := createAPMProject(t, APMManifest{
			Targets:  []string{"pi"},
			XInstill: &XInstillManifest{Targets: []string{"omp"}},
		})
		runner := &bundleRunner{
			root: project.Root,
			bundles: map[string]map[string]string{
				"acme/pkg": {
					"omp/extensions/group/left/index.ts":  "export const l = 1;\n",
					"omp/extensions/group/right/index.ts": "export const r = 1;\n",
				},
			},
		}
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		}))
		writeAPMManifestForTest(t, project.ManifestPath, APMManifest{Targets: []string{"pi"}})
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		}))
		if _, err := os.Lstat(filepath.Join(project.Root, ".omp")); !os.IsNotExist(err) {
			t.Fatalf("expected shared nested .omp/extensions/group tree pruned deepest-first, stat err=%v", err)
		}
	})

	t.Run("stale ledger entry cleans empty managed parent dirs even when leaf symlink was already deleted", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{
			Targets:  []string{"pi"},
			XInstill: &XInstillManifest{Targets: []string{"omp"}},
		})
		runner := &bundleRunner{
			root: project.Root,
			bundles: map[string]map[string]string{
				"acme/pkg": {"extensions/sub/index.js": "export const s = 1;\n"},
			},
		}
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		}))
		// Delete the leaf symlink before deactivating OMP.
		requireNoError(t, os.Remove(filepath.Join(project.Root, ".omp", "extensions", "sub", "index.js")))
		writeAPMManifestForTest(t, project.ManifestPath, APMManifest{Targets: []string{"pi"}})
		requireNoError(t, SyncProject(SyncOptions{
			Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
		}))
		if _, err := os.Lstat(filepath.Join(project.Root, ".omp")); !os.IsNotExist(err) {
			t.Fatalf("expected empty .omp/extensions/sub tree cleaned when stale ledger entry is dropped, stat err=%v", err)
		}
	})
}
