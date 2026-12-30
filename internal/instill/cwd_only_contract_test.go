package instill

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

// Contract for instill-ahq.4: cwd-only Project discovery and minimal init.
// Main-authored; the implementer must not edit this file.

func TestContractFindProjectIsCwdOnly(t *testing.T) {
	t.Parallel()

	t.Run("ancestor manifest is invisible from nested cwd", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		nested := filepath.Join(root, "pkg", "feature")
		requireNoError(t, os.MkdirAll(nested, 0o755))
		requireNoError(t, os.WriteFile(filepath.Join(root, "apm.yml"), []byte("dependencies: {}\n"), 0o644))

		_, found, err := FindProject(nested)
		requireNoError(t, err)
		requireEqual(t, false, found)
	})

	t.Run("manifest in start dir is found", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		requireNoError(t, os.WriteFile(filepath.Join(root, "apm.yml"), []byte("dependencies: {}\n"), 0o644))

		project, found, err := FindProject(root)
		requireNoError(t, err)
		requireEqual(t, true, found)
		requireEqual(t, root, project.Root)
		requireEqual(t, filepath.Join(root, "apm.yml"), project.ManifestPath)
	})

	t.Run("no manifest anywhere in cwd", func(t *testing.T) {
		t.Parallel()
		_, found, err := FindProject(t.TempDir())
		requireNoError(t, err)
		requireEqual(t, false, found)
	})
}

func TestContractInitRejectsExistingManifest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	original := "name: keep-me\nversion: 9.9.9\ntargets: [claude]\ndependencies: {apm: [], mcp: []}\n"
	requireNoError(t, os.WriteFile(filepath.Join(root, "apm.yml"), []byte(original), 0o644))

	err := InitProject(InitProjectOptions{
		Root:        root,
		LibraryPath: t.TempDir(),
		Targets:     []string{"pi"},
		TargetsSet:  true,
		Runner:      recordingRunner(nil, nil),
		Stdout:      ioDiscard(),
	})
	if err == nil {
		t.Fatal("InitProject() error = nil, want rejection of existing manifest")
	}
	data, readErr := os.ReadFile(filepath.Join(root, "apm.yml"))
	requireNoError(t, readErr)
	requireEqual(t, original, string(data))
}

func TestContractInitWritesBareManifestWithDetectedTargets(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	requireNoError(t, os.Mkdir(filepath.Join(root, ".pi"), 0o755))

	requireNoError(t, InitProject(InitProjectOptions{
		Root:        root,
		LibraryPath: t.TempDir(),
		Runner:      recordingRunner(nil, nil),
		Stdout:      ioDiscard(),
	}))

	var view struct {
		Name         string   `yaml:"name"`
		Version      string   `yaml:"version"`
		Targets      []string `yaml:"targets"`
		Dependencies any      `yaml:"dependencies"`
	}
	data, err := os.ReadFile(filepath.Join(root, "apm.yml"))
	requireNoError(t, err)
	requireNoError(t, yaml.Unmarshal(data, &view))
	requireEqual(t, filepath.Base(root), view.Name)
	requireEqual(t, "0.1.0", view.Version)
	requireEqual(t, []string{"pi"}, view.Targets)
	// Bare bootstrapper: no dependencies selected by init.
	if view.Dependencies != nil {
		if deps, ok := view.Dependencies.(map[string]any); ok {
			if apm, ok := deps["apm"].([]any); ok && len(apm) != 0 {
				t.Fatalf("dependencies.apm = %v, want empty in bare init", apm)
			}
			if mcp, ok := deps["mcp"].([]any); ok && len(mcp) != 0 {
				t.Fatalf("dependencies.mcp = %v, want empty in bare init", mcp)
			}
		}
	}
}

func TestContractInitUnionsDetectedWithDefaultTargets(t *testing.T) {
	// No t.Parallel: t.Setenv forbids parallel ancestors.
	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "instill")
	requireNoError(t, os.MkdirAll(configDir, 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(configDir, "config.json"), []byte(`{"default_targets": ["claude"]}`+"\n"), 0o600))
	t.Setenv("HOME", home)

	root := t.TempDir()
	requireNoError(t, os.Mkdir(filepath.Join(root, ".pi"), 0o755))

	requireNoError(t, InitProject(InitProjectOptions{
		Root:        root,
		LibraryPath: t.TempDir(),
		Runner:      recordingRunner(nil, nil),
		Stdout:      ioDiscard(),
	}))

	var view struct {
		Targets []string `yaml:"targets"`
	}
	data, err := os.ReadFile(filepath.Join(root, "apm.yml"))
	requireNoError(t, err)
	requireNoError(t, yaml.Unmarshal(data, &view))
	if !slices.Contains(view.Targets, "pi") || !slices.Contains(view.Targets, "claude") || len(view.Targets) != 2 {
		t.Fatalf("targets = %v, want union {pi, claude}", view.Targets)
	}
}

func TestContractInitEmptyResolutionFailsWithoutWriting(t *testing.T) {
	// No t.Parallel: t.Setenv forbids parallel ancestors.
	home := t.TempDir()
	t.Setenv("HOME", home)

	root := t.TempDir()
	err := InitProject(InitProjectOptions{
		Root:        root,
		LibraryPath: t.TempDir(),
		Runner:      recordingRunner(nil, nil),
		Stdout:      ioDiscard(),
	})
	if err == nil {
		t.Fatal("InitProject() error = nil, want failure when no targets resolve")
	}
	if _, statErr := os.Stat(filepath.Join(root, "apm.yml")); !os.IsNotExist(statErr) {
		t.Fatalf("apm.yml exists after failed init; stat err = %v", statErr)
	}
}
