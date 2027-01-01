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

func TestGeneratedExtensionContentUsesNonBlockingNodeChildProcess(t *testing.T) {
	t.Parallel()

	for _, harness := range []string{"pi", "omp"} {
		content := string(generatedExtensionContent(harness))
		for _, want := range []string{
			`import { spawn } from "node:child_process";`,
			`pi.on("session_start", (_event, ctx) => {`,
			`const SYNC_IN_FLIGHT_KEY = Symbol.for("instill.sync.inFlight");`,
			`if (globalThis[SYNC_IN_FLIGHT_KEY]) return;`,
			`globalThis[SYNC_IN_FLIGHT_KEY] = true;`,
			`globalThis[SYNC_IN_FLIGHT_KEY] = false;`,
			`function notify(ctx, message) {
  try {
    if (ctx && ctx.ui && typeof ctx.ui.notify === "function") {`,
			`spawn("instill", ["sync"], { stdio: "ignore", detached: typeof process !== "undefined" && process.platform !== "win32" })`,
			`if (typeof child.unref === "function") child.unref();`,
			`const SYNC_TIMEOUT_MS = 120000;`,
			`child.kill("SIGKILL")`,
			`process.once("exit", onExit)`,
			`process.removeListener("exit", onExit)`,
			`typeof process !== "undefined" && typeof process.once === "function"`,
			`detached: typeof process !== "undefined" && process.platform !== "win32"`,
			`process.kill(-child.pid, "SIGKILL")`,
			`process.once("SIGTERM", onTerm)`,
			`process.once("SIGINT", onInt)`,
			`process.prependOnceListener("SIGTERM", onTerm)`,
			`process.prependOnceListener("SIGINT", onInt)`,
			`typeof process.prependOnceListener === "function"`,
			`child.on("close", (code, signal) => {
      if (settled) return;
      killChild();
      settled = true;`,
			`let signalHandled = false;`,
			`signalHandled = true;`,
			`const keepFirst = (sig, fn) => {`,
			`if (settled || signalHandled || typeof process === "undefined") return;`,
			`const list = process.listeners(sig);`,
			`if (list.length <= 1 || list[0] === fn) return;`,
			`process.removeListener(sig, fn);`,
			`process.prependOnceListener(sig, fn);`,
			`queueMicrotask(() => keepFirst("SIGTERM", onTerm));`,
			`queueMicrotask(() => keepFirst("SIGINT", onInt));`,
			`queueMicrotask(() => keepFirst("exit", onExit));`,
			`process.prependOnceListener("exit", onExit)`,
			`const wrappedExit = origExit ? function (...args) {`,
			`process.exit = wrappedExit;`,
			`if (process.exit === wrappedExit) {`,
			`process.exit = origExit;`,
			`process.on("newListener", onNewListener)`,
			`process.removeListener("newListener", onNewListener)`,
			`typeof process !== "undefined" && typeof process.listenerCount === "function" && process.listenerCount("SIGTERM") === 0`,
			`typeof process !== "undefined" && typeof process.listenerCount === "function" && process.listenerCount("SIGINT") === 0`,
			`process.removeListener("SIGTERM", onTerm)`,
			`process.removeListener("SIGINT", onInt)`,
			`process.listenerCount("SIGTERM") === 0`,
			`process.listenerCount("SIGINT") === 0`,
			`child.on("error",`,
			`child.on("close", (code, signal) =>`,
			`ctx && ctx.ui && typeof ctx.ui.notify === "function"`,
			`ctx.ui.notify(message, "warning")`,
			`instill sync failed (exit " + code + "): instill may be offline, not installed, or missing from PATH. Continuing without sync.`,
			`instill sync skipped: instill may be offline, not installed, or missing from PATH. Continuing without sync.`,
		} {
			requireContains(t, content, want)
		}
		requireNotContains(t, content, "Bun.spawn")
		requireNotContains(t, content, `pi.on("session_start", async`)
		requireNotContains(t, content, "await proc.exited")
		if harness == "pi" {
			requireContains(t, content, "pi --approve")
			requireContains(t, content, "/trust")
		} else {
			requireNotContains(t, content, "pi --approve")
			requireNotContains(t, content, "/trust")
		}
	}
}

func TestGeneratedExtensionContentDeterministic(t *testing.T) {
	t.Parallel()

	for _, harness := range []string{"pi", "omp"} {
		if !bytes.Equal(generatedExtensionContent(harness), generatedExtensionContent(harness)) {
			t.Fatalf("generatedExtensionContent(%q) is not deterministic", harness)
		}
	}
}
