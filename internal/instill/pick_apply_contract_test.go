package instill

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPickApplyContractInstructionOnlyNoManifestWrite(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		instructions: []CatalogEntry{{
			Type:    LibraryTypeInstruction,
			Name:    "python-rules",
			Path:    "python-rules/INSTRUCTION.md",
			ApplyTo: "**/*.py",
		}},
	})
	root := t.TempDir()
	manifestPath := filepath.Join(root, "apm.yml")
	// Deliberately missing name/version and with unnormalized targets:
	// an instruction-only pick must not repair or rewrite this manifest.
	original := "targets: [Claude]\ndependencies:\n  apm: []\n  mcp: []\n"
	requireNoError(t, os.WriteFile(manifestPath, []byte(original), 0o644))
	oldTime := time.Unix(1234567890, 0)
	requireNoError(t, os.Chtimes(manifestPath, oldTime, oldTime))
	project := Project{Root: root, ManifestPath: manifestPath}
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeInstruction,
		Add:         []string{"python-rules"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})
	requireNoError(t, err)

	requireEqual(t, original, readFile(t, manifestPath))
	info, err := os.Stat(manifestPath)
	requireNoError(t, err)
	requireEqual(t, oldTime.Unix(), info.ModTime().Unix())
	got := readFile(t, filepath.Join(root, ".apm", "instructions", "python-rules.instructions.md"))
	requireContains(t, got, "# instruction python-rules")
}

func TestPickApplyContractFullOrderedPipeline(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		instructions: []CatalogEntry{{
			Type:    LibraryTypeInstruction,
			Name:    "python-rules",
			Path:    "python-rules/INSTRUCTION.md",
			ApplyTo: "**/*.py",
		}},
	})
	project := createAPMProject(t, APMManifest{
		Targets:      []string{"agent-skills"},
		XInstill:     &XInstillManifest{Targets: []string{"omp"}},
		Dependencies: APMDependencies{MCP: []MCPDependency{{Name: "registry-server", Registry: true}}},
	})
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeInstruction,
		Add:         []string{"python-rules"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})
	requireNoError(t, err)
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --only=apm --root " + project.Root,
		"apm prune",
		"apm compile --root " + project.Root + " --target pi",
	})
}

func TestPickApplyContractRollbackAfterInstall(t *testing.T) {
	t.Parallel()
	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills:       []CatalogEntry{{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"}},
		instructions: []CatalogEntry{{Type: LibraryTypeInstruction, Name: "rules", Path: "rules/INSTRUCTION.md", ApplyTo: "**/*.py"}},
	})
	for _, stage := range []string{"prune", "compile", "foo.ts"} {
		t.Run(stage, func(t *testing.T) {
			project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
			before := readFile(t, project.ManifestPath)
			instruction := projectContentPath(project.Root, LibraryTypeInstruction, "rules")
			collision := filepath.Join(project.Root, ".pi", "extensions", "foo.ts")
			for _, path := range []string{instruction, collision} {
				requireNoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				requireNoError(t, os.WriteFile(path, []byte("user content\n"), 0o644))
			}
			bundles := bundleRunner{
				root: project.Root,
				bundles: map[string]map[string]string{
					"acme/ext-pkg": {"extensions/foo.ts": "export const foo = 1;\n"},
				},
			}
			err := Pick(PickOptions{
				Project: project, LibraryPath: library, Stdout: ioDiscard(),
				Entries: []PickEntry{{Type: LibraryTypeSkill, Name: "docker"}, {Type: LibraryTypeInstruction, Name: "rules"}},
				Runner: func(name string, args ...string) ([]byte, error) {
					if args[0] == "install" {
						requireContains(t, readFile(t, project.ManifestPath), "docker")
						requireContains(t, readFile(t, instruction), "# instruction rules")
					}
					if args[0] == stage {
						return []byte(stage + " failed"), errors.New("exit status 1")
					}
					return bundles.run(name, args...)
				},
			})
			requireErrorContains(t, err, stage)
			requireEqual(t, before, readFile(t, project.ManifestPath))
			requireEqual(t, "user content\n", readFile(t, instruction))
			requireEqual(t, "user content\n", readFile(t, collision))
		})
	}
}

func TestPickApplyContractFirstPickInstallFailurePreservesPromptSymlink(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		instructions: []CatalogEntry{{
			Type:    LibraryTypeInstruction,
			Name:    "python-rules",
			Path:    "python-rules/INSTRUCTION.md",
			ApplyTo: "**/*.py",
		}},
	})
	root := t.TempDir()
	targetDir := t.TempDir()
	targetPath := filepath.Join(targetDir, "external-prompt.md")
	requireNoError(t, os.WriteFile(targetPath, []byte("external prompt\n"), 0o644))
	promptsDir := filepath.Join(root, ".apm", "prompts")
	requireNoError(t, os.MkdirAll(promptsDir, 0o750))
	linkPath := filepath.Join(promptsDir, "keep.md")
	if err := os.Symlink(targetPath, linkPath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	requireNoError(t, os.WriteFile(filepath.Join(promptsDir, "keep.txt"), []byte("prompt file\n"), 0o644))
	project := Project{Root: root, ManifestPath: filepath.Join(root, "apm.yml")}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeInstruction,
		Add:         []string{"python-rules"},
		Targets:     []string{"claude"},
		TargetsSet:  true,
		Runner: func(name string, args ...string) ([]byte, error) {
			if len(args) > 0 && args[0] == "install" {
				return []byte("install exploded\n"), errors.New("exit status 1")
			}
			return []byte("apm 1.0.2\n"), nil
		},
		Stdout: &bytes.Buffer{},
	})
	if err == nil {
		t.Fatal("Pick() error = nil, want install failure")
	}
	assertPathMissing(t, filepath.Join(root, "apm.yml"))
	info, err := os.Lstat(linkPath)
	requireNoError(t, err)
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("prompt link mode = %v, want symlink preserved", info.Mode())
	}
	gotTarget, err := os.Readlink(linkPath)
	requireNoError(t, err)
	requireEqual(t, targetPath, gotTarget)
	requireEqual(t, "external prompt\n", readFile(t, targetPath))
	requireEqual(t, "prompt file\n", readFile(t, filepath.Join(promptsDir, "keep.txt")))
}

func TestPickApplyContractFirstPickOMPCollision(t *testing.T) {
	t.Parallel()
	library := createCatalogLibrary(t, catalogLibrarySeed{
		mcp: []CatalogEntry{{Type: LibraryTypeMCP, Name: "db", Transport: "stdio", Command: "db-server"}},
	})
	for _, existing := range []bool{false, true} {
		name := "new outputs"
		if existing {
			name = "pre-existing outputs"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			project := Project{Root: root, ManifestPath: filepath.Join(root, "apm.yml")}
			collision := filepath.Join(root, ".omp", "extensions", "foo.ts")
			requireNoError(t, os.MkdirAll(filepath.Dir(collision), 0o755))
			requireNoError(t, os.WriteFile(collision, []byte("user extension"), 0o644))
			outputs := map[string]string{
				ompMCPFileName:   `{"mcpServers":{"old":{"command":"other"}}}`,
				ompMCPLedgerName: `{"servers":["old"]}`,
			}
			if existing {
				for path, data := range outputs {
					requireNoError(t, os.WriteFile(filepath.Join(root, path), []byte(data), 0o600))
				}
			}
			runner := bundleRunner{root: root, bundles: map[string]map[string]string{
				"acme/ext-pkg": {"omp/extensions/foo.ts": "export const foo = 1;\n"},
			}}
			err := Pick(PickOptions{
				Project: project, LibraryPath: library, Runner: runner.run, Stdout: ioDiscard(),
				Targets: []string{"omp"}, TargetsSet: true, Type: LibraryTypeMCP, Add: []string{"db"},
			})
			requireErrorContains(t, err, "foo.ts")
			assertPathMissing(t, project.ManifestPath)
			assertPathMissing(t, filepath.Join(root, "apm_modules"))
			requireEqual(t, "user extension", readFile(t, collision))
			for path, data := range outputs {
				if existing {
					requireEqual(t, data, readFile(t, filepath.Join(root, path)))
				} else {
					assertPathMissing(t, filepath.Join(root, path))
				}
			}
		})
	}
}

func TestPickApplyContractMCPOrphanRemoval(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	root := t.TempDir()
	manifestPath := filepath.Join(root, "apm.yml")
	original := "name: orphan-demo\nversion: 0.1.0\ntargets: [claude]\ndependencies:\n  apm: []\n  mcp:\n    - name: orphan\n      registry: false\n      command: orphan-cmd\n    - name: registry-server\n      registry: true\n      url: https://example.invalid/mcp\n"
	requireNoError(t, os.WriteFile(manifestPath, []byte(original), 0o644))
	project := Project{Root: root, ManifestPath: manifestPath}
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Entries:     []PickEntry{{Type: LibraryTypeMCP, Name: "orphan", Remove: true}},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})
	requireNoError(t, err)
	manifest, err := ReadAPMManifest(manifestPath)
	requireNoError(t, err)
	requireEqual(t, 1, len(manifest.Dependencies.MCP))
	requireEqual(t, "registry-server", manifest.Dependencies.MCP[0].Name)
	requireEqual(t, true, manifest.Dependencies.MCP[0].Registry)
}

func TestPickApplyContractMCPUnmanagedRemovalRejected(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	root := t.TempDir()
	manifestPath := filepath.Join(root, "apm.yml")
	original := "name: unmanaged-demo\nversion: 0.1.0\ntargets: [claude]\ndependencies:\n  apm: []\n  mcp:\n    - name: registry-server\n      registry: true\n      url: https://example.invalid/mcp\n"
	requireNoError(t, os.WriteFile(manifestPath, []byte(original), 0o644))
	project := Project{Root: root, ManifestPath: manifestPath}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Entries:     []PickEntry{{Type: LibraryTypeMCP, Name: "registry-server", Remove: true}},
		Runner:      recordingRunner(nil, nil),
		Stdout:      &bytes.Buffer{},
	})
	if err == nil {
		t.Fatal("Pick() error = nil, want unknown mcp error")
	}
	requireContains(t, ErrorMessage(err), "unknown mcp: registry-server")
	requireEqual(t, original, readFile(t, manifestPath))
}
