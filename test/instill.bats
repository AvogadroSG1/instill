#!/usr/bin/env bats

load test_helper/common
load test_helper/fake_apm
load test_helper/harness

setup_file() {
  export REPO_ROOT
  REPO_ROOT="$(cd "$BATS_TEST_DIRNAME/.." && pwd)"
  export INSTILL_TEST_DIR
  INSTILL_TEST_DIR="$(mktemp -d)"
  export INSTILL_BIN="$INSTILL_TEST_DIR/instill"
  (cd "$REPO_ROOT" && go build -o "$INSTILL_BIN" .)
  export MANIFEST_SEMANTICS_BIN="$INSTILL_TEST_DIR/manifest-semantics"
  (cd "$REPO_ROOT" && go build -o "$MANIFEST_SEMANTICS_BIN" ./test/test_helper/manifest_semantics.go)
}

teardown_file() {
  rm -rf "$INSTILL_TEST_DIR"
}

setup() {
  export HOME="$BATS_TEST_TMPDIR/home"
  mkdir -p "$HOME"
  export INSTILL_LIBRARY_PATH="$BATS_TEST_TMPDIR/library"
  mkdir -p "$INSTILL_LIBRARY_PATH"
  install_fake_apm
}

@test "library scan creates typed catalogs" {
  make_skill docker
  make_mcp local-db
  make_instruction python-rules
  make_prompt debug
  make_project

  scan_library

  [ -f "$INSTILL_LIBRARY_PATH/skills/catalog.csv" ]
  [ -f "$INSTILL_LIBRARY_PATH/mcp/catalog.csv" ]
  [ -f "$INSTILL_LIBRARY_PATH/instructions/catalog.csv" ]
  [[ "$(cat "$INSTILL_LIBRARY_PATH/skills/catalog.csv")" == *"docker,,docker/SKILL.md"* ]]
  [[ "$(cat "$INSTILL_LIBRARY_PATH/mcp/catalog.csv")" == *"local-db,stdio,local-db-mcp"* ]]
}

@test "init writes apm.yml and does not create legacy manifest or symlinks" {
  make_skill docker
  make_project
  scan_library

  run "$INSTILL_BIN" init --targets claude
  [ "$status" -eq 0 ]
  [ -f apm.yml ]
  [ ! -e .claude/skill-manifest.json ]
  [ ! -e .claude/skills/docker ]
  [[ "$(cat apm.yml)" == *"name: project"* ]]
  [[ "$(cat apm.yml)" == *"version: 0.1.0"* ]]
  [[ "$(cat apm.yml)" == *"dependencies:"* ]]
  [[ "$(cat apm.yml)" == *"apm: []"* ]]

  run "$INSTILL_BIN" pick --type skill docker
  [ "$status" -eq 0 ]
  [[ "$(cat apm.yml)" == *"$INSTILL_LIBRARY_PATH/skills/docker"* ]]
}

@test "pick copies typed local content and sync reports APM-backed counts" {
  make_skill docker
  make_instruction python-rules
  make_project
  scan_library

  run "$INSTILL_BIN" init --targets claude
  [ "$status" -eq 0 ]

  run "$INSTILL_BIN" pick --type skill docker
  [ "$status" -eq 0 ]

  run "$INSTILL_BIN" pick --type instruction python-rules
  [ "$status" -eq 0 ]
  [ -f .apm/instructions/python-rules.instructions.md ]
  [[ "$(cat .apm/instructions/python-rules.instructions.md)" == *"python-rules instruction"* ]]

  run "$INSTILL_BIN" sync
  [ "$status" -eq 0 ]
  [[ "$output" == *"ok: synced"* ]]
}

@test "sync deploys skill supporting files to shared .agents/skills" {
  make_skill docker
  add_skill_file docker scripts/smart_commit.sh
  make_project
  scan_library

  run "$INSTILL_BIN" init --targets claude,codex
  [ "$status" -eq 0 ]

  run "$INSTILL_BIN" pick --type skill docker
  [ "$status" -eq 0 ]

  run "$INSTILL_BIN" sync
  [ "$status" -eq 0 ]
  [ ! -L .agents/skills/docker ]
  [ -f .agents/skills/docker/SKILL.md ]
  [ -f .agents/skills/docker/scripts/smart_commit.sh ]
}

@test "pick adds MCP catalog entries to the APM manifest" {
  make_mcp local-db
  make_project
  scan_library

  run "$INSTILL_BIN" init --targets claude
  [ "$status" -eq 0 ]

  run "$INSTILL_BIN" pick --type mcp local-db

  [ "$status" -eq 0 ]
  [[ "$(cat apm.yml)" == *"name: local-db"* ]]
  [[ "$(cat apm.yml)" == *"command: local-db-mcp"* ]]
}

@test "pick rejects removal of user-owned MCP dependency missing from catalog" {
  make_project
  scan_library
  cat > apm.yml <<'YAML'
name: project
version: 1.0.0
dependencies:
  mcp:
    - {name: user-server, registry: true, x-owner: user}
YAML
  before="$(cat apm.yml)"

  run "$INSTILL_BIN" pick --type mcp --remove user-server

  [ "$status" -ne 0 ]
  [[ "$output" == *"unknown mcp: user-server"* ]]
  [ "$(cat apm.yml)" = "$before" ]
}

@test "pick preserves unknown manifest nodes" {
  make_skill docker
  make_mcp local-db
  mkdir -p "$INSTILL_LIBRARY_PATH/plugins/example/.claude-plugin"
  printf '{"name":"example"}\n' > "$INSTILL_LIBRARY_PATH/plugins/example/.claude-plugin/plugin.json"
  make_project
  scan_library
  cat > apm.yml <<'YAML'
# preserved head
name: project
version: 1.0.0
x-flow: {owner: user, values: [one, two]}
dependencies:
  lsp: [{name: gopls, x-user: true}]
  apm:
    - owner/remote#main
    - {marketplace: private, name: opaque}
  mcp:
    - io.example/opaque
    - {x-custom: true}
YAML

  run "$INSTILL_BIN" pick --type skill docker
  [ "$status" -eq 0 ]
  run "$MANIFEST_SEMANTICS_BIN" apm.yml
  [ "$status" -eq 0 ]
  run "$INSTILL_BIN" pick --type plugin example
  [ "$status" -eq 0 ]
  run "$MANIFEST_SEMANTICS_BIN" apm.yml
  [ "$status" -eq 0 ]
  run "$INSTILL_BIN" pick --type mcp local-db
  [ "$status" -eq 0 ]
  run "$MANIFEST_SEMANTICS_BIN" apm.yml
  [ "$status" -eq 0 ]

  manifest="$(cat apm.yml)"
  [[ "$manifest" == *"# preserved head"* ]]
  [[ "$manifest" == *"x-flow:"* ]]
  [[ "$manifest" == *"lsp:"* ]]
  [[ "$manifest" == *"owner/remote#main"* ]]
  [[ "$manifest" == *"marketplace: private"* ]]
  [[ "$manifest" == *"io.example/opaque"* ]]
  [[ "$manifest" == *"x-custom: true"* ]]
}

@test "sync preserves unknown manifest nodes in one reconciliation" {
  make_mcp local-db
  make_project
  mkdir -p .codex
  scan_library
  cat > apm.yml <<'YAML'
x-user: {flow: [one, two]}
dependencies:
  lsp: [{name: gopls}]
  apm: [owner/remote#main]
  mcp:
    - {name: local-db, registry: true, command: stale, x-owner: user}
    - io.example/opaque
YAML

  run "$INSTILL_BIN" sync
  [ "$status" -eq 0 ]

  manifest="$(cat apm.yml)"
  [[ "$manifest" == *"targets:"* ]]
  [[ "$manifest" == *"codex"* ]]
  [[ "$manifest" == *"registry: false"* ]]
  [[ "$manifest" == *"command: local-db-mcp"* ]]
  [[ "$manifest" == *"x-user:"* ]]
  [[ "$manifest" == *"lsp:"* ]]
  [[ "$manifest" == *"owner/remote#main"* ]]
  [[ "$manifest" == *"x-owner: user"* ]]
  [[ "$manifest" == *"io.example/opaque"* ]]
}

@test "add-hooks writes pi instill-sync extension and leaves claude settings untouched" {
  make_project
  mkdir -p .claude
  printf 'targets:\n  - pi\ndependencies: {}\n' > apm.yml
  printf '{"hooks":{"SessionStart":[{"matcher":"","hooks":[{"type":"command","command":"instill check-skills"}]}]}}\n' > .claude/settings.json

  run bash -c 'if script -q /dev/null true >/dev/null 2>&1; then script -q /dev/null "$1" add-hooks; else script -q -e -c "$1 add-hooks" /dev/null; fi' _ "$INSTILL_BIN"

  [ "$status" -eq 0 ]
  [[ "$output" == *"added instill-sync extension: .pi/extensions/instill-sync.ts"* ]]
  [[ "$(cat .pi/extensions/instill-sync.ts)" == *"session_start"* ]]
  [[ "$(cat .pi/extensions/instill-sync.ts)" == *"instill sync"* ]]
  [[ "$(cat .pi/.instill-extensions.json)" == *".pi/extensions/instill-sync.ts"* ]]
  [[ "$(cat .claude/settings.json)" == *"instill check-skills"* ]]
  [ ! -e .omp/extensions/instill-sync.ts ]
}
@test "full init pick sync flow creates all expected artifacts" {
  make_skill docker
  make_skill golang-testing
  make_mcp local-db
  make_instruction python-rules
  make_prompt debug
  make_project
  scan_library

  # Init writes a bare manifest; pick adds the first skill.
  run "$INSTILL_BIN" init --targets claude
  [ "$status" -eq 0 ]
  [ -f apm.yml ]
  [[ "$(cat apm.yml)" == *"name: project"* ]]
  [[ "$(cat apm.yml)" == *"apm: []"* ]]

  run "$INSTILL_BIN" pick --type skill docker
  [ "$status" -eq 0 ]
  [[ "$(cat apm.yml)" == *"docker"* ]]

  # Pick additional skill
  run "$INSTILL_BIN" pick --type skill golang-testing
  [ "$status" -eq 0 ]
  [[ "$(cat apm.yml)" == *"golang-testing"* ]]

  # Pick MCP server
  run "$INSTILL_BIN" pick --type mcp local-db
  [ "$status" -eq 0 ]
  [[ "$(cat apm.yml)" == *"local-db"* ]]

  # Pick instruction
  run "$INSTILL_BIN" pick --type instruction python-rules
  [ "$status" -eq 0 ]
  [ -f .apm/instructions/python-rules.instructions.md ]

  # Sync exercises apm install + compile
  run "$INSTILL_BIN" sync
  [ "$status" -eq 0 ]
  [[ "$output" == *"ok: synced"* ]]

  # Verify APM artifacts created by fake apm
  [ -f apm.lock.yaml ]
  [ -d .apm ]

  # Name and version fields preserved through picks
  [[ "$(cat apm.yml)" == *"name: project"* ]]
  [[ "$(cat apm.yml)" == *"version: 0.1.0"* ]]

  # Remove a skill and verify prune path
  run "$INSTILL_BIN" pick --type skill --remove docker
  [ "$status" -eq 0 ]
  [[ "$(cat apm.yml)" != *"docker"* ]]
  [[ "$(cat apm.yml)" == *"golang-testing"* ]]
}

# ──────────────────────────────────────────────────────────────────────────────
# E2E: init with all four types creates complete project state
# ──────────────────────────────────────────────────────────────────────────────

@test "init with all four types creates complete project state" {
  make_skill docker
  make_mcp local-db
  make_instruction python-rules
  make_prompt debug
  make_project
  scan_library

  # Init writes a bare manifest; pick adds the first skill.
  run "$INSTILL_BIN" init --targets claude
  [ "$status" -eq 0 ]
  [ -f apm.yml ]
  [[ "$(cat apm.yml)" == *"name: project"* ]]
  [[ "$(cat apm.yml)" == *'version: "0.1.0"'* ]]
  [[ "$(cat apm.yml)" == *"apm: []"* ]]

  run "$INSTILL_BIN" pick --type skill docker
  [ "$status" -eq 0 ]
  [[ "$(cat apm.yml)" == *"$INSTILL_LIBRARY_PATH/skills/docker"* ]]

  # Pick one MCP server
  run "$INSTILL_BIN" pick --type mcp local-db
  [ "$status" -eq 0 ]
  [[ "$(cat apm.yml)" == *"name: local-db"* ]]
  [[ "$(cat apm.yml)" == *"command: local-db-mcp"* ]]

  # Pick one instruction
  run "$INSTILL_BIN" pick --type instruction python-rules
  [ "$status" -eq 0 ]
  [ -f .apm/instructions/python-rules.instructions.md ]
  [[ "$(cat .apm/instructions/python-rules.instructions.md)" == *"python-rules"* ]]

  # Sync exercises apm install + compile
  run "$INSTILL_BIN" sync
  [ "$status" -eq 0 ]
  [[ "$output" == *"ok: synced"* ]]

  # Verify all artifacts present
  [ -f apm.lock.yaml ]
  [ -d .apm ]
  [[ "$(cat apm.yml)" == *"$INSTILL_LIBRARY_PATH/skills/docker"* ]]
  [[ "$(cat apm.yml)" == *"name: local-db"* ]]
  [[ "$(cat apm.yml)" == *"name: project"* ]]
  [[ "$(cat apm.yml)" == *'version: "0.1.0"'* ]]
}
@test "import directory copies typed content and rebuilds all catalogs" {
  make_project

  # Create a source directory with one of each type
  SOURCE="$BATS_TEST_TMPDIR/source"
  mkdir -p "$SOURCE/my-skill"
  printf '# my-skill\n' > "$SOURCE/my-skill/SKILL.md"

  mkdir -p "$SOURCE/my-mcp"
  printf '{"transport":"stdio","command":"my-mcp-server","args":["--port","3000"]}\n' > "$SOURCE/my-mcp/config.json"

  mkdir -p "$SOURCE/my-instruction"
  printf '# Follow these rules\n' > "$SOURCE/my-instruction/INSTRUCTION.md"

  run "$INSTILL_BIN" import directory "$SOURCE"
  [ "$status" -eq 0 ]

  # Content copied into library subdirectories
  [ -f "$INSTILL_LIBRARY_PATH/skills/my-skill/SKILL.md" ]
  [ -f "$INSTILL_LIBRARY_PATH/mcp/my-mcp/config.json" ]
  [ -f "$INSTILL_LIBRARY_PATH/instructions/my-instruction/INSTRUCTION.md" ]

  # All four catalogs rebuilt
  [ -f "$INSTILL_LIBRARY_PATH/skills/catalog.csv" ]
  [ -f "$INSTILL_LIBRARY_PATH/mcp/catalog.csv" ]
  [ -f "$INSTILL_LIBRARY_PATH/instructions/catalog.csv" ]

  # Catalog contents reference the imported entries
  [[ "$(cat "$INSTILL_LIBRARY_PATH/skills/catalog.csv")" == *"my-skill"* ]]
  [[ "$(cat "$INSTILL_LIBRARY_PATH/mcp/catalog.csv")" == *"my-mcp"* ]]
  [[ "$(cat "$INSTILL_LIBRARY_PATH/mcp/catalog.csv")" == *"my-mcp-server"* ]]
  [[ "$(cat "$INSTILL_LIBRARY_PATH/instructions/catalog.csv")" == *"my-instruction"* ]]

  # Does NOT create apm.yml (library-only operation)
  [ ! -e apm.yml ]
}

# ──────────────────────────────────────────────────────────────────────────────
# Multi-harness: sync produces artifacts for both .claude/ and .agents/
# ──────────────────────────────────────────────────────────────────────────────

@test "sync produces artifacts for both harnesses" {
  make_skill docker
  make_project
  scan_library

  run "$INSTILL_BIN" init --targets claude
  [ "$status" -eq 0 ]

  run "$INSTILL_BIN" pick --type skill docker
  [ "$status" -eq 0 ]

  run "$INSTILL_BIN" sync
  [ "$status" -eq 0 ]

  assert_both_harnesses_installed
  assert_both_harnesses_compiled
}

# ──────────────────────────────────────────────────────────────────────────────
# Multi-harness: sync with only Claude harness present
# ──────────────────────────────────────────────────────────────────────────────

@test "sync works when only .claude/ harness exists" {
  make_skill docker
  make_project
  scan_library

  install_fake_apm_claude_only

  run "$INSTILL_BIN" init --targets claude
  [ "$status" -eq 0 ]

  run "$INSTILL_BIN" pick --type skill docker
  [ "$status" -eq 0 ]

  run "$INSTILL_BIN" sync
  [ "$status" -eq 0 ]

  [ -f .claude/.apm-compiled ]
  [ ! -f .agents/.apm-installed ]
}
@test "init and pick work with both harness directories present" {
  make_skill docker
  make_skill golang-testing
  make_mcp local-db
  make_project
  scan_library

  mkdir -p .claude .agents

  run "$INSTILL_BIN" init --targets claude
  [ "$status" -eq 0 ]
  [ -f apm.yml ]

  run "$INSTILL_BIN" pick --type skill docker
  [ "$status" -eq 0 ]

  run "$INSTILL_BIN" pick --type skill golang-testing
  [ "$status" -eq 0 ]
  [[ "$(cat apm.yml)" == *"golang-testing"* ]]

  run "$INSTILL_BIN" pick --type mcp local-db
  [ "$status" -eq 0 ]
  [[ "$(cat apm.yml)" == *"local-db"* ]]

  run "$INSTILL_BIN" sync
  [ "$status" -eq 0 ]

  assert_both_harnesses_installed
  assert_both_harnesses_compiled
}

# ──────────────────────────────────────────────────────────────────────────────
# Targets: init writes targets when multiple harnesses detected
# ──────────────────────────────────────────────────────────────────────────────

@test "init writes targets when multiple harnesses detected" {
  make_skill docker
  make_project
  scan_library

  mkdir -p .claude .codex

  run "$INSTILL_BIN" init
  [ "$status" -eq 0 ]
  [ -f apm.yml ]

  [[ "$(cat apm.yml)" == *"targets:"* ]]
  [[ "$(cat apm.yml)" == *"claude"* ]]
  [[ "$(cat apm.yml)" == *"codex"* ]]
}

# ──────────────────────────────────────────────────────────────────────────────
# Targets: sync leaves manifest missing targets untouched
# ──────────────────────────────────────────────────────────────────────────────

@test "sync leaves manifest missing targets untouched" {
  make_skill docker
  make_project
  scan_library

  mkdir -p .claude .codex

  printf 'name: project\nversion: 0.1.0\ndependencies:\n    apm:\n        - %s/skills/docker\n' "$INSTILL_LIBRARY_PATH" > apm.yml

  [[ "$(cat apm.yml)" != *"targets:"* ]]
  before="$(cat apm.yml)"

  run "$INSTILL_BIN" sync
  [ "$status" -eq 0 ]

  [[ "$(cat apm.yml)" == "$before" ]]
  [[ "$(cat apm.yml)" != *"targets:"* ]]
}

# ──────────────────────────────────────────────────────────────────────────────
# Targets: strict APM rejects missing targets, instill prevents failure
# ──────────────────────────────────────────────────────────────────────────────

@test "sync with strict APM succeeds because instill writes targets first" {
  make_skill docker
  make_project
  scan_library

  mkdir -p .claude .codex
  install_fake_apm_strict

  run "$INSTILL_BIN" init
  [ "$status" -eq 0 ]

  run "$INSTILL_BIN" pick --type skill docker
  [ "$status" -eq 0 ]

  run "$INSTILL_BIN" sync
  [ "$status" -eq 0 ]
  [[ "$(cat apm.yml)" == *"targets:"* ]]
}

# ──────────────────────────────────────────────────────────────────────────────
# Targets: init with explicit --targets sets targets in manifest
# ──────────────────────────────────────────────────────────────────────────────

@test "init with explicit targets flag sets targets in apm.yml" {
  make_skill docker
  make_project
  scan_library

  run "$INSTILL_BIN" init --targets codex,opencode,hermes,claude,antigravity
  [ "$status" -eq 0 ]
  [ -f apm.yml ]

  [[ "$(cat apm.yml)" == *"targets:"* ]]
  [[ "$(cat apm.yml)" == *"codex"* ]]
  [[ "$(cat apm.yml)" == *"opencode"* ]]
  [[ "$(cat apm.yml)" == *"hermes"* ]]
  [[ "$(cat apm.yml)" == *"claude"* ]]
  [[ "$(cat apm.yml)" == *"antigravity"* ]]
}

@test "init accepts explicit pi target" {
  make_skill docker
  make_project
  scan_library

  run "$INSTILL_BIN" init --targets pi
  [ "$status" -eq 0 ]
  [[ "$(cat apm.yml)" == *"targets:"* ]]
  [[ "$(cat apm.yml)" == *"pi"* ]]
  [[ "$(cat apm.yml)" != *"x-instill"* ]]
}

# ──────────────────────────────────────────────────────────────────────────────
# Targets: targets command updates and lists targets
# ──────────────────────────────────────────────────────────────────────────────

@test "targets command updates targets in apm.yml and lists them" {
  make_skill docker
  make_project
  scan_library

  run "$INSTILL_BIN" init --targets claude
  [ "$status" -eq 0 ]

  run "$INSTILL_BIN" targets codex opencode hermes
  [ "$status" -eq 0 ]
  [[ "$output" == *"ok: targets set to codex, opencode, hermes"* ]]

  [[ "$(cat apm.yml)" == *"codex"* ]]
  [[ "$(cat apm.yml)" == *"opencode"* ]]
  [[ "$(cat apm.yml)" == *"hermes"* ]]

  run "$INSTILL_BIN" targets
  [ "$status" -eq 0 ]
  [[ "$output" == *"codex"* ]]
  [[ "$output" == *"opencode"* ]]
  [[ "$output" == *"hermes"* ]]
}

@test "init with opencode target creates apm.yml targeting opencode" {
  make_skill docker
  make_project
  scan_library

  run "$INSTILL_BIN" init --targets opencode
  [ "$status" -eq 0 ]
  [ -f apm.yml ]
  [[ "$(cat apm.yml)" == *"opencode"* ]]
}

@test "library add plugin-marketplace downloads a marketplace and pick installs it from the library" {
  install_fake_git_marketplace
  make_project

  run "$INSTILL_BIN" library add plugin-marketplace mattpocock/skills
  [ "$status" -eq 0 ]

  catalog="$(cat "$INSTILL_LIBRARY_PATH/plugins/catalog.csv")"
  [[ "$catalog" == *"mattpocock/mattpocock-skills,mattpocock,.,git,https://github.com/mattpocock/skills.git,3333333333333333333333333333333333333333,Matt Pocock skills,claude"* ]]
  [ ! -e "$INSTILL_LIBRARY_PATH/plugins/marketplaces" ]

  printf 'name: project\nversion: 0.1.0\ndependencies: {}\n' > apm.yml
  run "$INSTILL_BIN" pick --type plugin mattpocock/mattpocock-skills
  [ "$status" -eq 0 ]
  [[ "$(cat apm.yml)" == *"git: https://github.com/mattpocock/skills.git"* ]]
  [[ "$(cat apm.yml)" == *"ref: 3333333333333333333333333333333333333333"* ]]

  run "$INSTILL_BIN" library add plugin-marketplace mattpocock/skills
  [ "$status" -ne 0 ]
  [[ "$output" == *"library update plugin-marketplace mattpocock"* ]]
}

@test "library add plugin-marketplace autodetects Codex marketplace manifests" {
  install_fake_git_marketplace codex

  run "$INSTILL_BIN" library add plugin-marketplace mattpocock/skills
  [ "$status" -eq 0 ]

  catalog="$(cat "$INSTILL_LIBRARY_PATH/plugins/catalog.csv")"
  [[ "$catalog" == *"stack/stack,stack,plugins/stack,git,https://github.com/mattpocock/skills.git,3333333333333333333333333333333333333333,Stack plugin,codex"* ]]
}
