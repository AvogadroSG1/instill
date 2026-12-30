package instill

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPickReconcilesRelocatedDependencyAndResolvesUniqueLeafName(t *testing.T) {
	t.Parallel()

	relocated := CatalogEntry{
		Type: LibraryTypeSkill,
		Name: "productivity/gws-skills/gws-gmail-read",
		Path: "productivity/gws-skills/gws-gmail-read/SKILL.md",
	}
	todoCLI := CatalogEntry{
		Type: LibraryTypeSkill,
		Name: "productivity/todo-cli",
		Path: "productivity/todo-cli/SKILL.md",
	}
	library := createCatalogLibrary(t, catalogLibrarySeed{skills: []CatalogEntry{relocated, todoCLI}})
	project := createAPMProject(t, APMManifest{Dependencies: APMDependencies{APM: localDependencies(
		filepath.Join(library, "skills", "gws-skills", "gws-gmail-read"),
	)}})

	requireNoError(t, Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeSkill,
		Add:         []string{"todo-cli"},
		Runner:      recordingRunner(nil, nil),
		Stdout:      &bytes.Buffer{},
	}))

	manifest, err := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, err)
	requireEqual(t, localDependencies(
		skillDependencyPath(library, relocated),
		skillDependencyPath(library, todoCLI),
	), manifest.Dependencies.APM)
}

func TestResolveSkillDependenciesResolvesUniqueLeafName(t *testing.T) {
	t.Parallel()

	entry := CatalogEntry{
		Type: LibraryTypeSkill,
		Name: "productivity/todo-cli",
		Path: "productivity/todo-cli/SKILL.md",
	}
	library := createCatalogLibrary(t, catalogLibrarySeed{skills: []CatalogEntry{entry}})

	got, err := resolveSkillDependencies(library, []string{"todo-cli"})

	requireNoError(t, err)
	requireEqual(t, localDependencies(skillDependencyPath(library, entry)), got)
}

func TestOwnedDependencyNamesRecognizesRelocatedDependencies(t *testing.T) {
	t.Parallel()

	library := t.TempDir()
	skill := CatalogEntry{
		Type: LibraryTypeSkill,
		Name: "productivity/todo-cli",
		Path: "productivity/todo-cli/SKILL.md",
	}
	plugin := CatalogEntry{
		Type: LibraryTypePlugin,
		Name: "productivity/shortcuts-playground/claude",
		Path: "productivity/shortcuts-playground/claude/.claude-plugin/plugin.json",
	}
	dependencies := localDependencies(
		filepath.Join(library, "skills", "todo-cli"),
		filepath.Join(library, "plugins", "shortcuts-playground", "claude"),
	)

	requireEqual(t, []string{skill.Name}, ownedDependencyNames(dependencies, library, LibraryTypeSkill, []CatalogEntry{skill}))
	requireEqual(t, []string{plugin.Name}, ownedDependencyNames(dependencies, library, LibraryTypePlugin, []CatalogEntry{plugin}))
}

func TestPickAddsSkillPathAndRunsAPMInstall(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{{
			Type: LibraryTypeSkill,
			Name: "docker",
			Path: "docker/SKILL.md",
		}},
	})
	project := createAPMProject(t, APMManifest{})
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeSkill,
		Add:         []string{"docker"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	requireNoError(t, err)
	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, readErr)
	requireEqual(t, localDependencies(filepath.Join(library, "skills", "docker")), manifest.Dependencies.APM)
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --root " + project.Root,
	})
}

func TestPickAddsPluginPathAndRunsAPMInstall(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		plugins: []CatalogEntry{{
			Type: LibraryTypePlugin,
			Name: "shortcuts-playground/claude",
			Path: "shortcuts-playground/claude/.claude-plugin/plugin.json",
		}},
	})
	project := createAPMProject(t, APMManifest{})
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypePlugin,
		Add:         []string{"shortcuts-playground/claude"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	requireNoError(t, err)
	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, readErr)
	requireEqual(t, localDependencies(filepath.Join(library, "plugins", "shortcuts-playground", "claude")), manifest.Dependencies.APM)
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --root " + project.Root,
	})
}

func TestPickUnknownPluginNamesTypedLibraryShowGuidance(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypePlugin,
		Add:         []string{"missing-plugin"},
		Runner:      recordingRunner(nil, nil),
		Stdout:      &bytes.Buffer{},
	})

	if err == nil {
		t.Fatal("Pick() error = nil, want unknown plugin error")
	}
	if !strings.Contains(ErrorMessage(err), "instill library show --type plugin") {
		t.Fatalf("error = %q, want typed library show guidance for plugin", ErrorMessage(err))
	}
}

func TestPickPluginRemovalUpdatesManifestAndCallsAPMPrune(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		plugins: []CatalogEntry{{
			Type: LibraryTypePlugin,
			Name: "shortcuts-playground/claude",
			Path: "shortcuts-playground/claude/.claude-plugin/plugin.json",
		}},
	})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(filepath.Join(library, "plugins", "shortcuts-playground", "claude")),
		},
	})
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypePlugin,
		Remove:      []string{"shortcuts-playground/claude"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	requireNoError(t, err)
	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, readErr)
	requireEqual(t, 0, len(manifest.Dependencies.APM))
	assertCommands(t, calls, []string{
		"apm --version",
		"apm prune",
	})
}

func TestPickUnknownSkillNamesTypedLibraryShowGuidance(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeSkill,
		Add:         []string{"missing"},
		Runner:      recordingRunner(nil, nil),
		Stdout:      &bytes.Buffer{},
	})

	if err == nil {
		t.Fatal("Pick() error = nil, want unknown skill error")
	}
	if !strings.Contains(ErrorMessage(err), "instill library show --type skill") {
		t.Fatalf("error = %q, want typed library show guidance", ErrorMessage(err))
	}
}

func TestPickAddsMCPBlockAndRunsAPMInstall(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		mcp: []CatalogEntry{{
			Type:      LibraryTypeMCP,
			Name:      "local-db",
			Transport: "stdio",
			Command:   "sqlite-mcp",
			Args:      []string{"--db", "dev.db"},
			Env:       []string{"DB_PATH=${DB_PATH}"},
		}},
	})
	project := createAPMProject(t, APMManifest{})
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeMCP,
		Add:         []string{"local-db"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	requireNoError(t, err)
	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, readErr)
	requireEqual(t, []MCPDependency{{
		Name:      "local-db",
		Transport: "stdio",
		Registry:  false,
		Command:   "sqlite-mcp",
		Args:      []string{"--db", "dev.db"},
		Env:       map[string]string{"DB_PATH": "${DB_PATH}"},
	}}, manifest.Dependencies.MCP)
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --root " + project.Root,
	})
}

func TestPickSerializesMCPEnvironmentAsMappingAndSplitsFirstEquals(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		mcp: []CatalogEntry{{
			Type: LibraryTypeMCP, Name: "local-db", Transport: "stdio", Command: "sqlite-mcp",
			Env: []string{"TOKEN=${TOKEN}", "DSN=scheme://host?a=b"},
		}},
	})
	project := createAPMProject(t, APMManifest{})

	err := Pick(PickOptions{
		Project: project, LibraryPath: library, Type: LibraryTypeMCP, Add: []string{"local-db"},
		Runner: recordingRunner(nil, nil), Stdout: &bytes.Buffer{},
	})

	requireNoError(t, err)
	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, readErr)
	requireEqual(t, map[string]string{"DSN": "scheme://host?a=b", "TOKEN": "${TOKEN}"}, manifest.Dependencies.MCP[0].Env)
}

func TestPickAddsSelfDefinedHTTPMCPDependency(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		mcp: []CatalogEntry{{
			Type:      LibraryTypeMCP,
			Name:      "remote",
			Transport: "http",
			URL:       "https://example.test/mcp",
			Headers:   []string{"Authorization=Bearer ${ROOTLY_API_TOKEN}"},
		}},
	})
	project := createAPMProject(t, APMManifest{})

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeMCP,
		Add:         []string{"remote"},
		Runner:      recordingRunner(nil, nil),
		Stdout:      &bytes.Buffer{},
	})

	requireNoError(t, err)
	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, readErr)
	requireEqual(t, []MCPDependency{{
		Name:      "remote",
		Transport: "http",
		Registry:  false,
		URL:       "https://example.test/mcp",
		Extra:     map[string]any{"headers": map[string]any{"Authorization": "Bearer ${ROOTLY_API_TOKEN}"}},
	}}, manifest.Dependencies.MCP)
}

func TestPickCopiesInstructionAndRunsAPMInstall(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		instructions: []CatalogEntry{{
			Type:    LibraryTypeInstruction,
			Name:    "python-rules",
			Path:    "python-rules/INSTRUCTION.md",
			ApplyTo: "**/*.py",
		}},
	})
	project := createAPMProject(t, APMManifest{})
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
	got := readFile(t, filepath.Join(project.Root, ".apm", "instructions", "python-rules.instructions.md"))
	requireContains(t, got, "# instruction python-rules")
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --root " + project.Root,
	})
}

func TestPickInstructionFirstPickInstallFailureRollsBackContent(t *testing.T) {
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
	project := Project{Root: root, ManifestPath: filepath.Join(root, "apm.yml")}
	// Pre-existing instruction content must survive the rollback.
	requireNoError(t, os.MkdirAll(filepath.Join(root, ".apm", "instructions"), 0o750))
	requireNoError(t, os.WriteFile(filepath.Join(root, ".apm", "instructions", "keep.instructions.md"), []byte("keep me\n"), 0o644))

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
	requireContains(t, ErrorMessage(err), "install exploded")
	assertPathMissing(t, filepath.Join(root, "apm.yml"))
	assertPathMissing(t, filepath.Join(root, ".apm", "instructions", "python-rules.instructions.md"))
	requireEqual(t, "keep me\n", readFile(t, filepath.Join(root, ".apm", "instructions", "keep.instructions.md")))
}

func TestPickRejectsPromptAdd(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		prompts: []CatalogEntry{{
			Type: LibraryTypePrompt,
			Name: "debug",
			Path: "debug/PROMPT.md",
		}},
	})
	project := createAPMProject(t, APMManifest{})
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypePrompt,
		Add:         []string{"debug"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	if err == nil || !strings.Contains(err.Error(), "prompt has been retired") {
		t.Fatalf("Pick(prompt add) error = %v, want retirement error", err)
	}
	assertPathMissing(t, filepath.Join(project.Root, ".apm", "prompts", "debug.prompt.md"))
	assertCommands(t, calls, []string{})
}

func TestPickRemovalUpdatesManifestAndCallsAPMPrune(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{{
			Type: LibraryTypeSkill,
			Name: "docker",
			Path: "docker/SKILL.md",
		}},
	})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(filepath.Join(library, "skills", "docker")),
		},
	})
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeSkill,
		Remove:      []string{"docker"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	requireNoError(t, err)
	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, readErr)
	requireEqual(t, 0, len(manifest.Dependencies.APM))
	assertCommands(t, calls, []string{
		"apm --version",
		"apm prune",
	})
}

func TestPickMixedAddAndRemoveRunsInstallThenPrune(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{{
			Type: LibraryTypeSkill,
			Name: "golang",
			Path: "golang/SKILL.md",
		}},
	})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(filepath.Join(library, "skills", "docker")),
		},
	})
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeSkill,
		Add:         []string{"golang"},
		Remove:      []string{"docker"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	requireNoError(t, err)
	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, readErr)
	requireEqual(t, localDependencies(filepath.Join(library, "skills", "golang")), manifest.Dependencies.APM)
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --root " + project.Root,
		"apm prune",
	})
}

func TestPickRemovalSupportsNestedSkillNames(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{{
			Type: LibraryTypeSkill,
			Name: "cloud/azure/azure-cli",
			Path: "cloud/azure/azure-cli/SKILL.md",
		}},
	})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(filepath.Join(library, "skills", "cloud", "azure", "azure-cli")),
		},
	})
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeSkill,
		Remove:      []string{"cloud/azure/azure-cli"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	requireNoError(t, err)
	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, readErr)
	requireEqual(t, 0, len(manifest.Dependencies.APM))
	assertCommands(t, calls, []string{
		"apm --version",
		"apm prune",
	})
}

func TestPickRemovalSupportsStaleSkillDependencyMissingFromCatalog(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(filepath.Join(library, "skills", "docker")),
		},
	})
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeSkill,
		Remove:      []string{"docker"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	requireNoError(t, err)
	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, readErr)
	requireEqual(t, 0, len(manifest.Dependencies.APM))
	assertCommands(t, calls, []string{
		"apm --version",
		"apm prune",
	})
}

func TestPickRemovalSupportsStalePluginDependencyMissingFromCatalog(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(filepath.Join(library, "plugins", "plugin")),
		},
	})
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypePlugin,
		Remove:      []string{"plugin"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	requireNoError(t, err)
	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, readErr)
	requireEqual(t, 0, len(manifest.Dependencies.APM))
	assertCommands(t, calls, []string{
		"apm --version",
		"apm prune",
	})
}

func TestPickRemovalDeletesCopiedInstruction(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		instructions: []CatalogEntry{{
			Type: LibraryTypeInstruction,
			Name: "python-rules",
			Path: "python-rules/INSTRUCTION.md",
		}},
	})
	project := createAPMProject(t, APMManifest{})
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".apm", "instructions"), 0o755))
	requireNoError(t, os.WriteFile(
		filepath.Join(project.Root, ".apm", "instructions", "python-rules.instructions.md"),
		[]byte("old"),
		0o644,
	))
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeInstruction,
		Remove:      []string{"python-rules"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	requireNoError(t, err)
	assertPathMissing(t, filepath.Join(project.Root, ".apm", "instructions", "python-rules.instructions.md"))
	assertCommands(t, calls, []string{
		"apm --version",
		"apm prune",
	})
}

func TestPickRemovalRejectsUserOwnedMCPDependencyMissingFromCatalog(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			MCP: []MCPDependency{{
				Name:    "local-db",
				Command: "sqlite-mcp",
				Args:    []string{"--db", "dev.db"},
			}},
		},
	})
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeMCP,
		Remove:      []string{"local-db"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	if err == nil {
		t.Fatal("Pick() error = nil, want unknown MCP rejection")
	}
	requireContains(t, ErrorMessage(err), "unknown mcp: local-db")
	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, readErr)
	requireEqual(t, 1, len(manifest.Dependencies.MCP))
	requireEqual(t, "local-db", manifest.Dependencies.MCP[0].Name)
	assertCommands(t, calls, []string{
		"apm --version",
	})
}

func TestPickRemovalDeletesCopiedInstructionMissingFromCatalog(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".apm", "instructions"), 0o755))
	requireNoError(t, os.WriteFile(
		filepath.Join(project.Root, ".apm", "instructions", "python-rules.instructions.md"),
		[]byte("old"),
		0o644,
	))
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypeInstruction,
		Remove:      []string{"python-rules"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	requireNoError(t, err)
	assertPathMissing(t, filepath.Join(project.Root, ".apm", "instructions", "python-rules.instructions.md"))
	assertCommands(t, calls, []string{
		"apm --version",
		"apm prune",
	})
}

func TestPickRejectsPromptRemoval(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".apm", "prompts"), 0o755))
	requireNoError(t, os.WriteFile(
		filepath.Join(project.Root, ".apm", "prompts", "debug.prompt.md"),
		[]byte("old"),
		0o644,
	))
	calls := []string{}

	err := Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Type:        LibraryTypePrompt,
		Remove:      []string{"debug"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})

	if err == nil || !strings.Contains(err.Error(), "prompt has been retired") {
		t.Fatalf("Pick(prompt removal) error = %v, want retirement error", err)
	}
	if got := readFile(t, filepath.Join(project.Root, ".apm", "prompts", "debug.prompt.md")); got != "old" {
		t.Fatalf("prompt file = %q, want unchanged %q", got, "old")
	}
	assertCommands(t, calls, []string{})
}

func TestPickInstallManifestRollback(t *testing.T) {
	plugin := CatalogEntry{
		Type:        LibraryTypePlugin,
		Name:        "legacy-hooks",
		Path:        "legacy-hooks/.claude-plugin/plugin.json",
		Description: "Plugin with legacy hooks",
	}
	skill := CatalogEntry{
		Type:        LibraryTypeSkill,
		Name:        "docker",
		Path:        "docker/SKILL.md",
		Description: "Docker skill",
	}
	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills:  []CatalogEntry{skill},
		plugins: []CatalogEntry{plugin},
	})
	sentinelErr := errors.New("exit status 1")

	newFailingInstallRunner := func(calls *[]string, onInstall func()) CommandRunner {
		return func(name string, args ...string) ([]byte, error) {
			cmd := strings.TrimSpace(name + " " + strings.Join(args, " "))
			if calls != nil {
				*calls = append(*calls, cmd)
			}
			if cmd == "apm --version" {
				return []byte("apm 1.0.2\n"), nil
			}
			if len(args) > 0 && args[0] == "install" {
				if onInstall != nil {
					onInstall()
				}
				return []byte("hook filename target routing was removed\n"), sentinelErr
			}
			return []byte("ok\n"), nil
		}
	}

	t.Run("named plugin add restores exact bytes and permissions and skips prune", func(t *testing.T) {
		root := t.TempDir()
		manifestPath := filepath.Join(root, "apm.yml")
		original := "# preserve me\nname: rollback-demo\nversion: 0.1.0\ntargets: [codex]\ndependencies:\n  apm: []\n  mcp: []\n"
		requireNoError(t, os.WriteFile(manifestPath, []byte(original), 0o640))
		if runtime.GOOS != "windows" {
			requireNoError(t, os.Chmod(manifestPath, 0o640))
		}
		beforeInfo, err := os.Stat(manifestPath)
		requireNoError(t, err)

		project := Project{Root: root, ManifestPath: manifestPath}
		var calls []string
		var publishedDuringInstall string
		err = Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Type:        LibraryTypePlugin,
			Add:         []string{"legacy-hooks"},
			Runner: newFailingInstallRunner(&calls, func() {
				publishedDuringInstall = readFile(t, manifestPath)
			}),
			Stdout: ioDiscard(),
		})
		if err == nil {
			t.Fatal("Pick() error = nil, want install failure with rollback")
		}
		requireContains(t, publishedDuringInstall, "legacy-hooks")
		requireEqual(t, ExitGeneral, ExitCode(err))
		requireContains(t, ErrorMessage(err), "hook filename target routing was removed")
		requireContains(t, ErrorMessage(err), "error: restored apm.yml after APM install failed")
		requireEqual(t, original, readFile(t, manifestPath))
		if runtime.GOOS != "windows" {
			afterInfo, statErr := os.Stat(manifestPath)
			requireNoError(t, statErr)
			requireEqual(t, beforeInfo.Mode().Perm(), afterInfo.Mode().Perm())
		}
		assertCommands(t, calls, []string{
			"apm --version",
			"apm install --no-frozen --root " + root,
		})
	})

	t.Run("ApplySkillSelection rolls back manifest on install failure", func(t *testing.T) {
		root := t.TempDir()
		manifestPath := filepath.Join(root, "apm.yml")
		original := "# legacy caller\nname: skill-rollback\nversion: 0.1.0\ntargets: [codex]\ndependencies:\n  apm: []\n  mcp: []\n"
		requireNoError(t, os.WriteFile(manifestPath, []byte(original), 0o644))
		project := Project{Root: root, ManifestPath: manifestPath}
		var calls []string
		err := ApplySkillSelection(SkillSelectionOptions{
			Project:     project,
			LibraryPath: library,
			Skills:      []string{"docker"},
			Runner:      newFailingInstallRunner(&calls, nil),
			Stdout:      ioDiscard(),
		})
		if err == nil {
			t.Fatal("ApplySkillSelection() error = nil, want rollback error")
		}
		requireContains(t, ErrorMessage(err), "error: restored apm.yml after APM install failed")
		requireEqual(t, original, readFile(t, manifestPath))
		assertCommands(t, calls, []string{
			"apm --version",
			"apm install --no-frozen --root " + root,
		})
	})

	t.Run("initially absent manifest is removed on install failure", func(t *testing.T) {
		root := t.TempDir()
		manifestPath := filepath.Join(root, "apm.yml")
		project := Project{Root: root, ManifestPath: manifestPath}
		var calls []string
		err := Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Type:        LibraryTypePlugin,
			Add:         []string{"legacy-hooks"},
			Targets:     []string{"codex"},
			TargetsSet:  true,
			Runner:      newFailingInstallRunner(&calls, nil),
			Stdout:      ioDiscard(),
		})
		if err == nil {
			t.Fatal("Pick() error = nil, want install failure")
		}
		requireEqual(t, ExitGeneral, ExitCode(err))
		requireContains(t, ErrorMessage(err), "error: removed newly created apm.yml after APM install failed")
		assertPathMissing(t, manifestPath)
	})

	t.Run("symlink manifest is restored without mutating target", func(t *testing.T) {
		root := t.TempDir()
		targetDir := t.TempDir()
		targetPath := filepath.Join(targetDir, "real-apm.yml")
		original := "# symlink target\nname: sym-demo\nversion: 0.1.0\ntargets: [codex]\ndependencies:\n  apm: []\n  mcp: []\n"
		requireNoError(t, os.WriteFile(targetPath, []byte(original), 0o644))
		manifestPath := filepath.Join(root, "apm.yml")
		if err := os.Symlink(targetPath, manifestPath); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		project := Project{Root: root, ManifestPath: manifestPath}
		err := Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Type:        LibraryTypePlugin,
			Add:         []string{"legacy-hooks"},
			Runner:      newFailingInstallRunner(nil, nil),
			Stdout:      ioDiscard(),
		})
		if err == nil {
			t.Fatal("Pick() error = nil, want install failure")
		}
		requireContains(t, ErrorMessage(err), "error: restored apm.yml after APM install failed")
		info, lstatErr := os.Lstat(manifestPath)
		requireNoError(t, lstatErr)
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("manifest mode = %v, want symlink restored", info.Mode())
		}
		gotTarget, readlinkErr := os.Readlink(manifestPath)
		requireNoError(t, readlinkErr)
		requireEqual(t, targetPath, gotTarget)
		requireEqual(t, original, readFile(t, targetPath))
	})

	t.Run("no-op add fails without rollback claim", func(t *testing.T) {
		root := t.TempDir()
		manifestPath := filepath.Join(root, "apm.yml")
		pluginPath := filepath.Join(library, "plugins", "legacy-hooks")
		original := "name: noop\nversion: 0.1.0\ntargets: [codex]\ndependencies:\n  apm:\n    - " + pluginPath + "\n  mcp: []\n"
		requireNoError(t, os.WriteFile(manifestPath, []byte(original), 0o644))
		project := Project{Root: root, ManifestPath: manifestPath}
		err := Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Type:        LibraryTypePlugin,
			Add:         []string{"legacy-hooks"},
			Runner:      newFailingInstallRunner(nil, nil),
			Stdout:      ioDiscard(),
		})
		if err == nil {
			t.Fatal("Pick() error = nil, want install failure")
		}
		requireNotContains(t, ErrorMessage(err), "restored apm.yml")
		requireNotContains(t, ErrorMessage(err), "removed newly created apm.yml")
		requireEqual(t, original, readFile(t, manifestPath))
	})

	t.Run("external replacement during install keeps external bytes and returns ExitFilesystem", func(t *testing.T) {
		root := t.TempDir()
		manifestPath := filepath.Join(root, "apm.yml")
		original := "name: conflict\nversion: 0.1.0\ntargets: [codex]\ndependencies:\n  apm: []\n  mcp: []\n"
		external := "name: conflict\nversion: 0.1.0\n# external edit\n"
		requireNoError(t, os.WriteFile(manifestPath, []byte(original), 0o644))
		project := Project{Root: root, ManifestPath: manifestPath}
		err := Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Type:        LibraryTypePlugin,
			Add:         []string{"legacy-hooks"},
			Runner: newFailingInstallRunner(nil, func() {
				requireNoError(t, os.WriteFile(manifestPath, []byte(external), 0o644))
			}),
			Stdout: ioDiscard(),
		})
		if err == nil {
			t.Fatal("Pick() error = nil, want conflict failure")
		}
		requireEqual(t, ExitFilesystem, ExitCode(err))
		requireContains(t, ErrorMessage(err), "cannot restore apm.yml")
		requireContains(t, ErrorMessage(err), "hook filename target routing was removed")
		requireEqual(t, external, readFile(t, manifestPath))
	})

	t.Run("mode-only change during install keeps mode and returns ExitFilesystem", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX permission bits check is Unix-only")
		}
		root := t.TempDir()
		manifestPath := filepath.Join(root, "apm.yml")
		original := "name: mode-conflict\nversion: 0.1.0\ntargets: [codex]\ndependencies:\n  apm: []\n  mcp: []\n"
		requireNoError(t, os.WriteFile(manifestPath, []byte(original), 0o644))
		project := Project{Root: root, ManifestPath: manifestPath}
		err := Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Type:        LibraryTypePlugin,
			Add:         []string{"legacy-hooks"},
			Runner: newFailingInstallRunner(nil, func() {
				requireNoError(t, os.Chmod(manifestPath, 0o600))
			}),
			Stdout: ioDiscard(),
		})
		if err == nil {
			t.Fatal("Pick() error = nil, want mode-conflict failure")
		}
		requireEqual(t, ExitFilesystem, ExitCode(err))
		requireContains(t, ErrorMessage(err), "cannot restore apm.yml")
		requireContains(t, ErrorMessage(err), "hook filename target routing was removed")
		info, statErr := os.Stat(manifestPath)
		requireNoError(t, statErr)
		requireEqual(t, os.FileMode(0o600), info.Mode().Perm())
	})

	t.Run("removal-only failure retains removal and does not restore", func(t *testing.T) {
		root := t.TempDir()
		manifestPath := filepath.Join(root, "apm.yml")
		pluginPath := filepath.Join(library, "plugins", "legacy-hooks")
		original := "name: remove-fail\nversion: 0.1.0\ntargets: [codex]\ndependencies:\n  apm:\n    - " + pluginPath + "\n  mcp: []\n"
		requireNoError(t, os.WriteFile(manifestPath, []byte(original), 0o644))
		project := Project{Root: root, ManifestPath: manifestPath}
		var calls []string
		runner := func(name string, args ...string) ([]byte, error) {
			cmd := strings.TrimSpace(name + " " + strings.Join(args, " "))
			calls = append(calls, cmd)
			if cmd == "apm --version" {
				return []byte("apm 1.0.2\n"), nil
			}
			if len(args) > 0 && args[0] == "prune" {
				return []byte("prune boom\n"), sentinelErr
			}
			return []byte("ok\n"), nil
		}
		err := Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Type:        LibraryTypePlugin,
			Remove:      []string{"legacy-hooks"},
			Runner:      runner,
			Stdout:      ioDiscard(),
		})
		if err == nil {
			t.Fatal("Pick() error = nil, want prune failure")
		}
		requireNotContains(t, ErrorMessage(err), "restored apm.yml")
		requireNotContains(t, readFile(t, manifestPath), "legacy-hooks")
		assertCommands(t, calls, []string{
			"apm --version",
			"apm prune",
		})
	})
}
