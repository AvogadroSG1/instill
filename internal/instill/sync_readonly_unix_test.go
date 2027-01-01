//go:build !windows

package instill

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestKXN3_SyncReadsManifestOnceWithoutDuplicateRead(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	root := t.TempDir()
	requireNoError(t, os.MkdirAll(filepath.Join(root, ".pi"), 0o755))
	fifo := filepath.Join(root, "apm.yml")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}

	go func() {
		f, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		// Once the first reader opens the FIFO inode, replace the path on disk with a
		// conflicting legacy payload so any duplicate read of ManifestPath fails.
		_ = os.Remove(fifo)
		_ = os.WriteFile(fifo, []byte("name: proj\nversion: 0.1.0\ntargets: [agent-skills]\nx-instill:\n  targets: [pi]\n"), 0o644)
		_, _ = f.WriteString("name: proj\nversion: 0.1.0\ntargets: [pi]\ndependencies:\n  apm: []\n  mcp: []\n")
		_ = f.Close()
	}()
	t.Cleanup(func() {
		if r, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = r.Close()
		}
	})
	project := Project{Root: root, ManifestPath: fifo}
	requireNoError(t, SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      ioDiscard(),
	}))
}
