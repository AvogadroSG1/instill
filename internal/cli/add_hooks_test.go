package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AvogadroSG1/instill/internal/instill"
)

func TestAddHooksCLINoTTYIsSilentSuccess(t *testing.T) {
	root := createAPMProjectRoot(t, instill.APMManifest{Targets: []string{"pi"}})
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("Open(os.DevNull) error = %v", err)
	}
	t.Cleanup(func() {
		if err := stdin.Close(); err != nil {
			t.Fatalf("Close(stdin) error = %v", err)
		}
	})

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdin:  stdin,
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"add-hooks"},
		cwd:    root,
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	if stdout.String() != "" || stderr.String() != "" {
		t.Fatalf("stdout = %q stderr = %q, want silence", stdout.String(), stderr.String())
	}
	for _, path := range []string{".pi", ".omp", filepath.Join(".claude", "settings.json")} {
		if _, err := os.Stat(filepath.Join(root, path)); !os.IsNotExist(err) {
			t.Fatalf("%s exists after no-tty no-op; err = %v", path, err)
		}
	}
}

func TestAddHooksCLINoManifestExitsOneWhenTTY(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdin:  nil,
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"add-hooks"},
		cwd:    t.TempDir(),
		isTTY: func(*os.File) bool {
			return true
		},
	})

	if code != 1 {
		t.Fatalf("execute() = %d, want 1; stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "error: no manifest found — run 'instill init' first") {
		t.Fatalf("stderr = %q, want no manifest message", stderr.String())
	}
}

func TestAddHooksCLIAPMProjectWritesPiExtensionWhenTTY(t *testing.T) {
	root := createAPMProjectRoot(t, instill.APMManifest{Targets: []string{"pi"}})
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"add-hooks"},
		cwd:    root,
		isTTY: func(*os.File) bool {
			return true
		},
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	data, err := os.ReadFile(filepath.Join(root, ".pi", "extensions", "instill-sync.ts"))
	if err != nil {
		t.Fatalf("ReadFile(instill-sync.ts) error = %v", err)
	}
	for _, want := range []string{"session_start", "instill sync", "ctx.ui.notify", "pi --approve", "timeout"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("instill-sync.ts = %q, want %q", string(data), want)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf(".claude/settings.json exists; err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".omp", "extensions", "instill-sync.ts")); !os.IsNotExist(err) {
		t.Fatalf(".omp extension exists for pi-only manifest; err = %v", err)
	}
}

func TestAddHooksCLINoPiOrOMPTargetExitsOneWhenTTY(t *testing.T) {
	root := createAPMProjectRoot(t, instill.APMManifest{})
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"add-hooks"},
		cwd:    root,
		isTTY: func(*os.File) bool {
			return true
		},
	})

	if code != 1 {
		t.Fatalf("execute() = %d, want 1; stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "pi") || !strings.Contains(stderr.String(), "omp") {
		t.Fatalf("stderr = %q, want pi and omp named", stderr.String())
	}
	for _, path := range []string{".pi", ".omp"} {
		if _, err := os.Stat(filepath.Join(root, path)); !os.IsNotExist(err) {
			t.Fatalf("%s exists after no-target failure; err = %v", path, err)
		}
	}
}

func TestAddHooksCLIMalformedManifestExitsOneWhenTTY(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "apm.yml"), []byte("{"), 0o600); err != nil {
		t.Fatalf("WriteFile(apm.yml) error = %v", err)
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"add-hooks"},
		cwd:    root,
		isTTY: func(*os.File) bool {
			return true
		},
	})

	if code != 1 {
		t.Fatalf("execute() = %d, want 1; stderr = %q", code, stderr.String())
	}
}

func TestAddHooksHelpDocumentsTTYAndNonTTYNoOp(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"add-hooks", "--help"},
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	help := stdout.String()
	for _, want := range []string{
		".pi/extensions/instill-sync.ts",
		".omp/extensions/instill-sync.ts",
		".instill-extensions.json",
		".claude/settings.json",
		"TTY",
		"no-op",
	} {
		if !strings.Contains(help, want) {
			t.Fatalf("help = %q, want %q", help, want)
		}
	}
	lower := strings.ToLower(help)
	if !strings.Contains(lower, "not a tty") && !strings.Contains(lower, "non-tty") {
		t.Fatalf("help = %q, want non-TTY condition", help)
	}
	if !strings.Contains(lower, "exits 0 silently") {
		t.Fatalf("help = %q, want silent exit 0", help)
	}
}
