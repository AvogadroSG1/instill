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
// or a PATH problem all surface the same way.

const SYNC_TIMEOUT_MS = 120000;

export default function (pi) {
  pi.on("session_start", async (_event, ctx) => {
    try {
      const proc = Bun.spawn(["instill", "sync"], {
        timeout: SYNC_TIMEOUT_MS,
        stdout: "ignore",
        stderr: "ignore",
      });
      const code = await proc.exited;
      if (code !== 0) {
        notify(ctx, "instill sync failed (exit " + code + "): instill may be offline, not installed, or missing from PATH. Continuing without sync.");
      }
    } catch (err) {
      notify(ctx, "instill sync skipped: instill may be offline, not installed, or missing from PATH. Continuing without sync.");
    }
  });
}

function notify(ctx, message) {
  if (ctx && ctx.ui && typeof ctx.ui.notify === "function") {
    ctx.ui.notify(message, "warning");
  }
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

const SYNC_TIMEOUT_MS = 120000;

export default function (pi) {
  pi.on("session_start", async (_event, ctx) => {
    try {
      const proc = Bun.spawn(["instill", "sync"], {
        timeout: SYNC_TIMEOUT_MS,
        stdout: "ignore",
        stderr: "ignore",
      });
      const code = await proc.exited;
      if (code !== 0) {
        notify(ctx, "instill sync failed (exit " + code + "): instill may be offline, not installed, or missing from PATH. Continuing without sync.");
      }
    } catch (err) {
      notify(ctx, "instill sync skipped: instill may be offline, not installed, or missing from PATH. Continuing without sync.");
    }
  });
}

function notify(ctx, message) {
  if (ctx && ctx.ui && typeof ctx.ui.notify === "function") {
    ctx.ui.notify(message, "warning");
  }
}
`
