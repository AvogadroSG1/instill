# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Breaking

- **APM 1.0.2 is now the required floor.** Instill delegates package retrieval, lock state, security scanning, and harness rendering to APM 1.0.2 or newer; `instill bootstrap` and every project command refuse older APM. Pi 1.10.0 and OMP 19.8.6 are the supported harness floors, reported as grouped diagnostics by `instill status` (informational findings exit 0; `--portable` is the strict gate).
- **Pi/OMP MCP rendering is split by ownership.** `.pi/mcp.json` is APM-owned entirely (native Pi rendering in APM 1.0.2). `.omp/mcp.json` plus the `.omp/.instill-mcp.json` MCP ledger are Instill-owned and reconciled only from self-defined `dependencies.mcp`. The pi-mcp-adapter integration and the APM 0.39.0 remote-MCP shape table / overwrite-verification contract are retired (ADR 0011).
- **OMP is instill-owned only.** OMP is persisted under `x-instill.targets`, never in top-level `targets:`, and is backed by a synthesized `agent-skills` APM target when no other `.agents/skills` target is present. OMP-only projects install with `apm install --only=apm` (when MCP dependencies are present) followed by `apm compile --target pi`, and failing audit checks are waived by the OMP-only audit waiver.
- **The Prompt Library entry type is retired.** Model prompts as Skills instead; `pick --type prompt` and `prompts/` catalogs are gone. Library entries are now only Skill, Plugin, MCP Server, and Instruction.
- **Project discovery is current-directory only.** Instill looks for `apm.yml` in the current directory and never walks up to a parent.
- **Plugin marketplaces no longer keep a local mirror.** Registration takes an ephemeral Git snapshot and emits direct `{git, path, ref}` dependencies into `apm.yml`; `plugins/marketplaces/` is no longer written.
- **Sync is manifest-read-only.** `instill sync` never writes `apm.yml` and never advances pins. The former OpenCode plugin copy is retired; Sync leaves pre-existing `.opencode/plugins/instill-*` files untouched.
- **`instill add-hooks` is Pi/OMP-only.** It writes `.pi/extensions/instill-sync.ts` and/or `.omp/extensions/instill-sync.ts` (a `session_start` extension running `instill sync`, tracked in the extension ledger) and never touches Claude configuration. Non-TTY stdin is a silent exit-0 no-op.

### Added

- Pi/OMP extension and hook ownership: `instill sync` and `instill pick` reconcile relative symlinks (copy fallback only when symlink creation fails) into `.pi/extensions/`, `.omp/extensions/`, and `.omp/hooks/{pre,post}/`, record managed paths in committed `.pi/.instill-extensions.json` / `.omp/.instill-extensions.json` extension ledgers, and project declarative JSON hooks into `.pi/.instill-hooks.json` / `.omp/.instill-hooks.json` for the `pi-omp-hooks-bridge` bundle (ADR 0010, ADR 0012).
- Skill repositories: `instill library add skill-repo <repo> --name <namespace>` catalogs a repository's Skills as `<namespace>/<skill>` entries tracked in `skills/skill-repos.json`; `instill library update skill-repo <namespace>` refreshes the whole repository together, with `--accept-move` for subpath moves.
- Review-gated library updates: single entry, atomic marketplaces, and skill-repo refreshes, plus `instill library update --all`.
- `mise run contracts-runtime`: Tier 3 real-harness smoke against installed Pi/OMP binaries (`CONTRACTS_HARNESS=omp|pi|both`, default both), failing loudly with exit 2 when a binary is missing or below floor.
- `instill status` grouped diagnostics (Library vs manifest / Install & lock state / Pi/OMP overlays) with a `--portable` strict gate.

### Changed

- Frozen sync now verifies managed outputs after installation without pruning or compiling. Project-local `marketplaces` directories are accepted; references to the retired Library mirror are rejected.
- Interactive `pick` honors `--no-sync`, leaves untouched MCP aliases alone, and skips unchanged selections. Incremental changes run the same reconciliation as ordinary sync and restore the manifest and touched instructions on failure.
- Skills may now be nested to arbitrary depth in the library
  (`cloud/azure/azure-cli`); `ListLibrarySkills` walks until it finds a
  `SKILL.md`, and `IsValidSkillName` accepts any number of safe slash-separated
  segments. Deep names link to a single flat colon-joined symlink
  (`cloud:azure:azure-cli`).
- The `pick-skills` picker now derives its category tree directly from the
  library folder structure instead of `.categories.json`. The root retains
  `All`; drilled categories conditionally show `Unclassified` for skills living
  directly at that level, followed by deeper folders as drill-in subcategories
- `init` now accepts `--skills` flag for headless initialization without launching the TUI
- Skill names are always normalized (deduped + sorted) before writing the manifest
- Pi is a native APM target; OMP-only projects use `agent-skills` plus APM package-only installation (`--only=apm`) and `apm compile --target pi`.
- MCP installs preserve existing native flags/omissions across APM entry replacement, restore pre-existing OpenCode/Codex choices after partial failures, and serialize shared Claude project-toggle updates without changing approval/trust settings.
- `library scan` accepts client-style `mcpServers` wrappers in MCP config
  markers, selects the server matching the containing directory, and uses
  MCP import's transport normalization.
- `CLAUDE_CONFIG_DIR` import and toggle state use the real `.claude.json` basename.
- Remote plugins now come from GitHub plugin marketplaces. `library add --type plugin --repository`, `library update --type plugin`, and `source=git` plugin catalog rows were removed. Plugin catalog reads fail on legacy `source=git` rows until they are deleted.

### Fixed

- `instill pick --overwrite` now verifies the project against `apm audit --ci` before declaring success, with the OMP-only audit waiver for OMP-only projects.

### Upgrade

Existing projects must use the clean-slate recipe: upgrade APM to 1.0.2 or newer, Pi to 1.10.0 or newer, and OMP to 19.8.6 or newer; remove Prompt and legacy `source=git` plugin catalog rows; delete `apm.yml`, `apm.lock.yaml`, and the Instill-owned Pi/OMP overlays; then re-run `instill init`, `instill pick`, and `instill sync`. See the README's "Upgrading: Clean-Slate Recipe" section.

## [0.1.0] - 2026-01-01

### Added

- `init` command: initialize `.claude/skill-manifest.json` and `.claude/skills/` symlink directory; adds `.claude/skills/` to `.gitignore` automatically
- `pick-skills` command: add or remove skills from the manifest; interactive TUI (Bubbletea) or headless via positional args / `--remove` flag
- `check-skills` command: reconcile `.claude/skills/` symlinks with the manifest; removes stale symlinks and creates missing ones
- `show-library` command: list skills from the configured library; `--filter` flag for substring search; annotates selected skills when run inside a project
- Config resolution: `SKILL_LIBRARY_PATH` env var → `~/.config/instill/config.json` → interactive TTY prompt
- Atomic writes for all manifest and config files (write `.tmp`, rename)
- Exit codes: 0 success, 1 general, 2 environment, 3 filesystem
