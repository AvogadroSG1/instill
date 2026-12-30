# Plan: instill-ahq — APM-First Instill with First-Class Pi and Oh My Pi Support

Epic: `instill-ahq` (base `866978e`, branch `orchestrate/instill-ahq`,
worktree `/Users/avogadro/peter_code/instill-orchestrate-instill-ahq`).
All 17 children open; dependency order below is derived from `bd` blocks edges.

## Dependency order

| # | Bead | Depends on |
|---|------|-----------|
| 1 | instill-ahq.1 APM >= 1.0.2 floor; retire shims/Prompts/legacy env | — |
| 2 | instill-ahq.2 Retire overlays + Go lockfile parsing; read-only APM sync | .1 |
| 3 | instill-ahq.3 First-class pi/omp targets, x-instill projection | .2 |
| 4 | instill-ahq.4 Cwd-only discovery, minimal init, implicit first-pick | .3 |
| 5 | instill-ahq.5 Canonical `<type>:<name>` pick + cumulative 4-type TUI | .4 |
| 6 | instill-ahq.6 Multi-host Git identity, --ref pinning, mirrorless marketplaces | .2 |
| 7 | instill-ahq.7 skill-repo source discovery | .6 |
| 8 | instill-ahq.8 Review-gated library update | .7 |
| 9 | instill-ahq.9 Split Pi/OMP MCP management | .3 |
| 10 | instill-ahq.10 Extension/hook symlink wiring + JSON hook index | .3 |
| 11 | instill-ahq.11 Pi/OMP-only add-hooks | .10 |
| 12 | instill-ahq.12 Interactive pick --overwrite | .5, .9, .10 |
| 13 | instill-ahq.13 Grouped status, apm audit, --portable | .4, .6, .9, .10 |
| 14 | instill-ahq.14 CI APM 1.0.2 pin + Tier 2 contracts Groups 1–2 | .8, .12, .13 |
| 15 | instill-ahq.15 Tier 2 contracts Groups 3–5 | .11, .14 |
| 16 | instill-ahq.16 Tier 3 real-harness smoke (Pi >= 1.10.0, OMP >= 19.8.6) | .5, .9, .10 |
| 17 | instill-ahq.17 GLOSSARY.md, supersede ADRs 0001/0008/0009, new ADRs, docs | .8, .11, .12, .13 |

Note: .6 depends only on .2, so it may run after .2 in parallel with the
.3–.5 chain only if file scopes are disjoint; default is serial.

## Settled definitions (from epic spec)

- APM >= 1.0.2 is the sole package/pin/lock/audit backbone; `MinAPMVersion = "1.0.2"`.
- Library types: Skill, Plugin, MCP Server, Instruction (Prompt retired).
- Pi: native `targets: [pi]`; `.pi/mcp.json` 100% APM-owned.
- OMP: persisted in `x-instill.targets`; top-level `targets:` stays APM-valid.
- Project discovery: cwd `./apm.yml` only, no walk-up.
- `instill sync` is manifest-read-only; `--frozen` verifies read-only.
- No Homebrew side effects; `pi`/`omp` binaries never spawned by pick/sync.

## Contract commands (per piece, written RED by Main first)

- Go unit/race: `go test -count=1 ./...` (scoped per piece where narrower)
- Lint: `mise run lint` (golangci-lint v2.15.0)
- Vet: `go vet ./...`
- Bats: `bats test`
- Contracts: `mise run contracts` (built binary + real APM 1.0.2)
- Vuln: `go run golang.org/x/vuln/cmd/govulncheck@latest ./...`
- Format: `git ls-files '*.go' | xargs gofmt -l` (must be empty)

## Environment notes

- `apm` 1.0.2 present; `omp` 19.8.15 present; `pi` NOT installed locally
  (Tier 3 Pi checks must fail loudly / be scoped to omp where possible).
- Beads commands run only in primary checkout `/Users/avogadro/peter_code/instill`.
- Worktree is the only place source/test commands run.

## Gates per piece

RED contract fails for expected cause → implementer → Main verify
(contract + format + lint + vet + full tests + bats + govulncheck) →
independent reviewer APPROVE → one commit → push → `bd close`.
