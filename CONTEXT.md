# instill

Instill is a CLI that curates typed Library entries for AI coding projects and delegates package installation and harness rendering to APM.

## Language

**Library**:
A developer-local collection of typed catalog entries. Its path is configured by `INSTILL_LIBRARY_PATH`, the legacy `SKILL_LIBRARY_PATH`, or `~/.config/instill/config.json`.

**Library entry**:
A named catalog record of type Skill, Plugin, MCP Server, Instruction, or Prompt. Entries can reference local Library content; Skills and Plugins can also reference immutable Git sources.

**Skill**:
A package containing agent instructions rooted at `SKILL.md` that Instill supplies to APM. Skills are one Library entry type and MUST NOT be used as the generic term for Plugins or other entry types.

**Plugin**:
A harness plugin artifact containing extension metadata, commands, Skills, hooks, or related content that APM normalizes and installs as a package. A repository-backed Plugin is discovered through publisher-maintained Claude or Codex marketplace metadata and pinned by repository, package path, and commit SHA.

**Plugin marketplace**:
A publisher-curated catalog of Plugins available from a Git repository. A Library marketplace represents one repository and uses either the Claude or Codex marketplace format.

**Project**:
A directory containing the committed APM manifest `apm.yml`. Instill discovers a Project by walking up from the current directory.

**APM manifest**:
The committed `apm.yml` file declaring selected APM packages, MCP Servers, and harness targets. It is the project selection contract written by Instill and consumed by APM.

**Source pin**:
The full immutable Git commit SHA recorded in a Skill or Plugin catalog entry and copied into `apm.yml` by an explicit `pick`. `sync` MUST NOT advance source pins.

**APM lockfile**:
The `apm.lock.yaml` installation state owned by APM. It MUST NOT be treated as the Library catalog or the project selection contract.

**Sync**:
The operation that runs APM install and compile for the existing manifest selection, then copies OpenCode plugin files. Sync installs selected pins and renders configured targets; it MUST NOT discover newer Git revisions.

**OpenCode plugin copy**:
A file Sync writes to `.opencode/plugins/instill-<package>-<file>` from a selected APM package's `opencode/plugins/` directory when `opencode` is a target. The `instill-` prefix is the ownership marker (ADR 0001): Sync reconciles only prefixed files and never touches others.

**Extension ledger**:
A committed `.pi/.instill-extensions.json` or `.omp/.instill-extensions.json` file recording every managed extension, OMP hook, and declarative hook index path Sync or Pick wired into `.pi/extensions/`, `.omp/extensions/`, or `.omp/hooks/{pre,post}/`. The ledger is the ownership marker (ADR 0010): reconciliation prunes only ledger-listed paths, deletes empty ledgers, and never touches unmanaged hand-authored files.

**Hook index**:
A deterministic `.pi/.instill-hooks.json` or `.omp/.instill-hooks.json` file projecting declarative JSON hooks (`hooks/hooks.json`, `.apm/hooks/*.json`) from selected packages that ship no native TS/JS extension into the six `pi-omp-hooks-bridge` bridge events. It carries only `type: "command"` hooks, sorted by package, event, and command, and is tracked in the Extension ledger.

**Remote MCP shape**:
The per-harness JSON/TOML representation APM emits for remote (`http` or `sse`) MCP Servers, pinned to APM 0.39.0's `_remote_shapes.py` table (including retired legacy keys) as documented in ADR 0009.

**Overwrite verification**:
The post-install check `instill pick --overwrite` runs against APM lock state and project-local harness configs. It enforces exact placeholder matching on the APM lockfile, accepts single-pass install-time environment expansion for headers on legacy resolving targets (`gemini`, `antigravity`, legacy `claude`), and rejects unsupported SSE targets (`codex`, `antigravity`) before resetting project files.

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

- Instill MUST own Library discovery, catalog curation, project selection, copied Instruction or Prompt content, and OpenCode plugin copies (APM has no OpenCode plugin primitive).
- APM MUST own package retrieval, lock state, security scanning, and harness-specific rendering.
- Local and Git-backed Skills and Plugins share `dependencies.apm`; typed catalog membership is the Instill ownership boundary.
- Git package replacement and removal use stable identity (`repository + package path`), while exact installation changes include the immutable ref.
- Incremental selection changes preserve Project entries not owned by the modified typed Library selection; a complete replacement makes the typed selection and Project targets authoritative for project-local managed output. User-global state remains outside the Project ownership boundary.

## Example Dialogue

> **Developer:** "Does `instill sync` update Impeccable to the latest commit?"
>
> **Domain expert:** "No. Run `library update` to refresh the Library source pin, review it, then run `pick` to update the Project manifest. `sync` installs that selected pin."

> **Developer:** "Can one repository publish several Plugins?"
>
> **Domain expert:** "Yes. Register the repository with `--name` so Instill selects one plugin declared in its root Claude marketplace."

*Authored By Peter O'Connor with Assistance from OpenCode (openai/gpt-5.6-sol) · 2026-08-22 · Instill ubiquitous language and architecture context*
