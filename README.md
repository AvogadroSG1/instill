# instill

[![Go Version](https://img.shields.io/github/go-mod/go-version/AvogadroSg1/instill)](https://go.dev/)
[![License](https://img.shields.io/github/license/AvogadroSg1/instill)](./LICENSE)
[![Build Status][build-badge]][build-url]

`instill` curates a typed Library catalog for project-specific AI agent capabilities and delegates dependency resolution, lockfiles, install, and compile work to APM.

## Model

instill is the curated library UX. APM is the sync engine.

```mermaid
flowchart LR
    Library[Library catalog] --> Pick[instill pick]
    Pick --> Manifest[APM manifest: apm.yml]
    Manifest --> Sync[instill sync]
    Sync --> APM[apm install and apm compile]
    APM --> Project[.apm rendered project content]
```

- The **Library catalog** lives under `INSTILL_LIBRARY_PATH` and uses typed CSV files for skills, plugins, MCP servers, and instructions. The Prompt type is retired: model prompts as skills instead.
- The **APM manifest** is the project-local `apm.yml` file committed with the project. The effective target set is the union of the top-level `targets:` and the instill-owned `x-instill.targets`: Pi is a native APM target, while OMP is persisted only under `x-instill.targets` and backed by a synthesized `agent-skills` APM target when no other `.agents/skills` target is present.
- **Sync** means `instill sync` runs `apm install`, then `apm compile`, then reconciles Pi/OMP extension wiring, declarative hook indexes, and the OMP MCP overlay, then reports installed counts. Sync is manifest-read-only: it never writes `apm.yml` and never advances pins.
- **Skill deployment** is APM-owned: `apm install` copies each skill's full directory (including supporting files such as `scripts/`) into the shared `.agents/skills/<name>/` path used by converged harnesses; Claude Code receives its copy under `.claude/skills/`. instill no longer passes `--legacy-skill-paths`; on the next `apm install` APM prunes lock-tracked per-harness copies such as `.codex/skills/` automatically.
- **Typed library entries** let one library manage skills, plugins, MCP servers, and instructions without overloading a skill-only manifest.

## Version Floors

| Component | Minimum |
|-----------|---------|
| APM | 1.0.2 |
| Pi | 1.10.0 |
| OMP | 19.8.6 |

`instill bootstrap` ensures APM is installed and meets the APM 1.0.2 floor. `instill status` reports Pi and OMP versions against their floors as grouped diagnostics (Library vs manifest / Install & lock state / Pi/OMP overlays); informational findings exit 0, and `--portable` is the strict gate.

## Install

```bash
go install github.com/AvogadroSg1/instill@latest

# Or install from a local checkout (requires mise)
mise run install
```

APM MUST be available for commands that touch project APM state. If `apm` is missing, instill will try to install the configured APM formula with Homebrew. APM 1.0.2 or newer is required.

## Configure The Library

```bash
export INSTILL_LIBRARY_PATH=~/path/to/agent-library
```

`INSTILL_LIBRARY_PATH` has highest precedence. `~/.config/instill/config.json` is used when the environment variable is absent. `SKILL_LIBRARY_PATH` remains a migration fallback only.

Expected library shape:

```text
~/path/to/agent-library/
  .instill.lock
  skills/catalog.csv
  skills/golang-testing/SKILL.md
  skills/skill-repos.json
  plugins/catalog.csv
  plugins/example/.claude-plugin/plugin.json
  mcp/catalog.csv
  mcp/local-db/config.json
  instructions/catalog.csv
  instructions/python-rules/INSTRUCTION.md
```

Run `instill library scan` to create or refresh catalog CSV files from library content.
MCP `config.json` markers may be flat server objects or client-style wrappers
containing a matching `mcpServers.<directory-name>` entry. Wrapped entries use
the same transport normalization as MCP import.

### MCP Initial State and the Pi/OMP Split

```bash
instill library add --type mcp --name local-db --transport stdio \
  --command sqlite-mcp --default-enabled=false
instill pick --type mcp local-db
instill sync
```

`--default-enabled` is MCP-only. Omission leaves the initial harness behavior unchanged; explicit `true` or `false` supplies an initial default. The MCP CSV schema is `name,transport,command,args,url,env,headers,description,default_enabled`; `env` and `headers` contain comma-separated `KEY=VALUE` entries, and header values may use `${ENV_VAR}` placeholders. The last cell accepts empty, `true`, or `false`; old seven- and eight-column catalogs remain readable without a migration write. Defaults are Instill metadata, never fields in `apm.yml`.

Defaults apply only to names absent from the destination's applicable local configuration before installation. Existing choices—including omitted flags—win independently in OpenCode, Codex, Claude Code, and Pi. Subsequent installs refresh connection definitions without reapplying defaults. A deleted Instill-owned destination entry can receive the current default when recreated. Change existing library defaults in the CSV; scan preserves a curated non-empty value and uses a marker default only for an unspecified row. MCP additions create missing `config.json` markers, but never overwrite existing markers.

OpenCode uses project `opencode.json` `enabled`; Codex uses `.codex/config.toml` `enabled`. Claude uses the selected project's `disabledMcpServers` in `~/.claude.json`, or `$CLAUDE_CONFIG_DIR/.claude.json`. Claude defaults affect `/mcp` on/off state, **not approval or trust**; enabled servers still receive normal project approval prompts. Other user/global harness configuration is read for collisions, not rewritten.

**Pi and OMP MCP rendering is split by ownership** (ADR 0011):

- `.pi/mcp.json` is APM-owned entirely. APM 1.0.2 renders it natively for the `pi` target; Instill never writes it.
- `.omp/mcp.json` plus the `.omp/.instill-mcp.json` ledger (a `{"servers": [...]}` record) are Instill-owned. Instill reconciles them from self-defined `dependencies.mcp` only, and frozen sync verifies the ledger read-only.
- OMP is persisted under `x-instill.targets` (never in top-level `targets:`). When an OMP-only project (OMP in `x-instill.targets`, only `agent-skills` in `targets:`) has MCP dependencies, sync installs with `apm install --only=apm`; `pick --overwrite` installs with `--only=apm` unconditionally for OMP-only projects. Both then run `apm compile --target pi`. `instill status` and `pick --overwrite` run `apm audit --ci --no-policy --no-drift --no-fail-fast -f json`; failing audit checks for OMP-only projects are waived by the OMP-only audit waiver. Plain `instill sync` does not run the audit.

### Concurrent Mutations

Instill serializes cooperating Library and Project mutations with an exclusive advisory lock on the persistent `<root>/.instill.lock` file. The file remains after a command exits and is not evidence that a process currently owns the lock. Scans and imported content ignore it.

Lock acquisition has one 10-second timeout for the complete ordered root set. Unrelated roots can mutate concurrently. Commands that update both the Library and a Project release the Library lock after publishing catalog-derived Project state, while retaining the Project lock through APM install, prune, or compile.

When the MCP catalog contains false defaults, Instill acquires a stable user-home guard and the Claude state directory's nearest existing parent lock alongside the Library and Project locks in canonical order. It retains these locks through APM and toggle repair, including when APM first creates `.claude/` or a state write creates a missing private config directory. This deliberately serializes more installs across the same user's projects. No Claude state file or private parent is created unless a real toggle addition is needed. Native MCP writes preserve existing modes and unrelated data, reject writable symlinks, and fail on intervening byte changes rather than replacing a newer file.

Local filesystems are the supported correctness baseline. Advisory locks do not prevent changes by editors, scripts, older Instill versions, or any other non-cooperating process. NFS, SMB, FUSE, container bind mounts, and other network or virtual filesystems vary by server, client, and mount configuration; successful acquisition confirms participation in the local advisory protocol but MUST NOT be treated as verified cross-host exclusion.

### Remote Skills

Register a GitHub skill with its repository alone:

```bash
instill library add --type skill --repository owner/repo
```

Instill derives the skill name from `repo`, verifies `skills/{repo}/SKILL.md`, and records the canonical clone URL (`https://github.com/owner/repo.git`), virtual package path (`skills/{repo}`), and the default branch's full immutable commit SHA in `skills/catalog.csv`. The expanded skill catalog schema is `name,category,path,source,repository,ref,description`; existing four-column local catalogs remain readable and are migrated on write.

Public repositories require no special setup. Private repositories use the user's normal Git credential helpers and SSH/HTTPS configuration when Git accesses GitHub. Instill never accepts, writes, or stores credentials.

The catalog SHA is the source pin. When APM installs it, its lockfile records the resolved package as a second pin. Instill MUST NOT update either pin automatically. To intentionally refresh a remote skill to its current default-branch commit, run:

```bash
instill library update --type skill --name repo
instill pick --type skill repo
instill sync
```

The explicit `pick` updates this project's manifest to the catalog SHA. `sync` alone MUST NOT change project dependency refs. Review and commit the catalog, manifest, and APM lockfile changes after an explicit upgrade.

### Skill Repositories

A skill repository publishes several Skills under one name. Register it with a namespace prefix:

```bash
instill library add skill-repo owner/repo --name namespace
```

Members are cataloged as `<namespace>/<skill>` entries and tracked in the `skills/skill-repos.json` sidecar. Refresh the whole repository with `instill library update skill-repo <namespace>`; subpath moves require `--accept-move`.

### Plugin Marketplaces

`instill library add plugin-marketplace <owner/repo>` accepts a GitHub repository publishing either a Claude or Codex marketplace:

```bash
instill library add plugin-marketplace mattpocock/skills
instill library add plugin-marketplace StackEng/agent-toolkit
```

Claude marketplaces use `.claude-plugin/marketplace.json` and plugin packages with `.claude-plugin/plugin.json`. Codex marketplaces use `.agents/plugins/marketplace.json`; their packages use root `plugin.json` or the compatibility path `.codex-plugin/plugin.json`. When both Codex package manifests exist, their names must match and the root manifest is used.

Instill detects the format when the repository has one marketplace index. If it has both, specify `--format claude` or `--format codex`. Codex marketplace entries must point to repository-local `source.path` directories. External or unusable plugin entries are skipped and reported; the add fails if no plugins are installable.

Registration takes an ephemeral Git snapshot of the default-branch commit and emits direct `{git, path, ref}` dependencies into `apm.yml` when picked. There is no local mirror under `plugins/marketplaces/`; the snapshot is not kept in the Library. A repository may be registered only once; updates keep using its selected format.

To refresh a marketplace to its current default-branch commit:

```bash
instill library update plugin-marketplace mattpocock
instill pick --type plugin mattpocock/mattpocock-skills
instill sync
```

Legacy marketplace rows without a stored format are treated as Claude marketplaces. Git-pinned remote plugins are no longer supported. Plugin catalog reads fail with a `no longer supported` error until any `source=git` rows are removed from `plugins/catalog.csv`.

## Project Workflow

```bash
cd your-project
instill init --skills golang-testing
instill pick --type instruction python-rules
instill sync
instill add-hooks
```

Project discovery is current-directory only: Instill looks for `apm.yml` in the current directory and never walks up to a parent.

Incremental `instill pick` applies additions, removals, and reviewed Library refreshes in one install, prune, and compile pass. Confirming an unchanged selection does nothing. A kept MCP alias stays untouched; to edit or remove it, first replace the alias with an explicit mapping. Use `instill pick --no-sync` to edit the manifest and instructions offline, then run `instill sync` when ready.

`instill sync --frozen` runs the frozen APM install, then verifies Instill-managed outputs without pruning, compiling, or repairing drift. Run ordinary `instill sync` to reconcile those outputs.

### Complete Project Replacement

`instill pick --overwrite` opens the full four-type picker with every available Library entry selected. Edit selections across Skills, Plugins, MCP servers, and Instructions, then press `a` to apply the replacement. The confirmed operation replaces the project selection in `apm.yml` and reconciles project-local target output to match it, removing manual entries and stale managed output that are not in the selection.

Overwrite requires APM 1.0.2 or newer, runs only through the interactive picker, and cannot be combined with positional names or `--remove`. It leaves user-global configuration and unrelated project configuration keys untouched. Overwrite verification against a pinned APM shape table is retired: APM 1.0.2 rendering is authoritative, and Instill verifies only its own overlays (the OMP MCP ledger and extension ledgers) read-only. See ADR 0011.

Project artifacts:

```text
your-project/
  .instill.lock                 # persistent advisory lock file
  apm.yml                       # committed APM manifest
  apm.lock.yaml                 # APM lockfile when produced by APM
  .pi/mcp.json                  # APM-owned Pi MCP configuration
  .pi/.instill-extensions.json  # extension ledger (Instill-owned)
  .pi/.instill-hooks.json       # declarative hook index (Instill-owned)
  .omp/mcp.json                 # Instill-owned OMP MCP configuration
  .omp/.instill-mcp.json        # MCP ledger (Instill-owned)
  .omp/.instill-extensions.json # extension ledger (Instill-owned)
  .omp/.instill-hooks.json      # declarative hook index (Instill-owned)
```

`instill add-hooks` is Pi/OMP-only: it writes `.pi/extensions/instill-sync.ts` and/or `.omp/extensions/instill-sync.ts`, a `session_start` extension that runs `instill sync`, tracked in the extension ledger. It requires a Pi or OMP target and is a silent no-op (exit 0) when stdin is not a TTY. It never touches Claude configuration.

## Upgrading: Clean-Slate Recipe

**Breaking changes** in this release require a clean-slate upgrade: APM 1.0.2 or newer is the floor, Pi 1.10.0 and OMP 19.8.6 are the harness floors, the Prompt entry type is retired, and Pi/OMP MCP and extension ownership moved to APM-native rendering plus Instill ledgers. Do not try to migrate a project in place; start clean:

1. Upgrade APM to 1.0.2 or newer, Pi to 1.10.0 or newer, and OMP to 19.8.6 or newer.
2. In the Library, remove any Prompt catalog rows (model those prompts as Skills) and any legacy `source=git` plugin rows, then re-run `instill library scan`.
3. In each Project, delete `apm.yml` and `apm.lock.yaml`, plus the Instill-owned overlays `.pi/.instill-extensions.json`, `.pi/.instill-hooks.json`, `.omp/mcp.json`, `.omp/.instill-mcp.json`, `.omp/.instill-extensions.json`, and `.omp/.instill-hooks.json`. Leave hand-authored files in `.pi/` and `.omp/` alone.
4. Re-run `instill init`, `instill pick` for the entries you want, and `instill sync`. Run `instill add-hooks` if you want the Pi/OMP `session_start` sync hook.
5. Review the regenerated `apm.yml` and `apm.lock.yaml` and commit them.

## Commands

| Command | Description |
|---------|-------------|
| `instill init` | Create `apm.yml` for the current project and optionally seed skills |
| `instill targets` | View or configure target agents for compilation |
| `instill pick [name...]` | Add or remove typed library entries from `apm.yml`; `--overwrite` replaces the complete project selection |
| `instill sync` | Run `apm install` and `apm compile` for the current manifest, then reconcile Pi/OMP overlays |
| `instill status` | Grouped diagnostics: Library vs manifest, Install & lock state, Pi/OMP overlays; `--portable` is the strict gate |
| `instill library scan` | Rebuild typed catalog CSV files from library content |
| `instill library add` | Add one typed catalog entry, a `skill-repo`, or a `plugin-marketplace` |
| `instill library update` | Review-gated refresh of a skill, plugin, skill-repo, or plugin-marketplace; `--all` refreshes everything |
| `instill library show` | List typed catalog entries |
| `instill import` | Import legacy instill, graft, Claude config, or generic directories |
| `instill bootstrap` | Ensure APM is installed and meets the 1.0.2 floor |
| `instill add-hooks` | Install the Pi/OMP `instill-sync.ts` `session_start` extension (Pi/OMP-only) |

Legacy commands such as `instill check-skills` MUST NOT mutate project state. `check-skills` exits with migration guidance naming `instill sync`.

## Configuration

| Source | Precedence |
|--------|------------|
| `INSTILL_LIBRARY_PATH` environment variable | Highest |
| `SKILL_LIBRARY_PATH` environment variable | Migration fallback |
| `~/.config/instill/config.json` | Stored default |
| Interactive TTY prompt | Lowest |

`~/.config/instill/config.json` format:

```json
{
  "library_path": "~/ObsidianNotes/agent_config/skills"
}
```

## Exit Codes

| Code | Meaning |
|------|---------|
| `0` | Success |
| `1` | General error |
| `2` | Environment error |
| `3` | Filesystem error |

## Contributing

See [CONTRIBUTING.md](./CONTRIBUTING.md).

## License

MIT — see [LICENSE](./LICENSE).

[build-badge]: https://img.shields.io/github/actions/workflow/status/AvogadroSg1/instill/test.yml?branch=main
[build-url]: https://github.com/AvogadroSg1/instill/actions

*Authored By Peter O'Connor with Assistance from OpenCode (openai/gpt-5.6-sol) · 2026-08-22 · Advisory locking and repository-backed package documentation*
