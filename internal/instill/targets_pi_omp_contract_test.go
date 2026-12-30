package instill

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Contract for instill-ahq.3: first-class pi and omp Project targets.
// Main-authored; the implementer must not edit this file.

type contractManifestView struct {
	Targets  []string `yaml:"targets"`
	XInstill *struct {
		Targets []string `yaml:"targets"`
	} `yaml:"x-instill"`
}

func readContractManifestView(t *testing.T, path string) contractManifestView {
	t.Helper()
	data, err := os.ReadFile(path)
	requireNoError(t, err)
	var view contractManifestView
	requireNoError(t, yaml.Unmarshal(data, &view))
	return view
}

func setContractTargets(t *testing.T, project Project, targets []string) {
	t.Helper()
	requireNoError(t, SetProjectTargets(SetTargetsOptions{
		Project: project,
		Targets: targets,
		Stdout:  ioDiscard(),
	}))
}

func TestContractTargetsProjection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		targets     []string
		wantAPM     []string
		wantInstill []string // nil means x-instill must be absent
	}{
		{name: "pi only", targets: []string{"pi"}, wantAPM: []string{"pi"}},
		{name: "omp only", targets: []string{"omp"}, wantAPM: []string{"agent-skills"}, wantInstill: []string{"omp"}},
		{name: "omp and pi", targets: []string{"omp", "pi"}, wantAPM: []string{"pi"}, wantInstill: []string{"omp"}},
		{name: "omp and codex", targets: []string{"omp", "codex"}, wantAPM: []string{"codex"}, wantInstill: []string{"omp"}},
		{name: "omp and claude", targets: []string{"omp", "claude"}, wantAPM: []string{"claude", "agent-skills"}, wantInstill: []string{"omp"}},
		{name: "claude passthrough", targets: []string{"claude"}, wantAPM: []string{"claude"}},
		{name: "pi and claude", targets: []string{"pi", "claude"}, wantAPM: []string{"pi", "claude"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			manifestPath := filepath.Join(root, "apm.yml")
			original := "name: project # keep this comment\nversion: 0.1.0\ntargets: [claude]\nx-user: {keep: yes}\ndependencies: {apm: [], mcp: []}\n"
			requireNoError(t, os.WriteFile(manifestPath, []byte(original), 0o644))
			project := Project{Root: root, ManifestPath: manifestPath}

			setContractTargets(t, project, test.targets)

			view := readContractManifestView(t, manifestPath)
			requireEqual(t, test.wantAPM, view.Targets)
			if test.wantInstill == nil {
				if view.XInstill != nil {
					t.Fatalf("x-instill = %#v, want absent", view.XInstill)
				}
			} else {
				if view.XInstill == nil {
					t.Fatal("x-instill absent, want targets", test.wantInstill)
				}
				requireEqual(t, test.wantInstill, view.XInstill.Targets)
			}
			// ADR 0005: unmanaged nodes, comments, and formatting survive.
			data := readFile(t, manifestPath)
			requireContains(t, data, "keep this comment")
			requireContains(t, data, "x-user: {keep: yes}")
		})
	}
}

func TestContractTargetsClearingOMPRemovesXInstill(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	manifestPath := filepath.Join(root, "apm.yml")
	requireNoError(t, os.WriteFile(manifestPath, []byte("name: project\nversion: 0.1.0\ntargets: [agent-skills]\nx-instill:\n  targets: [omp]\ndependencies: {apm: [], mcp: []}\n"), 0o644))
	project := Project{Root: root, ManifestPath: manifestPath}

	setContractTargets(t, project, []string{"pi"})

	view := readContractManifestView(t, manifestPath)
	requireEqual(t, []string{"pi"}, view.Targets)
	if view.XInstill != nil {
		t.Fatalf("x-instill = %#v, want removed after omp cleared", view.XInstill)
	}
}

func TestContractTargetsReadHidesSynthesizedAgentSkills(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		manifest string
		want     []string
	}{
		{
			name:     "omp only",
			manifest: "name: project\nversion: 0.1.0\ntargets: [agent-skills]\nx-instill:\n  targets: [omp]\ndependencies: {apm: [], mcp: []}\n",
			want:     []string{"omp"},
		},
		{
			name:     "omp and pi",
			manifest: "name: project\nversion: 0.1.0\ntargets: [pi]\nx-instill:\n  targets: [omp]\ndependencies: {apm: [], mcp: []}\n",
			want:     []string{"omp", "pi"},
		},
		{
			name:     "omp and claude",
			manifest: "name: project\nversion: 0.1.0\ntargets: [claude, agent-skills]\nx-instill:\n  targets: [omp]\ndependencies: {apm: [], mcp: []}\n",
			want:     []string{"claude", "omp"},
		},
		{
			name:     "pi only",
			manifest: "name: project\nversion: 0.1.0\ntargets: [pi]\ndependencies: {apm: [], mcp: []}\n",
			want:     []string{"pi"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			manifestPath := filepath.Join(root, "apm.yml")
			requireNoError(t, os.WriteFile(manifestPath, []byte(test.manifest), 0o644))
			got, err := GetProjectTargets(Project{Root: root, ManifestPath: manifestPath})
			requireNoError(t, err)
			if !slices.Equal(got, test.want) {
				t.Fatalf("GetProjectTargets() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestContractDetectHarnessTargetsPiAndOMP(t *testing.T) {
	t.Parallel()

	t.Run("pi directory", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		requireNoError(t, os.Mkdir(filepath.Join(root, ".pi"), 0o755))
		requireEqual(t, []string{"pi"}, DetectHarnessTargets(root))
	})
	t.Run("omp directory", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		requireNoError(t, os.Mkdir(filepath.Join(root, ".omp"), 0o755))
		requireEqual(t, []string{"omp"}, DetectHarnessTargets(root))
	})
	t.Run("both directories", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		requireNoError(t, os.Mkdir(filepath.Join(root, ".pi"), 0o755))
		requireNoError(t, os.Mkdir(filepath.Join(root, ".omp"), 0o755))
		got := DetectHarnessTargets(root)
		if !slices.Contains(got, "pi") || !slices.Contains(got, "omp") || len(got) != 2 {
			t.Fatalf("DetectHarnessTargets() = %v, want [omp pi]", got)
		}
	})
}

// Separate top-level test: t.Setenv forbids any parallel ancestor.
func TestContractDetectHarnessTargetsIgnoresPICodingAgentDir(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	requireNoError(t, os.Mkdir(filepath.Join(other, ".pi"), 0o755))
	t.Setenv("PI_CODING_AGENT_DIR", other)
	requireEqual(t, []string{}, DetectHarnessTargets(root))
}

func TestContractDefaultAvailableTargets(t *testing.T) {
	t.Parallel()
	requireEqual(t, []string{"omp", "pi", "claude", "codex", "opencode", "copilot"}, DefaultAvailableTargets)
}

func TestContractInitAcceptsPiTarget(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	library := t.TempDir()
	requireNoError(t, InitProject(InitProjectOptions{
		Root:        root,
		LibraryPath: library,
		Targets:     []string{"pi"},
		Runner:      recordingRunner(nil, nil),
	}))
	view := readContractManifestView(t, ProjectAPMPath(root))
	requireEqual(t, []string{"pi"}, view.Targets)
	if view.XInstill != nil {
		t.Fatalf("x-instill = %#v, want absent for pi-only init", view.XInstill)
	}
}

func TestContractSyncOMPOnlyUsesPiCompileAndOnlyAPM(t *testing.T) {
	t.Parallel()
	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			MCP: []MCPDependency{{Name: "github", Transport: "stdio", Command: "github-mcp"}},
		},
	})
	data := readFile(t, project.ManifestPath)
	data = strings.Replace(data, "targets: []", "targets: [agent-skills]\nx-instill:\n  targets: [omp]", 1)
	requireNoError(t, os.WriteFile(project.ManifestPath, []byte(data), 0o644))

	var calls []string
	requireNoError(t, SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      ioDiscard(),
	}))
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --only=apm --root " + project.Root,
		"apm prune",
		"apm compile --root " + project.Root + " --target pi",
	})
	assertPathMissing(t, filepath.Join(project.Root, ".pi"))
}

func TestContractSyncOMPOnlyFrozenUsesFrozenOnlyAPM(t *testing.T) {
	t.Parallel()
	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			MCP: []MCPDependency{{Name: "github", Transport: "stdio", Command: "github-mcp"}},
		},
	})
	data := readFile(t, project.ManifestPath)
	data = strings.Replace(data, "targets: []", "targets: [agent-skills]\nx-instill:\n  targets: [omp]", 1)
	requireNoError(t, os.WriteFile(project.ManifestPath, []byte(data), 0o644))

	var calls []string
	requireNoError(t, SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      ioDiscard(),
		Frozen:      true,
	}))
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --frozen --only=apm --root " + project.Root,
		"apm prune",
		"apm compile --root " + project.Root + " --target pi",
	})
}

func TestContractSyncOMPWithPiTargetUsesPlainInstallAndCompile(t *testing.T) {
	t.Parallel()
	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			MCP: []MCPDependency{{Name: "github", Transport: "stdio", Command: "github-mcp"}},
		},
	})
	data := readFile(t, project.ManifestPath)
	data = strings.Replace(data, "targets: []", "targets: [pi]\nx-instill:\n  targets: [omp]", 1)
	requireNoError(t, os.WriteFile(project.ManifestPath, []byte(data), 0o644))

	var calls []string
	requireNoError(t, SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      ioDiscard(),
	}))
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --root " + project.Root,
		"apm prune",
		"apm compile --root " + project.Root,
	})
}

func TestContractPickDependencyTargetsOMPMapsToAgentSkills(t *testing.T) {
	t.Parallel()
	library := createCatalogLibrary(t, catalogLibrarySeed{
		plugins: []CatalogEntry{{
			Type: LibraryTypePlugin,
			Name: "shortcuts-playground/claude",
			Path: "shortcuts-playground/claude/.claude-plugin/plugin.json",
		}},
	})
	project := createAPMProject(t, APMManifest{})

	requireNoError(t, Pick(PickOptions{
		Project:           project,
		LibraryPath:       library,
		Type:              LibraryTypePlugin,
		Add:               []string{"shortcuts-playground/claude"},
		DependencyTargets: []string{"omp"},
		Runner:            recordingRunner(nil, nil),
		Stdout:            &bytes.Buffer{},
	}))

	var raw map[string]any
	data, err := os.ReadFile(project.ManifestPath)
	requireNoError(t, err)
	requireNoError(t, yaml.Unmarshal(data, &raw))
	dependencies := raw["dependencies"].(map[string]any)
	apmDeps := dependencies["apm"].([]any)
	dep := apmDeps[0].(map[string]any)
	targets, ok := dep["targets"].([]any)
	if !ok {
		t.Fatalf("dependency targets = %#v, want [agent-skills]", dep["targets"])
	}
	if len(targets) != 1 || targets[0] != "agent-skills" {
		t.Fatalf("dependency targets = %v, want [agent-skills]", targets)
	}
}
