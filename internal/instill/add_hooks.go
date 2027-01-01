package instill

import (
	"context"
	"io"
	"os"
	"path/filepath"
)

// generatedExtensionRelPath returns the project-relative destination of the
// managed instill-sync extension for a harness ("pi" or "omp").
func generatedExtensionRelPath(harness string) string {
	return "." + harness + "/extensions/instill-sync.ts"
}

// generatedExtensionHarness reports whether path is a generated
// instill-sync extension and, if so, its harness.
func generatedExtensionHarness(path string) (string, bool) {
	for _, harness := range []string{"pi", "omp"} {
		if path == generatedExtensionRelPath(harness) {
			return harness, true
		}
	}
	return "", false
}

// isGeneratedLedgerEntry reports whether entry is a generated add-hooks
// instill-sync entry (Target == "") rather than a bundle-provided symlink
// at the same path (Target != "").
func isGeneratedLedgerEntry(entry extensionLedgerEntry) (string, bool) {
	if entry.Target != "" {
		return "", false
	}
	return generatedExtensionHarness(entry.Path)
}

// generatedExtensionContent returns the deterministic bytes of the managed
// instill-sync extension for a harness. The content is a pure function of
// the harness so repeated AddHooks runs, reconcile, and frozen verification
// all agree byte-for-byte.
func generatedExtensionContent(harness string) []byte {
	if harness == "omp" {
		return []byte(ompInstillSyncExtension)
	}
	return []byte(piInstillSyncExtension)
}

// AddHooksOptions configures AddHooksWithOptions.
type AddHooksOptions struct {
	Project Project
	Stdin   *os.File
	Stdout  io.Writer
	Stderr  io.Writer
	IsTTY   func(*os.File) bool
}

// AddHooks generates the managed instill-sync session_start extension for
// every pi/omp target in the project manifest and tracks each generated
// file in its harness extension ledger. It never touches
// .claude/settings.json.
func AddHooks(project Project, stdout io.Writer) error {
	return AddHooksWithOptions(AddHooksOptions{Project: project, Stdout: stdout})
}

func AddHooksWithOptions(opts AddHooksOptions) error {
	return withRootLocks(context.Background(), []string{opts.Project.Root}, func(ctx context.Context, held *heldLocks) error {
		return addHooksLocked(ctx, held, opts)
	})
}

func addHooksLocked(ctx context.Context, held *heldLocks, opts AddHooksOptions) error {
	project := opts.Project
	if err := held.requireContext(ctx, project.Root); err != nil {
		return err
	}
	emitMutationTestEvent("dependent-read:hooks")
	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	manifest, err := ReadAPMManifest(project.ManifestPath)
	if err != nil {
		return err
	}
	var harnesses []string
	if piTargetActive(manifest) {
		harnesses = append(harnesses, "pi")
	}
	if ompActive(manifest) {
		harnesses = append(harnesses, "omp")
	}
	if len(harnesses) == 0 {
		return NewExitError(ExitGeneral, "error: add-hooks requires a pi or omp target: set targets to include pi or x-instill.targets to include omp")
	}
	for _, harness := range harnesses {
		if err := validateHarnessContainment(project.Root, harness); err != nil {
			return err
		}
	}
	// Collision scan before any writes: existing generated files that
	// are not recorded in their harness ledger are unowned.
	var collisions []string
	for _, harness := range harnesses {
		ledger, err := loadLedgerValidated(project.Root, harness)
		if err != nil {
			return err
		}
		owned := false
		for _, entry := range ledger.Entries {
			if entry.Path == generatedExtensionRelPath(harness) && entry.Target == "" {
				owned = true
			}
		}
		relPath := generatedExtensionRelPath(harness)
		if owned {
			continue
		}
		if _, err := os.Lstat(filepath.Join(project.Root, filepath.FromSlash(relPath))); err == nil {
			collisions = append(collisions, relPath)
		} else if !os.IsNotExist(err) {
			return filesystemError("error: cannot inspect "+relPath, err)
		}
	}
	reconcileOpts := extensionReconcileOptions{Root: project.Root, Manifest: manifest, Stdout: stdout, Stderr: opts.Stderr, Stdin: opts.Stdin, IsTTY: opts.IsTTY}
	if err := confirmCollisions(reconcileOpts, collisions); err != nil {
		return err
	}
	// Prune generated hooks for harnesses that are no longer active.
	for _, harness := range []string{"pi", "omp"} {
		if harnessActive(manifest, harness) {
			continue
		}
		if err := validateHarnessContainment(project.Root, harness); err != nil {
			return err
		}
		ledger, err := loadLedgerValidated(project.Root, harness)
		if err != nil {
			return err
		}
		var remaining []extensionLedgerEntry
		found := false
		for _, entry := range ledger.Entries {
			if _, ok := isGeneratedLedgerEntry(entry); ok {
				found = true
				continue
			}
			remaining = append(remaining, entry)
		}
		if !found {
			continue
		}
		relPath := generatedExtensionRelPath(harness)
		dest := filepath.Join(project.Root, filepath.FromSlash(relPath))
		var removed []string
		if info, err := os.Lstat(dest); err == nil && info.Mode().IsRegular() {
			if err := os.Remove(dest); err != nil { //nolint:gosec // Previously generated destination.
				return filesystemError("error: cannot prune stale "+relPath, err)
			}
		}
		// The generated ledger entry is being pruned regardless of
		// whether the leaf still exists, so its ancestors may be empty.
		removed = append(removed, relPath)
		path := ledgerPath(project.Root, harness)
		if len(remaining) == 0 {
			if err := os.Remove(path); err == nil { //nolint:gosec // Ledger inside the project.
				removed = append(removed, "."+harness+"/.instill-extensions.json")
			} else if !os.IsNotExist(err) {
				return filesystemError("error: cannot delete empty ledger "+path, err)
			}
		} else if err := writeIfChanged(path, marshalLedger(remaining)); err != nil {
			return err
		}
		pruneRemovedAncestors(project.Root, harness, removed)
	}
	for _, harness := range harnesses {
		relPath := generatedExtensionRelPath(harness)
		dest := filepath.Join(project.Root, filepath.FromSlash(relPath))
		if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
			return filesystemError("error: cannot create directory for "+relPath, err)
		}
		if err := writeFileAtomic(dest, generatedExtensionContent(harness), 0o644); err != nil {
			return filesystemError("error: cannot write "+relPath, err)
		}
		if err := upsertGeneratedLedgerEntry(project.Root, harness, relPath); err != nil {
			return err
		}
		if err := writeLine(stdout, "added instill-sync extension: "+relPath); err != nil {
			return err
		}
	}
	return nil
}

// upsertGeneratedLedgerEntry records a generated extension in the harness
// ledger, preserving every other existing entry. The write is a no-op when
// the ledger already matches, keeping repeated runs byte-identical.
func upsertGeneratedLedgerEntry(root, harness, relPath string) error {
	path := ledgerPath(root, harness)
	ledger, err := loadLedgerValidated(root, harness)
	if err != nil {
		return err
	}
	entries := make([]extensionLedgerEntry, 0, len(ledger.Entries)+1)
	for _, entry := range ledger.Entries {
		if entry.Path != relPath {
			entries = append(entries, entry)
		}
	}
	entries = append(entries, extensionLedgerEntry{Path: relPath, Target: ""})
	return writeIfChanged(path, marshalLedger(entries))
}

const piInstillSyncExtension = `// Managed by instill add-hooks. Do not edit by hand.
// Regenerate with: instill add-hooks
//
// Pi only loads project extensions after the project is trusted.
// Approve this project once with "pi --approve" (or "/trust" in the TUI);
// after that, every session_start runs "instill sync".
//
// Fail-soft: sync failures are reported with ctx.ui.notify and never
// block the session. A missing instill binary, no network (offline),
// or a PATH problem all surface the same way. The sync is bounded by
// a timeout so a hung child cannot stall the harness.

import { spawn } from "node:child_process";

const SYNC_TIMEOUT_MS = 120000;

const SYNC_IN_FLIGHT_KEY = Symbol.for("instill.sync.inFlight");

export default function (pi) {
  pi.on("session_start", (_event, ctx) => {
    if (globalThis[SYNC_IN_FLIGHT_KEY]) return;
    globalThis[SYNC_IN_FLIGHT_KEY] = true;
    let child;
    try {
      child = spawn("instill", ["sync"], { stdio: "ignore", detached: typeof process !== "undefined" && process.platform !== "win32" });
    } catch {
      globalThis[SYNC_IN_FLIGHT_KEY] = false;
      notify(ctx, "instill sync skipped: instill may be offline, not installed, or missing from PATH. Continuing without sync.");
      return;
    }
    if (typeof child.unref === "function") child.unref();
    let settled = false;
    let timedOut = false;
    let signalHandled = false;
    const killChild = () => {
      if (settled) return;
      if (typeof process !== "undefined" && process.platform !== "win32" && typeof child.pid === "number") {
        try {
          process.kill(-child.pid, "SIGKILL");
          return;
        } catch {}
      }
      try {
        child.kill("SIGKILL");
      } catch {}
    };
    const timer = setTimeout(() => {
      if (settled) return;
      timedOut = true;
      killChild();
    }, SYNC_TIMEOUT_MS);
    if (typeof timer.unref === "function") {
      timer.unref();
    }
    const onExit = () => {
      signalHandled = true;
      killChild();
    };
    const onTerm = () => {
      signalHandled = true;
      killChild();
      if (typeof process !== "undefined" && typeof process.listenerCount === "function" && process.listenerCount("SIGTERM") === 0) {
        try {
          process.kill(process.pid, "SIGTERM");
        } catch {}
      }
    };
    const onInt = () => {
      signalHandled = true;
      killChild();
      if (typeof process !== "undefined" && typeof process.listenerCount === "function" && process.listenerCount("SIGINT") === 0) {
        try {
          process.kill(process.pid, "SIGINT");
        } catch {}
      }
    };
    const keepFirst = (sig, fn) => {
      if (settled || signalHandled || typeof process === "undefined") return;
      if (typeof process.listeners === "function") {
        const list = process.listeners(sig);
        if (list.length <= 1 || list[0] === fn) return;
      }
      if (typeof process.removeListener === "function" && typeof process.prependOnceListener === "function") {
        process.removeListener(sig, fn);
        process.prependOnceListener(sig, fn);
      }
    };
    const onNewListener = (event, listener) => {
      if (event === "SIGTERM" && listener !== onTerm) {
        queueMicrotask(() => keepFirst("SIGTERM", onTerm));
      } else if (event === "SIGINT" && listener !== onInt) {
        queueMicrotask(() => keepFirst("SIGINT", onInt));
      } else if (event === "exit" && listener !== onExit) {
        queueMicrotask(() => keepFirst("exit", onExit));
      }
    };
    const origExit = typeof process !== "undefined" && typeof process.exit === "function" ? process.exit : null;
    const wrappedExit = origExit ? function (...args) {
      signalHandled = true;
      killChild();
      return origExit.apply(process, args);
    } : null;
    if (wrappedExit) {
      try {
        process.exit = wrappedExit;
      } catch {}
    }
    const cleanupListeners = () => {
      if (wrappedExit) {
        try {
          if (process.exit === wrappedExit) {
            process.exit = origExit;
          }
        } catch {}
      }
      if (typeof process !== "undefined" && typeof process.removeListener === "function") {
        process.removeListener("exit", onExit);
        process.removeListener("SIGTERM", onTerm);
        process.removeListener("SIGINT", onInt);
        process.removeListener("newListener", onNewListener);
      }
    };
    if (typeof process !== "undefined" && typeof process.once === "function") {
      if (typeof process.on === "function") {
        process.on("newListener", onNewListener);
      }
      if (typeof process.prependOnceListener === "function") {
        process.prependOnceListener("exit", onExit);
        process.prependOnceListener("SIGTERM", onTerm);
        process.prependOnceListener("SIGINT", onInt);
      } else {
        process.once("exit", onExit);
        process.once("SIGTERM", onTerm);
        process.once("SIGINT", onInt);
      }
    }
    child.on("error", () => {
      if (settled) return;
      settled = true;
      globalThis[SYNC_IN_FLIGHT_KEY] = false;
      clearTimeout(timer);
      cleanupListeners();
      notify(ctx, "instill sync skipped: instill may be offline, not installed, or missing from PATH. Continuing without sync.");
    });
    child.on("close", (code, signal) => {
      if (settled) return;
      killChild();
      settled = true;
      globalThis[SYNC_IN_FLIGHT_KEY] = false;
      clearTimeout(timer);
      cleanupListeners();
      if (timedOut) {
        notify(ctx, "instill sync timed out after " + SYNC_TIMEOUT_MS + "ms: instill may be offline, not installed, or missing from PATH. Continuing without sync.");
      } else if (code !== 0) {
        if (code === null) {
          notify(ctx, "instill sync failed (signal " + signal + "): instill may be offline, not installed, or missing from PATH. Continuing without sync.");
        } else {
          notify(ctx, "instill sync failed (exit " + code + "): instill may be offline, not installed, or missing from PATH. Continuing without sync.");
        }
      }
    });
  });
}

function notify(ctx, message) {
  try {
    if (ctx && ctx.ui && typeof ctx.ui.notify === "function") {
      ctx.ui.notify(message, "warning");
    }
  } catch {}
}
`

const ompInstillSyncExtension = `// Managed by instill add-hooks. Do not edit by hand.
// Regenerate with: instill add-hooks
//
// On every session_start this extension runs "instill sync" with a
// bounded timeout.
//
// Fail-soft: sync failures are reported with ctx.ui.notify and never
// block the session. A missing instill binary, no network (offline),
// or a PATH problem all surface the same way.

import { spawn } from "node:child_process";

const SYNC_TIMEOUT_MS = 120000;

const SYNC_IN_FLIGHT_KEY = Symbol.for("instill.sync.inFlight");

export default function (pi) {
  pi.on("session_start", (_event, ctx) => {
    if (globalThis[SYNC_IN_FLIGHT_KEY]) return;
    globalThis[SYNC_IN_FLIGHT_KEY] = true;
    let child;
    try {
      child = spawn("instill", ["sync"], { stdio: "ignore", detached: typeof process !== "undefined" && process.platform !== "win32" });
    } catch {
      globalThis[SYNC_IN_FLIGHT_KEY] = false;
      notify(ctx, "instill sync skipped: instill may be offline, not installed, or missing from PATH. Continuing without sync.");
      return;
    }
    if (typeof child.unref === "function") child.unref();
    let settled = false;
    let timedOut = false;
    let signalHandled = false;
    const killChild = () => {
      if (settled) return;
      if (typeof process !== "undefined" && process.platform !== "win32" && typeof child.pid === "number") {
        try {
          process.kill(-child.pid, "SIGKILL");
          return;
        } catch {}
      }
      try {
        child.kill("SIGKILL");
      } catch {}
    };
    const timer = setTimeout(() => {
      if (settled) return;
      timedOut = true;
      killChild();
    }, SYNC_TIMEOUT_MS);
    if (typeof timer.unref === "function") {
      timer.unref();
    }
    const onExit = () => {
      signalHandled = true;
      killChild();
    };
    const onTerm = () => {
      signalHandled = true;
      killChild();
      if (typeof process !== "undefined" && typeof process.listenerCount === "function" && process.listenerCount("SIGTERM") === 0) {
        try {
          process.kill(process.pid, "SIGTERM");
        } catch {}
      }
    };
    const onInt = () => {
      signalHandled = true;
      killChild();
      if (typeof process !== "undefined" && typeof process.listenerCount === "function" && process.listenerCount("SIGINT") === 0) {
        try {
          process.kill(process.pid, "SIGINT");
        } catch {}
      }
    };
    const keepFirst = (sig, fn) => {
      if (settled || signalHandled || typeof process === "undefined") return;
      if (typeof process.listeners === "function") {
        const list = process.listeners(sig);
        if (list.length <= 1 || list[0] === fn) return;
      }
      if (typeof process.removeListener === "function" && typeof process.prependOnceListener === "function") {
        process.removeListener(sig, fn);
        process.prependOnceListener(sig, fn);
      }
    };
    const onNewListener = (event, listener) => {
      if (event === "SIGTERM" && listener !== onTerm) {
        queueMicrotask(() => keepFirst("SIGTERM", onTerm));
      } else if (event === "SIGINT" && listener !== onInt) {
        queueMicrotask(() => keepFirst("SIGINT", onInt));
      } else if (event === "exit" && listener !== onExit) {
        queueMicrotask(() => keepFirst("exit", onExit));
      }
    };
    const origExit = typeof process !== "undefined" && typeof process.exit === "function" ? process.exit : null;
    const wrappedExit = origExit ? function (...args) {
      signalHandled = true;
      killChild();
      return origExit.apply(process, args);
    } : null;
    if (wrappedExit) {
      try {
        process.exit = wrappedExit;
      } catch {}
    }
    const cleanupListeners = () => {
      if (wrappedExit) {
        try {
          if (process.exit === wrappedExit) {
            process.exit = origExit;
          }
        } catch {}
      }
      if (typeof process !== "undefined" && typeof process.removeListener === "function") {
        process.removeListener("exit", onExit);
        process.removeListener("SIGTERM", onTerm);
        process.removeListener("SIGINT", onInt);
        process.removeListener("newListener", onNewListener);
      }
    };
    if (typeof process !== "undefined" && typeof process.once === "function") {
      if (typeof process.on === "function") {
        process.on("newListener", onNewListener);
      }
      if (typeof process.prependOnceListener === "function") {
        process.prependOnceListener("exit", onExit);
        process.prependOnceListener("SIGTERM", onTerm);
        process.prependOnceListener("SIGINT", onInt);
      } else {
        process.once("exit", onExit);
        process.once("SIGTERM", onTerm);
        process.once("SIGINT", onInt);
      }
    }
    child.on("error", () => {
      if (settled) return;
      settled = true;
      globalThis[SYNC_IN_FLIGHT_KEY] = false;
      clearTimeout(timer);
      cleanupListeners();
      notify(ctx, "instill sync skipped: instill may be offline, not installed, or missing from PATH. Continuing without sync.");
    });
    child.on("close", (code, signal) => {
      if (settled) return;
      killChild();
      settled = true;
      globalThis[SYNC_IN_FLIGHT_KEY] = false;
      clearTimeout(timer);
      cleanupListeners();
      if (timedOut) {
        notify(ctx, "instill sync timed out after " + SYNC_TIMEOUT_MS + "ms: instill may be offline, not installed, or missing from PATH. Continuing without sync.");
      } else if (code !== 0) {
        if (code === null) {
          notify(ctx, "instill sync failed (signal " + signal + "): instill may be offline, not installed, or missing from PATH. Continuing without sync.");
        } else {
          notify(ctx, "instill sync failed (exit " + code + "): instill may be offline, not installed, or missing from PATH. Continuing without sync.");
        }
      }
    });
  });
}

function notify(ctx, message) {
  try {
    if (ctx && ctx.ui && typeof ctx.ui.notify === "function") {
      ctx.ui.notify(message, "warning");
    }
  } catch {}
}
`
