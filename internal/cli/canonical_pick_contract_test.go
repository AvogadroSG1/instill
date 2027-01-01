package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AvogadroSG1/instill/internal/instill"
)

func createContractLibrary(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := instill.WriteCatalog(root, instill.LibraryTypeSkill, []instill.CatalogEntry{{
		Type: instill.LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md",
	}}); err != nil {
		t.Fatalf("WriteCatalog(skill) error = %v", err)
	}
	if err := instill.WriteCatalog(root, instill.LibraryTypePlugin, []instill.CatalogEntry{{
		Type: instill.LibraryTypePlugin, Name: "local-scoped", Path: "local-scoped/.claude-plugin/plugin.json",
	}}); err != nil {
		t.Fatalf("WriteCatalog(plugin) error = %v", err)
	}
	if err := instill.WriteCatalog(root, instill.LibraryTypeMCP, []instill.CatalogEntry{{
		Type: instill.LibraryTypeMCP, Name: "local-db", Transport: "stdio", Command: "sqlite-mcp",
	}}); err != nil {
		t.Fatalf("WriteCatalog(mcp) error = %v", err)
	}
	if err := instill.WriteCatalog(root, instill.LibraryTypeInstruction, []instill.CatalogEntry{{
		Type: instill.LibraryTypeInstruction, Name: "python-rules", Path: "python-rules/INSTRUCTION.md", ApplyTo: "**/*.py",
	}}); err != nil {
		t.Fatalf("WriteCatalog(instruction) error = %v", err)
	}
	files := map[string]string{
		filepath.Join(root, "skills", "docker", "SKILL.md"):                             "# skill docker\n",
		filepath.Join(root, "plugins", "local-scoped", ".claude-plugin", "plugin.json"): `{"name":"local-scoped"}` + "\n",
		filepath.Join(root, "instructions", "python-rules", "INSTRUCTION.md"):           "# instruction python-rules\n",
	}
	for path, content := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("MkdirAll(%s) error = %v", path, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile(%s) error = %v", path, err)
		}
	}
	return root
}

func contractManifest(t *testing.T, root string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "apm.yml"))
	if err != nil {
		t.Fatalf("ReadFile(apm.yml) error = %v", err)
	}
	return string(data)
}

func TestContractMixedTypePickAppliesAllTypesInOneSyncPass(t *testing.T) {
	library := createContractLibrary(t)
	root := createAPMProjectRoot(t, instill.APMManifest{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	calls := []string{}
	var stdout, stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "skill:docker", "plugin:local-scoped", "mcp:local-db", "instruction:python-rules"},
		cwd:    root,
		runner: recordingRunner(&calls),
	})
	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	manifest := contractManifest(t, root)
	if !strings.Contains(manifest, filepath.Join(library, "skills", "docker")) {
		t.Fatalf("manifest = %q, want skill:docker dependency", manifest)
	}
	if !strings.Contains(manifest, filepath.Join(library, "plugins", "local-scoped")) {
		t.Fatalf("manifest = %q, want plugin:local-scoped dependency", manifest)
	}
	if !strings.Contains(manifest, "local-db") {
		t.Fatalf("manifest = %q, want mcp:local-db dependency", manifest)
	}
	if _, err := os.Stat(filepath.Join(root, ".apm", "instructions", "python-rules.instructions.md")); err != nil {
		t.Fatalf("instruction file missing: %v", err)
	}
	installs := 0
	for _, call := range calls {
		if strings.HasPrefix(call, "apm install") {
			installs++
		}
	}
	if installs != 1 {
		t.Fatalf("apm install calls = %d, want exactly 1 single sync pass; calls = %#v", installs, calls)
	}
}

func TestContractMixedTypeRemoveKeepsUntouchedEntries(t *testing.T) {
	library := createContractLibrary(t)
	root := createAPMProjectRoot(t, instill.APMManifest{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout, stderr bytes.Buffer
	if code := execute(commandConfig{
		stdout: &stdout, stderr: &stderr,
		args: []string{"pick", "skill:docker", "mcp:local-db", "instruction:python-rules"},
		cwd:  root, runner: recordingRunner(nil),
	}); code != 0 {
		t.Fatalf("seed pick execute() = %d, want 0; stderr = %q", code, stderr.String())
	}

	calls := []string{}
	stdout.Reset()
	stderr.Reset()
	code := execute(commandConfig{
		stdout: &stdout, stderr: &stderr,
		args: []string{"pick", "--remove", "mcp:local-db"},
		cwd:  root, runner: recordingRunner(&calls),
	})
	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	manifest := contractManifest(t, root)
	if strings.Contains(manifest, "local-db") {
		t.Fatalf("manifest = %q, want mcp:local-db removed", manifest)
	}
	if !strings.Contains(manifest, filepath.Join(library, "skills", "docker")) {
		t.Fatalf("manifest = %q, want untouched skill:docker kept", manifest)
	}
	if _, err := os.Stat(filepath.Join(root, ".apm", "instructions", "python-rules.instructions.md")); err != nil {
		t.Fatalf("untouched instruction file missing: %v", err)
	}
	var installs, prunes, compiles int
	for _, call := range calls {
		switch {
		case strings.HasPrefix(call, "apm install"):
			installs++
		case strings.HasPrefix(call, "apm prune"):
			prunes++
		case strings.HasPrefix(call, "apm compile"):
			compiles++
		}
	}
	if installs != 1 || prunes != 1 || compiles != 1 {
		t.Fatalf("sync pipeline = install:%d prune:%d compile:%d, want exactly one each; calls = %#v", installs, prunes, compiles, calls)
	}
}

func TestContractCanonicalPrefixConflictsWithExplicitType(t *testing.T) {
	library := createContractLibrary(t)
	root := createAPMProjectRoot(t, instill.APMManifest{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout, stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout, stderr: &stderr,
		args: []string{"pick", "--type", "plugin", "skill:docker"},
		cwd:  root, runner: recordingRunner(nil),
	})
	if code == 0 {
		t.Fatal("execute() = 0, want non-zero for --type/plugin conflicting with skill: prefix")
	}
	if !strings.Contains(strings.ToLower(stderr.String()), "conflict") && !strings.Contains(strings.ToLower(stderr.String()), "--type") {
		t.Fatalf("stderr = %q, want conflict or --type guidance", stderr.String())
	}
	if manifest := contractManifest(t, root); strings.Contains(manifest, "docker") {
		t.Fatalf("manifest = %q, want no change after rejected pick", manifest)
	}
}

func TestContractDepTargetsRejectedWithNonPluginEntry(t *testing.T) {
	library := createContractLibrary(t)
	root := createAPMProjectRoot(t, instill.APMManifest{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout, stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout, stderr: &stderr,
		args: []string{"pick", "--dep-targets", "claude", "skill:docker"},
		cwd:  root, runner: recordingRunner(nil),
	})
	if code == 0 {
		t.Fatal("execute() = 0, want non-zero for --dep-targets with non-plugin entry")
	}
	if manifest := contractManifest(t, root); strings.Contains(manifest, "docker") {
		t.Fatalf("manifest = %q, want no change after rejected pick", manifest)
	}
}

func TestContractNoSyncWritesOnlyManifestAndInstructions(t *testing.T) {
	library := createContractLibrary(t)
	root := createAPMProjectRoot(t, instill.APMManifest{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	calls := []string{}
	var stdout, stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout, stderr: &stderr,
		args: []string{"pick", "--no-sync", "skill:docker", "instruction:python-rules"},
		cwd:  root, runner: recordingRunner(&calls),
	})
	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	if len(calls) != 0 {
		t.Fatalf("runner calls = %#v, want none under --no-sync", calls)
	}
	if manifest := contractManifest(t, root); !strings.Contains(manifest, filepath.Join(library, "skills", "docker")) {
		t.Fatalf("manifest = %q, want skill:docker dependency", manifest)
	}
	if _, err := os.Stat(filepath.Join(root, ".apm", "instructions", "python-rules.instructions.md")); err != nil {
		t.Fatalf("instruction file missing under --no-sync: %v", err)
	}
}

func TestContractPickPreservesUnmanagedManifestNodes(t *testing.T) {
	library := createContractLibrary(t)
	root := t.TempDir()
	raw := "# project manifest\nname: demo\nversion: \"0.1.0\"\nx-custom: keep-me\ndependencies:\n  apm:\n    - repo: manual/dep\n      version: \"1.2.3\"\n"
	if err := os.WriteFile(filepath.Join(root, "apm.yml"), []byte(raw), 0o644); err != nil {
		t.Fatalf("WriteFile(apm.yml) error = %v", err)
	}
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout, stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout, stderr: &stderr,
		args: []string{"pick", "skill:docker"},
		cwd:  root, runner: recordingRunner(nil),
	})
	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	manifest := contractManifest(t, root)
	for _, want := range []string{"# project manifest", "x-custom: keep-me", "manual/dep", filepath.Join(library, "skills", "docker")} {
		if !strings.Contains(manifest, want) {
			t.Fatalf("manifest = %q, want unmanaged node %q preserved", manifest, want)
		}
	}
}

func TestContractSyncFailureRestoresManifestAndInstructionSnapshots(t *testing.T) {
	library := createContractLibrary(t)
	root := createAPMProjectRoot(t, instill.APMManifest{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout, stderr bytes.Buffer
	if code := execute(commandConfig{
		stdout: &stdout, stderr: &stderr,
		args: []string{"pick", "instruction:python-rules"},
		cwd:  root, runner: recordingRunner(nil),
	}); code != 0 {
		t.Fatalf("seed pick execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	instructionPath := filepath.Join(root, ".apm", "instructions", "python-rules.instructions.md")
	if err := os.WriteFile(instructionPath, []byte("sentinel: pre-existing instruction\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(instruction) error = %v", err)
	}
	before := contractManifest(t, root)

	failing := func(name string, args ...string) ([]byte, error) {
		command := strings.TrimSpace(name + " " + strings.Join(args, " "))
		if command == "apm --version" {
			return []byte("apm 1.0.2\n"), nil
		}
		if strings.HasPrefix(command, "apm install") {
			return nil, errors.New("install failed")
		}
		return []byte("ok\n"), nil
	}
	stdout.Reset()
	stderr.Reset()
	code := execute(commandConfig{
		stdout: &stdout, stderr: &stderr,
		args: []string{"pick", "skill:docker", "instruction:python-rules"},
		cwd:  root, runner: failing,
	})
	if code == 0 {
		t.Fatal("execute() = 0, want non-zero when apm install fails")
	}
	if got := contractManifest(t, root); got != before {
		t.Fatalf("manifest after failed sync = %q, want byte-identical restore of %q", got, before)
	}
	data, err := os.ReadFile(instructionPath)
	if err != nil {
		t.Fatalf("ReadFile(instruction) error = %v", err)
	}
	if string(data) != "sentinel: pre-existing instruction\n" {
		t.Fatalf("instruction after failed sync = %q, want pre-existing sentinel restored", string(data))
	}
}

func TestContractMixedTypePickRefreshesOnlyNamedEntries(t *testing.T) {
	library := createContractLibrary(t)
	root := t.TempDir()
	raw := "name: demo\nversion: \"0.1.0\"\ndependencies:\n  apm:\n    - repo: manual/stale\n      version: \"9.9.9\"\n"
	if err := os.WriteFile(filepath.Join(root, "apm.yml"), []byte(raw), 0o644); err != nil {
		t.Fatalf("WriteFile(apm.yml) error = %v", err)
	}
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout, stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout, stderr: &stderr,
		args: []string{"pick", "skill:docker"},
		cwd:  root, runner: recordingRunner(nil),
	})
	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	manifest := contractManifest(t, root)
	if !strings.Contains(manifest, "manual/stale") || !strings.Contains(manifest, "9.9.9") {
		t.Fatalf("manifest = %q, want untouched manual/stale pin preserved", manifest)
	}
	if !strings.Contains(manifest, filepath.Join(library, "skills", "docker")) {
		t.Fatalf("manifest = %q, want skill:docker dependency", manifest)
	}
}
