# instill

Instill is a CLI that curates typed Library entries for AI coding projects and delegates package installation and harness rendering to APM. APM 1.0.2 or newer is the required install engine; Pi 1.10.0 or newer and OMP 19.8.6 or newer are the supported harness floors.

## Language

**Library**:
A developer-local collection of typed catalog entries. Its path is configured by `INSTILL_LIBRARY_PATH`, the legacy `SKILL_LIBRARY_PATH`, or `~/.config/instill/config.json`.

**Library entry**:
A named catalog record of type Skill, Plugin, MCP Server, or Instruction. Entries can reference local Library content; Skills and Plugins can also reference immutable Git sources. The Prompt type is retired: model prompts as Skills instead.

**Skill**:
A package containing agent instructions rooted at `SKILL.md` that Instill supplies to APM. Skills are one Library entry type and MUST NOT be used as the generic term for Plugins or other entry types.

**Plugin**:
A harness plugin artifact containing extension metadata, commands, Skills, hooks, or related content that APM normalizes and installs as a package. A repository-backed Plugin is discovered through a Plugin marketplace and pinned by repository, package path, and commit SHA.

**MCP Server**:
A Model Context Protocol server definition (transport, command or URL, environment, and headers) that a Project installs so harnesses can reach external tools and data. MCP Servers are one Library entry type; their installation is split by harness (see **MCP ledger** and ADR 0011).

**Instruction**:
A standing instruction document that a Project installs to shape agent behavior. Instructions are one Library entry type.

**Plugin marketplace**:
A publisher-curated catalog of Plugins available from a Git repository. Registering a Plugin marketplace with `instill library add plugin-marketplace <owner/repo>` takes an ephemeral Git snapshot and emits direct `{git, path, ref}` dependencies into `apm.yml`; no local mirror is kept under `plugins/marketplaces/`.

**Skill repository**:
A Git repository publishing several Skills under one name, registered with `instill library add skill-repo <repo>` and given a `--name` namespace prefix. Its members are cataloged as `<name>/<skill>` entries and tracked in the `skills/skill-repos.json` sidecar; refreshing the repository refreshes every member together.

**Project**:
A directory containing the committed APM manifest `apm.yml`. Instill discovers a Project only in the current directory; it never walks up to a parent.

**APM manifest**:
The committed `apm.yml` file declaring selected APM packages, MCP Servers, and harness targets. It is the project selection contract written by Instill and consumed by APM. The effective target set is the union of the top-level `targets:` and the instill-owned `x-instill.targets`: Pi is a native APM target, while OMP is persisted only under `x-instill.targets` and backed by a synthesized `agent-skills` APM target when no other `.agents/skills` target is present.

**Source pin**:
The full immutable Git commit SHA recorded in a Skill or Plugin catalog entry and copied into `apm.yml` by an explicit `pick`. `sync` MUST NOT advance source pins.

**APM lockfile**:
The `apm.lock.yaml` installation state owned by APM. It MUST NOT be treated as the Library catalog or the project selection contract.

**Sync**:
The operation that runs APM install and compile for the existing manifest selection, then reconciles Pi/OMP extension wiring, declarative hook indexes, and the OMP MCP overlay. Sync is manifest-read-only: it never writes `apm.yml`, never advances pins, and verifies read-only under `--frozen`. It installs selected pins and renders configured targets; it MUST NOT discover newer Git revisions.

**Extension ledger**:
A committed `.pi/.instill-extensions.json` or `.omp/.instill-extensions.json` file recording every managed extension, OMP hook, and declarative hook index path Sync or Pick wired into `.pi/extensions/`, `.omp/extensions/`, or `.omp/hooks/{pre,post}/`, sorted by path. The ledger is the ownership marker (ADR 0010): reconciliation prunes only ledger-listed paths, deletes empty ledgers, and never touches unmanaged hand-authored files.

**MCP ledger**:
The committed `.omp/.instill-mcp.json` file recording the `{"servers": [...]}` Instill manages in `.omp/mcp.json`. Instill reconciles `.omp/mcp.json` only from self-defined `dependencies.mcp`; `.pi/mcp.json` is APM-owned entirely. The ledger is the ownership marker for Instill-owned OMP MCP entries (ADR 0011).

**Declarative hook index**:
A deterministic `.pi/.instill-hooks.json` or `.omp/.instill-hooks.json` file projecting declarative JSON hooks (`hooks/hooks.json`, `.apm/hooks/*.json`) from selected packages that ship no native TS/JS extension into the six `pi-omp-hooks-bridge` bridge events. It carries only `type: "command"` hooks, sorted by package, event, and command, and is tracked in the Extension ledger. Bundles shipping a native TS/JS extension suppress their JSON hooks.

**Remote MCP shape**:
The per-harness JSON/TOML representation APM emits for remote (`http` or `sse`) MCP Servers. Instill no longer pins a per-target shape table or post-install overwrite verification contract: APM 1.0.2 owns rendering, and Instill delegates MCP rendering to APM for native targets, reconciling only the Instill-owned OMP overlay (ADR 0011).

**Overwrite verification**:
Retired. `instill pick --overwrite` no longer verifies generated runtime MCP definitions against a pinned shape table; APM 1.0.2 rendering is authoritative and Instill verifies only its own overlays (the OMP MCP ledger and extension ledgers) read-only. See ADR 0011.

## Relationships

```mermaid
flowchart LR
    Library[Typed Library catalogs] --> Pick[instill pick]
    Pick --> Manifest[apm.yml]
    Manifest --> Install[APM install]
    Install --> Lock[apm.lock.yaml]
    Install --> Compile[APM compile]
    Compile --> Harnesses[Harness artifacts]
```

- Instill MUST own Library discovery, catalog curation, project selection, and the Pi/OMP overlays (extension wiring, declarative hook indexes, and the OMP MCP ledger). APM has no OpenCode plugin primitive, and the former OpenCode plugin copy is retired: Sync leaves pre-existing `.opencode/plugins/instill-*` files untouched.
- APM MUST own package retrieval, lock state, security scanning, and harness-specific rendering, including `.pi/mcp.json` for Pi.
- Local and Git-backed Skills and Plugins share `dependencies.apm`; typed catalog membership is the Instill ownership boundary.
- Git package replacement and removal use stable identity (`repository + package path`), while exact installation changes include the immutable ref.
- Incremental selection changes preserve Project entries not owned by the modified typed Library selection; a complete replacement makes the typed selection and Project targets authoritative for project-local managed output. User-global state remains outside the Project ownership boundary.
- `instill status` reports grouped diagnostics (Library vs manifest / Install & lock state / Pi/OMP overlays); informational findings exit 0, and `--portable` is the strict gate.

## Example Dialogue

> **Developer:** "Does `instill sync` update Impeccable to the latest commit?"
>
> **Domain expert:** "No. Run `library update` to refresh the Library source pin, review it, then run `pick` to update the Project manifest. `sync` installs that selected pin."

> **Developer:** "Can one repository publish several Skills?"
>
> **Domain expert:** "Yes. Register the repository with `instill library add skill-repo owner/repo --name namespace`, then pick its members by their namespaced names."

*Authored By Peter O'Connor with Assistance from OpenCode (openai/gpt-5.6-sol) · 2026-08-22 · Instill ubiquitous language and architecture context*
