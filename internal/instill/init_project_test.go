package instill

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestInitProjectCreatesAPMManifestWithoutLegacyFiles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{{
			Type: LibraryTypeSkill,
			Name: "docker",
			Path: "docker/SKILL.md",
		}},
	})

	var stdout bytes.Buffer
	if err := InitProject(InitProjectOptions{
		Root:        root,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      &stdout,
	}); err != nil {
		t.Fatalf("InitProject() error = %v", err)
	}

	manifest, err := ReadAPMManifest(filepath.Join(root, "apm.yml"))
	if err != nil {
		t.Fatalf("ReadAPMManifest() error = %v", err)
	}
	if manifest.Name != filepath.Base(root) {
		t.Fatalf("manifest name = %q, want %q", manifest.Name, filepath.Base(root))
	}
	if manifest.Version != "0.1.0" {
		t.Fatalf("manifest version = %q, want %q", manifest.Version, "0.1.0")
	}
	if len(manifest.Dependencies.APM) != 0 {
		t.Fatalf("manifest dependencies.apm = %#v, want empty", manifest.Dependencies.APM)
	}
	assertPathMissing(t, filepath.Join(root, ".claude", "skill-manifest.json"))
	assertPathMissing(t, filepath.Join(root, ".claude", "skills"))
	assertPathMissing(t, filepath.Join(root, ".agents", "skills"))
}

func TestInitProjectWithSkillsWritesSkillPathsAndRunsAPMInstall(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{{
			Type: LibraryTypeSkill,
			Name: "docker",
			Path: "docker/SKILL.md",
		}},
	})

	calls := []string{}
	runner := recordingRunner(&calls, nil)
	if err := InitProject(InitProjectOptions{
		Root:        root,
		LibraryPath: library,
		Skills:      []string{"docker"},
		Runner:      runner,
		Stdout:      &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("InitProject() error = %v", err)
	}

	manifest, err := ReadAPMManifest(filepath.Join(root, "apm.yml"))
	if err != nil {
		t.Fatalf("ReadAPMManifest() error = %v", err)
	}
	want := filepath.Join(library, "skills", "docker")
	if len(manifest.Dependencies.APM) != 1 || manifest.Dependencies.APM[0].Local != want {
		t.Fatalf("manifest dependencies.apm = %#v, want [%q]", manifest.Dependencies.APM, want)
	}
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --root " + root,
	})
}

func TestInitProjectWritesTargetsWhenMultipleHarnessesDetected(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	requireNoError(t, os.MkdirAll(filepath.Join(root, ".claude"), 0o755))
	requireNoError(t, os.MkdirAll(filepath.Join(root, ".codex"), 0o755))

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{{
			Type: LibraryTypeSkill,
			Name: "docker",
			Path: "docker/SKILL.md",
		}},
	})

	if err := InitProject(InitProjectOptions{
		Root:        root,
		LibraryPath: library,
		Skills:      []string{"docker"},
		Runner:      recordingRunner(nil, nil),
		Stdout:      &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("InitProject() error = %v", err)
	}

	manifest, err := ReadAPMManifest(filepath.Join(root, "apm.yml"))
	if err != nil {
		t.Fatalf("ReadAPMManifest() error = %v", err)
	}
	if len(manifest.Targets) != 2 {
		t.Fatalf("manifest targets = %#v, want 2 entries", manifest.Targets)
	}
	requireEqual(t, "claude", manifest.Targets[0])
	requireEqual(t, "codex", manifest.Targets[1])
}

func TestInitProjectWithExplicitTargets(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	library := createCatalogLibrary(t, catalogLibrarySeed{})

	if err := InitProject(InitProjectOptions{
		Root:        root,
		LibraryPath: library,
		Targets:     []string{"opencode", "hermes"},
		TargetsSet:  true,
		Runner:      recordingRunner(nil, nil),
		Stdout:      &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("InitProject() error = %v", err)
	}

	manifest, err := ReadAPMManifest(filepath.Join(root, "apm.yml"))
	if err != nil {
		t.Fatalf("ReadAPMManifest() error = %v", err)
	}
	if len(manifest.Targets) != 2 || manifest.Targets[0] != "opencode" || manifest.Targets[1] != "hermes" {
		t.Fatalf("manifest targets = %#v, want [opencode, hermes]", manifest.Targets)
	}
}

func TestInitProjectWithSelectTargetsCallback(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	requireNoError(t, os.MkdirAll(filepath.Join(root, ".claude"), 0o755))
	library := createCatalogLibrary(t, catalogLibrarySeed{})

	var receivedDetected []string
	if err := InitProject(InitProjectOptions{
		Root:        root,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      &bytes.Buffer{},
		SelectTargets: func(detected []string) ([]string, error) {
			receivedDetected = detected
			return []string{"codex", "opencode", "antigravity"}, nil
		},
	}); err != nil {
		t.Fatalf("InitProject() error = %v", err)
	}

	if len(receivedDetected) != 1 || receivedDetected[0] != "claude" {
		t.Fatalf("receivedDetected = %#v, want [claude]", receivedDetected)
	}

	manifest, err := ReadAPMManifest(filepath.Join(root, "apm.yml"))
	if err != nil {
		t.Fatalf("ReadAPMManifest() error = %v", err)
	}
	if len(manifest.Targets) != 3 || manifest.Targets[0] != "codex" || manifest.Targets[1] != "opencode" || manifest.Targets[2] != "antigravity" {
		t.Fatalf("manifest targets = %#v, want [codex, opencode, antigravity]", manifest.Targets)
	}
}

func TestInitProjectWithSelectTargetsErrorAborts(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	library := createCatalogLibrary(t, catalogLibrarySeed{})

	err := InitProject(InitProjectOptions{
		Root:        root,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      &bytes.Buffer{},
		SelectTargets: func(detected []string) ([]string, error) {
			return nil, NewExitError(ExitGeneral, "initialization cancelled")
		},
	})

	if err == nil {
		t.Fatal("InitProject() expected error, got nil")
	}
	assertPathMissing(t, filepath.Join(root, "apm.yml"))
}

func TestInitForcePreservesUnknownManifestContent(t *testing.T) {
	root := t.TempDir()
	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"}},
	})
	manifestPath := ProjectAPMPath(root)
	requireNoError(t, os.WriteFile(manifestPath, []byte(`# user comment
name: 'old'
version: "9.9.9"
target: legacy
x-user: &user {quoted: "value", flow: [one, two]} # preserve line
x-copy: *user
dependencies:
  lsp: [{name: gopls, x-style: 'quoted'}] # preserve lsp
  apm:
    - owner/remote#main # opaque shorthand
    - {marketplace: private, name: opaque} # opaque mapping
  mcp:
    - io.example/server # opaque mcp
`), 0o640))
	before := mustManifestNode(t, manifestPath)

	err := InitProject(InitProjectOptions{
		Root: root, LibraryPath: library, Skills: []string{"docker"}, Targets: []string{"codex"}, TargetsSet: true,
		Force: true, Runner: recordingRunner(nil, nil), Stdout: &bytes.Buffer{},
	})
	requireNoError(t, err)
	data := readFile(t, manifestPath)
	for _, preserved := range []string{"# user comment", "target: legacy", "x-user:", "lsp:", "owner/remote#main", "marketplace: private", "io.example/server"} {
		requireContains(t, data, preserved)
	}
	info, err := os.Stat(manifestPath)
	requireNoError(t, err)
	requireEqual(t, os.FileMode(0o640), info.Mode().Perm())
	manifest, err := ReadAPMManifest(manifestPath)
	requireNoError(t, err)
	requireEqual(t, filepath.Base(root), manifest.Name)
	requireEqual(t, "0.1.0", manifest.Version)
	requireEqual(t, []string{"codex"}, manifest.Targets)
	after := mustManifestNode(t, manifestPath)
	assertNodeGraphEqualExcept(t, before, after, map[string]struct{}{
		"name": {}, "version": {}, "targets": {}, "dependencies.apm": {}, "dependencies.mcp": {},
	})
	beforeRoot, _ := apmManifestMapping(before)
	afterRoot, _ := apmManifestMapping(after)
	beforeDependencies := mappingValue(beforeRoot, "dependencies")
	afterDependencies := mappingValue(afterRoot, "dependencies")
	beforeAPM := mappingValue(beforeDependencies, "apm")
	afterAPM := mappingValue(afterDependencies, "apm")
	assertNodeSemantics(t, beforeAPM.Content[0], afterAPM.Content[0])
	assertNodeSemantics(t, beforeAPM.Content[1], afterAPM.Content[1])
	assertNodeSemantics(t, mappingValue(beforeDependencies, "mcp").Content[0], mappingValue(afterDependencies, "mcp").Content[0])
	if mappingValue(afterRoot, "x-copy").Alias != mappingValue(afterRoot, "x-user") {
		t.Fatal("init --force changed preserved alias target identity")
	}
}

func TestInitForceCancellationLeavesManifestUnchanged(t *testing.T) {
	root := t.TempDir()
	library := createCatalogLibrary(t, catalogLibrarySeed{})
	path := ProjectAPMPath(root)
	original := "name: existing\nversion: 1.0.0\nx-user: keep\n"
	requireNoError(t, os.WriteFile(path, []byte(original), 0o644))

	err := InitProject(InitProjectOptions{
		Root: root, LibraryPath: library, Force: true, Runner: recordingRunner(nil, nil),
		SelectSkills: func() (InitialSkillSelectionPlan, bool, error) {
			return InitialSkillSelectionPlan{}, false, nil
		},
	})
	if err == nil {
		t.Fatal("InitProject() error = nil, want cancellation")
	}
	requireEqual(t, original, readFile(t, path))
}

func assertPathMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("path %q exists; err = %v", path, err)
	}
}
