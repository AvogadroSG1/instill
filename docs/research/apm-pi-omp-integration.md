# Research: APM, Pi, and Oh My Pi Integration (`instill-k7i.2`)

**Date:** 2026-12-21  
**Ticket:** `instill-k7i.2` — Verify APM, Pi, and Oh My Pi integration  
**Scope:** Primary-source verification of APM (`microsoft/apm`), Pi (`earendil-works/pi`), and Oh My Pi (`can1357/oh-my-pi`) rendering, discovery, native installers, pinning/removal, target detection, MCP support/precedence, and cross-harness interactions (Claude, Codex, OpenCode, plus Copilot where `.mcp.json` collides), compared against Instill's current baseline. Evidenced gaps are identified objectively without selecting a fallback architecture.

---

## 1. Versioned Primary Sources & Evidence Classification

Every claim in this report is classified as:
- **[VERIFIED-SRC]** — Verified directly in upstream source code, JSON schema, or compiled package JS at the pinned commit/version.
- **[VERIFIED-CLI]** — Verified directly by running the installed CLI in an isolated `mktemp -d` workspace with isolated `HOME` (cleaned up on exit).
- **[DOC]** — Documented in official first-party documentation at the pinned commit/version.
- **[UNSUPPORTED]** — Explicitly unsupported or rejected, citing the rejecting code or doc.
- **[UNVERIFIED]** — Could not be directly confirmed from live execution or primary docs; reason stated explicitly.

### Pinned Versions Investigated

| System | Installed Locally | Latest Upstream Stable (2026-12-21) | Primary Repository & Verified Commit SHAs |
| --- | --- | --- | --- |
| **Instill (repo baseline)** | Local worktree `/Users/poconnor/peter_code/instill` | N/A | `https://github.com/AvogadroSG1/instill` (baseline docs & `internal/instill/`) |
| **APM** | `1.0.0` (`/opt/homebrew/Cellar/apm/1.0.0/bin/apm`, `0bed940`) | **`v1.0.0`** (2026-12-18) | `https://github.com/microsoft/apm` — `v1.0.0` = `0bed940a8fc4319254c7b32b29ef09de7eed03cc` |
| **Pi** | `@earendil-works/pi-coding-agent@1.7.0` (`/opt/homebrew/lib/node_modules/@earendil-works/pi-coding-agent`) | **`v1.10.0`** (2026-12-11) | `https://github.com/earendil-works/pi` — `v1.7.0` = `fb0fe823539f6d04850f6e34748c01f01f212e1f`; `v1.10.0` = `23b38e60d3506a7fefc2b31db65e680f4d7a8350` |
| **Oh My Pi (`omp`)** | `19.2.1` (`/opt/homebrew/Cellar/omp/19.2.1/bin/omp`) | **`v19.8.6`** (2026-12-20) | `https://github.com/can1357/oh-my-pi` — `v19.2.1` = `b55cd1bb664d8ab46ddc77f2a34eb47555dbf1ac`; `v19.8.6` = `d2bc257862d32a378efb5d776714949235aa3153` |

*Note on Pi upstream identity:* The installed Pi package (`package.json`) and APM v1.0.0 both target `https://github.com/earendil-works/pi` (`@earendil-works/pi-coding-agent`, author Mario Zechner), which supersedes the older `@mariozechner/*` / `badlogic/pi-mono` package scope (Pi maps legacy `@mariozechner/*` imports to `@earendil-works/*` in `docs/extensions.md:166`) [VERIFIED-SRC].

---

## 2. Original Instill Integration Baseline (What Instill Targeted)

Instill's current codebase was built around **APM 0.39.0** (with backward-compat checks for APM ≤ 0.36) and third-party **`pi-mcp-adapter` 4.0.0**, before APM added a native `pi` target and before Pi shipped built-in MCP (`@earendil-works/pi-mcp`).

1. **Target set & interactive picker (`internal/instill/`):** [VERIFIED-SRC]
   - `DefaultAvailableTargets` (`internal/instill/target_picker.go:13-19`): `codex`, `opencode`, `hermes`, `claude`, `antigravity`.
   - `DetectHarnessTargets` (`internal/instill/project.go:22-52`): detects `.antigravity`, `.claude`, `.codex`, `.cursor`, `.gemini`, `.hermes`, `.kiro`, `.opencode`, `.windsurf`. If **none** exist and `.pi/` exists, it returns `["agent-skills"]` (`project.go:47-49`).
   - `overwriteAllTargets` (`internal/instill/project_overwrite.go:42`): `claude`, `codex`, `copilot`, `cursor`, `gemini`, `grok-build`, `kiro`, `opencode`, `windsurf` (9 targets — **no `pi`**).
   - `overwriteTargetAliases` (`internal/instill/project_overwrite.go:41`): `"agents": "copilot"`, `"agy": "antigravity"`. (In APM v1.0.0, `--target agents` was removed from CLI flags while `vscode` became a deprecated alias for `copilot` — see Section 3.)
2. **Pi treatment in Instill baseline:** [VERIFIED-SRC]
   - `rejectPiTargets` (`internal/instill/targets.go:71-78`) **hard-rejects** `"pi"` in `apm.yml` targets with `"error: pi MCP support is activated by the .pi directory, not apm.yml targets"`, and `normalizeAPMProjectTargets` (`targets.go:80-97`) strips `"pi"` from `manifest.Targets`.
   - Instill writes Pi MCP config directly to **`.pi/mcp-adapter.json`** with a private ownership marker `"_instillManagedServers"` (`internal/instill/mcp_enabled_pi.go:15-22,205-312`) and includes a 1,071-line projection of **`pi-mcp-adapter` 4.0.0**'s config/import/package/plugin loader (`internal/instill/mcp_enabled_pi_sources.go:18-19`), including `PI_MCP_CONFIG_MODE=exclusive`, `httpTransport: "sse"`, and `disabled` flags (`mcp_enabled_pi.go:98-110`).
   - Instill has **zero** awareness of `.omp/` or Oh My Pi.
3. **MCP runtime shapes & paths assumed by Instill (`docs/adr/0009-apm-remote-mcp-shapes-and-overwrite-verification.md`, `internal/instill/project_selection_apply.go:555-565`):** [VERIFIED-SRC]
   - Pinned to APM 0.39.0 `_remote_shapes.py`:
     - `claude`: `.mcp.json` (`mcpServers`), `http` (`type: "http"`, `url`), `sse` (`type: "sse"`, `url`).
     - `codex`: `.codex/config.toml` (`mcp_servers`), `http` (`url`), `sse` **UNSUPPORTED** (pre-reset fail-fast).
     - `opencode`: `opencode.json` (`mcp`), both `http` and `sse` collapsed to `type: "remote"`, `url`.
     - `copilot`: `overwriteMCPRuntimes` still lists `.github/mcp.json`, while ADR 0009 notes follow-up `instill-xq5` that APM 0.39.0 moved Copilot project MCP to workspace-root `.mcp.json` (shared with Claude) and retired `.vscode/mcp.json`.
     - `gemini` (`.gemini/settings.json`), `antigravity` (`.agents/mcp_config.json`, SSE unsupported), `cursor` (`.cursor/mcp.json`), `kiro` (`.kiro/settings/mcp.json`), `vscode` (`.vscode/mcp.json`).
   - Instill manages OpenCode plugin copies directly to `.opencode/plugins/instill-<package>-<file>` (`CONTEXT.md:37-38,58`, `internal/instill/opencode_plugins.go:15-194`) because APM has no OpenCode plugin primitive.
   - Ownership boundary (`docs/adr/0001-manifest-as-permission-ownership-boundary.md`): manifest-driven reconciliation for `settings.local.json` `Skill(...)` entries and `instill-` prefix for `.opencode/plugins/`.

---

## 3. Current Stable APM (`microsoft/apm` v1.0.0, `0bed940`)

### 3.1 Supported Targets, Detection, and Aliases

From `src/apm_cli/core/target_catalog.py` and `src/apm_cli/integration/targets.py` (`v1.0.0`, `0bed940`) [VERIFIED-SRC]:

- **10 auto-detected targets included in `--target all` (`in_all=True`, `AUTO_DETECT_ORDER`):**
  `copilot` (`.github`), `claude` (`.claude` / `CLAUDE.md`), `cursor` (`.cursor` / `.cursorrules`), `opencode` (`.opencode`), `codex` (`.codex`), `gemini` (`.gemini` / `GEMINI.md`), `windsurf` (`.windsurf`), `kiro` (`.kiro`), `grok-build` (`.grok`), **`pi` (`.pi/`)**.
- **Explicit-only stable targets (`explicit_only=True`, never auto-detected, excluded from `all`):**
  `agent-skills` (`.agents/skills/` only), `antigravity` (alias `agy`), `hermes`, `grok-bot`.
- **MCP-only target:** `intellij` (user-scope MCP only; uses `copilot` primitive profile).
- **Experimental targets (feature-flagged, excluded from `all`):** `copilot-app`, `copilot-cowork`, `grok-cloud`, `openclaw`.
- **Target alias changes in v1.0.0:**
  - `vscode` is a **deprecated alias** canonicalized to `copilot` (`target_catalog.py:72`) — it has no `.vscode/mcp.json` destination; project MCP lands in workspace-root `.mcp.json` [VERIFIED-SRC].
  - `--target agents` was **removed** from CLI flags and `apm config` in v1.0.0 (`target_catalog.py:100-127`); only legacy singular `target:` in `apm.yml` still accepts it [VERIFIED-SRC].
- **Oh My Pi (`omp` / `oh-my-pi`) support in APM v1.0.0:**
  - **[UNSUPPORTED]** APM v1.0.0 has **no** `omp` or `oh-my-pi` target, alias, detector, or adapter (`target_catalog.py`, `targets.py`, full repo code search for `oh-my-pi` / `omp` returned zero target references) [VERIFIED-SRC].
  - **[VERIFIED-CLI]** Running `apm targets` in a directory containing only `.omp/` marks all 10 targets `inactive` (and `active_targets()` falls back to `[copilot]` if no target is declared and nothing is detected, `targets.py:1750-1752`).

### 3.2 What APM v1.0.0 Renders, Installs, Compiles, and Prunes for `pi`

Qualified by APM upstream against **Pi 1.6.0** (`docs/src/content/docs/reference/targets-matrix.md`, `src/apm_cli/integration/targets.py:1219-1250`, `src/apm_cli/integration/user_root_paths.py:39-42,67-73`) [VERIFIED-SRC]:

| Artifact Kind | Project Scope (`apm install --target pi`) | Global/User Scope (`apm install -g --target pi`) | Notes & Evidence |
| --- | --- | --- | --- |
| **Target detection** | `.pi/` directory exists (`detect_by_dir=True`, `in_all=True`) | `~/.pi/agent/` (or `$PI_CODING_AGENT_DIR`, must be absolute, verbatim untrimmed) exists | `target_catalog.py:293-297`, `targets.py:1231-1233`, `user_root_paths.py:67-73`; confirmed by `apm targets` [VERIFIED-SRC] [VERIFIED-CLI] |
| **Skills** | `.agents/skills/<name>/SKILL.md` (`deploy_root=".agents"`; `--legacy-skill-paths` moves to `.pi/skills/`) | `~/.pi/agent/skills/<name>/SKILL.md` (or `$PI_CODING_AGENT_DIR/skills/`; overrides `deploy_root`) | `targets.py:1226-1236,1407-1433`; confirmed by `apm install` & `apm install -g` [VERIFIED-SRC] [VERIFIED-CLI] |
| **Prompts / Commands** | `.pi/prompts/<name>.md` (from `.apm/prompts/*.prompt.md` via `claude_command` transformer) | `~/.pi/agent/prompts/<name>.md` (or `$PI_CODING_AGENT_DIR/prompts/`) | `targets.py:1225`, `command_integrator.py:114-121`. `command_inputs=""` so `${input:name}` is **not** translated; kept verbatim with `[!]` warning [VERIFIED-SRC] [VERIFIED-CLI] |
| **Instructions** | Compile-only (`compile_family="agents"`): `apm compile` emits `AGENTS.md` | `apm compile -g` (global compile family `"agents"`) | `target_catalog.py:424-430`; confirmed by `apm compile` [VERIFIED-SRC] [VERIFIED-CLI] |
| **Agents / Subagents** | **Not supported** — skipped with `[!]` warning | **Not supported** — skipped with `[!]` warning | Not in `KNOWN_TARGETS["pi"].primitives`; confirmed by `apm install` [UNSUPPORTED] [VERIFIED-CLI] |
| **Lifecycle Hooks** | **Not supported** — skipped with `[!]` warning | **Not supported** — skipped with `[!]` warning | Not in `KNOWN_TARGETS["pi"].primitives`; confirmed by `apm install` [UNSUPPORTED] [VERIFIED-CLI] |
| **Pi Extensions (`.ts`/`.js`)** | **Not supported** — APM has no `extensions` primitive | **Not supported** | No extension integrator exists in `src/apm_cli/integration/` [UNSUPPORTED] [VERIFIED-SRC] |
| **Plugins (native registration)** | **Not supported** (`native_plugin_settings=None`, `hosts_agent_plugins=False`); APM never writes `.pi/settings.json` or `trust.json` | **Not supported** | `targets.py:1220-1250`, `targets-matrix.md` ("APM never writes Pi's `trust.json` or `settings.json`") [UNSUPPORTED] [VERIFIED-SRC] |
| **MCP Servers** | `.pi/mcp.json` (`mcpServers` key), opt-in: written **only** if `.pi/` exists (`KiroClientAdapter.update_config` gate) | `~/.pi/agent/mcp.json` (or `$PI_CODING_AGENT_DIR/mcp.json`) | `adapters/client/pi.py`, `targets.py:1242-1249`, `adapters/client/kiro.py:56-68`; confirmed [VERIFIED-SRC] [VERIFIED-CLI] |
| **LSP Servers** | **Not supported** (APM writes LSP only for `claude`, `copilot`, `opencode`) | **Not supported** | `docs/src/content/docs/reference/targets-matrix.md` [UNSUPPORTED] [DOC] |
| **Uninstall / Pruning** | `apm uninstall <pkg>` removes lockfile-tracked `.agents/skills/<name>/` and `.pi/prompts/<name>.md`; stale MCP cleanup removes unmodified APM-fingerprinted `.pi/mcp.json` entries | Same under `~/.pi/agent/` via user lockfile | Confirmed `apm uninstall` [VERIFIED-CLI]; stale MCP lifecycle in `tests/integration/test_mcp_stale_removal_ownership_lifecycle.py` [VERIFIED-SRC] |

#### Critical APM v1.0.0 Pi MCP Rendering Details (`pi.py`, `kiro.py`, `mcp_json_values.py`, `mcp_env_reference.py`)

Verified from source AND isolated `apm install` run [VERIFIED-SRC] [VERIFIED-CLI]:
1. **Allowed server keys:** Only `("command", "args", "env", "cwd", "type", "url", "headers")` are written (`targets.py:1247`); other keys (e.g., Pi's `exposure`, `toolExposure`, `timeout`, `oauth`, `description`, or `disabled`/`enabled`) are stripped by `encode_mcp_server` unless specifically set (`disabled` is stripped by `allowed_keys` on `pi`, though `configure_mcp_server` sets `server_config["disabled"] = True` AFTER `_format_server_config` if `enabled=False` — note Pi uses `"enabled": false`, NOT `"disabled": true`! See Section 4.4 & Section 7!).
2. **Transports:** `stdio` and Streamable HTTP (`url`, no `type` key emitted). **SSE is explicitly refused** (`url_keys={TRANSPORT_STREAMABLE_HTTP: "url", TRANSPORT_SSE: UNSUPPORTED}`, `adapters/client/pi.py:24-30`), skipped with `[!]` warning and not claimed in `apm.lock.yaml`.
3. **Static `env` values are REWRITTEN to `${KEY}` placeholders (`keep_literals=False`):**
   - `ENV_REFERENCES[("pi", "project"|"user")]` sets `keep_literals=False` (`mcp_env_reference.py:141-153`).
   - **[VERIFIED-CLI]** Authoring `env: { STATIC_KEY: debug, SECRET_KEY: "${MY_SECRET}" }` in `apm.yml` caused `apm 1.0.0` to write:
     `"STATIC_KEY": "${STATIC_KEY}", "SECRET_KEY": "${MY_SECRET}"` into `.pi/mcp.json`!
   - Static literal values in `env` are **lost** on Pi (unlike Claude/OpenCode, which set `keep_literals=True`).
4. **Literal `$` escaping:** `literal_dollar="$$"` (`mcp_env_reference.py:147`). In `env` and `headers`, literal `$` outside `${VAR}` is escaped to `$$` (verified: `"cost-$5"` rendered as `"cost-$$5"` in `.pi/mcp.json`) [VERIFIED-CLI].
5. **Refusals:** APM refuses to write a server for Pi when:
   - Server name does not match `^[A-Za-z0-9_-]+$` (`mcp_env_reference.py:148`).
   - Server name differs from an existing server in `mcp.json` only by `-` vs `_` (`name_equivalent=("-", "_")`, `targets.py:1248`, `mcp_json_values.py:55-68`).
   - Any `env` or `headers` value (or dependency value) starts with `!` (`exec_prefix="!"`, `mcp_env_reference.py:146`).
   - A `${VAR}` placeholder appears in a field Pi does not expand (`command`, `args`, `cwd`, `url` — `fields=("env", "headers")`, `mcp_json_values.py:47-51`), or a registry argument variable is secret/env-sourced (`refuses_argument_variables=True`).
6. **Project trust reminder:** Every project install prints `[i] Pi loads .agents/skills, .pi/prompts and .pi/mcp.json only after you trust this project (pi --approve, or accept Pi's trust prompt).` (`targets.py:1238-1241`).

### 3.3 Relevant APM v1.0.0 Behavior for Claude, Codex, OpenCode, and Copilot

From `targets.py`, `adapters/client/{claude,codex,opencode,copilot_project}.py`, `_remote_shapes.py`, and `mcp_env_reference.py` [VERIFIED-SRC]:

- **Claude (`claude`):**
  - Skills: `.claude/skills/<name>/SKILL.md` (does **not** converge to `.agents/skills/`).
  - Commands: `.claude/commands/<name>.md` (`command_inputs="named"`). Agents: `.claude/agents/<name>.md`. Instructions: path-scoped -> `.claude/rules/<name>.md`; always-on -> `AGENTS.md` + `CLAUDE.md` importing `@AGENTS.md`. Hooks: merged into `.claude/settings.json`.
  - Native plugins: declared in `.claude/settings.json`.
  - MCP: `.mcp.json` (project, opt-in when `.claude/` exists) and `~/.claude.json` or `$CLAUDE_CONFIG_DIR/.claude.json` (user). Supports `stdio`, `http` (`type: "http"`), `sse` (`type: "sse"`). Preserves `${VAR}` and `${VAR:-default}` across all 5 fields (`keep_literals=True`). Rewrites `.agents/skills/<name>/...` launcher commands to `.claude/skills/<name>/...` when the Claude skill copy exists (`claude.py:219-233`).
- **Copilot (`copilot`, deprecated alias `vscode`):**
  - **Shared `.mcp.json` with Claude!** `CopilotProjectClientAdapter` (`copilot_project.py:47-105`) writes workspace-root `.mcp.json` (no marker dir required when `copilot` is active) using Claude's identical entry shape (`type: stdio/http/sse`, `${VAR}`). User MCP: `$COPILOT_HOME/mcp-config.json`.
  - Skills: `.agents/skills/<name>/SKILL.md`. Prompts: `.github/prompts/`. Agents: `.github/agents/`. Hooks: `.github/hooks/*.json`. Native plugins: `.github/copilot/settings.json` (`hosts_agent_plugins=True`).
- **Codex (`codex`):**
  - Skills: `.agents/skills/<name>/SKILL.md` (project) / `~/.agents/skills/<name>/SKILL.md` (user, even when `CODEX_HOME` relocates `~/.codex`).
  - Agents: `.codex/agents/<name>.toml`. Hooks: `.codex/hooks.json`. Instructions: `AGENTS.md` only. No prompts/commands.
  - MCP: `.codex/config.toml` / `$CODEX_HOME/config.toml` (`[mcp_servers.*]`). Supports `stdio` and `http` (`url`); **SSE is UNSUPPORTED**. Uses `FORWARD_BY_NAME` (`env_vars`, `env_http_headers`, `bearer_token_env_var`); skips project servers with env refs in `args` or non-same-name `env` refs.
- **OpenCode (`opencode`):**
  - Skills: `.agents/skills/<name>/SKILL.md` (project) / `~/.agents/skills/<name>/SKILL.md` (user — deliberately skips `~/.config/opencode/skills/` to avoid double-load).
  - Agents: `.opencode/agents/<name>.md`. Commands: `.opencode/commands/<name>.md` (`command_inputs="positional"`). Instructions: `AGENTS.md` (user: `$XDG_CONFIG_HOME/opencode/AGENTS.md` with `applyTo` retained).
  - Hooks & OpenCode `.ts`/`.js` plugins: **not supported by APM**.
  - MCP: `opencode.json` (project, opt-in when `.opencode/` exists) / `$XDG_CONFIG_HOME/opencode/opencode.json` (user). Supports v1 (`mcp.<name>`, `enabled`) and auto-detects v2 (`mcp.servers.<name>`, `disabled: true`). Translates env refs to `{env:VAR}` (`keep_literals=True`). Remote `http` and `sse` both emit `type: "remote"`, `url` — marked `verified=False` in `UNVERIFIED_REMOTE_SHAPES` (`_remote_shapes.py:217-225,253`) [UNVERIFIED].

---

## 4. Pi (`earendil-works/pi` v1.7.0 installed; v1.10.0 latest stable)

All paths/behaviors below were verified directly in installed `@earendil-works/pi-coding-agent@1.7.0` (`dist/` + `docs/` + `@earendil-works/pi-mcp@1.7.0`) and cross-checked against `v1.7.0...v1.10.0` upstream releases [VERIFIED-SRC].

**Delta between installed v1.7.0 and latest v1.10.0 (relevant to integration):** [DOC] [VERIFIED-SRC]
- **v1.8.0 (2026-12-03):** Added stateless MCP `2026-07-28` negotiation (`"protocol": "2026-07-28"` optional in `mcp.json`), published `https://pi.dev/schemas/mcp.schema.json`, and updated `cross-spawn` so Windows MCP `command` cannot embed args.
- **v1.9.0 (2026-12-09):** Fixed `pi update` installing a duplicate project copy for `autoload: false` project package filters; fixed stdio wrapper cleanup.
- **v1.10.0 (2026-12-11):** Fixed duplicate `AGENTS.md` / extension loading via symlinks or Windows case differences; codemode pending namespaces for MCP. No changes to skill/extension/MCP file paths or transport support (`v1.7.0...v1.10.0` diff showed zero changes to `packages/coding-agent/docs/{mcp,skills,packages,configuration,settings,extensions}.md` except v1.8.0 protocol/schema additions).

### 4.1 Project Trust Gate (`docs/security.md`, `dist/core/trust-manager.js`)

Pi enforces a **project trust boundary** (`~/.pi/agent/trust.json`) [VERIFIED-SRC] [VERIFIED-CLI]:
- **Trust-gated project resources** (`docs/security.md:37-43`): `.pi/settings.json`, `.pi/mcp.json`, `.pi/{extensions,skills,prompts,themes}`, `.pi/{SYSTEM,APPEND_SYSTEM}.md`, and **project `.agents/skills`** (cwd and ancestors).
- **Not trust-gated:** `AGENTS.override.md`, `AGENTS.md`, `CLAUDE.md` (and `sessionDir` lookup).
- **Important CLI detail [VERIFIED-CLI]:** Standalone `pi mcp list --json` requires an already-saved trust decision in `~/.pi/agent/trust.json`; it rejects `--approve` (`Unknown option --approve`) and ignores `defaultProjectTrust: "always"` in `~/.pi/agent/settings.json`, reporting `.pi/mcp.json` ignored until Pi trusts the project. Interactive/session `pi --approve` trusts for one invocation; `/trust` persists to `~/.pi/agent/trust.json`.

### 4.2 Skills Discovery & Precedence (`dist/core/package-manager.js:71-85,306-323,2186-2242`, `dist/core/skills.js:121-403`)

- **Discovery paths & precedence order** (first loaded wins on name collision; identical `realpath` deduplicated silently; differing same-name skills emit a collision diagnostic and keep the winner — **no namespacing**): [VERIFIED-SRC]
  1. Project `settings.json` explicit `skills` paths (`rank 0`, trust-gated)
  2. Project auto-discovered (`rank 1`, trust-gated):
     - `<cwd>/.pi/skills/` (recursive for `*/SKILL.md`, plus direct root `*.md` with description)
     - `<cwd>/.agents/skills/` walking upward through ancestors to `.git` root (excluding `~/.agents/skills`)
  3. User `settings.json` explicit `skills` paths (`rank 2`)
  4. User auto-discovered (`rank 3`):
     - `$PI_CODING_AGENT_DIR/skills/` (default `~/.pi/agent/skills/`)
     - `~/.agents/skills/`
  5. Package skills (`rank 4`, from `settings.json` `packages`)
- **Validation:** Requires non-empty `description` frontmatter (`skills.js:252-254`). Respects `.gitignore`, `.ignore`, `.fdignore` (`skills.js:12`). Supports `disable-model-invocation: true`. Does **not** read `.claude/skills/`, `.omp/skills/`, `.codex/skills/`, or `.opencode/skills/` [VERIFIED-SRC].

### 4.3 Pi Extensions, Lifecycle Hooks, and Native Package Installer (`docs/extensions.md`, `docs/packages.md`, `docs/cli.md`)

- **No separate JSON shell-hook system:** Pi models lifecycle interception exclusively via **TypeScript/JavaScript extensions** loaded in-process via `jiti` (`docs/extensions.md:5,211`), subscribing to events via `pi.on(...)` (`session_start`, `tool_call`, `tool_result`, `before_agent_start`, `input`, `context`, `resources_discover`, `project_trust`, etc.) [VERIFIED-SRC] [DOC].
- **Extension auto-discovery locations** (`docs/extensions.md:129-136`):
  - Project (trust-gated): `.pi/extensions/*.{ts,js}`, `.pi/extensions/*/index.{ts,js}`, `.pi/extensions/*/package.json` (`pi.extensions`).
  - User: `~/.pi/agent/extensions/...` (same 1-level layout; honors `PI_CODING_AGENT_DIR`).
  - Explicit paths in `settings.json#extensions` (supports `!glob`, `+path`, `-path`, and `builtin:mcp`/`builtin:codemode`/`builtin:tool-search`/`builtin:llama.cpp`).
- **Native package installer (`pi install` / `pi remove` / `pi update` / `pi list` / `pi config`):** [DOC]
  - **Sources:** `npm:@scope/pkg[@version]`, `git:github.com/org/repo[@ref]` (or `https://...`), local path `./dir` or `./ext.ts`.
  - **Scope & state files:**
    - Global (default): writes `packages` array in `~/.pi/agent/settings.json` (npm packages installed into Pi's npm dir; git repos cloned and reconciled).
    - Project (`-l` / `--local`): writes `packages` array in `.pi/settings.json` (trust-gated). Project entry replaces global entry with same identity (npm package name, git URL without ref, or resolved local path); with `autoload: false` it acts as a filtering delta (`docs/packages.md:147-151`).
    - Ephemeral: `pi -e <source>` caches under `~/.pi/agent/tmp/extensions/` without modifying settings.
  - **Pinning semantics (`docs/packages.md:42`):** Versioned npm specs (`@1.2.3`) and git tags/commits (`@v1`, `@<sha>`) are **pinned**; `pi update --extensions` reconciles the checkout without moving a pinned ref. Unversioned specs advance.
  - **Removal semantics (`docs/cli.md:260-305`):** `pi remove <source>` (alias `pi uninstall <source>`, `-l` for project) removes the package and its `settings.json` entry.
  - **Package format (`docs/packages.md:48-77`):** Conventional `extensions/`, `skills/`, `prompts/`, `themes/` directories or explicit `package.json#pi` manifest. Host packages (`@earendil-works/pi-*`, `typebox`) must be `peerDependencies: "*"` (legacy `@mariozechner/*` and `@sinclair/typebox` are mapped by Pi's loader).

### 4.4 MCP in Pi (`@earendil-works/pi-mcp`, `dist/extensions/mcp/{config,runtime}.js`, `docs/mcp.md`)

1. **Built-in vs adapter:** Pi 1.7.0+ (and 1.6.0+ per APM's qualification) has **native built-in MCP** (`builtin:mcp`, backed by `@earendil-works/pi-mcp`) [VERIFIED-SRC].
   - **Replacement rule (`docs/mcp.md:268`):** If any installed extension registers `/mcp` (such as third-party **`pi-mcp-adapter`**), Pi disables built-in MCP for sessions and stops reading `mcp.json` in sessions (shell `pi mcp` commands always use built-in).
2. **Config files & discovery precedence (`dist/extensions/mcp/config.js:103-115`):** [VERIFIED-SRC] [VERIFIED-CLI]
   - Reads **ONLY** two files:
     1. `<agentDir>/mcp.json` (default `~/.pi/agent/mcp.json`, or `$PI_CODING_AGENT_DIR/mcp.json`) — loaded first.
     2. `<cwd>/.pi/mcp.json` (only when `projectTrusted === true`) — loaded second, **replaces** a same-name global server.
   - **Partial project override:** A project entry without `command`, `url`, or `type` overrides only `enabled`, `exposure`, and `toolExposure` of the global server (`config.js:38,63-79`).
   - **Extension-registered servers (`pi.registerMcpServer`):** Lowest precedence; any `mcp.json` entry of the same name overrides them (`dist/extensions/mcp/index.js:190-245`).
   - **Does Pi read workspace-root `.mcp.json` natively?** **[UNSUPPORTED] NO.** Verified in `dist/extensions/mcp/config.js:103-109` and empirically via `pi mcp list --json` [VERIFIED-SRC] [VERIFIED-CLI]. (Pi's `docs/mcp.md:104-113` explicitly documents manual migration from Claude/Cursor/VS Code/Codex/OpenCode into `mcp.json`.)
3. **Transports:**
   - `stdio` (`command`, `args`, `env`, `cwd`; leading `~/` expanded in `command`, `args`, `cwd`).
   - Streamable HTTP (`url`, optional `type: "http"` or `"streamable-http"`, `headers`, `oauth`, `auth` — note `auth` is **forbidden in project `.pi/mcp.json`**, `config.js:92-95`).
   - **Legacy SSE (`type: "sse"`): [UNSUPPORTED] explicitly rejected** in `validateMcpServerConfig` (`@earendil-works/pi-mcp/dist/config.js:34-36`) [VERIFIED-SRC].
4. **Env/header expansion (`dist/core/resolve-config-value.js:21-96`, `dist/extensions/mcp/runtime.js:53-73`):** [VERIFIED-SRC]
   - Applied **ONLY** to `env` values, `headers` values, and `oauth.clientSecret` — **NOT** `command`, `args`, `cwd`, or `url` (which only expand leading `~/`).
   - Supports `${VAR}`, `$VAR`, `$$` (literal `$`), `$!` (literal `!`), and whole-value `!shell command` execution. **Does NOT support `${VAR:-default}`** (colons/hyphens fail `ENV_VAR_NAME_RE = /^[A-Za-z_][A-Za-z0-9_]*$/`, leaving the token literal!). Missing env vars throw at transport creation (`resolveConfigValueOrThrow`).
5. **Naming & disable key:**
   - Server names must match `/^[A-Za-z0-9_-]+$/`. Names differing only in `-` vs `_` collide and the second is rejected (`config.js:87-91`).
   - Native disable key is **`"enabled": false`** (`@earendil-works/pi-mcp/dist/config.js:53`, `docs/mcp.md:69`), **NOT** `"disabled": true` (which Pi ignores because `validateMcpServerConfig` passes through unknown fields without acting on `disabled`).
6. **Native MCP CLI:** `pi mcp add|remove|list|login|logout` (`-l` / `--local` for `.pi/mcp.json`).

---

## 5. Oh My Pi (`can1357/oh-my-pi` v19.2.1 installed; v19.8.6 latest stable)

All source paths below were verified in `can1357/oh-my-pi` at `v19.8.6` (`d2bc257862d32a378efb5d776714949235aa3153`), with explicit checks against installed `v19.2.1` (`b55cd1bb664d8ab46ddc77f2a34eb47555dbf1ac`) and isolated `/tmp` CLI runs on `omp 19.2.1` [VERIFIED-SRC] [VERIFIED-CLI].

**Major provider delta between installed `v19.2.1` and latest `v19.8.6` (`src/discovery/index.ts`):** [VERIFIED-SRC]
- `v19.2.1` imported `cline`, `cursor`, `gemini`, `github`, `vscode`, `windsurf` discovery providers and had `enableUserSource`/`disableUserSource` for foreign home directories.
- **`v19.8.6` removed all six of those providers** (`cline`, `cursor`, `gemini`, `github`, `vscode`, `windsurf`) and **stopped reading other tools' user-level home directories** (`~/.claude`, `~/.codex`, `~/.config/opencode` are never read; `docs/mcp-config.md:31`, `docs/skills.md:117`).
- **Neither `v19.2.1` nor `v19.8.6` has a `.pi/` discovery provider** (`SOURCE_PATHS` in `src/discovery/helpers.ts:44-49` contains only `native` [`.omp`], `claude` [`.claude`], `codex` [`.codex`], `opencode` [`.opencode`]) [VERIFIED-SRC].

### 5.1 Config Roots & Env-Var Overlap with Pi (`packages/utils/src/dirs.ts`)

- Default project root: `.omp/` (`CONFIG_DIR_NAME = ".omp"`, `dirs.ts:32`).
- Default user root: `~/.omp/agent/` (or `~/.omp/profiles/<name>/agent/` when `omp --profile <name>` / `OMP_PROFILE` / `PI_PROFILE` is active; optional XDG data/state/cache split via `omp config init-xdg`).
- **Shared environment variables with Pi (`dirs.ts:4,297-299`, `docs/mcp-config.md:21`, `docs/extension-loading.md:35`):** [VERIFIED-SRC] [DOC]
  - `PI_CONFIG_DIR` overrides the home config directory name (default `.omp`).
  - **`PI_CODING_AGENT_DIR`** overrides OMP's default-profile user agent directory — the **exact same env var** Pi and APM v1.0.0 use for Pi's user root (`~/.pi/agent`)! (Named OMP profiles ignore `PI_CODING_AGENT_DIR`.)

### 5.2 Skills Discovery & Precedence (`docs/skills.md`, `src/discovery/{builtin,agents,claude,codex,opencode,skillshare,claude-plugins,omp-plugins,agent-plugins}.ts`)

- **Layout:** **Non-recursive**, strictly one level `<skills-root>/<skill-name>/SKILL.md` (`docs/skills.md:25-44`). Nested `<root>/group/<skill>/SKILL.md` is ignored (unlike Pi, which recurses).
- **Provider priority order (descending, higher wins bare name; differing same-name copies are NOT dropped — lower-priority copies are kept under `<namespace>/<name>`! Identical copies collapse silently):** [VERIFIED-SRC] [VERIFIED-CLI]
  1. `native` (priority **100**): `<ancestor>/.omp/skills/` (walking up from cwd to repo root, excluding `$HOME`) -> `<agentDir>/skills/` (`~/.omp/agent/skills/`). Requires `description`.
  2. `skillshare` (priority **95**): skills pinned in `.omp/skills.lock.json` / `<agentDir>/skills.lock.json` unpacked under `~/.omp/skillshare/@scope/name/<version>/`.
  3. `omp-plugins` (priority **90**): `skills/` bundled in extension packages (`extensions:`, `-e`, `~/.omp/plugins/node_modules`). Requires `description`.
  4. `claude` (priority **80**): `<ancestor>/.claude/skills/` (project walk-up only; `~/.claude/skills` is **never** read).
  5. `agent-plugins` (priority **75**): portable Agent Plugins packages with root `plugin.json` (`skills/<name>/SKILL.md`, strict Agent Skills validation).
  6. Priority **70** group (in registration order):
     - `claude-plugins` (installed marketplace plugins / `--plugin-dir`)
     - `agents`: `<ancestor>/.agent/skills/` & `<ancestor>/.agents/skills/` (project walk-up) -> `~/.agent/skills/` & `~/.agents/skills/` (user)
     - `codex`: `<cwd>/.codex/skills/` (project only; `~/.codex/skills` never read)
  7. `opencode` (priority **55**): `<cwd>/.opencode/skills/` (project only; `~/.config/opencode/skills` never read).
  8. `omp-managed` (priority **5**): `~/.omp/agent/managed-skills` (auto-learn).
  - *Post-pass:* `skills.customDirectories` (non-recursive) overrides default provider bare names (re-namespacing displaced providers) [DOC].
- **Does OMP read `.pi/skills/` or `~/.pi/agent/skills/`?** **[UNSUPPORTED] NO** (unless `PI_CODING_AGENT_DIR` is explicitly pointed at `~/.pi/agent`). Empirically confirmed via `omp skill list --json` in isolated `/tmp`: with `dup-skill` in all four dirs (`.pi/skills`, `.agents/skills`, `~/.pi/agent/skills`, `~/.agents/skills`), OMP loaded **only** `.agents/skills/dup-skill` (bare) and `~/.agents/skills/dup-skill` (`agents/dup-skill`), ignoring both `.pi/` directories [VERIFIED-CLI].

### 5.3 Extensions, Hooks, Plugins, and Native Installers (`docs/extension-loading.md`, `docs/hooks.md`, `docs/plugin-manager-installer-plumbing.md`)

- **Extension auto-discovery (`docs/extension-loading.md:27-39`):** [DOC]
  - Native provider only: `<cwd>/.omp/extensions` (cwd-only, no ancestor walk), `<agentDir>/extensions/` (`~/.omp/agent/extensions`), plus `extensions` array in `config.yml`/`config.yaml` and legacy `settings.json`, plus installed plugin manifests (`package.json#omp.extensions` with fallback to `package.json#pi.extensions`).
  - **`.pi/extensions/` is explicitly NOT auto-discovered** (`docs/extension-loading.md:39`: *"Legacy `.pi` is still accepted in package manifests (`pi.extensions`) and project override lookup, but `.pi/extensions` is not a native root here."*).
- **Pi extension runtime compatibility (`legacy-pi-compat.ts`):** [DOC]
  - Bun `onLoad` hook rewrites `@mariozechner/*`, **`@earendil-works/*`**, and `@sinclair/typebox` imports onto OMP's host-bundled copies/shims (`docs/extension-loading.md:260-266`). So Pi extensions distributed via `omp plugin install` or placed in `.omp/extensions/` (or `package.json#pi.extensions`) are supported through compatibility shims, though full API parity for every Pi 1.10 extension API is not guaranteed [UNVERIFIED for arbitrary third-party Pi extensions].
- **Lifecycle hooks (`docs/hooks.md`):** [VERIFIED-SRC] [DOC]
  - Default runtime merges JS/TS hook factories into `ExtensionRunner` (`--hook` aliases `--extension`).
  - Native auto-discovery scans **only** `<cwd>/.omp/hooks/pre/*.{ts,js}`, `<cwd>/.omp/hooks/post/*.{ts,js}`, and `<agentDir>/hooks/{pre,post}/*.{ts,js}` (files directly under `hooks/` are ignored).
  - **Claude Code JSON shell hooks (`.claude/settings.json` `PreToolUse`/`PostToolUse` or `hooks.json`): [UNSUPPORTED]** `src/discovery/claude.ts` registers no `hook` provider, `src/discovery/claude-plugins.ts:394-405` scans only `hooks/pre/` and `hooks/post/` script files, and repo search for `PreToolUse` / `hooks.json` in `can1357/oh-my-pi` found zero hook-loader references [VERIFIED-SRC].
- **Native installers, pinning, and removal (`docs/plugin-manager-installer-plumbing.md`, `omp plugin --help`, `omp skill --help`):** [VERIFIED-SRC] [VERIFIED-CLI] [DOC]
  1. **Plugins (`omp plugin`):**
     - `omp plugin install <spec>` (npm, git incl. `github:u/r#ref` and Pi-style `git:github.com/u/r`, local path -> `link`, or `name@marketplace`).
     - Uses embedded Bun (`BUN_BE_BUN=1`); **npm/git/link installs are user-scoped ONLY** (`~/.omp/plugins/{package.json,bun.lock,node_modules,omp-plugins.lock.json}` — `--scope` is ignored with a warning for npm/git/link!).
     - **Marketplace plugins** (`name@marketplace`) support **both** user (`~/.omp/plugins/installed_plugins.json`) and project (`<anchor>/.omp/plugins/installed_plugins.json` + `node_modules` symlink + `omp-plugins.lock.json`) scopes; project enabled plugins shadow user plugins.
     - Project-local overrides: `.omp/plugin-overrides.json` (read-only disable/feature/settings overrides).
     - **Pinning/Update/Removal:** npm/git deps live in `~/.omp/plugins/package.json` + `bun.lock`; `omp plugin upgrade <name>` advances npm to latest and re-resolves recorded git ref while preserving enablement/features; `omp plugin uninstall <name>` runs `bun uninstall`, deletes `node_modules/<name>`, and removes lockfile state.
  2. **Skills (`omp skill`, Skillshare registry `skills.omp.sh`):**
     - `omp skill install [-g] @scope/name[@range]`, `update`, `uninstall`, `list`, `import`.
     - Pins versions + integrity hashes in project `.omp/skills.lock.json` or user `<agentDir>/skills.lock.json`, unpacked into `~/.omp/skillshare/@scope/name/<version>/` (`src/discovery/skillshare.ts:1-60`).

### 5.4 MCP in Oh My Pi (`docs/mcp-config.md`, `docs/mcp-protocol-transports.md`, `src/discovery/{builtin,claude,codex,opencode,mcp-json}.ts`)

1. **Native reading of project `.mcp.json`?** **YES — natively**, via the `mcp-json` fallback provider (`src/discovery/mcp-json.ts:171-193`) reading `<cwd>/mcp.json` then `<cwd>/.mcp.json` at **priority 5** (lowest) [VERIFIED-SRC].
2. **Full 7-tier MCP discovery & collision precedence (descending; first wins; no cross-provider field merge except within OpenCode layers):** [VERIFIED-SRC] [DOC]
   1. `native` (priority **100**): `.omp/mcp.json` -> `.omp/.mcp.json` -> `<agentDir>/mcp.json` -> `<agentDir>/.mcp.json` (active profile user dir; honors `PI_CODING_AGENT_DIR` in default profile).
   2. `omp-plugins` (priority **90**): enabled OMP extension packages (`mcp.json`/`.mcp.json`).
   3. `claude` (priority **80**): `<cwd>/.claude/.mcp.json` -> `<cwd>/.claude/mcp.json` (first file with servers wins; note **not** root `.mcp.json`, and `~/.claude.json` is never read).
   4. `agent-plugins` (priority **75**): portable Agent Plugins (`plugin.json` + root `mcp.json`).
   5. `claude-plugins` & `codex` (priority **70**): installed marketplace plugin `.mcp.json` AND `<cwd>/.codex/config.toml` (`[mcp_servers.*]`, project only).
   6. `opencode` (priority **55**): `<cwd>/opencode.json` -> `opencode.jsonc` -> `.opencode/opencode.json` -> `.opencode/opencode.jsonc` (deep-merged across those 4 layers; supports `{env:VAR}` and `{file:path}`).
   7. `mcp-json` (priority **5**): `<cwd>/mcp.json` -> `<cwd>/.mcp.json` (project root fallback).
   - **Endpoint dedup:** A differently named server from a lower-priority provider is **also shadowed** if its transport, endpoint/command inputs, auth, and `requestIdFormat` match a higher-priority server (`docs/mcp-config.md:578`).
   - **User overrides:** Active-profile user `disabledServers` (highest-precedence denylist) and `enabledServers` (force-enable allowlist, overridden by `disabledServers`). `mcp.enableProjectConfig: false` drops all project sources before dedup.
   - **Silent/built-in filters:** OMP silently drops recognized browser-automation MCP servers (`playwright`, `puppeteer`, `browserbase`, etc.) when `browser.enabled` + Eval are active (`docs/mcp-config.md:614-620`) and drops Codex's `node_repl` when Eval JS is active (`docs/mcp-config.md:480-494`).
   - **Does OMP read `.pi/mcp.json`?** **[UNSUPPORTED] NO.** Neither `builtin.ts` nor any other discovery provider reads `<cwd>/.pi/mcp.json` [VERIFIED-SRC].
3. **Transports (`docs/mcp-config.md:190-275`, `docs/mcp-protocol-transports.md`):** [DOC]
   - **`stdio`**, **Streamable HTTP (`type: "http"`, both modern `2026-07-28` and legacy `2025-11-25`)**, AND **legacy HTTP+SSE (`type: "sse"`, `2024-11-05`)** are all supported!
   - Discovery infers `http` for URL-only entries and `stdio` for command entries; direct writer/validator requires explicit `type` (`stdio`/`http`/`sse`).
4. **Env/header expansion (`docs/mcp-config.md:411-460`):** [VERIFIED-SRC] [DOC]
   - **Discovery-time:** `${VAR}` and `${VAR:-default}` expanded recursively across `command`, `args`, `env`, `cwd`, `url`, `headers`, `auth`, `oauth` in OMP-native and root `mcp.json`/`.mcp.json` (unresolved placeholders stay literal). OpenCode provider expands `{env:VAR}` and `{file:path}`. Codex provider merges `env_vars`, `env_http_headers`, `bearer_token_env_var`.
   - **Pre-connect (on `env` and `headers`, except Agent Plugins):**
     1. Leading `!command` executes via shell in project dir (10s timeout, cached, re-run on 401/403).
     2. Otherwise, if the **entire string value** matches a non-empty environment variable name (e.g. `"FOO": "FOO"`), OMP substitutes that env var's value; else uses literal string.
   - *Note:* OMP does **not** document `$$` literal-dollar unescaping (unlike Pi's `resolve-config-value.js`).

---

## 6. Cited Per-Harness Integration Matrix (APM v1.0.0 vs Harnesses)

| Dimension | **Pi** (`1.7.0` / `1.10.0`) | **Oh My Pi** (`19.2.1` / `19.8.6`) | **Claude Code** (via APM v1.0.0) | **Codex CLI** (via APM v1.0.0) | **OpenCode** (via APM v1.0.0) |
| --- | --- | --- | --- | --- | --- |
| **APM v1.0.0 target** | **`pi`** (`in_all=True`, auto-detected by `.pi/`) [VERIFIED-SRC] | **None** [UNSUPPORTED] | **`claude`** (`in_all=True`, `.claude/` or `CLAUDE.md`) [VERIFIED-SRC] | **`codex`** (`in_all=True`, `.codex/`) [VERIFIED-SRC] | **`opencode`** (`in_all=True`, `.opencode/`) [VERIFIED-SRC] |
| **APM project skills path** | `.agents/skills/<n>/SKILL.md` (`.pi/skills/` with `--legacy-skill-paths`) [VERIFIED-CLI] | N/A (reads `.agents/skills/` if another target writes it) [VERIFIED-CLI] | `.claude/skills/<n>/SKILL.md` (non-converged) [VERIFIED-SRC] | `.agents/skills/<n>/SKILL.md` [VERIFIED-SRC] | `.agents/skills/<n>/SKILL.md` [VERIFIED-SRC] |
| **APM user (`-g`) skills path** | `~/.pi/agent/skills/<n>/SKILL.md` (`$PI_CODING_AGENT_DIR/skills/`) [VERIFIED-CLI] | N/A (does **not** read `~/.pi/agent/skills/`; reads `~/.agents/skills/` and `~/.omp/agent/skills/`) [VERIFIED-CLI] | `~/.claude/skills/<n>/SKILL.md` (`$CLAUDE_CONFIG_DIR`) [VERIFIED-SRC] | `~/.agents/skills/<n>/SKILL.md` [VERIFIED-SRC] | `~/.agents/skills/<n>/SKILL.md` [VERIFIED-SRC] |
| **Harness native skill discovery & precedence** | 1. Proj `settings.json` 2. `.pi/skills/` -> ancestor `.agents/skills/` (trust-gated, recursive) 3. User `settings.json` 4. `~/.pi/agent/skills/` -> `~/.agents/skills/` 5. Packages. First wins; no namespacing. [VERIFIED-SRC] | Non-recursive `*/SKILL.md`: `native` (`.omp/skills/`, `~/.omp/agent/skills/`, prio 100) > `skillshare` (95) > `omp-plugins` (90) > `claude` (proj `.claude/skills/`, 80) > `agent-plugins` (75) > `claude-plugins`/`agents` (`.agent[s]/skills/`, `~/.agent[s]/skills/`)/`codex` (proj `.codex/skills/`, 70) > `opencode` (proj `.opencode/skills/`, 55) > `omp-managed` (5). Custom dirs outrank providers. Differing duplicates namespaced `<ns>/<name>`. **Ignores `.pi/`**. [VERIFIED-SRC] [VERIFIED-CLI] | `~/.claude/skills/`, `.claude/skills/` (per APM docs) [DOC] | `~/.agents/skills/`, `.agents/skills/` (per APM docs) [DOC] | `~/.config/opencode/skills/`, `~/.claude/skills/`, `~/.agents/skills/`, `.agents/skills/`, `.opencode/skills/` (per APM docs) [DOC] |
| **Prompts / Commands** | APM writes `.pi/prompts/<n>.md` / `~/.pi/agent/prompts/<n>.md` (`${input:...}` unexpanded, warns). Pi reads `.pi/prompts/` & `~/.pi/agent/prompts/` (`$1`, `$@`, `$ARGUMENTS`). [VERIFIED-CLI] | OMP reads `.omp/prompts/`, `.omp/commands/`, `.agent[s]/{prompts,commands}/`, `.claude/commands/`, `.opencode/commands/`. **Ignores `.pi/prompts/`**. [VERIFIED-SRC] | APM writes `.claude/commands/<n>.md` (named `$arg`). [VERIFIED-SRC] | Not supported by APM. [VERIFIED-SRC] | APM writes `.opencode/commands/<n>.md` (positional `$1..$n`). [VERIFIED-SRC] |
| **Instructions / Context** | APM compiles `AGENTS.md`. Pi loads `AGENTS.override.md`/`AGENTS.md`/`CLAUDE.md` (untrusted ok) + `.pi/{SYSTEM,APPEND_SYSTEM}.md` (trust-gated). [VERIFIED-SRC] | OMP walks ancestors for `AGENTS.md`, `CLAUDE.md`, `.omp/RULES.md`, `.omp/rules/`, `.agent[s]/rules/`. [VERIFIED-SRC] | APM writes `.claude/rules/<n>.md` + `AGENTS.md` + `CLAUDE.md` (`@AGENTS.md`). [VERIFIED-SRC] | APM compiles `AGENTS.md`. [VERIFIED-SRC] | APM compiles `AGENTS.md` (`~/.config/opencode/AGENTS.md` at user scope). [VERIFIED-SRC] |
| **Extensions / Plugins** | **APM:** Not supported; never writes `settings.json`. **Pi native:** `.pi/extensions/`, `~/.pi/agent/extensions/`, `settings.json#packages` via `pi install` (`npm:`, `git:`, local; `-l` project). Pinned npm/git refs stay pinned on `pi update --extensions`. [VERIFIED-SRC] [DOC] | **APM:** Not supported. **OMP native:** `.omp/extensions/`, `~/.omp/agent/extensions/`, `config.yml#extensions`, `omp plugin install` (user-only for npm/git/link in `~/.omp/plugins/`; user+project for `name@marketplace` in `.omp/plugins/`). Compat-rewrites `@earendil-works/*` & `@mariozechner/*`; accepts `package.json#pi.extensions` but **ignores `.pi/extensions/`**. [VERIFIED-SRC] [DOC] | **APM:** Native plugin registration in `.claude/settings.json`. [VERIFIED-SRC] | **APM:** `apm pack` emits `.codex-plugin/plugin.json`. [DOC] | **APM:** No OpenCode plugin primitive (Instill copies `.opencode/plugins/instill-*`). [VERIFIED-SRC] |
| **Lifecycle Hooks** | **APM:** Not supported (skipped with `[!]`). **Pi native:** JS/TS extension `pi.on(...)` events only; no JSON shell-hook config. [VERIFIED-SRC] | **APM:** Not supported. **OMP native:** `.omp/hooks/{pre,post}/*.{ts,js}` & `~/.omp/agent/hooks/{pre,post}/*.{ts,js}` (loaded into `ExtensionRunner`). **No** Claude JSON `PreToolUse` shell hooks. [VERIFIED-SRC] | **APM:** Merges into `.claude/settings.json` (documented Claude events only). [VERIFIED-SRC] | **APM:** Merges into `.codex/hooks.json` (documented Codex events only). [VERIFIED-SRC] | **APM:** Not supported (silently skipped). [DOC] |
| **MCP: reads project `.mcp.json`?** | **NO** (built-in reads only `.pi/mcp.json` & `~/.pi/agent/mcp.json`; third-party `pi-mcp-adapter` replaces built-in `/mcp` if installed). [VERIFIED-SRC] [VERIFIED-CLI] | **YES — natively**, as priority-5 fallback (`mcp.json` > `.mcp.json`) below `.omp/`, `omp-plugins`, `.claude/.mcp.json`, `agent-plugins`, `claude-plugins`/`.codex/config.toml`, `opencode.json`. **Does NOT read `.pi/mcp.json`**. [VERIFIED-SRC] | **YES — natively** (project scope `--scope project`). [VERIFIED-SRC] | **NO** (reads `.codex/config.toml`). [VERIFIED-SRC] | **NO** (reads `opencode.json[c]` / `.opencode/opencode.json[c]`). [VERIFIED-SRC] |
| **MCP: what APM v1.0.0 writes** | `.pi/mcp.json` (opt-in if `.pi/` exists) & `~/.pi/agent/mcp.json` (`mcpServers`). `stdio` & `http` (`url`, no `type`); **SSE refused**. **Rewrites static `env` values to `${KEY}`** (`keep_literals=False`)! Escapes `$` -> `$$`. Refuses `!`, invalid names, `-`/`_` name clashes, `${VAR}` in `args`/`url`/`command`. [VERIFIED-SRC] [VERIFIED-CLI] | **Nothing** (no `omp` target). OMP only sees APM output indirectly if `claude`/`copilot` wrote `.mcp.json`, `codex` wrote `.codex/config.toml`, or `opencode` wrote `opencode.json`. [VERIFIED-SRC] | `.mcp.json` (shared with Copilot!) & `~/.claude.json` (`mcpServers`). `stdio`, `http` (`type: "http"`), `sse` (`type: "sse"`). Preserves `${VAR}`, `${VAR:-default}`, and static literals (`keep_literals=True`). [VERIFIED-SRC] | `.codex/config.toml` & `$CODEX_HOME/config.toml` (`mcp_servers`). `stdio`, `http` (`url`); **SSE refused**. `FORWARD_BY_NAME` (`env_vars`, `env_http_headers`, `bearer_token_env_var`). [VERIFIED-SRC] | `opencode.json` & `$XDG_CONFIG_HOME/opencode/opencode.json` (`mcp` v1 or `mcp.servers` v2). `stdio` (`type: "local"`, `command: [...]`, `environment`), `http` & `sse` (`type: "remote"`, `url`, `UNVERIFIED_REMOTE_SHAPES`). `{env:VAR}`, `keep_literals=True`. [VERIFIED-SRC] |
| **MCP transports (harness native)** | `stdio`, Streamable HTTP (`http`/`streamable-http`; MCP `2026-07-28` in Pi ≥ 1.8.0). **SSE rejected**. [VERIFIED-SRC] | `stdio`, Streamable HTTP (`http`, `2026-07-28` + `2025-11-25`), **AND legacy SSE (`sse`, `2024-11-05`)**. [DOC] | `stdio`, `http`, `sse` [DOC] | `stdio`, `http` (no SSE) [DOC] | `stdio` (`local`), `remote` (HTTP/SSE) [DOC] |
| **MCP env/header expansion (harness native)** | `${VAR}`, `$VAR`, `$$`, `$!`, `!cmd` in `env`, `headers`, `oauth.clientSecret` only. **No `${VAR:-default}`**. Missing var throws. [VERIFIED-SRC] | Discovery: `${VAR}` & `${VAR:-default}` across all string fields (unresolved stays literal). Pre-connect (`env`/`headers`): `!cmd` (10s, cached, re-run on 401/403) or bare env-var name matching non-empty env var. OpenCode files: `{env:VAR}`, `{file:path}`. [VERIFIED-SRC] [DOC] | `${VAR}` and `${VAR:-default}` across `command`, `args`, `env`, `url`, `headers` (unset stays literal). [DOC] | Forward-by-name only (`env_vars`, `env_http_headers`, `bearer_token_env_var`); no string interpolation. [DOC] | `{env:VAR}` (unset -> empty string) and `{file:path}`. [VERIFIED-SRC] |

---

## 7. Cross-Harness Ownership & Collision Matrix

| Shared Surface / Mechanism | Harnesses Involved | Exact Ownership / Collision Behavior |
| --- | --- | --- |
| **Workspace-root `.mcp.json`** | **Claude, Copilot (incl. `vscode`), Oh My Pi** (Pi does **not** read it) | APM v1.0.0 writes `.mcp.json` for **both** `claude` and `copilot` (`copilot_project.py`). If `claude` is active, Claude's adapter rewrites `.agents/skills/<name>/...` launcher commands to `.claude/skills/<name>/...` for **both** Claude and Copilot (`claude.py:219-233`). Oh My Pi reads root `.mcp.json` natively at priority 5 — **only** if no higher-priority provider (`.omp/mcp.json`, `.claude/.mcp.json`, `.codex/config.toml`, `opencode.json`) defines the same server name or equivalent endpoint. If `codex` or `opencode` is also targeted in the same repo, **OMP silently shadows root `.mcp.json`** with `.codex/config.toml` (priority 70) or `opencode.json` (priority 55) — including Codex's SSE omission! [VERIFIED-SRC] |
| **`.agents/skills/` (project)** | **Pi, Oh My Pi, Codex, OpenCode, Copilot, Cursor, Gemini, Windsurf, Antigravity, Hermes** | APM v1.0.0 converges project skills for `pi`, `codex`, `opencode`, `copilot`, etc. into `.agents/skills/`. Both Pi (trust-gated, below `.pi/skills/`) and Oh My Pi (`agents` provider, priority 70 — **below** `.omp/skills/` [100] and **below** `.claude/skills/` [80]!) read `.agents/skills/`. If a repo targets `[claude, pi]`, APM writes identical skill copies to `.claude/skills/` AND `.agents/skills/`; OMP deduplicates identical copies silently, but if they ever diverge, `.claude/skills/` (prio 80) beats `.agents/skills/` (prio 70) in OMP! [VERIFIED-SRC] [VERIFIED-CLI] |
| **`~/.agents/skills/` vs `~/.pi/agent/skills/` (user scope)** | **Pi, Oh My Pi, Codex, OpenCode, Copilot** | `apm install -g --target pi` deploys user skills to `~/.pi/agent/skills/`, whereas `codex`/`opencode`/`agent-skills` deploy to `~/.agents/skills/`. **Pi reads BOTH** (`~/.pi/agent/skills/` wins over `~/.agents/skills/`, emitting a collision diagnostic if both exist, `package-manager.js:2232-2239`). **Oh My Pi reads `~/.agents/skills/` and `~/.omp/agent/skills/`, NOT `~/.pi/agent/skills/`** (unless `PI_CODING_AGENT_DIR` is set). [VERIFIED-SRC] [VERIFIED-CLI] |
| **`PI_CODING_AGENT_DIR` env var** | **Pi, Oh My Pi, APM (`-g --target pi`)** | Both Pi (`config.ts`) and Oh My Pi (`packages/utils/src/dirs.ts:4,297-299`, default profile only) read `PI_CODING_AGENT_DIR` to relocate their user agent dir, and APM v1.0.0 uses it for `--target pi -g`. Setting `PI_CODING_AGENT_DIR` to share or relocate Pi's dir simultaneously redirects OMP's default-profile user dir (`mcp.json`, `skills/`, `extensions/`, `sessions/`, `agent.db`!). [VERIFIED-SRC] |
| **`AGENTS.md` (project root & nested)** | **Pi, Oh My Pi, Claude, Codex, OpenCode, Copilot** | All compile into `AGENTS.md` (`compile_family="agents"` or `"claude"`/`"vscode"`). Both Pi and OMP walk ancestor directories for `AGENTS.md` (without requiring Pi project trust). Claude adds sibling `CLAUDE.md` importing `@AGENTS.md`; OMP reads **both** `AGENTS.md` and `CLAUDE.md` unless `context-file:*:CLAUDE.md` is disabled (`docs/extension-loading.md:196-207`). [VERIFIED-SRC] |
| **`.pi/mcp.json` vs `.pi/mcp-adapter.json`** | **Pi (built-in), `pi-mcp-adapter`, APM v1.0.0, Instill baseline** | APM v1.0.0 writes `.pi/mcp.json` (Pi built-in MCP). Instill's current baseline writes `.pi/mcp-adapter.json` (third-party `pi-mcp-adapter` 4.0.0). If `pi-mcp-adapter` is installed in Pi, Pi's built-in MCP turns itself off for sessions and **ignores `.pi/mcp.json` completely** (`docs/mcp.md:268`). Conversely, without `pi-mcp-adapter`, Pi **ignores `.pi/mcp-adapter.json` completely**. [VERIFIED-SRC] |
| **`.pi/settings.json` & `~/.pi/agent/settings.json` vs `.omp/`** | **Pi, Oh My Pi, APM** | APM explicitly never touches Pi's `settings.json` or `trust.json`. Pi's native `pi install -l` writes `.pi/settings.json#packages`. OMP ignores `.pi/settings.json` completely and uses `.omp/config.yml`, `.omp/settings.json`, `.omp/plugin-overrides.json`, `.omp/plugins/installed_plugins.json`, and `.omp/skills.lock.json`. [VERIFIED-SRC] |
| **`.omp/` vs APM target auto-detection** | **Oh My Pi, APM** | An `.omp/` directory is invisible to APM's `DetectHarnessTargets` / `active_targets()`. In a workspace with only `.omp/` and no `targets:` in `apm.yml`, APM falls back to `copilot` (`.github/`, `.agents/skills/`, `.mcp.json`). [VERIFIED-SRC] [VERIFIED-CLI] |

---

## 8. Evidenced Gaps (Objective Inventory — No Fallback Chosen)

1. **Instill baseline vs APM v1.0.0 Pi divergence (4 breaking mismatches):**
   - Instill currently **rejects** `targets: [pi]` (`internal/instill/targets.go:71-78`) and omits `pi` from `overwriteAllTargets` (`project_overwrite.go:42`), whereas APM v1.0.0 makes `pi` a first-class `in_all` target auto-detected by `.pi/` (`target_catalog.py:293-297,424-430`).
   - Instill currently writes `.pi/mcp-adapter.json` for `pi-mcp-adapter` 4.0.0 (including `httpTransport: "sse"` and `"disabled"`), whereas Pi ≥ 1.6.0 has built-in MCP reading `.pi/mcp.json` (rejecting SSE and using `"enabled": false`), and APM v1.0.0 writes `.pi/mcp.json`.
   - Instill's `overwriteMCPRuntimes` (`project_selection_apply.go:555-565`) has no `pi` row and still expects `copilot` at `.github/mcp.json` and `vscode` at `.vscode/mcp.json` (both retired in APM 0.39.0/1.0.0 in favor of shared `.mcp.json` and `vscode` -> `copilot` alias).
   - Instill's `overwriteTargetAliases` maps `agents -> copilot`, while APM v1.0.0 removed `--target agents` from CLI flags.
2. **APM v1.0.0 has zero Oh My Pi (`omp`) target support:**
   - No `.omp/` target detection, no `.omp/mcp.json`, no `.omp/skills/`, no `.omp/prompts/`, no `.omp/commands/`, no `.omp/rules/`, no `.omp/extensions/`, no `.omp/hooks/{pre,post}/`, and no user-scope `~/.omp/agent/` deployment.
   - Because OMP does **not** read `.pi/mcp.json`, `.pi/skills/`, `.pi/prompts/`, `.pi/extensions/`, or `~/.pi/agent/skills/`, targeting `pi` in APM does **not** configure OMP for MCP, prompts, or user-scope skills (only project `.agents/skills/` and `AGENTS.md` overlap).
3. **APM v1.0.0 Pi MCP adapter bugs/limitations verified against Pi 1.7.0:**
   - **Static `env` literal loss:** `ENV_REFERENCES[("pi", ...)]` sets `keep_literals=False`, so APM v1.0.0 rewrites static literal `env` entries (e.g., `STATIC_KEY: debug`) into `"STATIC_KEY": "${STATIC_KEY}"`, which causes Pi's `resolveConfigValueOrThrow` to fail at connect time unless `STATIC_KEY` is exported in the host environment [VERIFIED-CLI] [VERIFIED-SRC].
   - **Disabled server key mismatch:** `KiroClientAdapter.configure_mcp_server` writes `"disabled": true` when `enabled=False` (`kiro.py:258-259`), whereas Pi's built-in MCP schema uses `"enabled": false` (`@earendil-works/pi-mcp/dist/config.js:53`, `docs/mcp.md:69`) — Pi ignores unknown key `disabled` [VERIFIED-SRC].
   - **SSE unsupported by both Pi and APM's `pi` adapter:** Any SSE MCP server is skipped for Pi (whereas OMP natively supports `sse`).
   - **No `${VAR:-default}` in Pi:** Pi rejects `${VAR:-default}` as an invalid env var name (keeps literal), whereas Claude and OMP expand it.
   - **No Pi MCP metadata passthrough:** APM's `allowed_keys` strips Pi's `exposure`, `toolExposure`, `description`, `timeout`, `oauth`, and `protocol` fields (`targets.py:1247`).
   - **Opt-in `.pi/` directory gate:** APM's `PiClientAdapter` skips writing `.pi/mcp.json` if `.pi/` does not already exist (`kiro.py:59-61`), and Pi ignores `.pi/mcp.json` until the project is explicitly trusted in `~/.pi/agent/trust.json`.
4. **No APM primitive for Pi extensions, OMP extensions, OMP hooks, or OpenCode plugins:**
   - APM v1.0.0 skips `hooks` and `agents` for `pi` and has no `extensions` primitive for Pi or OMP, nor a plugin primitive for OpenCode.
   - Pi (`pi install` -> `settings.json#packages`) and OMP (`omp plugin install` -> `~/.omp/plugins/` & `.omp/plugins/`, `omp skill install` -> `skills.lock.json`) each have their own native package managers, lockfiles, and pinning/upgrade models that APM does not drive or reconcile.
5. **Cross-harness MCP precedence & filtering hazards when OMP coexists with Claude/Codex/OpenCode:**
   - OMP discovers `.codex/config.toml` (prio 70) and `opencode.json` (prio 55) **ahead of** root `.mcp.json` (prio 5) — so in a multi-target project, OMP's effective MCP definitions can come from Codex or OpenCode rather than `.mcp.json`, inheriting Codex's SSE skip or OpenCode's `{env:VAR}` / empty-string unset semantics.
   - OMP silently filters recognized browser-automation MCP servers (Playwright, Puppeteer, etc.) and Codex's `node_repl` unless overridden.
6. **Prompt argument incompatibility for Pi:**
   - APM deploys `.prompt.md` files to `.pi/prompts/<name>.md` via `claude_command`, leaving `${input:<name>}` unexpanded (warning at install), whereas Pi expands only positional `$1`, `$@`, `$ARGUMENTS`, `${1:-default}`, `${@:N:L}`.

---

## 9. Explicit Unverified Claims & Boundaries

1. **Live `omp v19.8.6` binary execution [UNVERIFIED-CLI]:** The locally installed binary is `omp/19.2.1`; `v19.8.6` behaviors (especially removal of `cursor`/`gemini`/`github`/`vscode`/`windsurf`/`cline` providers and removal of foreign home-directory reads) were verified from `can1357/oh-my-pi` source at tag `v19.8.6` (`d2bc257862d32a378efb5d776714949235aa3153`), not by running a `v19.8.6` binary.
2. **Live `pi v1.10.0` binary execution [UNVERIFIED-CLI]:** The locally installed binary is `pi 1.7.0`; `v1.8.0`–`v1.10.0` deltas were verified from GitHub release notes and the `v1.7.0...v1.10.0` file diff on `earendil-works/pi`, not by running a `v1.10.0` binary.
3. **Interactive Pi session with `pi-mcp-adapter` co-installed [UNVERIFIED-CLI]:** The replacement rule (an extension registering `/mcp` disables `builtin:mcp` and stops reading `mcp.json` in sessions) is cited from Pi 1.7.0 `docs/mcp.md:266-270`, not executed live with `pi-mcp-adapter`.
4. **Pi extension binary/API compatibility inside Oh My Pi [UNVERIFIED]:** While `docs/extension-loading.md:260-266` documents Bun `onLoad` rewriting of `@earendil-works/*` and `@mariozechner/*` imports onto OMP host shims, actual runtime compatibility of arbitrary Pi 1.7–1.10 extensions (e.g., extensions using `pi.registerMcpServer`, `pi.registerPendingNamespace`, or `project_trust`) inside OMP was not tested.
5. **OpenCode SSE remote MCP shape in APM v1.0.0 [UNVERIFIED]:** APM's own `_remote_shapes.py:217-225,253` marks `opencode` (along with `cursor`, `kiro`, `windsurf`, `intellij`) as `verified=False` in `UNVERIFIED_REMOTE_SHAPES`.
6. **APM `KiroClientAdapter` `enabled: false` -> `"disabled": true` live write for Pi [UNVERIFIED-CLI]:** Verified from source code (`kiro.py:258-259` sets `server_config["disabled"] = True` after `_format_server_config`, while Pi `config.js:53` reads `enabled`); not triggered in our isolated `apm install` test because our test manifest omitted `enabled: false`.
