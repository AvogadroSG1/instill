package cli

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/AvogadroSG1/instill/internal/instill"
)

// Contract for instill-ahq.12: pick --overwrite is strictly interactive.
// Non-TTY stdin, positional args, --remove, and --no-sync are rejected
// before the picker runs. Main-authored; the implementer must not edit
// this file.

func ahq12CLIPick(t *testing.T, args []string, tty bool) (int, string, bool) {
	t.Helper()
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{})
	root := createAPMProjectRoot(t, instill.APMManifest{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stderr bytes.Buffer
	called := false
	code := execute(commandConfig{
		stdin:  os.Stdin,
		stderr: &stderr,
		args:   args,
		cwd:    root,
		runner: recordingRunner(nil),
		isTTY:  func(*os.File) bool { return tty },
		pickTUI: func(instill.PickTUIOptions) error {
			called = true
			return nil
		},
	})
	return code, stderr.String(), called
}

func TestContractPickOverwriteRejectsNonTTY(t *testing.T) {
	code, stderr, called := ahq12CLIPick(t, []string{"pick", "--overwrite"}, false)
	if code == 0 || called {
		t.Fatalf("execute() = %d, picker called = %v, want non-TTY rejection", code, called)
	}
	if !strings.Contains(stderr, "terminal") {
		t.Fatalf("stderr = %q, want terminal/TTY error", stderr)
	}
}

func TestContractPickOverwriteRejectsPositionalArgs(t *testing.T) {
	code, stderr, called := ahq12CLIPick(t, []string{"pick", "--overwrite", "docker"}, true)
	if code == 0 || called {
		t.Fatalf("execute() = %d, picker called = %v, want positional rejection", code, called)
	}
	if !strings.Contains(stderr, "--overwrite") {
		t.Fatalf("stderr = %q, want --overwrite error", stderr)
	}
}

func TestContractPickOverwriteRejectsRemove(t *testing.T) {
	code, _, called := ahq12CLIPick(t, []string{"pick", "--overwrite", "--remove"}, true)
	if code == 0 || called {
		t.Fatalf("execute() = %d, picker called = %v, want --remove rejection", code, called)
	}
}

func TestContractPickOverwriteRejectsNoSync(t *testing.T) {
	code, stderr, called := ahq12CLIPick(t, []string{"pick", "--overwrite", "--no-sync"}, true)
	if code == 0 || called {
		t.Fatalf("execute() = %d, picker called = %v, want --no-sync rejection", code, called)
	}
	if !strings.Contains(stderr, "--no-sync") {
		t.Fatalf("stderr = %q, want --no-sync error", stderr)
	}
}

func TestContractPickOverwriteTTYRoutesToPicker(t *testing.T) {
	code, stderr, called := ahq12CLIPick(t, []string{"pick", "--overwrite"}, true)
	if code != 0 || !called {
		t.Fatalf("execute() = %d, picker called = %v, stderr = %q, want TTY route to picker", code, called, stderr)
	}
}
