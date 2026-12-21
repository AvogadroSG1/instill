# Research Report: What APM Owns for Git Sources and Lock State (`instill-k7i.1`)

- **Ticket:** `instill-k7i.1` — Verify what APM owns for Git sources and lock state
- **Date:** 2026-12-21
- **Repository Baseline:** `AvogadroSG1/instill` (`/Users/poconnor/peter_code/instill`)
- **Upstream Primary Target:** `microsoft/apm` **`v1.0.0`** — commit `0bed940a8fc4319254c7b32b29ef09de7eed03cc` (released `2026-12-18T19:35:12Z`; confirmed latest GitHub release via `gh release list --repo microsoft/apm`, matching locally installed `/opt/homebrew/bin/apm` `1.0.0 (0bed940)`).
- **Evidence Labels Used Throughout:**
  - **[VERIFIED: SOURCE]** — Confirmed directly in `microsoft/apm@0bed940` Python source or `instill` Go source.
  - **[VERIFIED: CLI]** — Confirmed by isolated `mktemp -d` execution of `/opt/homebrew/bin/apm` `1.0.0 (0bed940)` with isolated `HOME` / `APM_HOME`.
  - **[DOCUMENTED]** — Stated in official first-party `microsoft/apm@0bed940` documentation or OpenAPM 1.0.0 spec.
  - **[UNSUPPORTED]** — Explicitly rejected by `microsoft/apm@0bed940` code, spec, or CLI run.
  - **[UNVERIFIED]** — Not directly tested live (exact reason stated).

---

## 1. Original Instill Integration Baseline

Instill's APM integration (`CONTEXT.md`, ADRs `0002`–`0009`, `docs/reference/apm-manifest-schema.md`, and `internal/instill/`) was built incrementally across APM `0.22.0` → `0.39.0`:

| Aspect | Instill Baseline Implementation | Exact Code / Doc Citation |
|---|---|---|
| **APM minimum floor** | `MinAPMVersion = "0.22.0"` (general); `0.35.0` for `--dep-targets` and `pick --overwrite`; MCP shapes pinned to APM `0.39.0` `_remote_shapes.py` | `internal/instill/apm_runner.go:14`, `pick_skills.go:12`, `project_selection_apply.go:19`, `docs/adr/0009-apm-remote-mcp-shapes-and-overwrite-verification.md` |
| **APM CLI invocations** | `apm install --root <root>` (adds `--only apm` for Pi-only `agent-skills`), `apm compile --root <root>` (`--clean` in overwrite), `apm prune` (no `--frozen`/`--no-frozen`, no `lock`, no `update`, no `audit`, no `uninstall`) | `internal/instill/apm_runner.go:81-159`, `project_selection_apply.go:110-123` |
| **Git source pinning** | Only GitHub `owner/repo` accepted by `library add`; Instill resolves default branch to a 40-char SHA itself, emits `{git: <https-url>, path: <rel>, ref: <40-char-sha>}` into `apm.yml`; `sync` never moves pins | `docs/adr/0004-repository-backed-library-packages.md:88-115`, `internal/instill/pick_skills.go:674-686`, `remote_skill.go:113-135`, `remote_plugin.go:116-175` |
| **Local marketplace mirroring** | `instill library add plugin-marketplace` shallow-checks out the entire GitHub repo into `$LIBRARY/plugins/marketplaces/<name>/`, parses `.claude-plugin/marketplace.json` or `.agents/plugins/marketplace.json` (Codex), catalogs rows with `Source: "marketplace"`, and **`pluginDependencyFromCatalog` emits a local filesystem path** into `apm.yml` (pointing into `$LIBRARY/plugins/marketplaces/<name>/...`) | `internal/instill/plugin_marketplace.go:83-136,228-360`, `internal/instill/pick_skills.go:681-686`, `docs/adr/0008-claude-and-codex-plugin-marketplaces.md` |
| **Instill `apm.lock.yaml` parsing** | Two separate YAML parsers: (1) `sync.go:readAPMLock` + `reportSkillContentDrift` reads `dependencies[].{package_type, source, local_path, deployed_file_hashes}` to report `hash mismatch: skill <name>` for local `claude_skill` deps; (2) `project_overwrite.go:prepareLock` + `project_selection_apply.go:readFreshOverwriteLock` validates `lockfile_version` (`"1"`–`"4"`), `dependencies`, `deployments`, `mcp_servers`, `mcp_configs`, `mcp_target_servers` to enforce containment, scope, and post-overwrite MCP/deployment verification | `internal/instill/sync.go:262-271,305-337,404-516`, `internal/instill/project_overwrite.go:838-960`, `internal/instill/project_selection_apply.go:125-157,325-480` |
| **MCP ownership** | Catalog-matched entries are emitted to root `dependencies.mcp` as `registry: false` with explicit `transport`, `command`/`url`, `args`, `env`. Unmatched entries round-trip untouched via `yaml.Node` | `docs/adr/0003-catalog-authoritative-mcp-dependencies.md`, `docs/reference/apm-manifest-schema.md:429-465` |

### Why Instill Originally Built Mirroring and Lock Parsing
1. **Local marketplace mirroring:** Early APM had no project-committed `marketplaces:` map (requiring machine-global `apm marketplace add`), did not support Codex `.agents/plugins/marketplace.json` discovery, and Instill wanted Library-level offline browsing/pinning of multi-plugin marketplaces before `pick`.
2. **Lockfile parsing:** Early APM lacked `content_hash` local-source drift checks, lacked `apm audit --ci` 17-check replay/MCP-ownership verification, and had shifting remote MCP shapes (≤0.36 vs 0.39.0) plus retired `.github/mcp.json` / `.vscode/mcp.json` locations that Instill's `pick --overwrite` verified manually against `apm.lock.yaml`.

---

## 2. Baseline vs. Current APM `1.0.0` Capability Matrix

| Capability | Instill Baseline (APM `0.22`–`0.39`) | APM `1.0.0` (`0bed940`) | Status & Primary Source |
|---|---|---|---|
| **Git hosts & URLs** | Instill restricts `library add` to GitHub `owner/repo`; manifest schema doc knew shorthand/URLs/ADO | GitHub, `*.ghe.com`, GHES, GitLab (incl. nested groups via object form or `type: gitlab`), Bitbucket, ADO Services/Server, generic Git (`https://`, `http://` with `--allow-insecure`, `git@host:`, `ssh://git@host[:port]/`, `host:port/owner/repo`), manifest `default_host:` | **[VERIFIED: SOURCE]** `src/apm_cli/models/dependency/reference.py`, `docs/.../manifest-schema.md` §3.15, §4.1.1–4.1.2 |
| **Browser web URLs** | Not modeled | Accepted on CLI (`apm install https://github.com/o/r/tree/main/skills/x`, GitLab `/-/tree/...`, ADO `?path=&version=`) and normalized to `{git, path, ref}`; **refused** as a raw `apm.yml` string | **[VERIFIED: SOURCE]** `reference.py:from_web_source`, `parse()` (`WebSourceInManifestError`), `install-packages.md` |
| **Full 40-char commit SHA pins** | Assumed immutable; Instill manages pin bumps via `library update` + `pick` | Supported in `#<sha>` and `ref: <sha>`. **Enforces origin branch/tag reachability** once over network on cold cache (PR/fork/dangling commits refused). `apm install` never moves a SHA. `apm update` moves a 40-char SHA **only** to the highest **annotated** non-prerelease semver tag (rewriting `apm.yml` with `# <tag>`); repos without annotated semver tags retain the SHA unchanged | **[VERIFIED: SOURCE]** `src/apm_cli/cache/commit_reachability.py:1-25,require_reachable_commit`, `src/apm_cli/deps/revision_pins.py:92-196,245-310` |
| **Semver ranges on Git deps** | Noted in draft schema; not used by Instill | `ref: "^1.2.0"` / `~1.4` / `>=2.0 <3` / `1.5.x` / `^1 \|\| ^2` resolved via remote tags (`v{version}`, `{name}--v{version}`, `{name}-v{version}`, `{version}`), diamond intersection supported; locked with `constraint`, `resolved_tag`, `version`, `resolved_commit`, `resolved_at` | **[VERIFIED: SOURCE]** `reference.py:ref_kind`, `manifest-schema.md` §4.1.2, `lockfile-spec.md` |
| **Subpath / virtual packages** | `{git, path, ref}` used by Instill for skills & plugins | Subdirectory (`owner/repo/subpath` or `{git, path, ref}`) and single-file (`.prompt.md`, `.instructions.md`, `.agent.md` only). `.collection.yml`/`.yaml` **removed** (#1094) | **[VERIFIED: SOURCE]** `reference.py:VIRTUAL_FILE_SUBDIRECTORIES`, `REMOVED_COLLECTION_EXTENSIONS`, `manifest-schema.md` §4.1.3 |
| **Skill subset selection** | Instill preserves `skills:` on local object deps; no Git `skills:` management | `--skill NAME` / `skills: [...]` (or `["*"]` to force loose deployment of Claude plugins at project scope) on Git, local, and registry deps; locked in `skill_subset`, `target_subset`, `subset_pairings`, `skill_paths` | **[VERIFIED: SOURCE]** `manifest-schema.md` §4.1.2, `lockfile-spec.md`, `install-plugins.md` |
| **Local path dependencies** | Emitted as string path for Library skills/plugins and mirrored marketplaces | Directory or single primitive file (`./`, `../`, `/`, `~/`, normalized `.\`, `..\`, `~\`). Locked with `source: local`, `local_path`, and framed SHA-256 `content_hash` (lockfile v4). `--frozen` verifies `content_hash` and fails on local source edits. Transitive local-in-local uses relative `local:<anchored_local_path>` inside monorepos; remote-repo `path:` stays inside parent repo at parent commit | **[VERIFIED: CLI & SOURCE]** Isolated run (Test 2, steps 1 & 4), `manifest-schema.md` §4.1.2, `lockfile-spec.md` |
| **Workspaces / multi-package monorepos** | Not modeled | **Out of scope / unsupported in OpenAPM 1.0.0.** Only transitive `git: parent` + `path:` sibling references and monorepo `../` local-path anchoring exist | **[UNSUPPORTED]** `docs/src/content/docs/specs/openapm-v1.0.0.md` §1.1 (non-goals), `manifest-schema.md` §4.1.2 |
| **Claude / Copilot marketplaces** | Instill clones repo into `$LIBRARY/plugins/marketplaces/<name>/` and emits local path | **Project-committed `marketplaces:` map in root `apm.yml`** (`name`, `source`, optional `ref`) resolves `{name, marketplace, version?}` with **no** global `apm marketplace add`! Auto-probes `marketplace.json`, `.github/plugin/marketplace.json`, `.claude-plugin/marketplace.json`. Supports hosted HTTPS URLs, Git repos, local dirs/files, live local `apm.yml` catalogs. Lockfile records `discovered_via`, `marketplace_plugin_name`, `source_url`, `source_digest` + TOFU ref-change pins in `APM_HOME` | **[VERIFIED: CLI & SOURCE]** Isolated run (Test 2), `src/apm_cli/marketplace/{client.py,project_marketplaces.py,resolver.py,user_manifest.py}` |
| **Codex marketplaces (`.agents/plugins/marketplace.json`)** | Instill clones repo locally and parses `{"source": "local", "path": "..."}` | **Authoring only (`apm pack`), NOT consumable.** `_MARKETPLACE_PATHS` does not probe `.agents/plugins/marketplace.json`; `marketplaces:` in `apm.yml` has no `path:` field; and even with `apm marketplace add --path .agents/plugins/marketplace.json`, Codex `"source": "local"` dict entries are rejected as `unsupported source type 'local'` | **[UNSUPPORTED / VERIFIED: CLI & SOURCE]** Isolated run (Test 1), `marketplace/client.py:96-100`, `marketplace/models.py:66-127`, `marketplace/user_manifest.py:25`, `marketplace/output_mappers.py:217-250,350-358` |
| **Codex native plugins (`.codex-plugin/plugin.json`)** | Instill treats as local plugin path | Native registration supported **only** at user scope (`-g --target codex`) with Codex CLI `>= 0.163.0` on `PATH` (qualified on macOS arm64 only); **project scope fails explicitly** | **[DOCUMENTED / UNSUPPORTED AT PROJECT SCOPE]** `docs/.../package-types.md`, `installing-from-marketplaces.md` |
| **Claude / Copilot native plugins** | Not modeled (Instill assumed split primitives) | From 0.37+, `.claude-plugin/plugin.json` targeting `claude` (or `copilot` at project scope) deploys **whole** to `.agents/plugins/<plugin>/` and registers in `.claude/settings.json` + `.github/copilot/settings.json` (plus `~/.claude/plugins/known_marketplaces.json` when folder is trusted by Claude); MCP/LSP stays inside plugin for Claude/Copilot. Use `skills: ["*"]` at project scope to force loose skill deployment | **[DOCUMENTED]** `docs/.../install-plugins.md`, `lockfile-spec.md` (`native_plugin`, `native_declared`) |
| **Lockfile format & integrity** | Instill accepts `lockfile_version` `"1"`–`"4"`; parses `deployed_file_hashes` & `mcp_*` | `lockfile_version: "4"` default (framed `content_hash`), `manifest_targets`, canonical `deployments` ledger (with per-runtime MCP URI `content_hash` receipts), `mcp_omissions`, `lsp_*`, `native_plugin`, `exec_status`, `carried_licenses`, `declared_license`, `extensions`, `skill_paths`, `subset_pairings`; `generated_at` omitted on new locks | **[VERIFIED: CLI & SOURCE]** Isolated run (Test 2), `docs/.../lockfile-spec.md` |
| **Frozen / CI mode** | Not invoked by Instill | `apm install --frozen` (and **auto-enabled whenever `CI` is truthy and `apm.lock.yaml` exists!**) verifies manifest sync, immutable transitive pins, local `content_hash`, MCP baselines, dropped targets, `exec_status`, and every `deployed_file_hashes` entry before/after deployment without writing `apm.lock.yaml` | **[VERIFIED: CLI & DOCS]** Isolated run (Test 1 & Test 2 steps 2, 4, 5), `docs/.../cli/install.md` |
| **Lock-only resolution** | Not invoked by Instill | `apm lock [--update]` resolves & writes `apm.lock.yaml` without deploying/deleting files; **caveat:** does not populate MCP baselines or deployed files on a fresh lock, so fresh `apm lock` output fails `apm install --frozen` when MCP servers or deployed files exist | **[VERIFIED: CLI & DOCS]** Isolated run (Test 1), `docs/.../cli/lock.md` |
| **Drift & audit gate** | Instill `status` checks local skill `deployed_file_hashes`; `pick --overwrite` validates MCP/deployments | `apm audit --ci` runs **17 baseline checks** (cache-only install replay diff, `content-integrity`, `config-consistency`, `native-mcp-ownership`, `deployment-ledger-owners`, `lockfile-targets-current`, `exec-status-current`, `agents-md-current`, etc.) + Unicode security scan | **[VERIFIED: CLI & DOCS]** Isolated run (Test 2 step 3), `docs/.../lockfile-spec.md`, `cli/audit.md` |
| **Cleanup / uninstall / prune** | Instill runs `apm prune` on overwrite; never calls `apm uninstall` | `apm prune` removes orphan `apm_modules/`, deployed files (with receipt/render proof), orphan package MCP & LSP entries, merged hooks, and repairs `deployments` ledger; `apm uninstall` removes manifest entry + transitive orphans + approvals + deployed files/hooks/MCP/LSP/native plugins | **[VERIFIED: CLI & DOCS]** Isolated run (Test 2 step 6), `docs/.../cli/prune.md`, `cli/uninstall.md` |

---

## 3. Direct Reference Forms APM `1.0.0` Can Install

Applies uniformly to **skills** (`SKILL.md`, `skills/<name>/SKILL.md`), **plugins** (`plugin.json`, `.claude-plugin/plugin.json`, Agent Plugin v1, `.codex-plugin/plugin.json` at `-g`), **APM packages** (`.apm/`), **hook packages** (`hooks/*.json`), and **MCP-bearing packages** (see §4).

### 3.1 Repository Root & Host Forms **[VERIFIED: SOURCE]**
Parsed by `DependencyReference.parse()` (`src/apm_cli/models/dependency/reference.py`) and object-form parser (`manifest-schema.md` §4.1):
- **Default-host shorthand:** `owner/repo[#ref]` — resolves to `apm.yml`'s `default_host:` if set, else `GITHUB_HOST`, else `github.com`.
- **Host-qualified shorthand:** `gitlab.com/acme/standards#v2.0`, `git.internal:8443/team/repo#main` (HTTPS shorthand; `:443` normalized away; SSH custom ports require `ssh://`).
- **Full Git URLs:** `https://...`, `http://...` (requires `--allow-insecure` or `--allow-insecure-host`, plus `allow_insecure: true` in object form), `git@host:org/repo.git` (SCP shorthand, no custom port), `ssh://git@host[:port]/org/repo.git`.
- **Azure DevOps:** `dev.azure.com/org/project/_git/repo` or `https://dev.azure.com/org/project/_git/repo` (Services and Server with `ADO_HOST`/`APM_ADO_HOSTS`; `/tfs/` prefix rejected).
- **Artifactory VCS proxy / dedicated registries (experimental):** `host/artifactory/<key>/owner/repo` or `{id, registry?, path?, version}` (requires `apm experimental enable registries`).
- **Browser web URLs (CLI only):** `apm install https://github.com/o/r/tree/main/skills/x`, GitLab `/-/tree/...`, ADO `?path=/x&version=GBmain` (`reference.py:from_web_source`). **[UNSUPPORTED]** as a string inside `apm.yml` (`WebSourceInManifestError`).
- **Unsupported prefixes / schemes:** `github:owner/repo`, `gitlab:owner/repo`, protocol-relative `//...`, and `file://` in `dependencies.apm` (`reference.py:_SOURCE_PREFIX_RE`, `is_local_path`, `_parse_standard_url`) **[VERIFIED: SOURCE]**. (Note: `file://` IS supported for `apm marketplace add` in `marketplace/models.py:_looks_like_local_path`.)

### 3.2 Full 40-Char Commit SHA Pinning vs. Branch / Tag / Semver **[VERIFIED: SOURCE]**
- **Syntax:** `owner/repo#<40-char-sha>` or `{git: ..., path: ..., ref: "<40-char-sha>"}`. Abbreviated SHAs (7–39 hex chars) parse as literal refs and are prefix-checked against locked commits on `--frozen`, whereas `apm update`'s revision-pin resolver requires a full 40-char hex SHA (`deps/revision_pins.py:21,76`).
- **Reachability requirement (critical operational detail):** `src/apm_cli/cache/commit_reachability.py` enforces that **every pinned Git commit SHA (manifest `#sha` or lockfile `resolved_commit`) MUST be reachable from an origin `refs/heads/*` or `refs/tags/*`**.
  - Commits reachable only via PR refs (`refs/pull/N/head`), MR refs, or forks are **refused** (`CommitNotReachableError`).
  - First install of a non-tip SHA performs one `git fetch --filter=tree:0` of origin heads/tags into a reachability repo and caches a per-origin verdict under `<cache>/reachability/<shard>/verified-v2/<sha>`. **An offline first install of a pinned SHA fails closed**; subsequent installs reuse the verdict offline.
  - Non-exact refs (`head`, tail matches like `feature` for `team/feature`, `refs/pull/7/head`) are refused (`manifest-schema.md` §4.1.1).
- **Exact tag vs. semver range:** `ref: v1.2.3` is a **literal** tag; `ref: "1.2.3"` (no `v`), `^1.2.0`, `~1.4`, `>=2.0 <3`, `1.5.x`, `^1 || ^2` route through `GitSemverResolver` (`reference.py:ref_kind`).

### 3.3 Subpath / Virtual Package / Monorepo Subdirectory References **[VERIFIED: SOURCE]**
- **Shorthand:** `owner/repo/skills/security[#ref]` (subdirectory) or `owner/repo/prompts/review.prompt.md[#ref]` (single file).
- **Object form (required for nested GitLab groups, custom `alias`, `skills`, `targets`, or HTTPS/SSH URLs with subpath):**
  ```yaml
  - git: https://github.com/owner/repo.git
    path: plugins/my-plugin
    ref: a1b2c3d4e5f6789012345678901234567890abcd
    alias: my-plugin        # optional apm_modules/<alias>
    skills: [review]        # optional skill subset, or ["*"]
    targets: [claude, pi]   # optional target intersection
  ```
- **Single-file extensions:** ONLY `.prompt.md`, `.instructions.md`, `.agent.md` (`reference.py:VIRTUAL_FILE_SUBDIRECTORIES`). Everything else is classified as a subdirectory probed at fetch time for `apm.yml`, `SKILL.md`, `skills/`, `plugin.json`, `hooks/*.json`. Legacy `.collection.yml`/`.yaml` is **removed** (`REMOVED_COLLECTION_EXTENSIONS`).
- **Sparse fetch:** Non-GitHub / generic Git single-file/path fetches use `git fetch --filter=blob:none --depth=1` with non-cone sparse checkout (`src/apm_cli/deps/git_file_transport.py`).

### 3.4 Local Path References **[VERIFIED: CLI & SOURCE]**
- **Accepted forms:** `./...`, `../...`, `/abs/path`, `~/...` (plus `.\`, `..\`, `~\` normalized to POSIX), either string or `{path: ..., alias?, skills?, targets?}` (`manifest-schema.md` §4.1.1–4.1.2). At user scope (`~/.apm/apm.yml`), paths must be absolute or `~/...`.
- **Single-file or directory:** Accepts directory packages or one `.agent.md`/`.instructions.md`/`.prompt.md`. Symlinked single files and symlinks escaping a package are rejected.
- **Lockfile & cache interaction:** Recorded with `source: local`, `local_path`, and framed SHA-256 `content_hash` over the source tree (no `resolved_commit`). Plain `apm install` and `apm update` re-snapshot local sources; `apm install --frozen` verifies `content_hash` and exits `1` if the local source changed (verified in Test 2, step 4).
- **Local-in-remote `path:`:** If a remote Git package declares a relative `path:` inside its own repo, APM expands it to the parent repo at the **parent's resolved commit**; escaping/absolute/registry-package `path:` declarations are refused (`manifest-schema.md` §4.1.2).

### 3.5 Workspaces / Multi-Package Composition **[UNSUPPORTED / DOCUMENTED]**
- **Workspace / monorepo composition is explicitly UNSUPPORTED in OpenAPM 1.0.0** (`docs/src/content/docs/specs/openapm-v1.0.0.md` §1.1: *"Workspace / monorepo composition (shared lockfile across sibling packages, intra-workspace resolve-to-local, workspace publish) is out of scope for OpenAPM 1.0.0 and reserved for a later version"*).
- **What DOES exist for monorepos:**
  1. **Transitive sibling `git: parent`:** Inside a transitively resolved remote package, `{git: parent, path: skills/shared}` expands to the parent's host, repo, and resolved commit (`manifest-schema.md` §4.1.2).
  2. **Monorepo relative anchoring:** A transitive local package in the same Git repo is keyed `local:../sibling` rather than an absolute path (`lockfile-spec.md`).
  3. **Multi-skill bundles (`skills/<name>/SKILL.md`):** One repository can ship many skills selectable via `skills: [...]` (`package-types.md`).
  4. **Candidate `replace:` table:** Unratified candidate requiring explicit `$schema: .../manifest-source-replacements-v1.schema.json` and lockfile version `"3"` (`manifest-schema.md` §3.13).

### 3.6 Plugin Marketplace References **[VERIFIED: CLI & SOURCE]**
- **Global registration:** `apm marketplace add SOURCE [--name N] [--ref R] [--path P] [--host FQDN]` (stored in `~/.apm/marketplaces.json`, cached 1h in `~/.apm/cache/marketplace/`). Also reconcilable via user manifest `~/.apm/apm.yml` `marketplaces:` on `apm install -g`.
- **Project-committed `marketplaces:` (NO global registration needed!):**
  ```yaml
  marketplaces:
    - name: contoso
      source: https://github.com/contoso/agent-marketplace
      ref: v2.0.0          # or #ref in source; local paths must be abs or ~/
  dependencies:
    apm:
      - name: security-review
        marketplace: contoso
        version: "^2.0.0"  # optional semver range or exact version; raw refs via CLI #ref
  ```
  - Validated by `src/apm_cli/marketplace/user_manifest.py` (allowed keys strictly `name`, `source`, `ref` — **no `path:` key**).
  - Bound in memory per command (`project_marketplaces.py`); never written to `~/.apm/marketplaces.json`; shadows same-named global registration; **refused** in dependency manifests.
  - Lockfile stores concrete resolved Git coordinates + `discovered_via`, `marketplace_plugin_name`, `source_url`, `source_digest` (omitted for local catalogs). Subsequent `apm install` / `--frozen` replay the locked commit **without contacting the marketplace** (except when a locked package has MCP/LSP servers and no `apm_modules/` checkout).
  - APM also stores TOFU version-to-ref pins in `APM_HOME` (`marketplace/version_pins.py`): if a marketplace silently re-points an installed plugin version to a different ref, `apm install` refuses unless `--accept-ref-change` or `apm update` is run.
- **Supported catalog formats for consumption:**
  - Auto-probed paths (`client.py:96-100`): `marketplace.json`, `.github/plugin/marketplace.json` (Copilot), `.claude-plugin/marketplace.json` (Claude).
  - Supported plugin `source` shapes (`models.py:66,389-435`): relative string path (`"./plugins/demo"`), Copilot `"repository": "owner/repo"`, or dict with `type`/`source`/`kind` in `{"github", "url", "git-subdir", "gitlab"}` (plus optional `registry` routing and inline `mcpServers`/`lspServers` catalog-only packages).
- **UNSUPPORTED marketplace formats for consumption:**
  - **Codex `.agents/plugins/marketplace.json`:** Not in `_MARKETPLACE_PATHS`; project `marketplaces:` cannot specify `path:`; and Codex's `{"source": {"source": "local", "path": "./plugins/..."}}` is rejected as `unsupported source type 'local'` (even though `CodexMarketplaceMapper` in `output_mappers.py:217-250,350-358` *emits* that exact format during `apm pack`!). Verified live in Test 1.
  - **Claude `npm` / `command` sources:** Skipped as unsupported (`models.py:66,94`).

---

## 4. MCP Servers: Package Dependency vs. Manifest Declaration

APM models MCP servers along two distinct axes — **where the server is declared** and **how it is resolved/trusted**:

| Dimension | Top-Level Manifest Declaration (`dependencies.mcp` in root `apm.yml`) | Package-Bundled / Transitive MCP Server (inside an APM package, plugin, marketplace entry, or bundle) |
|---|---|---|
| **Where authored** | Project's committed `apm.yml` (`dependencies.mcp` or `devDependencies.mcp`), via edit or `apm install --mcp NAME ...` | (a) Dependency package's `apm.yml` `dependencies.mcp` (`devDependencies.mcp` ignored, `#2340`); (b) Claude plugin `.mcp.json` or `plugin.json` `mcpServers` (`plugin_parser.py` normalizes to `registry: false` `MCPDependency` dicts); (c) Catalog-only marketplace inline `mcpServers`; (d) Local `apm pack` bundle `mcp.json` (self-defined only) |
| **Registry vs. self-defined** | **String** (`io.github.github/github-mcp-server`) or **object with `registry: true \| <url>`** → resolved from MCP registry (`api.mcp.github.com` default; never switches registries). **Object with `registry: false`** → self-defined; requires `transport` (`stdio`+`command` or `http`/`sse`/`streamable-http`+`url`) | Same `MCPDependency` model. Plugin `.mcp.json` / `plugin.json` `mcpServers` always synthesize `registry: false` (`plugin_parser.py:1503`). APM packages may declare registry or self-defined entries |
| **Trust & approval gate** | Always admitted as consumer intent (still subject to org policy `apm-policy.yml`) | **Depth 1 (direct dependency):** Auto-trusted when `executables:` gate is off (`mcp_config_view.py:1399-1406`, verified in Test 2: `[i] Trusting direct dependency MCP 'plugin-srv' from 'demo'`). **Depth > 1 (transitive):** Self-defined servers, custom `registry:` URLs, or config overlays (`env`/`headers`/`args`/`url`/`command`/`cwd`/extras) are **parked by default** (`REASON_UNTRUSTED_TRANSITIVE`). Admitting requires either (1) re-declaring in root `apm.yml`, (2) `apm approve <pkg>` (writes content-pinned `sha256:` under `executables.allow` in `apm.yml`), or (3) one-off `--trust-transitive-mcp` (rejected by `apm audit --ci` and removed on next plain install). If `executables:` block or org policy is active, **every** package MCP server requires pinned approval |
| **Deployment target behavior** | Rendered to every active target (intersected with entry `targets:`), translating `${VAR}`/`${env:VAR}` per harness (`manifest-schema.md` §4.2.4; `<VAR>` removed in `1.0.0`). Never overwrites a differing user-owned connection with the same name (exits `1`) | **Split / non-native targets (Codex, OpenCode, Cursor, Gemini, Kiro, Windsurf, etc.):** Rendered to each harness's MCP config file identically to root servers (verified in Test 2 for `plugin-srv` → `.codex/config.toml` + `opencode.json`). **Native plugins on Claude / Copilot:** MCP stays inside `.agents/plugins/<plugin>/`; APM writes **no** entry to `.mcp.json` for Claude/Copilot (`install-mcp-servers.md`, `mcp_config_view.py:1374`) |
| **Lockfile tracking** | Recorded in `mcp_servers`, `mcp_configs`, `mcp_target_servers`, and `deployments` (`kind: uri, target: mcp, runtime: <target>, content_hash: sha256:...`). No `mcp_config_provenance` entry (root owns it) | Same fields **plus** `mcp_config_provenance: {<server>: <declaring-package>}` (verified in Test 2: `plugin-srv: demo`) or `bundle:<id>`. Parked/excluded servers record signed `mcp_omissions: {<server>: {declaration: <fingerprint>, reason: <only-apm|untrusted-transitive|unapproved-executables|denied|definition-changed>}}` |
| **Removal / cleanup** | Removing from `apm.yml` + `apm install` removes APM-owned runtime entries (verified against URI `content_hash` receipt; edited entries preserved with exit `1`) | Removing or pruning the declaring package (`apm uninstall` or `apm prune`) automatically removes its contributed MCP entries from all owning runtimes (verified in Test 2 step 6) |

**Rule of thumb (when is MCP a package dependency vs. manifest declaration?):**
- **Manifest declaration (`dependencies.mcp`):** Standalone MCP servers selected directly by the project (e.g., Linear, GitHub, Serena, local stdio tools curated in Instill's MCP catalog).
- **Package dependency (bundled inside an APM package or plugin):** MCP servers tightly coupled to a plugin/package's skills, commands, or `${CLAUDE_PLUGIN_ROOT}` scripts. APM installs, locks, tracks provenance (`mcp_config_provenance`), enforces transitive trust/pinned approvals, and garbage-collects them on `uninstall`/`prune`.

---

## 5. CLI Command Lifecycle & Pin/Refresh Examples

### 5.1 Command Lifecycle Table (`microsoft/apm@0bed940`)

| Command | Mutates `apm.yml`? | Mutates `apm.lock.yaml`? | Mutates `apm_modules/` & Deployed State? | Notes & Guarantees |
|---|---|---|---|---|
| `apm init [--yes] [--target ...]` | Creates (or overwrites with `--yes`) minimal `apm.yml` (`version: 1.0.0`, `includes: auto`) | No | No | Never guesses `targets:` unattended |
| `apm init --discover --apply` | Merges discovered local skill/package paths into `dependencies.apm` | **Yes** (project scope): pins `local_path` in `apm.lock.yaml` (no `deployed_files`); refuses in `CI` if lock exists | No (does not copy/deploy) | Subsequent `apm install --frozen` / `apm audit --ci` require a real `apm install` first |
| `apm install` (bare) | No | Writes only on semantic change (no-op leaves file untouched; promotes to `lockfile_version: "4"`) | Installs locked commits (re-snapshots local paths), deploys primitives/MCP/LSP/native plugins, updates root `.gitattributes` block, retires dropped targets & stale files (with receipt/render proof) | **Auto-switches to `--frozen` when `CI` is truthy and `apm.lock.yaml` exists!** Pass `--no-frozen` to mutate lock in CI |
| `apm install <pkg>...` / `--mcp` | Adds/updates entry in `apm.yml` (bootstraps `apm.yml` if absent; restores on failure) | Updates only named packages (+ their transitive closure) & MCP entries they bring | Deploys named packages; leaves unrelated packages/root MCP servers untouched | `--dev` writes to `devDependencies`; `--root DIR` redirects all outputs to `DIR` while reading `apm.yml` from `$PWD` |
| `apm install --frozen` | **Never** (rejects positional `<pkg>` and `--mcp`) | **Never** | Hydrates missing `apm_modules/` from locked pins and deploys; fails closed (exit `1`, no writes) on missing lock, manifest/ref/transport/MCP drift, local `content_hash` drift, dropped targets, stale `exec_status`, or any `deployed_file_hashes` mismatch | CI-safe reproducibility gate (`cli/install.md`, verified live in Test 2) |
| `apm install --refresh` | No | Rewrites with freshly resolved commits/hashes | Re-resolves all refs upstream, **bypasses package cache**, revalidates marketplaces strictly (no stale cache fallback), transactional staging | Stronger than `--update` (always re-fetches bytes) |
| `apm install --update` | No (deprecated in favor of `apm update`) | Rewrites with newly resolved commits/hashes | Re-resolves entire dependency graph upstream (may reuse cached bytes for newly resolved SHA), transactional staging | Does **not** rewrite 40-char SHA pins in `apm.yml` (unlike `apm update`) |
| `apm lock [--update]` | No | Resolves & writes `apm.lock.yaml` (`--update` refreshes mutable refs upstream) | Populates cache/downloads; **deploys and deletes nothing**; preserves existing `deployed_files`/`deployments` rows | **Warning:** Fresh `apm lock` omits MCP configs & deployed files, so its output fails `apm install --frozen` and `apm audit --ci` until `apm install --no-frozen` runs (verified live in Test 1) |
| `apm lock export` | No | No (read-only) | No | Deterministic CycloneDX 1.5 / SPDX 2.3 SBOM from lockfile (`purl` + `content_hash` + `declared_license`) |
| `apm update [PKGS...] [--dry-run] [--yes] [-f json]` | **Only for full 40-char SHA pins** that have a newer **annotated** non-prerelease semver tag (`<new_sha> # <tag>`) | Rewrites lockfile after consent (`[y/N]`, default No; `--yes` for non-interactive) | Downloads in isolated staging, prints primitive-level diff plan (`+`/`-`/`~`), deploys updated packages, reconciles dropped targets & executable approvals, revalidates marketplaces strictly | Restores empty `apm_modules/` without prompting if refs unchanged; skips/retains SHA pins lacking annotated semver tags |
| `apm outdated [-f json]` | No | No (read-only) | No | Compares locked entries against upstream tags/branches/annotated-tag SHA candidates |
| `apm prune [--dry-run]` | No (requires `apm.yml`) | Removes orphan dependency entries, orphan MCP/LSP records, and repairs stale `deployments` ledger owners | Offline only. Deletes orphan `apm_modules/`, receipt/render-verified deployed files, orphan MCP/LSP entries, merged hook entries, and revoked native plugins | Keeps empty `apm.lock.yaml` if zero deps remain (verified live in Test 2 step 6) |
| `apm uninstall <PKGS...> [--trust-lockfile]` | Removes declared entry (+ its `executables.allow` pin; keeps `executables:` block) | Removes entries & unused transitive orphans; re-anchors shared surviving transitive deps; keeps empty lockfile if zero remain | Removes `apm_modules/`, deployed files (strict receipt/render proof unless `--trust-lockfile`), hooks, MCP/LSP entries, native plugins | Refuses before writing if a managed file/hook was edited or lacks evidence. Local bundles remove hooks only |
| `apm compile [--clean] [--check] [--root DIR]` | No | Only when a `targets:` contraction removes deployed files | Renders `AGENTS.md` / `CLAUDE.md` / `GEMINI.md` (`--clean` removes orphaned generated context files; `--check` exits non-zero on drift without writing) | Never overwrites hand-authored unmarked `AGENTS.md` (supports `managed_section` markers) |
| `apm audit [--ci] [--strip]` | No | No (read-only) | `--strip` strips hidden Unicode; `--ci` replays install in scratch dir and runs **17 baseline checks** (exit `1` on violation) | `apm audit --ci` refuses unknown lockfile fields; upgrade CI APM first |
| `apm deps list \| tree \| why \| clean` | No | No | `clean` deletes `apm_modules/` only (keeps `apm.yml` and `apm.lock.yaml`) | `list` prints portable `_local/<name>` keys for `uninstall` |

### 5.2 Concrete Pin & Refresh Examples

#### Example A: Immutable 40-char Commit SHA Pin (Instill's Current Model)
```yaml
# apm.yml
dependencies:
  apm:
    - git: https://github.com/acme/agent-skills.git
      path: skills/code-review
      ref: 3f2a9c1000000000000000000000000000000001
```
- **Plain `apm install` / `apm install --frozen`:** Installs `3f2a9c1...` (after verifying once over the network that `3f2a9c1...` is reachable from an origin branch or tag). Never moves the pin.
- **`apm update --yes`:**
  - If `acme/agent-skills` publishes an **annotated** semver tag `v1.2.0` (or `code-review-v1.2.0` / `code-review--v1.2.0`) pointing to `b71e04d...`, APM rewrites `apm.yml` to:
    `ref: b71e04d000000000000000000000000000000002 # v1.2.0`
    and updates `apm.lock.yaml` (`resolved_commit`, `resolved_tag`, `deployed_file_hashes`).
  - If the repo has **no annotated semver tag** (only branch commits or lightweight tags), `apm update` logs one summary warning and **retains `3f2a9c1...` unchanged**. Moving it requires editing `ref:` in `apm.yml` (e.g. via `instill library update` + `pick`) and running `apm install --no-frozen`.

#### Example B: Semver Range Pin (Git Tags or Marketplace)
```yaml
# apm.yml
dependencies:
  apm:
    - git: acme/agent-skills
      path: skills/code-review
      ref: "^1.2.0"
```
- **First `apm install`:** Resolves highest matching tag (e.g. `v1.4.2`) → writes `constraint: "^1.2.0"`, `resolved_tag: v1.4.2`, `version: "1.4.2"`, `resolved_commit: <40-char-sha>`, `resolved_at: <rfc3339>` to `apm.lock.yaml` (`lockfile_version: "4"`).
- **Subsequent `apm install` / `apm install --frozen`:** Replays `<40-char-sha>` deterministically without re-resolving tags.
- **Refresh:** `apm outdated` reports newer matching tags; `apm update` moves the lockfile to `v1.5.0` without changing `apm.yml`.

#### Example C: Project-Committed Claude/Copilot Marketplace (Zero Global State)
```yaml
# apm.yml
marketplaces:
  - name: pbakaus
    source: https://github.com/pbakaus/impeccable
    ref: main   # or tag/SHA
dependencies:
  apm:
    - name: impeccable
      marketplace: pbakaus
```
- **First `apm install`:** Fetches `.claude-plugin/marketplace.json` in memory (no `apm marketplace add`), resolves plugin source + commit, locks `repo_url`, `resolved_commit`, `discovered_via: pbakaus`, `marketplace_plugin_name: impeccable`, `source_url`, `source_digest`.
- **Subsequent `apm install` / `apm install --frozen`:** Replays locked commit **without contacting the marketplace**.
- **Refresh:** `apm update impeccable@pbakaus` revalidates the marketplace strictly (no stale cache), accepts any publisher ref move, updates `apm.lock.yaml` and deployed files.

#### Example D: Local Path Pin & Drift Detection
```yaml
# apm.yml
dependencies:
  apm:
    - path: ./packages/my-skill
```
- **First `apm install`:** Computes framed SHA-256 `content_hash` over `./packages/my-skill` and stores it in `apm.lock.yaml`.
- **Local edit + `apm install --frozen`:** Fails closed with `local dependency './packages/my-skill' content differs from its locked snapshot`.
- **Local edit + `apm install`:** Re-snapshots source, updates deployed files and `content_hash` in `apm.lock.yaml`.

---

## 6. What Instill Can Drop vs. What APM `1.0.0` Cannot Replace

### 6.1 Local Marketplace Mirroring (`$LIBRARY/plugins/marketplaces/<name>/`)

| Sub-problem | Can APM `1.0.0` Replace It? | Analysis |
|---|---|---|
| **Consuming Claude (`.claude-plugin/marketplace.json`) or Copilot (`.github/plugin/marketplace.json`) Git marketplaces in a project** | **YES** | Project-root `marketplaces:` + `{name, marketplace, version?}` works on a fresh clone / CI with zero global `apm marketplace add` state, caches catalogs in `~/.apm/cache/marketplace/`, locks `resolved_commit` + `source_url` + `source_digest`, and replays offline without re-querying the catalog. Alternatively, Instill can emit direct `{git, path, ref}` SHA pins without keeping a full local checkout mirror. |
| **Consuming Codex repository marketplaces (`.agents/plugins/marketplace.json`)** | **NO** | APM `1.0.0` does **not** probe `.agents/plugins/marketplace.json`, does **not** allow `path:` in `apm.yml`'s `marketplaces:`, and rejects Codex's `{"source": {"source": "local", "path": "./..."}}` plugin entries as `unsupported source type 'local'` (verified live). |
| **Project-scope installation of Codex-only plugins (`.codex-plugin/plugin.json` without root `plugin.json`/`SKILL.md`/`.apm/`)** | **NO** | APM `1.0.0` explicitly refuses project-scope installation of `.codex-plugin/plugin.json` bundles (user-scope `-g --target codex` with Codex CLI ≥ `0.163.0` on macOS arm64 only). Note: if a Codex marketplace plugin carries root `plugin.json` or `skills/`/`SKILL.md`, APM can install its directory via `{git, path, ref}` as a Claude plugin collection or skill collection — which removes the need for a *local disk mirror*, though Instill still owns Codex marketplace index parsing. |
| **Library-level offline browsing, curation (category/description), and explicit SHA-pin review before `pick`** | **NO** | APM has no developer-local typed Library catalog (`skills.csv`/`plugins.csv`/`mcp.csv`) or two-step `library update` → review → `pick` workflow. However, Instill only needs Git-object metadata reads (like ADR 0004) — **not** a permanent local working-tree checkout under `plugins/marketplaces/<name>/` — for repositories whose plugins APM can install via `{git, path, ref}` or `marketplaces:`. |

### 6.2 Instill's `apm.lock.yaml` Parsing (`sync.go`, `project_overwrite.go`, `project_selection_apply.go`)

| Instill Lock-Parsing Logic | Can APM `1.0.0` Replace It? | Analysis |
|---|---|---|
| **Local skill content drift (`sync.go:reportSkillContentDrift`)** | **LARGELY YES** | APM `1.0.0` records framed `content_hash` on every local dependency and verifies both local-source drift (`apm install --frozen`) and deployed-file drift (`apm audit --ci`). Instill only needs to read `apm.lock.yaml` here if `instill status` wants to print per-Library-name `hash mismatch: skill <name>` lines without invoking `apm audit` / `--frozen`. |
| **Deployed-file presence, hash integrity, target contraction, and stale MCP/file cleanup (`project_selection_apply.go`, `project_overwrite.go`)** | **YES (for APM-owned targets)** | APM `1.0.0` now natively performs: (1) target contraction on `apm install`, (2) full orphan package + deployed file + contributed MCP/LSP + hook cleanup on `apm prune` / `apm uninstall`, (3) `apm audit --ci` (17 checks including `config-consistency`, `native-mcp-ownership`, `content-integrity`, `deployed-files-present`, `lockfile-targets-current`, `drift`, `agents-md-current`), and (4) `apm install --frozen` pre- and post-deploy verification. |
| **Destructive reset of *user-authored / unmanaged* target files & MCP entries (`pick --overwrite`)** | **NO (by design)** | APM `1.0.0` deliberately **refuses** to overwrite or delete user-authored/edited files, hooks, or differing MCP entries (even with `--force` for MCP collisions). If `instill pick --overwrite` must remain authoritative over hand-authored target files/configs, Instill must still perform its pre-install reset; post-install verification for APM-managed targets can delegate to `apm audit --ci` instead of re-implementing lockfile/MCP schema validation in Go. |
| **Instill-specific overlays outside APM** | **NO** | APM does **not** replace: (1) OpenCode plugin `.ts`/`.js` copies to `.opencode/plugins/instill-*` (ADR 0001), (2) Instill's `enabled` toggle preservation on OpenCode/Codex MCP entries across installs (note: APM `1.0.0` now supports `enabled` on OpenCode `dependencies.mcp` entries in `manifest-schema.md` §4.2.2, which can replace OpenCode-side preservation if Instill writes it to `apm.yml`, but Codex `enabled` preservation remains Instill-owned), (3) Pi MCP config reconciliation (see sibling ticket `instill-k7i.2`), (4) Library-catalog-vs-manifest drift (`update available` / `available in library` / `removed from library` in `instill status`). |

### 6.3 Critical Integration Hazards Discovered in APM `1.0.0`
1. **CI Auto-Frozen Breakage **[VERIFIED: CLI]**:** In APM `1.0.0`, whenever `CI` is set (non-empty, not `0`/`false`) and `apm.lock.yaml` exists, `apm install` silently becomes `apm install --frozen`. Because `internal/instill/apm_runner.go:81` and `project_selection_apply.go:110` invoke `apm install --root <root>` without `--no-frozen`, running `instill pick` or `instill sync` in CI (or any environment with `CI=true`) after modifying `apm.yml` will fail with `--frozen: apm.lock.yaml is out of sync with apm.yml`. Instill must explicitly choose `--no-frozen` for mutating `pick`/`sync` operations (and optionally offer `--frozen` for CI-only sync).
2. **Native Plugin Layout Shift (APM `0.37+`) **[DOCUMENTED]**:** For `claude` (and `copilot` at project scope), APM `1.0.0` deploys `.claude-plugin/plugin.json` packages **whole** to `.agents/plugins/<plugin>/` and writes `.claude/settings.json` + `.github/copilot/settings.json` (plus `~/.claude/plugins/known_marketplaces.json` for trusted folders), keeping plugin MCP servers inside the plugin instead of `.mcp.json` — and native plugins are documented not to load in `claude -p` unless `skills: ["*"]` is set on the dependency. Instill's `pick --overwrite` currently expects loose primitive/MCP deployment and would fail verification on native Claude plugins unless adapted or opted into `skills: ["*"]`.
3. **Commit SHA Reachability Network Dependency **[VERIFIED: SOURCE]**:** Instill pins remote skills/plugins to 40-char SHAs. On a cold cache, APM `1.0.0` requires network access once to verify the SHA is reachable from an origin branch/tag, and refuses force-pushed/orphaned/PR-only SHAs.

---

## 7. Explicit Gaps & Unverified Cases

1. **Codex marketplace consumption (`[UNSUPPORTED]`):** Verified in source (`marketplace/client.py:96-100`, `marketplace/models.py:66`) and live CLI (Test 1) that APM `1.0.0` cannot consume `.agents/plugins/marketplace.json` or Codex `{"source": "local", "path": "..."}` entries.
2. **Workspaces / shared monorepo lockfile (`[UNSUPPORTED]`):** Explicitly excluded from OpenAPM `1.0.0` (`docs/src/content/docs/specs/openapm-v1.0.0.md` §1.1).
3. **Remote Git 40-char SHA `apm update` & reachability fetch (`[VERIFIED: SOURCE]`, `[UNVERIFIED: LIVE NETWORK]`):** Verified directly in `src/apm_cli/deps/revision_pins.py` and `src/apm_cli/cache/commit_reachability.py`; not exercised against a live remote GitHub repository to avoid external network dependency in isolated verification.
4. **Remote Git marketplace via `marketplaces:` in `apm.yml` (`[VERIFIED: SOURCE]`, `[VERIFIED: CLI FOR LOCAL CATALOG]`):** Verified live for a local Claude marketplace in `apm.yml` (Test 2) and in `project_marketplaces.py` / `client.py` / `resolver.py` for remote Git/HTTPS catalogs; remote HTTPS/GitHub marketplace fetch was not executed over live network.
5. **Private registry (`registries:` / `id:` / `version:`) and `replace:` candidate (`[DOCUMENTED]`, `[UNVERIFIED: CLI]`):** Both are experimental/unratified in APM `1.0.0` (`registries:` requires `apm experimental enable registries`; `replace:` requires explicit candidate `$schema` and lockfile `"3"`). Not tested live.
6. **Project-scope `{git, path, ref}` pointing at a Codex-marketplace plugin directory containing root `plugin.json` vs. `.codex-plugin/plugin.json` only (`[DOCUMENTED]`, `[UNVERIFIED: CLI]`):** Per `docs/.../package-types.md`, root `plugin.json` takes precedence over `.codex-plugin/plugin.json` and installs as a Claude plugin collection at project scope, whereas `.codex-plugin/plugin.json` alone fails at project scope; not live-tested against a remote Git subpath.

---

## 8. Primary Sources Cited

- **APM Release & Installed Binary:** `microsoft/apm` tag `v1.0.0`, commit `0bed940a8fc4319254c7b32b29ef09de7eed03cc` (2026-12-18); `/opt/homebrew/bin/apm` (`1.0.0 (0bed940)`).
- **APM Source Code (`microsoft/apm@0bed940`):**
  - `src/apm_cli/models/dependency/reference.py`
  - `src/apm_cli/deps/revision_pins.py`
  - `src/apm_cli/deps/plugin_parser.py`
  - `src/apm_cli/deps/git_file_transport.py`
  - `src/apm_cli/cache/commit_reachability.py`
  - `src/apm_cli/marketplace/{client.py,models.py,resolver.py,project_marketplaces.py,user_manifest.py,output_mappers.py}`
  - `src/apm_cli/install/phases/services.py`
  - `src/apm_cli/install/mcp/integration.py`
  - `src/apm_cli/integration/mcp_config_view.py`
- **APM Official Docs & Spec (`microsoft/apm@0bed940`):**
  - `docs/src/content/docs/specs/openapm-v1.0.0.md`
  - `docs/src/content/docs/reference/{manifest-schema.md,lockfile-spec.md,package-types.md}`
  - `docs/src/content/docs/consumer/{install-packages.md,install-plugins.md,installing-from-marketplaces.md,install-mcp-servers.md,approve-executables.mdx,update-and-refresh.mdx,run-in-ci.mdx}`
  - `docs/src/content/docs/reference/cli/{init.md,install.md,lock.md,update.md,prune.md,uninstall.md,marketplace.md}`
- **Instill Baseline (`AvogadroSG1/instill`):**
  - `CONTEXT.md`, `docs/reference/apm-manifest-schema.md`
  - `docs/adr/{0002,0003,0004,0008,0009}-*.md`
  - `internal/instill/{apm_runner.go,apm_manifest.go,pick_skills.go,plugin_marketplace.go,remote_plugin.go,remote_skill.go,sync.go,project_overwrite.go,project_selection_apply.go}`
