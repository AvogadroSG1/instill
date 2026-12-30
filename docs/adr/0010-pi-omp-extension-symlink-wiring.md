# ADR 0010: Pi & Oh My Pi Extension Symlink Wiring

- **Status:** Accepted
- **Date:** 2026-12-30
- **Related Issues:** `instill-ahq.10`

## Context

Pi (`.pi/`) and Oh My Pi (`.omp/`) discover extensions by scanning project-local
directories (`.pi/extensions/`, `.omp/extensions/`, `.omp/hooks/{pre,post}/`).
APM deploys selected packages under `apm_modules/**` but does not wire those
layouts into the harness directories, so a package shipping
`extensions/*.ts`, `pi/extensions/`, `omp/extensions/`, or `hooks/{pre,post}/`
content was invisible to the harnesses until a user hand-linked it.

Declarative JSON hooks (`hooks/hooks.json`, `.apm/hooks/*.json`) have no
harness-native consumer either: only the `pi-omp-hooks-bridge` extension
translates them into bridge events. Without a deterministic projection,
packages with JSON-only hooks were silently inert.

## Decision

`instill sync` and `instill pick` reconcile extension wiring after APM
install/prune/compile, in `internal/instill/extensions.go`:

1. **Discovery.** Walk `.agents/skills/<name>/` and `apm_modules/**` (bundle
   roots resolved with realpath). Recognized layouts:
   `extensions/*.{ts,js}`, `extensions/*/index.{ts,js}`,
   `extensions/*/package.json` (`omp.extensions` / `pi.extensions` arrays),
   `pi/extensions/`, `omp/extensions/`, `hooks/{pre,post}/*.{ts,js}`,
   `hooks/hooks.json`, `.apm/hooks/*.json`.
2. **Wiring.** Generic `extensions/*` go to `.pi/extensions/`; `pi/extensions/`
   to `.pi/extensions/`; `omp/extensions/` to `.omp/extensions/`;
   `hooks/{pre,post}` to `.omp/hooks/{pre,post}/`. Destinations are relative
   symlinks computed from project-relative source paths (never
   `EvalSymlinks`-resolved absolutes, which corrupt on macOS
   `/var` → `/private/var`); copy fallback only when `os.Symlink` fails.
   No `pi`/`omp` CLI invocations; no writes outside the project root.
3. **Extension ledger.** Every managed path (extensions, OMP hooks, hook
   index files) is recorded, sorted by path, in committed
   `.pi/.instill-extensions.json` / `.omp/.instill-extensions.json`
   (`{"entries": [{"path": <dest>, "target": <source>}]}`). Reconciliation
   prunes only ledger-listed paths, deletes empty ledgers, and leaves
   unmanaged hand-authored files untouched. Managed `.omp/extensions/`
   entries are never added to `.gitignore`.
4. **Collisions.** An unmanaged symlink whose target is exactly the desired
   one is auto-adopted with a one-line `adopted` note and recorded in the
   ledger. Any other existing file/symlink at a destination collects ALL
   colliding paths first, then prompts `[y/N]` on a TTY (N/EOF aborts
   non-zero) or fails fast naming every path when non-TTY. Pick collision
   aborts roll back through the existing `manifestRollback` mechanism.
5. **Hook index.** When at least one selected package declares declarative
   JSON hooks and ships no native TS/JS extension (any extension layout),
   generate `.pi/.instill-hooks.json` and `.omp/.instill-hooks.json`:
   `{"version": 1, "hooks": [...]}` sorted by package, event, command, each
   hook carrying `package`, `bundleRoot` (project-relative), `event`,
   `type: "command"`, `command`, optional `matcher` and `timeout`. Only the
   six bridge events (`PreToolUse`, `PostToolUse`, `SessionStart`,
   `UserPromptSubmit`, `Stop`, `PreCompact`) are indexed; `prompt`/`agent`
   types and unmapped events are skipped with a diagnostic. Native bundles
   are suppressed per-bundle (all events), preventing double execution when
   the native extension intercepts tool calls itself. When hooks are indexed
   but no `pi-omp-hooks-bridge` extension is wired, Sync warns. The index is
   pruned when no hooks remain.
6. **`--frozen`.** Verification recomputes desired state from `apm_modules`
   and compares ledger bytes, symlink targets, and hook-index bytes
   read-only; drift errors name the drifted path. Zero file writes.

## Consequences

- Extension wiring is a committed, reviewable artifact (ledgers + indexes),
  not local state; `sync --frozen` proves it without mutation.
- Hand-authored extensions in `.pi/` / `.omp/` are never clobbered: only
  ledger-listed paths are managed, and collisions stop before any write
  (pick rolls back; sync fails fast non-TTY).
- Packages shipping both a native extension and JSON hooks get the native
  path only; JSON hooks are indexed only for JSON-only packages, so the
  bridge never double-executes a package's hooks.
- Interactive collision resolution requires a TTY `Stdin` on `SyncOptions` /
  `PickOptions` / `SkillSelectionOptions`; the CLI and TUI entry points pass
  `os.Stdin`, so non-TTY invocations fail fast while interactive ones prompt.
