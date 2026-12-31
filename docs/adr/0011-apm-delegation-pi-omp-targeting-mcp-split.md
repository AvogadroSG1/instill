# ADR 0011: APM Delegation, Pi/OMP Targeting, and the MCP Split

- **Status:** Accepted
- **Date:** 2026-12-30
- **Supersedes:** ADR 0008 (Claude and Codex Plugin Marketplace Discovery), ADR 0009 (APM 0.39.0 Remote MCP Shapes & Overwrite Verification Contract)

## Decision

Instill delegates all package retrieval, lock state, security scanning, and harness rendering to APM 1.0.2 or newer, and owns only the Library catalog, project selection, and the Pi/OMP overlays. Pi is a native pi target in the top-level `targets:`; OMP is instill-owned only, persisted under `x-instill.targets` and backed by a synthesized `agent-skills` APM target when no other `.agents/skills` target is present, so the effective target set is the union of `targets:` and `x-instill.targets`. MCP rendering is split by ownership: `.pi/mcp.json` is APM-owned entirely, while `.omp/mcp.json` plus the `.omp/.instill-mcp.json` MCP ledger are Instill-owned and reconciled only from self-defined `dependencies.mcp`. This retires the APM 0.39.0 remote-MCP shape table, the overwrite-verification contract, and the pi-mcp-adapter integration in favour of APM 1.0.2's native rendering.

## Context

APM 1.0.2 renders Pi natively, including `.pi/mcp.json`, so Instill's hand-rolled Pi MCP adapter deployment and per-target remote-shape verification (ADR 0009) became redundant machinery pinned to an old APM release. OMP, by contrast, has no APM target of its own: Instill must persist OMP intent separately from APM's `targets:` and synthesize an `agent-skills` backing so skill content still reaches `.agents/skills/`. OMP-only projects (OMP in `x-instill.targets`, only `agent-skills` in `targets:`) need package-only installation followed by an explicit `apm compile --target pi` to render the Pi overlay, and their audit failures are waived by the OMP-only audit waiver rather than failing `instill status` or `pick --overwrite`.

## Considered Options

**Option A (chosen): Delegate to APM 1.0.2; split MCP ownership by harness.** Pi rendering and `.pi/mcp.json` are APM's job; OMP intent lives in `x-instill.targets` with an `agent-skills` backing; Instill reconciles `.omp/mcp.json` from `dependencies.mcp` only, tracked by the `.omp/.instill-mcp.json` ledger. One APM floor (1.0.2) replaces per-target shape knowledge.

**Option B: Keep the ADR 0009 shape table and overwrite verification.** Pinning Instill's verification to a specific APM release's `_remote_shapes.py` table meant every APM upgrade risked silent verification failures, and the table said nothing about OMP. Rejected: the knowledge belongs in APM, not in a second implementation.

**Option C: Make OMP a top-level APM target.** Writing `omp` into `targets:` would claim APM renders OMP artifacts it does not render, and APM would prune or mis-render the synthesized backing. Rejected: `x-instill.targets` keeps instill-owned intent honest and lets the `agent-skills` backing be hidden when another `.agents/skills` target already covers it.

## Consequences

- APM 1.0.2 is a hard floor: `instill bootstrap` and every project command refuse older APM, and CI pins APM 1.0.2. Pi 1.10.0 and OMP 19.8.6 are the harness floors reported by `instill status`.
- OMP-only installs run `apm install --only=apm` (sync only when MCP dependencies are present; `pick --overwrite` unconditionally for OMP-only projects) and then `apm compile --target pi`; the OMP-only audit waiver waives failing audit checks for OMP-only projects so a missing Pi rendering path does not block `instill status` or `pick --overwrite`.
- `instill status` and `pick --overwrite` run `apm audit --ci --no-policy --no-drift --no-fail-fast -f json`; plain `instill sync` does not run the audit. Sync is manifest-read-only: it never writes `apm.yml` and never advances pins. Frozen sync verifies the OMP MCP ledger read-only.
- Plugin marketplaces are ephemeral Git snapshots emitting direct `{git, path, ref}` dependencies into `apm.yml`; there is no local mirror under `plugins/marketplaces/` to keep in sync.
- The Prompt Library entry type is retired; prompts are modelled as Skills.
