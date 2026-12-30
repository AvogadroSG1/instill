package instill

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddHooksOMPOnlyWritesOMPGeneratedExtension(t *testing.T) {
	project := createAPMProject(t, APMManifest{
		XInstill: &XInstillManifest{Targets: []string{"omp"}},
	})

	var stdout bytes.Buffer
	requireNoError(t, AddHooks(project, &stdout))

	if got, want := stdout.String(), "added instill-sync extension: .omp/extensions/instill-sync.ts\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	data, err := os.ReadFile(filepath.Join(project.Root, ".omp", "extensions", "instill-sync.ts"))
	requireNoError(t, err)
	for _, want := range []string{"session_start", "instill sync", "ctx.ui.notify", "timeout", "spawn"} {
		requireContains(t, string(data), want)
	}
	requireNotContains(t, string(data), "pi --approve")
	if _, err := os.Stat(filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts")); !os.IsNotExist(err) {
		t.Fatalf(".pi extension exists for omp-only manifest; err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(project.Root, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf(".claude/settings.json exists; err = %v", err)
	}
}

func TestAddHooksNoTargetTouchesNothing(t *testing.T) {
	t.Parallel()

	project := createAPMProject(t, APMManifest{})
	settingsPath := filepath.Join(project.Root, ".claude", "settings.json")
	requireNoError(t, os.MkdirAll(filepath.Dir(settingsPath), 0o755))
	requireNoError(t, os.WriteFile(settingsPath, []byte("pre-existing\n"), 0o644))

	err := AddHooks(project, &bytes.Buffer{})
	if err == nil {
		t.Fatal("AddHooks() error = nil, want pi/omp target error")
	}
	if !strings.Contains(err.Error(), "pi") || !strings.Contains(err.Error(), "omp") {
		t.Fatalf("AddHooks() error = %q, want pi and omp named", err)
	}
	got, err := os.ReadFile(settingsPath)
	requireNoError(t, err)
	if string(got) != "pre-existing\n" {
		t.Fatalf(".claude/settings.json = %q, want byte-untouched", string(got))
	}
	for _, path := range []string{".pi", ".omp"} {
		if _, err := os.Stat(filepath.Join(project.Root, path)); !os.IsNotExist(err) {
			t.Fatalf("%s exists after no-target failure; err = %v", path, err)
		}
	}
}

func TestAddHooksPreservesOtherLedgerEntries(t *testing.T) {
	t.Parallel()

	project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
	ledgerPath := ledgerPath(project.Root, "pi")
	requireNoError(t, os.MkdirAll(filepath.Dir(ledgerPath), 0o755))
	other := extensionLedgerEntry{Path: ".pi/extensions/demo.ts", Target: ".agents/skills/demo/extensions/demo.ts"}
	requireNoError(t, os.WriteFile(ledgerPath, marshalLedger([]extensionLedgerEntry{other}), 0o644))

	requireNoError(t, AddHooks(project, &bytes.Buffer{}))

	ledger, err := loadLedger(ledgerPath)
	requireNoError(t, err)
	if len(ledger.Entries) != 2 {
		t.Fatalf("ledger entries = %#v, want demo and generated entries", ledger.Entries)
	}
}
