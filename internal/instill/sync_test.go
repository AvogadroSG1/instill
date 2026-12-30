package instill

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestStatusRecognizesRelocatedLocalDependencies(t *testing.T) {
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

	var skillsOutput bytes.Buffer
	requireNoError(t, reportSkillStatus(&skillsOutput, library, dependencies, []CatalogEntry{skill}, []CatalogEntry{plugin}))
	requireEqual(t, "", skillsOutput.String())
	var pluginsOutput bytes.Buffer
	requireNoError(t, reportPluginStatus(&pluginsOutput, library, dependencies, []CatalogEntry{plugin}))
	requireEqual(t, "", pluginsOutput.String())
}

func TestStatusPreservesGitAndExternalLocalDependencyBehavior(t *testing.T) {
	t.Parallel()

	library := t.TempDir()
	externalPath := filepath.Join(t.TempDir(), "external-skill")
	gitDependency := APMDependency{Git: &GitDependency{
		Repository: "https://example.test/skills.git",
		Path:       "skill",
		Ref:        "main",
	}}
	var output bytes.Buffer
	requireNoError(t, reportSkillStatus(&output, library, []APMDependency{{Local: externalPath}, gitDependency}, nil, nil))
	requireEqual(t, "removed from library: skill external-skill\n", output.String())
}

func TestSyncProjectRunsInstallThenCompileAndReportsSummary(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"}},
	})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(filepath.Join(library, "skills", "docker")),
			MCP: []MCPDependency{{Name: "local-db", Command: "sqlite-mcp"}},
		},
	})
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".apm", "instructions"), 0o755))
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".apm", "prompts"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(project.Root, ".apm", "instructions", "python.instructions.md"), []byte("x"), 0o644))
	requireNoError(t, os.WriteFile(filepath.Join(project.Root, ".apm", "prompts", "debug.prompt.md"), []byte("x"), 0o644))

	calls := []string{}
	var stdout bytes.Buffer
	err := SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &stdout,
	})

	requireNoError(t, err)
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --root " + project.Root,
		"apm prune",
		"apm compile --root " + project.Root,
	})
	requireContains(t, stdout.String(), "ok: synced")
	requireNotContains(t, stdout.String(), "skills")
}

func TestSyncProjectRejectsMalformedMCPCatalogBeforeAPMInstall(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	requireNoError(t, os.WriteFile(filepath.Join(library, "mcp", "catalog.csv"), []byte("wrong,header\n"), 0o644))
	project := createAPMProject(t, APMManifest{})

	calls := []string{}
	err := SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      ioDiscard(),
	})

	if err == nil {
		t.Fatal("SyncProject() error = nil, want malformed catalog error")
	}
	requireEqual(t, "error: malformed catalog: invalid header", err.Error())
	assertCommands(t, calls, []string{"apm --version"})
}

func TestSyncProjectExpandsHomeInScalarLocalDependency(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	realSkill := filepath.Join(home, "skills", "real")
	requireNoError(t, os.MkdirAll(realSkill, 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(realSkill, "SKILL.md"), []byte("# real\n"), 0o644))

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies("~/skills/real"),
		},
	})

	calls := []string{}
	err := SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      ioDiscard(),
	})

	requireNoError(t, err)
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --root " + project.Root,
		"apm prune",
		"apm compile --root " + project.Root,
	})

	missingProject := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies("~/skills/nope"),
		},
	})
	missingCalls := []string{}
	err = SyncProject(SyncOptions{
		Project:     missingProject,
		LibraryPath: library,
		Runner:      recordingRunner(&missingCalls, nil),
		Stdout:      ioDiscard(),
	})

	if err == nil {
		t.Fatal("SyncProject() error = nil, want missing local dependency error")
	}
	requireEqual(t, "error: clean-slate pre-flight: local dependency ~/skills/nope does not exist", err.Error())
	assertCommands(t, missingCalls, []string{"apm --version"})
}

func TestProjectStatusReportsRemovedAvailableAndHashMismatch(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{
			{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"},
			{Type: LibraryTypeSkill, Name: "golang-cli", Path: "golang-cli/SKILL.md"},
		},
		instructions: []CatalogEntry{
			{Type: LibraryTypeInstruction, Name: "python-rules", Path: "python-rules/INSTRUCTION.md"},
		},
	})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(
				filepath.Join(library, "skills", "docker"),
				filepath.Join(library, "skills", "missing"),
			),
		},
	})
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".apm", "instructions"), 0o755))
	requireNoError(t, os.WriteFile(
		filepath.Join(project.Root, ".apm", "instructions", "python-rules.instructions.md"),
		[]byte("# stale instruction\n"),
		0o644,
	))

	calls := []string{}
	var stdout bytes.Buffer
	err := ProjectStatus(StatusOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &stdout,
	})

	requireNoError(t, err)
	assertCommands(t, calls, []string{"apm --version", "apm audit --ci --no-policy --no-drift --no-fail-fast -f json"})
	got := stdout.String()
	requireContains(t, got, "removed from library: skill missing")
	requireContains(t, got, "available in library: skill golang-cli")
	requireContains(t, got, "hash mismatch: instruction python-rules")
}

func TestProjectStatusNoContentMismatchWhenProjectCopyMatchesLibrary(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		instructions: []CatalogEntry{
			{Type: LibraryTypeInstruction, Name: "python-rules", Path: "python-rules/INSTRUCTION.md"},
		},
		prompts: []CatalogEntry{
			{Type: LibraryTypePrompt, Name: "debug", Path: "debug/PROMPT.md"},
		},
	})
	project := createAPMProject(t, APMManifest{})
	copyContent := func(sourceRel []string, destRel []string) {
		data, err := os.ReadFile(filepath.Join(append([]string{library}, sourceRel...)...))
		requireNoError(t, err)
		dest := filepath.Join(append([]string{project.Root}, destRel...)...)
		requireNoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
		requireNoError(t, os.WriteFile(dest, data, 0o644))
	}
	copyContent(
		[]string{"instructions", "python-rules", "INSTRUCTION.md"},
		[]string{".apm", "instructions", "python-rules.instructions.md"},
	)
	copyContent(
		[]string{"prompts", "debug", "PROMPT.md"},
		[]string{".apm", "prompts", "debug.prompt.md"},
	)
	// A legacy lock with bogus hashes MUST NOT produce mismatch reports:
	// content drift is judged against the library, never the lockfile.
	requireNoError(t, os.WriteFile(
		filepath.Join(project.Root, "apm.lock.yaml"),
		[]byte(strings.Join([]string{
			"instructions:",
			"  - name: python-rules",
			"    sha256: deadbeef",
			"prompts:",
			"  - name: debug",
			"    sha256: deadbeef",
			"",
		}, "\n")),
		0o644,
	))

	got := runProjectStatus(t, library, project)

	requireNotContains(t, got, "hash mismatch:")
}

func TestProjectStatusSupportsNestedSkillsAndMultiTypeDrift(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{
			{Type: LibraryTypeSkill, Name: "cloud/azure/azure-cli", Path: "cloud/azure/azure-cli/SKILL.md"},
			{Type: LibraryTypeSkill, Name: "golang-cli", Path: "golang-cli/SKILL.md"},
		},
		plugins: []CatalogEntry{
			{Type: LibraryTypePlugin, Name: "shortcuts-playground/claude", Path: "shortcuts-playground/claude/.claude-plugin/plugin.json"},
			{Type: LibraryTypePlugin, Name: "available-plugin", Path: "available-plugin/plugin.json"},
		},
		mcp: []CatalogEntry{
			{Type: LibraryTypeMCP, Name: "current-mcp", Transport: "stdio", Command: "current-mcp"},
			{Type: LibraryTypeMCP, Name: "available-mcp", Transport: "stdio", Command: "available-mcp"},
		},
		instructions: []CatalogEntry{
			{Type: LibraryTypeInstruction, Name: "python-rules", Path: "python-rules/INSTRUCTION.md"},
			{Type: LibraryTypeInstruction, Name: "available-instruction", Path: "available-instruction/INSTRUCTION.md"},
		},
		prompts: []CatalogEntry{
			{Type: LibraryTypePrompt, Name: "debug", Path: "debug/PROMPT.md"},
			{Type: LibraryTypePrompt, Name: "available-prompt", Path: "available-prompt/PROMPT.md"},
		},
	})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(
				filepath.Join(library, "skills", "cloud", "azure", "azure-cli"),
				filepath.Join(library, "skills", "missing", "skill"),
				filepath.Join(library, "plugins", "shortcuts-playground", "claude"),
				filepath.Join(library, "plugins", "missing-plugin"),
			),
			MCP: []MCPDependency{
				{Name: "current-mcp", Command: "current-mcp"},
				{Name: "missing-mcp", Command: "missing-mcp"},
			},
		},
	})
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".apm", "instructions"), 0o755))
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".apm", "prompts"), 0o755))
	requireNoError(t, os.WriteFile(
		filepath.Join(project.Root, ".apm", "instructions", "python-rules.instructions.md"),
		[]byte("# stale instruction\n"),
		0o644,
	))
	requireNoError(t, os.WriteFile(
		filepath.Join(project.Root, ".apm", "prompts", "debug.prompt.md"),
		[]byte("# stale prompt\n"),
		0o644,
	))

	calls := []string{}
	var stdout bytes.Buffer
	err := ProjectStatus(StatusOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &stdout,
	})

	requireNoError(t, err)
	assertCommands(t, calls, []string{"apm --version", "apm audit --ci --no-policy --no-drift --no-fail-fast -f json"})
	got := stdout.String()
	requireNotContains(t, got, "available in library: skill cloud/azure/azure-cli")
	requireContains(t, got, "removed from library: skill missing/skill")
	requireContains(t, got, "available in library: skill golang-cli")
	requireNotContains(t, got, "available in library: plugin shortcuts-playground/claude")
	requireContains(t, got, "removed from library: plugin missing-plugin")
	requireContains(t, got, "available in library: plugin available-plugin")
	requireContains(t, got, "removed from library: mcp missing-mcp")
	requireContains(t, got, "available in library: mcp available-mcp")
	requireContains(t, got, "available in library: instruction available-instruction")
	requireContains(t, got, "hash mismatch: instruction python-rules")
	requireNotContains(t, got, "prompt debug")
	requireNotContains(t, got, "prompt available-prompt")
	requireNotContains(t, got, "removed from library: prompt")
	requireNotContains(t, got, "available in library: prompt")
	requireNotContains(t, got, "hash mismatch: prompt")
}

func TestProjectStatusStaleLockDoesNotSuppressAvailableCopiedContent(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		instructions: []CatalogEntry{
			{Type: LibraryTypeInstruction, Name: "python-rules", Path: "python-rules/INSTRUCTION.md"},
		},
	})
	project := createAPMProject(t, APMManifest{})
	requireNoError(t, os.WriteFile(
		filepath.Join(project.Root, "apm.lock.yaml"),
		[]byte(strings.Join([]string{
			"instructions:",
			"  - name: python-rules",
			"    sha256: deadbeef",
			"",
		}, "\n")),
		0o644,
	))

	calls := []string{}
	var stdout bytes.Buffer
	err := ProjectStatus(StatusOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &stdout,
	})

	requireNoError(t, err)
	assertCommands(t, calls, []string{"apm --version", "apm audit --ci --no-policy --no-drift --no-fail-fast -f json"})
	got := stdout.String()
	requireContains(t, got, "available in library: instruction python-rules")
	requireNotContains(t, got, "hash mismatch: instruction python-rules")
}

func TestProjectStatusReportsOrphanedCopiedContentWithoutLockData(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".apm", "instructions"), 0o755))
	requireNoError(t, os.WriteFile(
		filepath.Join(project.Root, ".apm", "instructions", "orphaned.instructions.md"),
		[]byte("# orphaned instruction\n"),
		0o644,
	))

	calls := []string{}
	var stdout bytes.Buffer
	err := ProjectStatus(StatusOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &stdout,
	})

	requireNoError(t, err)
	assertCommands(t, calls, []string{"apm --version", "apm audit --ci --no-policy --no-drift --no-fail-fast -f json"})
	requireContains(t, stdout.String(), "removed from library: instruction orphaned")
}

func TestProjectStatusDoesNotReportOpaqueAPMScalarsAsRemovedSkills(t *testing.T) {
	library := createCatalogLibrary(t, catalogLibrarySeed{})
	root := t.TempDir()
	path := ProjectAPMPath(root)
	requireNoError(t, os.WriteFile(path, []byte(`name: project
version: 1.0.0
dependencies:
  apm:
    - owner/repository#main
    - !custom /library/skills/tagged
    - /library/skills/local
`), 0o644))
	project := Project{Root: root, ManifestPath: path}

	manifest, err := ReadAPMManifest(path)
	requireNoError(t, err)
	if len(manifest.Dependencies.APM) != 1 || manifest.Dependencies.APM[0].Local != "/library/skills/local" {
		t.Fatalf("typed APM projection = %#v, want only ordinary local path", manifest.Dependencies.APM)
	}
	var stdout bytes.Buffer
	requireNoError(t, ProjectStatus(StatusOptions{Project: project, LibraryPath: library, Runner: recordingRunner(nil, nil), Stdout: &stdout}))
	requireContains(t, stdout.String(), "removed from library: skill local")
	requireNotContains(t, stdout.String(), "owner/repository")
	requireNotContains(t, stdout.String(), "tagged")
}

type catalogLibrarySeed struct {
	skills       []CatalogEntry
	plugins      []CatalogEntry
	mcp          []CatalogEntry
	instructions []CatalogEntry
	prompts      []CatalogEntry
}

func createCatalogLibrary(t *testing.T, seed catalogLibrarySeed) string {
	t.Helper()

	root := t.TempDir()
	writeCatalogFixtures(t, root, LibraryTypeSkill, seed.skills)
	writeCatalogFixtures(t, root, LibraryTypePlugin, seed.plugins)
	writeCatalogFixtures(t, root, LibraryTypeMCP, seed.mcp)
	writeCatalogFixtures(t, root, LibraryTypeInstruction, seed.instructions)
	writeCatalogFixtures(t, root, LibraryTypePrompt, seed.prompts)
	return root
}

func writeCatalogFixtures(t *testing.T, root string, typ LibraryType, entries []CatalogEntry) {
	t.Helper()

	requireNoError(t, WriteCatalog(root, typ, entries))
	for _, entry := range entries {
		relative := catalogContentRelativePath(entry)
		if relative == "" {
			continue
		}
		target := filepath.Join(root, projectLibraryTypeDir(typ), relative)
		requireNoError(t, os.MkdirAll(filepath.Dir(target), 0o755))
		requireNoError(t, os.WriteFile(target, []byte(catalogContent(entry)), 0o644))
	}
}

func createAPMProject(t *testing.T, manifest APMManifest) Project {
	t.Helper()

	root := t.TempDir()
	path := filepath.Join(root, "apm.yml")
	writeAPMManifestForTest(t, path, manifest)
	return Project{
		Root:             root,
		ManifestPath:     path,
		SymlinkDir:       filepath.Join(root, ".claude", "skills"),
		AgentsSymlinkDir: filepath.Join(root, ".agents", "skills"),
	}
}

func writeAPMManifestForTest(t *testing.T, path string, manifest APMManifest) {
	t.Helper()
	normalizeAPMManifest(&manifest)
	data, err := yaml.Marshal(manifest)
	requireNoError(t, err)
	requireNoError(t, os.WriteFile(path, data, 0o644))
}

func recordingRunner(calls *[]string, responses map[string][]byte) CommandRunner {
	return func(name string, args ...string) ([]byte, error) {
		command := strings.TrimSpace(name + " " + strings.Join(args, " "))
		if calls != nil {
			*calls = append(*calls, command)
		}
		if responses != nil {
			if output, ok := responses[command]; ok {
				return output, nil
			}
		}
		if command == "apm --version" {
			return []byte("apm 1.0.2\n"), nil
		}
		if name == "apm" && len(args) > 0 && args[0] == "audit" {
			return []byte(`{"schema_version":1,"passed":true,"complete":true,"checks":[],"summary":{"total":0,"passed":0,"failed":0,"warned":0,"not_run":0},"policy":{}}`), nil
		}
		return []byte("ok\n"), nil
	}
}

func assertCommands(t *testing.T, got []string, want []string) {
	t.Helper()
	requireEqual(t, want, got)
}

func requireNotContains(t *testing.T, got string, want string) {
	t.Helper()
	if strings.Contains(got, want) {
		t.Fatalf("got %q, did not expect to contain %q", got, want)
	}
}

func ioDiscard() *bytes.Buffer {
	return &bytes.Buffer{}
}

func projectLibraryTypeDir(typ LibraryType) string {
	switch typ {
	case LibraryTypeSkill:
		return "skills"
	case LibraryTypePlugin:
		return "plugins"
	case LibraryTypeMCP:
		return "mcp"
	case LibraryTypeInstruction:
		return "instructions"
	case LibraryTypePrompt:
		return "prompts"
	default:
		return ""
	}
}

func catalogContentRelativePath(entry CatalogEntry) string {
	switch entry.Type {
	case LibraryTypeSkill, LibraryTypePlugin, LibraryTypeInstruction, LibraryTypePrompt:
		return entry.Path
	default:
		return ""
	}
}

func catalogContent(entry CatalogEntry) string {
	switch entry.Type {
	case LibraryTypeSkill:
		return "# skill " + entry.Name + "\n"
	case LibraryTypePlugin:
		return "{\"name\":\"" + entry.Name + "\"}\n"
	case LibraryTypeInstruction:
		return "# instruction " + entry.Name + "\n"
	case LibraryTypePrompt:
		return "# prompt " + entry.Name + "\n"
	default:
		return ""
	}
}
