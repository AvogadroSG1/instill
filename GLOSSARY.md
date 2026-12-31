# Instill

Instill is a CLI that curates a typed Library of agent capabilities for AI coding projects and delegates package installation and harness rendering to APM. This glossary defines the vocabulary shared by the Library, the Project, and the APM manifest.

## Language

**Library**:
A developer-local collection of typed catalog entries that a Project selects from. It is the curated source of what a Project may install.
_Avoid_: catalog, registry, repo

**Library entry**:
A named catalog record in the Library, of one of four types: Skill, Plugin, MCP Server, or Instruction. A Library entry is the unit a Project selects.
_Avoid_: item, package, prompt

**Skill**:
A package of agent instructions rooted at a `SKILL.md` file, supplied by Instill to APM for installation into a Project. A Skill is one Library entry type and is never used as the generic term for other entry types.
_Avoid_: prompt, capability

**Plugin**:
A harness plugin artifact — extension metadata, commands, Skills, hooks, or related content — that APM normalizes and installs as a package. A Plugin is one Library entry type.
_Avoid_: skill, extension

**MCP Server**:
A Model Context Protocol server definition — a command, URL, and connection settings — that a Project installs so harnesses can reach external tools and data. An MCP Server is one Library entry type.
_Avoid_: MCP adapter, tool server

**Instruction**:
A standing instruction document that a Project installs to shape agent behavior in that Project. An Instruction is one Library entry type.
_Avoid_: prompt, rule file

**Plugin marketplace**:
A publisher-curated catalog of Plugins published from a Git repository. Registering a Plugin marketplace makes its Plugins available as Library entries.
_Avoid_: plugin registry, store

**Skill repository**:
A Git repository that publishes several Skills under one name, so the Skills can be added, refreshed, and pinned together as a group. A Skill repository is a source of Library entries, not itself a Library entry.
_Avoid_: skill package, monorepo

**Project**:
A directory containing a committed APM manifest. A Project is the unit that selects Library entries and installs them for its harnesses.
_Avoid_: workspace, app

**APM manifest**:
The committed `apm.yml` file in a Project declaring selected APM packages, MCP Servers, and harness targets. It is the Project's selection contract, written by Instill and consumed by APM.
_Avoid_: lockfile, config

**Source pin**:
The full immutable Git commit SHA recorded for a Skill or Plugin Library entry and copied into the APM manifest when the entry is selected. A Source pin records exactly which revision a Project installs.
_Avoid_: version, ref

**APM lockfile**:
The `apm.lock.yaml` installation state owned by APM, recording what was resolved and installed for a Project. It is installation state, not the Library catalog or the selection contract.
_Avoid_: manifest, catalog

**Sync**:
The operation that installs and renders the Project's existing APM manifest selection — running APM install and compile, then reconciling Pi and OMP overlays — without changing the selection or advancing any Source pin.
_Avoid_: update, upgrade, install

**Extension ledger**:
A committed record, one per Pi or OMP harness directory, listing every extension, hook, and hook index path Instill manages in that directory. The Extension ledger is the ownership marker: only ledger-listed paths are reconciled or pruned.
_Avoid_: manifest, registry

**MCP ledger**:
A committed record in the OMP harness directory listing the MCP Servers Instill manages in the OMP MCP configuration. The MCP ledger is the ownership marker for Instill-owned OMP MCP entries.
_Avoid_: MCP config, adapter file

**Declarative hook index**:
A generated, deterministic index of declarative JSON hooks from selected packages, projecting them onto the events a Pi/OMP hooks bridge understands. It exists only for packages that declare JSON hooks but ship no native extension of their own.
_Avoid_: hook config, bridge config
