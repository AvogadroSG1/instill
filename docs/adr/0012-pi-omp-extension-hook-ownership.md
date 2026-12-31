# ADR 0012: Pi & OMP Extension and Hook Ownership

- **Status:** Accepted
- **Date:** 2026-12-30
- **Supersedes:** ADR 0001 (Manifest as the ownership boundary for agent permissions)
- **Companion:** ADR 0010 (Pi & Oh My Pi Extension Symlink Wiring)

## Decision

Instill owns Pi and OMP extension and hook wiring for the project only: `instill sync` and `instill pick` reconcile relative symlinks (with a copy fallback only when symlink creation fails) into `.pi/extensions/`, `.omp/extensions/`, and `.omp/hooks/{pre,post}/`, record every managed path in the committed `.pi/.instill-extensions.json` / `.omp/.instill-extensions.json` extension ledgers, and project declarative JSON hooks into `.pi/.instill-hooks.json` / `.omp/.instill-hooks.json` for the `pi-omp-hooks-bridge` bundle. `instill add-hooks` installs the Pi/OMP-only `instill-sync.ts` session_start extension into those same directories. This replaces ADR 0001's manifest-as-permission-boundary model for Pi/OMP wiring with ledger-based ownership, and it is project-only: Instill never writes user-global harness configuration.

## Context

ADR 0010 established the wiring mechanics — discovery, relative-symlink destinations, ledger pruning, collision handling, and the six-event declarative hook index. What it did not record is the ownership decision that supersedes ADR 0001: the manifest is no longer the boundary for what Instill manages in Pi/OMP harness directories. The extension ledger is. An unmanaged symlink pointing at exactly the desired target is auto-adopted; any other collision prompts `[y/N]` on a TTY and fails fast when non-TTY, so hand-authored files are never clobbered silently. `add-hooks` likewise belongs to this ownership model: it writes a session_start extension that runs `instill sync`, tracked in the extension ledger, instead of registering a Claude Code `SessionStart` hook in `.claude/settings.json`.

## Consequences

- Extension and hook ownership is a committed, reviewable artifact (ledgers and hook indexes), not local state; `sync --frozen` proves it without mutation.
- Hand-authored extensions in `.pi/` / `.omp/` are never clobbered: only ledger-listed paths are managed, and collisions stop before any write.
- Bundles shipping a native TS/JS extension suppress their declarative JSON hooks, so the `pi-omp-hooks-bridge` never double-executes a package's hooks.
- `add-hooks` is Pi/OMP-only and a silent no-op (exit 0) when stdin is not a TTY; it never touches `.claude/settings.json`.
