---
name: instill
description: Consume and curate an instill-managed AI-agent library. Use when picking or syncing agent skills, plugins, or MCP servers, editing or reviewing `apm.yml`, running `instill` commands, curating the local library, or adding plugin marketplaces.
---

# Instill

`instill` curates a local library of agent content (skills, plugins, MCP servers, instructions) and selects items into a project. The project's `apm.yml` is the committed selection contract; `instill sync` installs what it lists. The Prompt entry type is retired — model prompts as Skills. APM 1.0.2 or newer is required; Pi 1.10.0 and OMP 19.8.6 are the harness floors.

This skill covers concepts and workflows. For flags, run `instill <cmd> --help`. For config and exit codes, read `llms.txt`.

## Concepts

- **Library**: a directory of typed content. Resolved from `INSTILL_LIBRARY_PATH` first, then `library_path` in `~/.config/instill/config.json`.
- **Layout**: `skills/<name>/SKILL.md`, `plugins/`, `mcp/<name>/config.json`, `instructions/<name>/INSTRUCTION.md`. Each typed folder has a `catalog.csv`. A skill repository (`instill library add skill-repo <repo> --name <namespace>`) catalogs its Skills as `<namespace>/<skill>` entries tracked in `skills/skill-repos.json`.
- **Project**: a directory containing `apm.yml`. instill finds it only in the current directory — it never walks up to a parent.
- **Targets**: the effective target set is the union of the top-level `targets:` and the instill-owned `x-instill.targets`. Pi is a native APM target; OMP is persisted only under `x-instill.targets` and backed by a synthesized `agent-skills` APM target when no other `.agents/skills` target is present.
- **Sync**: `apm install` + `apm compile`, then reconciliation of Pi/OMP extension wiring, declarative hook indexes, and the OMP MCP overlay. Sync is manifest-read-only: it never writes `apm.yml` and never advances pins.
- **Pi/OMP MCP split**: `.pi/mcp.json` is APM-owned entirely. `.omp/mcp.json` plus the `.omp/.instill-mcp.json` MCP ledger (`{"servers": [...]}`) are Instill-owned, reconciled only from self-defined `dependencies.mcp`. OMP-only projects install with `apm install --only=apm` (when MCP dependencies are present) followed by `apm compile --target pi`.
- **Extension ledgers**: `.pi/.instill-extensions.json` and `.omp/.instill-extensions.json` record every managed extension, OMP hook, and hook index path, sorted by path. Only ledger-listed paths are reconciled or pruned; hand-authored files are never touched.
- **Nested skills**: skills may live in group folders (e.g. `cloud/azure/azure-cli`). Always pick them by full path.

## Consuming (in a project)

1. Choose items: `instill pick <name...>` (add `--type <type>` for non-skill types such as `plugin`).
2. Remove items: `instill pick --remove <name...>`.
3. Install: `instill sync`.
4. Check drift: `instill status` reports grouped diagnostics (Library vs manifest / Install & lock state / Pi/OMP overlays); informational findings exit 0, `--portable` is the strict gate.
5. New project: `instill init` creates the manifest. Use `--force` only with explicit user intent to overwrite.
6. Session hook (optional): `instill add-hooks` writes `.pi/extensions/instill-sync.ts` and/or `.omp/extensions/instill-sync.ts`, a `session_start` extension that runs `instill sync`, tracked in the extension ledger. Pi/OMP-only; silent no-op (exit 0) when stdin is not a TTY.

## Curating (the library)

1. Add content: `instill library add --type <type> --name <name> ...`, `instill library add --type <skill|plugin> --repository <owner/repo>`, `instill library add skill-repo <owner/repo> --name <namespace>`, or `instill library add plugin-marketplace <owner/repo>` (see Remote sources).
2. Import existing state: `instill import <subcommand>` (see `instill import --help`).
3. Inspect: `instill library show [--type <type>] [--filter <text>]`.
4. Rebuild catalogs after any content change: `instill library scan`.
5. Refresh a remote pin: `instill library update --type <skill|plugin> --name <name>`, `instill library update skill-repo <namespace>`, or `instill library update plugin-marketplace <name>`. `--all` refreshes every eligible remote source.

## Rules

- You MUST NOT hand-edit the project's `apm.yml`. You MUST change selections with `instill pick` (or `instill pick --remove`).
- You MUST NOT hand-add a catalog row without matching content. `instill library scan` deletes it (`removed: <name> (content not found)`).
- For skills and plugins, `scan` regenerates `name` and `path` from the folder and keeps the existing `description` and any customized `category`. Change the content, then scan.
- For MCP, `scan` keeps the existing `transport`, `command`, `args`, `url`, `env`, `headers`, and `default_enabled` values. It reads `config.json` only for new entries: editing `command` and rescanning left the old value in the row. To change an existing MCP row, edit `mcp/catalog.csv` directly.
- You MUST use `instill library add --type mcp --default-enabled=true|false` only to set the initial state for a name new to a harness. Existing choices win; do not expect the flag to change them.
- You MUST NOT assume `instill sync` updates Git source pins. It never does. See Failure checks.

## Failure checks

**Non-canonical `source=git` plugin rows break plugin catalog reads.**
Symptom: plugin catalog reads fail with `remote plugin requires git repository, root path, and full commit SHA`. Cause: `plugins/catalog.csv` contains a legacy marketplace-style `source=git` row (e.g. `<marketplace>/<plugin>` name or non-root path). Fix: delete those rows, then re-add the marketplace with `instill library add plugin-marketplace <owner/repo>`. Standalone single-repo GitHub plugins with root `path=.` and a 40-hex commit SHA are supported via `instill library add --type plugin --repository <owner/repo>`.

**`instill sync` does not advance Git source pins.**
To pick up a newer commit, in order:
1. `instill library update --type <skill|plugin> --name <name>` (or `instill library update skill-repo <namespace>` / `instill library update plugin-marketplace <name>`) to refresh the library pin.
2. Review the changed library content.
3. `instill pick [--type plugin] <name>` to update the project manifest.
4. `instill sync` to install it.

**Nested skill.** Pick it by its full group path (e.g. `cloud/azure/azure-cli`), not the leaf name.

**Drift.** `instill status` prints `hash mismatch: skill <name>` when a skill's library content changed since the last `apm install`. Run `instill sync`, which runs `apm install` again. Do not edit copied `.apm` content by hand.

## Remote sources (standalone GitHub plugins, skill repositories & plugin marketplaces)

- **Standalone remote GitHub plugin**: `instill library add --type plugin --repository <owner/repo>` pins the repo's default-branch commit in `plugins/catalog.csv` as `source=git` (`path=.`), accepting `.claude-plugin/plugin.json`, `.codex-plugin/plugin.json`, `plugin.json`, or `apm.yml` at the repo root. Selecting it with `instill pick --type plugin <name>` writes `{git, ref}` (with `path` omitted) to `apm.yml`; refresh the pin with `instill library update --type plugin --name <name>`.
- **Skill repository**: `instill library add skill-repo <owner/repo> --name <namespace>` catalogs every Skill in the repository as a `<namespace>/<skill>` entry, pinned to the repository's commit and tracked in `skills/skill-repos.json`. Refresh the whole repository with `instill library update skill-repo <namespace>`; subpath moves require `--accept-move`.
- **Plugin marketplace**: `instill library add plugin-marketplace <owner/repo>` takes an ephemeral Git snapshot of the repository's default-branch commit and emits direct `{git, path, ref}` dependencies into `apm.yml` when picked. No local mirror is kept in the Library.
  - The snapshot is not kept in the library; `instill sync` does NOT fetch it again on each run.
  - To refresh, run `instill library update plugin-marketplace <name>`, review the changes, then `instill pick` and `instill sync` as needed.
  - Do not treat a marketplace as a live link to GitHub. Its contents are whatever the last snapshot resolved.
