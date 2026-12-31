package instill

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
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
		Targets:     []string{"codex"},
		TargetsSet:  true,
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

func TestInitProjectWritesBareManifestWithoutAPMInstall(t *testing.T) {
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
		Targets:     []string{"docker"},
		TargetsSet:  true,
		Runner:      runner,
		Stdout:      &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("InitProject() error = %v", err)
	}

	manifest, err := ReadAPMManifest(filepath.Join(root, "apm.yml"))
	if err != nil {
		t.Fatalf("ReadAPMManifest() error = %v", err)
	}
	if len(manifest.Dependencies.APM) != 0 {
		t.Fatalf("manifest dependencies.apm = %#v, want empty", manifest.Dependencies.APM)
	}
	assertCommands(t, calls, []string{"apm --version"})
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

func TestInitRejectsExistingManifest(t *testing.T) {
	root := t.TempDir()
	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"}},
	})
	manifestPath := ProjectAPMPath(root)
	original := "# user comment\nname: 'old'\nversion: \"9.9.9\"\n"
	requireNoError(t, os.WriteFile(manifestPath, []byte(original), 0o640))

	err := InitProject(InitProjectOptions{
		Root: root, LibraryPath: library, Targets: []string{"codex"}, TargetsSet: true,
		Runner: recordingRunner(nil, nil), Stdout: &bytes.Buffer{},
	})
	if err == nil {
		t.Fatal("InitProject() error = nil, want existing-manifest error")
	}
	requireEqual(t, original, readFile(t, manifestPath))
}

func TestInitSelectTargetsCancellationLeavesManifestUnchanged(t *testing.T) {
	root := t.TempDir()
	library := createCatalogLibrary(t, catalogLibrarySeed{})
	path := ProjectAPMPath(root)
	original := "name: existing\nversion: 1.0.0\nx-user: keep\n"
	requireNoError(t, os.WriteFile(path, []byte(original), 0o644))

	err := InitProject(InitProjectOptions{
		Root: root, LibraryPath: library, Runner: recordingRunner(nil, nil),
		SelectTargets: func(detected []string) ([]string, error) {
			return nil, NewExitError(ExitGeneral, "initialization cancelled")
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

func TestResolveProjectTargetsRejectsExplicitEmpty(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		explicit []string
		set      bool
	}{
		{name: "empty slice set", explicit: []string{}, set: true},
		{name: "nil set", explicit: nil, set: true},
		{name: "empty strings only", explicit: []string{"", ""}, set: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ResolveProjectTargets(t.TempDir(), tc.explicit, tc.set)
			if err == nil {
				t.Fatal("ResolveProjectTargets() error = nil, want no-targets guidance")
			}
			if !strings.Contains(ErrorMessage(err), "pass --targets or set default_targets") {
				t.Fatalf("error = %q, want --targets/default_targets guidance", ErrorMessage(err))
			}
		})
	}
}
