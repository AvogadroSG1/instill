package instill

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestDetectHarnessTargetsPiDirectory(t *testing.T) {
	root := t.TempDir()
	requireNoError(t, os.Mkdir(filepath.Join(root, ".pi"), 0700))
	requireEqual(t, []string{"pi"}, DetectHarnessTargets(root))
	requireNoError(t, os.Mkdir(filepath.Join(root, ".claude"), 0700))
	requireEqual(t, []string{"claude", "pi"}, DetectHarnessTargets(root))
	requireNoError(t, os.Mkdir(filepath.Join(root, ".omp"), 0700))
	requireEqual(t, []string{"claude", "omp", "pi"}, DetectHarnessTargets(root))
}

func TestTargetsAcceptExplicitPi(t *testing.T) {
	for _, callback := range []bool{false, true} {
		root := t.TempDir()
		library := t.TempDir()
		opts := InitProjectOptions{Root: root, LibraryPath: library, Targets: []string{"pi"}, TargetsSet: true, Runner: func(string, ...string) ([]byte, error) { return []byte("1.0.2"), nil }}
		if callback {
			opts.Targets = nil
			opts.TargetsSet = false
			opts.SelectTargets = func([]string) ([]string, error) { return []string{"pi"}, nil }
		}
		requireNoError(t, InitProject(opts))
		manifest, err := ReadAPMManifest(ProjectAPMPath(root))
		requireNoError(t, err)
		requireEqual(t, []string{"pi"}, manifest.Targets)
		if manifest.XInstill != nil {
			t.Fatal("pi init wrote x-instill")
		}
	}
	root := t.TempDir()
	requireNoError(t, InitProject(InitProjectOptions{Root: root, LibraryPath: t.TempDir(), Targets: []string{"pi"}, TargetsSet: true, Runner: func(string, ...string) ([]byte, error) { return []byte("1.0.2"), nil }}))
	requireNoError(t, SetProjectTargets(SetTargetsOptions{Project: Project{Root: root, ManifestPath: ProjectAPMPath(root)}, Targets: []string{"pi"}}))
	targets, err := GetProjectTargets(Project{Root: root, ManifestPath: ProjectAPMPath(root)})
	requireNoError(t, err)
	requireEqual(t, []string{"pi"}, targets)
}

func TestTargetsPiIsNative(t *testing.T) {
	for _, operation := range []string{"install", "compile", "sync", "pick", "selection"} {
		t.Run(operation, func(t *testing.T) {
			root := t.TempDir()
			library := t.TempDir()
			requireNoError(t, os.Mkdir(filepath.Join(root, ".pi"), 0700))
			manifest := []byte("name: project\nversion: 0.1.0\ntargets: [pi]\nx-user: {keep: yes}\ndependencies: {apm: [], mcp: []}\n")
			requireNoError(t, os.WriteFile(ProjectAPMPath(root), manifest, 0640))
			project := Project{Root: root, ManifestPath: ProjectAPMPath(root), SymlinkDir: filepath.Join(root, ".claude", "skills"), AgentsSymlinkDir: filepath.Join(root, ".agents", "skills")}
			targets, err := GetProjectTargets(project)
			requireNoError(t, err)
			requireEqual(t, []string{"pi"}, targets)
			if !bytes.Equal(manifest, []byte(readFile(t, project.ManifestPath))) {
				t.Fatal("GetProjectTargets wrote manifest")
			}
			runner := func(name string, args ...string) ([]byte, error) {
				if len(args) > 0 && args[0] == "--version" {
					return []byte("1.0.2"), nil
				}
				return nil, nil
			}
			switch operation {
			case "install":
				err = RunAPMInstall(runner, root)
			case "compile":
				err = RunAPMCompile(runner, root)
			case "sync":
				err = SyncProject(SyncOptions{Project: project, LibraryPath: library, Runner: runner, Stdout: &bytes.Buffer{}})
			case "pick":
				writeTypedLibraryMarker(t, filepath.Join(library, "instructions", "probe", "INSTRUCTION.md"), "content")
				requireNoError(t, ScanLibraryType(library, LibraryTypeInstruction, nil))
				err = Pick(PickOptions{Project: project, LibraryPath: library, Type: LibraryTypeInstruction, Add: []string{"probe"}, Runner: runner})
			case "selection":
				err = ApplySkillSelection(SkillSelectionOptions{Project: project, LibraryPath: library, Runner: runner})
			}
			requireNoError(t, err)
			if !bytes.Contains([]byte(readFile(t, project.ManifestPath)), []byte("keep: yes")) {
				t.Fatal("operation dropped unrelated YAML")
			}
			current, err := ReadAPMManifest(project.ManifestPath)
			requireNoError(t, err)
			requireEqual(t, []string{"pi"}, current.Targets)
			if current.XInstill != nil {
				t.Fatal("operation wrote x-instill for pi")
			}
		})
	}
}
