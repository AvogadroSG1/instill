package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AvogadroSG1/instill/internal/instill"
	"gopkg.in/yaml.v3"
)

// Contract for instill-ahq.4: cwd-only discovery, minimal init, implicit
// first-pick. Main-authored; the implementer must not edit this file.

func contractReadTargets(t *testing.T, manifestPath string) []string {
	t.Helper()
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("ReadFile(%s) error = %v", manifestPath, err)
	}
	var view struct {
		Targets []string `yaml:"targets"`
	}
	if err := yaml.Unmarshal(data, &view); err != nil {
		t.Fatalf("yaml.Unmarshal(%s) error = %v", manifestPath, err)
	}
	return view.Targets
}

func TestContractSyncFromNestedDirDoesNotFindAncestor(t *testing.T) {
	// No t.Parallel: t.Setenv forbids parallel ancestors.
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{})
	root := t.TempDir()
	nested := filepath.Join(root, "pkg", "feature")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	ancestorManifest := "name: ancestor\nversion: 0.1.0\ntargets: [claude]\ndependencies: {apm: [], mcp: []}\n"
	if err := os.WriteFile(filepath.Join(root, "apm.yml"), []byte(ancestorManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout, stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"sync"},
		cwd:    nested,
		runner: recordingRunner(nil),
	})
	if code == 0 {
		t.Fatalf("sync from nested dir = 0, want failure; stderr = %q", stderr.String())
	}
	data, err := os.ReadFile(filepath.Join(root, "apm.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != ancestorManifest {
		t.Fatalf("ancestor apm.yml mutated:\n%s", data)
	}
}

func TestContractInitRejectsRemovedFlags(t *testing.T) {
	// No t.Parallel: t.Setenv forbids parallel ancestors.
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	for _, args := range [][]string{
		{"init", "--force"},
		{"init", "--skills", "docker"},
	} {
		root := t.TempDir()
		var stdout, stderr bytes.Buffer
		code := execute(commandConfig{
			stdout: &stdout,
			stderr: &stderr,
			args:   args,
			cwd:    root,
			runner: recordingRunner(nil),
		})
		if code == 0 {
			t.Fatalf("init %v = 0, want unknown-flag failure; stderr = %q", args, stderr.String())
		}
		if _, err := os.Stat(filepath.Join(root, "apm.yml")); !os.IsNotExist(err) {
			t.Fatalf("init %v wrote apm.yml, want no manifest", args)
		}
	}
}

func TestContractInitNonTTYEmptyResolutionFails(t *testing.T) {
	// No t.Parallel: t.Setenv forbids parallel ancestors.
	home := t.TempDir()
	t.Setenv("HOME", home)
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"init"},
		cwd:    root,
		runner: recordingRunner(nil),
		isTTY:  func(*os.File) bool { return false },
	})
	if code == 0 {
		t.Fatalf("init = 0, want failure with no resolvable targets; stderr = %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "--targets") {
		t.Fatalf("stderr = %q, want actionable guidance mentioning --targets", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(root, "apm.yml")); !os.IsNotExist(err) {
		t.Fatalf("apm.yml exists after failed init; stat err = %v", err)
	}
}

func TestContractFirstPickCreatesManifestImplicitly(t *testing.T) {
	// No t.Parallel: t.Setenv forbids parallel ancestors.
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{
		skills: []catalogFixture{{typ: "skill", name: "docker", path: "docker/SKILL.md"}},
	})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".pi"), 0o755); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	var calls []string
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "docker"},
		cwd:    root,
		runner: recordingRunner(&calls),
	})
	if code != 0 {
		t.Fatalf("first pick = %d, want 0; stderr = %q", code, stderr.String())
	}
	targets := contractReadTargets(t, filepath.Join(root, "apm.yml"))
	if len(targets) != 1 || targets[0] != "pi" {
		t.Fatalf("implicit manifest targets = %v, want [pi]", targets)
	}
}

func TestContractFirstPickAcceptsTargetsFlagOnlyWhenCreating(t *testing.T) {
	// No t.Parallel: t.Setenv forbids parallel ancestors.
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{
		skills: []catalogFixture{{typ: "skill", name: "docker", path: "docker/SKILL.md"}},
	})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	// Creating: --targets accepted.
	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "--targets", "claude", "docker"},
		cwd:    root,
		runner: recordingRunner(nil),
	})
	if code != 0 {
		t.Fatalf("first pick --targets = %d, want 0; stderr = %q", code, stderr.String())
	}
	if targets := contractReadTargets(t, filepath.Join(root, "apm.yml")); len(targets) != 1 || targets[0] != "claude" {
		t.Fatalf("targets = %v, want [claude]", targets)
	}

	// Existing project: --targets rejected with a hint to use instill targets.
	var stdout2, stderr2 bytes.Buffer
	code = execute(commandConfig{
		stdout: &stdout2,
		stderr: &stderr2,
		args:   []string{"pick", "--targets", "pi", "docker"},
		cwd:    root,
		runner: recordingRunner(nil),
	})
	if code == 0 {
		t.Fatalf("pick --targets on existing project = 0, want rejection; stderr = %q", stderr2.String())
	}
	if !strings.Contains(stderr2.String(), "instill targets") {
		t.Fatalf("stderr = %q, want hint to use instill targets", stderr2.String())
	}
}

func TestContractFirstPickRemoveRejectedWithoutManifest(t *testing.T) {
	// No t.Parallel: t.Setenv forbids parallel ancestors.
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "--remove", "docker"},
		cwd:    root,
		runner: recordingRunner(nil),
	})
	if code == 0 {
		t.Fatalf("pick --remove without manifest = 0, want rejection")
	}
	if _, err := os.Stat(filepath.Join(root, "apm.yml")); !os.IsNotExist(err) {
		t.Fatalf("apm.yml created by rejected --remove; stat err = %v", err)
	}
}

func TestContractFirstPickUnresolvedTargetsFailsWithoutFiles(t *testing.T) {
	// No t.Parallel: t.Setenv forbids parallel ancestors.
	home := t.TempDir()
	t.Setenv("HOME", home)
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{
		skills: []catalogFixture{{typ: "skill", name: "docker", path: "docker/SKILL.md"}},
	})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "docker"},
		cwd:    root,
		runner: recordingRunner(nil),
		isTTY:  func(*os.File) bool { return false },
	})
	if code == 0 {
		t.Fatalf("first pick with unresolved targets = 0, want failure; stderr = %q", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(root, "apm.yml")); !os.IsNotExist(err) {
		t.Fatalf("apm.yml exists after failed first pick; stat err = %v", err)
	}
}

func TestContractFirstPickSyncFailureRollsBackNewManifest(t *testing.T) {
	// No t.Parallel: t.Setenv forbids parallel ancestors.
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{
		skills: []catalogFixture{{typ: "skill", name: "docker", path: "docker/SKILL.md"}},
	})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".pi"), 0o755); err != nil {
		t.Fatal(err)
	}
	lockSentinel := "lock: pre-existing\n"
	if err := os.WriteFile(filepath.Join(root, "apm.lock.yaml"), []byte(lockSentinel), 0o644); err != nil {
		t.Fatal(err)
	}
	keepDir := filepath.Join(root, "keep-me")
	if err := os.Mkdir(keepDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runner := func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		if strings.HasPrefix(command, "apm install") {
			return nil, instill.NewExitError(instill.ExitGeneral, "error: apm install failed (contract probe)")
		}
		if command == "apm --version" {
			return []byte("apm 1.0.2\n"), nil
		}
		return []byte("ok\n"), nil
	}

	var stdout, stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "docker"},
		cwd:    root,
		runner: runner,
	})
	if code == 0 {
		t.Fatalf("first pick with failing install = 0, want failure; stderr = %q", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(root, "apm.yml")); !os.IsNotExist(err) {
		t.Fatalf("apm.yml left behind after rollback; stat err = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, "apm.lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != lockSentinel {
		t.Fatalf("pre-existing apm.lock.yaml mutated during rollback: %q", data)
	}
	if _, err := os.Stat(keepDir); err != nil {
		t.Fatalf("pre-existing empty dir removed during rollback: %v", err)
	}
}

func TestContractInteractiveFirstPickUsesCwdProject(t *testing.T) {
	// No t.Parallel: t.Setenv forbids parallel ancestors.
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	ancestor := t.TempDir()
	cwd := filepath.Join(ancestor, "sub")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ancestor, "apm.yml"), []byte("name: ancestor\ndependencies: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var captured instill.PickTUIOptions
	var stdout, stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick"},
		cwd:    cwd,
		runner: recordingRunner(nil),
		pickTUI: func(opts instill.PickTUIOptions) error {
			captured = opts
			return nil
		},
	})
	if code != 0 {
		t.Fatalf("interactive first pick = %d, want 0, stderr = %q", code, stderr.String())
	}
	if captured.Project.Root != cwd {
		t.Fatalf("TUI project root = %q, want cwd %q", captured.Project.Root, cwd)
	}
	if captured.Project.ManifestPath != filepath.Join(cwd, "apm.yml") {
		t.Fatalf("TUI manifest = %q, want %q", captured.Project.ManifestPath, filepath.Join(cwd, "apm.yml"))
	}
	if _, err := os.Stat(filepath.Join(cwd, "apm.yml")); !os.IsNotExist(err) {
		t.Fatalf("apm.yml created before Apply confirmation; stat err = %v", err)
	}
}
