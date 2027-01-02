package instill

// Contract for instill-ahq.9: split Pi & Oh My Pi MCP management.
// Main-authored; the implementer must not edit this file.
//
// Pinned seams (exported, package instill):
//   - ReconcileOMPMCP(root string, manifest APMManifest, stdout io.Writer) error
//       Renders .omp/mcp.json + .omp/.instill-mcp.json from self-defined
//       dependencies.mcp entries. Called by sync (non-frozen) after APM
//       install/prune/compile, and by pick after a successful install/prune.
//   - VerifyOMPMCP(root string, manifest APMManifest) error
//       Read-only verification used by sync --frozen. Zero writes; fails
//       closed on drift or malformed JSON.
//   - PiMCPDiagnostics(manifest APMManifest, stdout io.Writer) error
//       Emits Pi limitation diagnostics (static literal env, sse,
//       default_enabled=false, workspace trust, legacy adapter). Called by
//       sync and pick when pi is a target.
//   - SiblingMCPWarnings(root string, manifest APMManifest, stdout io.Writer) error
//       Warns when OMP-importable sibling configs expose servers absent
//       from apm.yml. Wired into pick --remove and exposed for status.
//   - OMPOnlyAuditWaiver(report APMAuditReport, manifest APMManifest) APMAuditReport
//       Returns a copy of report with failing "config-consistency" checks
//       waived (Passed=true, message annotated) when the project is
//       OMP-only and every reconciled dependencies.mcp server is
//       Instill-owned. Used by status and --overwrite (pick --overwrite).
//
// OMP rendering rules pinned here:
//   - .omp/mcp.json is {"mcpServers": {...}} with explicit "type":
//     stdio|http|sse, connection fields verbatim (${VAR}, ${VAR:-default},
//     static literals, !cmd), and "$schema" only on newly created files.
//   - .omp/.instill-mcp.json ledger: {"servers": ["name", ...]} sorted;
//     deleted when empty.
//   - default_enabled=false writes "enabled": false on first write only;
//     later reconciliations update connection fields only, preserving user
//     enabled and OMP fields (timeout, platforms, instructions, oauth,
//     auth, requestIdFormat) plus top-level $schema/disabledServers/
//     enabledServers.
//   - Hand-managed entries (not in the ledger) are untouched, with a
//     warning when a manifest entry collides with one.
//   - Registry-only entries (registry != false) are warned and skipped.
//   - Pruning removes owned entries no longer in the manifest; .omp/mcp.json
//     is deleted only when no hand-managed entries and no user top-level
//     keys remain; the ledger is deleted when empty.
//   - Diagnostics go to stdout (the same writer sync/pick use for "ok:").

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const ahq9Schema = "https://raw.githubusercontent.com/can1357/oh-my-pi/main/schemas/mcp.schema.json"

func ahq9Manifest(targets []string, xTargets []string, mcp []MCPDependency) APMManifest {
	manifest := APMManifest{Targets: targets, Dependencies: APMDependencies{MCP: mcp}}
	if xTargets != nil {
		manifest.XInstill = &XInstillManifest{Targets: xTargets}
	}
	return manifest
}

func ahq9Write(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, rel)
	requireNoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	requireNoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func ahq9Read(t *testing.T, root, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, rel))
	requireNoError(t, err)
	return string(data)
}

func ahq9MustNotExist(t *testing.T, root, rel string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, rel)); !os.IsNotExist(err) {
		t.Fatalf("%s exists after operation (stat err = %v)", rel, err)
	}
}

func ahq9OMPMCP(t *testing.T, root string) map[string]any {
	t.Helper()
	var doc map[string]any
	requireNoError(t, json.Unmarshal([]byte(ahq9Read(t, root, ".omp/mcp.json")), &doc))
	return doc
}

func ahq9Servers(t *testing.T, root string) map[string]any {
	t.Helper()
	doc := ahq9OMPMCP(t, root)
	servers, ok := doc["mcpServers"].(map[string]any)
	if !ok {
		t.Fatalf(".omp/mcp.json missing mcpServers object: %s", ahq9Read(t, root, ".omp/mcp.json"))
	}
	return servers
}

func ahq9Ledger(t *testing.T, root string) []string {
	t.Helper()
	var doc struct {
		Servers []string `json:"servers"`
	}
	requireNoError(t, json.Unmarshal([]byte(ahq9Read(t, root, ".omp/.instill-mcp.json")), &doc))
	return doc.Servers
}

func ahq9Stdio(name, command string, args ...string) MCPDependency {
	return MCPDependency{Name: name, Transport: "stdio", Registry: false, Command: command, Args: args}
}

func TestContractOMPMCPFirstWriteRendersSchemaValidStdioAndHTTP(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	manifest := ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, []MCPDependency{
		ahq9Stdio("local-db", "sqlite-mcp", "--db", "${DB_PATH:-/tmp/db.sqlite}"),
		{Name: "remote", Transport: "http", Registry: false, URL: "https://example.test/mcp", Extra: map[string]any{"headers": map[string]any{"Authorization": "Bearer ${TOKEN}"}}},
	})
	var stdout bytes.Buffer
	requireNoError(t, ReconcileOMPMCP(root, manifest, &stdout))

	doc := ahq9OMPMCP(t, root)
	if doc["$schema"] != ahq9Schema {
		t.Fatalf("$schema = %v, want %q", doc["$schema"], ahq9Schema)
	}
	servers := ahq9Servers(t, root)
	db, ok := servers["local-db"].(map[string]any)
	if !ok {
		t.Fatalf("local-db missing: %v", servers)
	}
	if db["type"] != "stdio" || db["command"] != "sqlite-mcp" {
		t.Fatalf("local-db = %v, want type stdio + command", db)
	}
	if args, _ := db["args"].([]any); len(args) != 2 || args[1] != "${DB_PATH:-/tmp/db.sqlite}" {
		t.Fatalf("local-db args = %v, want verbatim ${DB_PATH:-/tmp/db.sqlite}", db["args"])
	}
	remote, ok := servers["remote"].(map[string]any)
	if !ok || remote["type"] != "http" || remote["url"] != "https://example.test/mcp" {
		t.Fatalf("remote = %v, want type http + url", servers["remote"])
	}
	if headers, _ := remote["headers"].(map[string]any); headers["Authorization"] != "Bearer ${TOKEN}" {
		t.Fatalf("remote headers = %v, want verbatim ${TOKEN}", remote["headers"])
	}
	requireEqual(t, []string{"local-db", "remote"}, ahq9Ledger(t, root))
}

func TestContractOMPMCPVerbatimEnvLiteralsAndBangCommands(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	manifest := ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, []MCPDependency{
		{Name: "bang", Transport: "stdio", Registry: false, Command: "!which sqlite-mcp", Env: map[string]string{
			"STATIC": "literal-value", "EXPANDED": "${API_KEY}", "DEFAULTED": "${HOME:-/home/user}",
		}},
	})
	var stdout bytes.Buffer
	requireNoError(t, ReconcileOMPMCP(root, manifest, &stdout))
	server := ahq9Servers(t, root)["bang"].(map[string]any)
	if server["command"] != "!which sqlite-mcp" {
		t.Fatalf("command = %v, want verbatim !cmd", server["command"])
	}
	env, _ := server["env"].(map[string]any)
	if env["STATIC"] != "literal-value" || env["EXPANDED"] != "${API_KEY}" || env["DEFAULTED"] != "${HOME:-/home/user}" {
		t.Fatalf("env = %v, want verbatim values", env)
	}
}

func TestContractOMPMCPDefaultEnabledFalseFirstWriteOnly(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	manifest := ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, []MCPDependency{
		ahq9Stdio("off", "sqlite-mcp"),
	})
	// First write: default_enabled=false via Extra marker.
	manifest.Dependencies.MCP[0].Extra = map[string]any{"default_enabled": false}
	var stdout bytes.Buffer
	requireNoError(t, ReconcileOMPMCP(root, manifest, &stdout))
	if ahq9Servers(t, root)["off"].(map[string]any)["enabled"] != false {
		t.Fatalf("first write: enabled = %v, want false", ahq9Servers(t, root)["off"])
	}
	// User flips enabled to true and adds an OMP field; next reconcile with
	// a changed command must keep enabled and the OMP field.
	existing := ahq9OMPMCP(t, root)
	existing["mcpServers"].(map[string]any)["off"].(map[string]any)["enabled"] = true
	existing["mcpServers"].(map[string]any)["off"].(map[string]any)["timeout"] = 30
	raw, err := json.Marshal(existing)
	requireNoError(t, err)
	ahq9Write(t, root, ".omp/mcp.json", string(raw))

	manifest.Dependencies.MCP[0].Command = "sqlite-mcp-v2"
	manifest.Dependencies.MCP[0].Extra = map[string]any{"default_enabled": false}
	requireNoError(t, ReconcileOMPMCP(root, manifest, &stdout))
	server := ahq9Servers(t, root)["off"].(map[string]any)
	if server["enabled"] != true {
		t.Fatalf("reconcile: enabled = %v, want user toggle preserved", server["enabled"])
	}
	if server["timeout"] != float64(30) {
		t.Fatalf("reconcile: timeout = %v, want OMP field preserved", server["timeout"])
	}
	if server["command"] != "sqlite-mcp-v2" {
		t.Fatalf("reconcile: command = %v, want connection field updated", server["command"])
	}
}

func TestContractOMPMCPHandManagedEntryUntouchedWithWarning(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ahq9Write(t, root, ".omp/mcp.json", `{"mcpServers":{"hand":{"type":"stdio","command":"hand-tool","enabled":false}}}`)
	manifest := ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, []MCPDependency{
		ahq9Stdio("hand", "sqlite-mcp"),
	})
	var stdout bytes.Buffer
	requireNoError(t, ReconcileOMPMCP(root, manifest, &stdout))
	server := ahq9Servers(t, root)["hand"].(map[string]any)
	if server["command"] != "hand-tool" || server["enabled"] != false {
		t.Fatalf("hand-managed entry mutated: %v", server)
	}
	if !strings.Contains(stdout.String(), "hand") {
		t.Fatalf("stdout = %q, want collision warning naming hand", stdout.String())
	}
	ahq9MustNotExist(t, root, ".omp/.instill-mcp.json")
}

func TestContractOMPMCPPrunesOwnedAndDeletesEmptyFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var stdout bytes.Buffer
	requireNoError(t, ReconcileOMPMCP(root, ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, []MCPDependency{
		ahq9Stdio("gone", "sqlite-mcp"),
	}), &stdout))
	requireNoError(t, ReconcileOMPMCP(root, ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, nil), &stdout))
	ahq9MustNotExist(t, root, ".omp/mcp.json")
	ahq9MustNotExist(t, root, ".omp/.instill-mcp.json")
}

func TestContractOMPMCPPruneKeepsHandManagedAndTopLevelKeys(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ahq9Write(t, root, ".omp/mcp.json", `{"$schema":"`+ahq9Schema+`","disabledServers":["hand"],"mcpServers":{"hand":{"type":"stdio","command":"hand-tool"}}}`)
	var stdout bytes.Buffer
	requireNoError(t, ReconcileOMPMCP(root, ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, []MCPDependency{
		ahq9Stdio("gone", "sqlite-mcp"),
	}), &stdout))
	requireNoError(t, ReconcileOMPMCP(root, ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, nil), &stdout))
	doc := ahq9OMPMCP(t, root)
	if doc["disabledServers"] == nil {
		t.Fatalf("top-level disabledServers dropped: %v", doc)
	}
	if ahq9Servers(t, root)["hand"] == nil {
		t.Fatalf("hand-managed entry dropped: %v", doc)
	}
	ahq9MustNotExist(t, root, ".omp/.instill-mcp.json")
}

func TestContractOMPMCPRegistryOnlyWarnedAndSkipped(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	manifest := ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, []MCPDependency{
		{Name: "registry-only", Registry: "github:owner/repo"},
	})
	var stdout bytes.Buffer
	requireNoError(t, ReconcileOMPMCP(root, manifest, &stdout))
	if !strings.Contains(stdout.String(), "registry-only") {
		t.Fatalf("stdout = %q, want registry-only warning", stdout.String())
	}
	ahq9MustNotExist(t, root, ".omp/mcp.json")
	ahq9MustNotExist(t, root, ".omp/.instill-mcp.json")
}

func TestContractVerifyOMPMCPFrozenReadOnlyAndFailsClosed(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	manifest := ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, []MCPDependency{
		ahq9Stdio("local-db", "sqlite-mcp"),
	})
	var stdout bytes.Buffer
	requireNoError(t, ReconcileOMPMCP(root, manifest, &stdout))
	beforeMCP := ahq9Read(t, root, ".omp/mcp.json")
	beforeLedger := ahq9Read(t, root, ".omp/.instill-mcp.json")
	requireNoError(t, VerifyOMPMCP(root, manifest))
	requireEqual(t, beforeMCP, ahq9Read(t, root, ".omp/mcp.json"))
	requireEqual(t, beforeLedger, ahq9Read(t, root, ".omp/.instill-mcp.json"))

	// Drift: command changed behind Instill's back.
	ahq9Write(t, root, ".omp/mcp.json", strings.Replace(beforeMCP, "sqlite-mcp", "tampered", 1))
	if err := VerifyOMPMCP(root, manifest); err == nil {
		t.Fatal("VerifyOMPMCP accepted drifted .omp/mcp.json")
	}
	// Malformed JSON fails closed too.
	ahq9Write(t, root, ".omp/mcp.json", "{not json")
	if err := VerifyOMPMCP(root, manifest); err == nil {
		t.Fatal("VerifyOMPMCP accepted malformed .omp/mcp.json")
	}
}

func TestContractPiDiagnosticsCoverLimitations(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ahq9Write(t, root, ".pi/mcp-adapter.json", `{"sentinel":true}`)
	manifest := ahq9Manifest([]string{"pi"}, nil, []MCPDependency{
		{Name: "literal-env", Transport: "stdio", Registry: false, Command: "tool", Env: map[string]string{"API_KEY": "sk-live"}},
		{Name: "stream", Transport: "sse", Registry: false, URL: "https://example.test/sse"},
		{Name: "off", Transport: "stdio", Registry: false, Command: "tool", Extra: map[string]any{"default_enabled": false}},
	})
	var stdout bytes.Buffer
	requireNoError(t, PiMCPDiagnostics(root, manifest, &stdout))
	out := stdout.String()
	for _, want := range []string{"literal-env", "stream", "sse", "off", "default_enabled", "pi --approve", "/trust", "mcp-adapter.json"} {
		if !strings.Contains(out, want) {
			t.Fatalf("diagnostics missing %q:\n%s", want, out)
		}
	}
}

func TestContractPiDiagnosticsSilentWithoutPiOrServers(t *testing.T) {
	t.Parallel()
	var stdout bytes.Buffer
	requireNoError(t, PiMCPDiagnostics(t.TempDir(), ahq9Manifest([]string{"claude"}, nil, []MCPDependency{
		{Name: "stream", Transport: "sse", Registry: false, URL: "https://example.test/sse"},
	}), &stdout))
	if stdout.String() != "" {
		t.Fatalf("diagnostics on non-Pi project = %q, want empty", stdout.String())
	}
}

func TestContractSiblingMCPWarningsFireOnStaleServers(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ahq9Write(t, root, ".claude/.mcp.json", `{"mcpServers":{"stale":{"type":"stdio","command":"old-tool"}}}`)
	ahq9Write(t, root, "opencode.json", `{"mcp":{"also-stale":{"type":"stdio","command":"older"}}}`)
	ahq9Write(t, root, ".codex/config.toml", "[mcp_servers.toml-stale]\ncommand = \"toml-tool\"\n")
	manifest := ahq9Manifest([]string{"omp"}, []string{"omp"}, []MCPDependency{
		ahq9Stdio("current", "sqlite-mcp"),
	})
	var stdout bytes.Buffer
	requireNoError(t, SiblingMCPWarnings(root, manifest, &stdout))
	out := stdout.String()
	for _, want := range []string{"stale", "also-stale", "toml-stale", ".claude/.mcp.json", "opencode.json", ".codex/config.toml"} {
		if !strings.Contains(out, want) {
			t.Fatalf("sibling warnings missing %q:\n%s", want, out)
		}
	}
}

func TestContractSiblingMCPWarningsSilentWhenServersDeclared(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ahq9Write(t, root, ".omp/.mcp.json", `{"mcpServers":{"current":{"type":"stdio","command":"sqlite-mcp"}}}`)
	var stdout bytes.Buffer
	requireNoError(t, SiblingMCPWarnings(root, ahq9Manifest([]string{"omp"}, []string{"omp"}, []MCPDependency{
		ahq9Stdio("current", "sqlite-mcp"),
	}), &stdout))
	if stdout.String() != "" {
		t.Fatalf("sibling warnings = %q, want empty", stdout.String())
	}
}

func TestContractOMPOnlyAuditWaiverAppliesOnlyToOMPOnly(t *testing.T) {
	t.Parallel()
	report := APMAuditReport{Passed: false, Checks: []APMAuditCheck{
		{Name: "config-consistency", Passed: false, Message: "omp drift"},
		{Name: "native-mcp-drift", Passed: false, Message: "pi drift"},
	}}
	ompOnly := ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, []MCPDependency{
		ahq9Stdio("local-db", "sqlite-mcp"),
	})
	waived := OMPOnlyAuditWaiver(report, ompOnly)
	if !waived.Checks[0].Passed {
		t.Fatalf("config-consistency not waived for OMP-only: %+v", waived.Checks[0])
	}
	if waived.Checks[1].Passed {
		t.Fatalf("native-mcp-drift waived; only config-consistency may be waived")
	}
	if report.Checks[0].Passed {
		t.Fatal("waiver mutated the input report")
	}
	mixed := ahq9Manifest([]string{"pi", "agent-skills"}, []string{"omp"}, []MCPDependency{
		ahq9Stdio("local-db", "sqlite-mcp"),
	})
	if got := OMPOnlyAuditWaiver(report, mixed); got.Checks[0].Passed {
		t.Fatal("config-consistency waived for mixed [pi, omp] project")
	}
}

func TestContractSyncOMPOnlyReconcilesAndPiStaysAPMOwned(t *testing.T) {
	t.Parallel()
	library := createCatalogLibrary(t, catalogLibrarySeed{})
	root := t.TempDir()
	path := filepath.Join(root, "apm.yml")
	requireNoError(t, os.WriteFile(path, []byte(`name: project
version: 0.1.0
targets: [agent-skills]
x-instill:
  targets: [omp]
dependencies:
  apm: []
  mcp:
    - name: local-db
      transport: stdio
      registry: false
      command: sqlite-mcp
`), 0o644))
	project := Project{Root: root, ManifestPath: path}
	var stdout bytes.Buffer
	requireNoError(t, SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      &stdout,
	}))
	if ahq9Servers(t, root)["local-db"] == nil {
		t.Fatalf("sync did not render .omp/mcp.json: %s", ahq9Read(t, root, ".omp/mcp.json"))
	}
	ahq9MustNotExist(t, root, ".pi/mcp.json")
}

func TestContractSyncFrozenVerifiesOMPMCPReadOnly(t *testing.T) {
	t.Parallel()
	library := createCatalogLibrary(t, catalogLibrarySeed{})
	root := t.TempDir()
	path := filepath.Join(root, "apm.yml")
	requireNoError(t, os.WriteFile(path, []byte(`name: project
version: 0.1.0
targets: [agent-skills]
x-instill:
  targets: [omp]
dependencies:
  apm: []
  mcp:
    - name: local-db
      transport: stdio
      registry: false
      command: sqlite-mcp
`), 0o644))
	project := Project{Root: root, ManifestPath: path}
	var stdout bytes.Buffer
	requireNoError(t, SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      &stdout,
	}))
	beforeMCP := ahq9Read(t, root, ".omp/mcp.json")
	beforeLedger := ahq9Read(t, root, ".omp/.instill-mcp.json")
	requireNoError(t, SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      &stdout,
		Frozen:      true,
	}))
	requireEqual(t, beforeMCP, ahq9Read(t, root, ".omp/mcp.json"))
	requireEqual(t, beforeLedger, ahq9Read(t, root, ".omp/.instill-mcp.json"))

	// Frozen sync must fail closed on drift.
	ahq9Write(t, root, ".omp/mcp.json", strings.Replace(beforeMCP, "sqlite-mcp", "tampered", 1))
	if err := SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      &stdout,
		Frozen:      true,
	}); err == nil {
		t.Fatal("frozen sync accepted drifted .omp/mcp.json")
	}
}

func TestContractPickRemoveWarnsOnSiblingConfigs(t *testing.T) {
	t.Parallel()
	library := createCatalogLibrary(t, catalogLibrarySeed{
		mcp: []CatalogEntry{{Type: LibraryTypeMCP, Name: "local-db", Transport: "stdio", Command: "sqlite-mcp"}},
	})
	root := t.TempDir()
	path := filepath.Join(root, "apm.yml")
	requireNoError(t, os.WriteFile(path, []byte(`name: project
version: 0.1.0
targets: [agent-skills]
x-instill:
  targets: [omp]
dependencies:
  apm: []
  mcp:
    - name: local-db
      transport: stdio
      registry: false
      command: sqlite-mcp
`), 0o644))
	ahq9Write(t, root, ".claude/.mcp.json", `{"mcpServers":{"stale":{"type":"stdio","command":"old-tool"}}}`)
	var stdout bytes.Buffer
	requireNoError(t, Pick(PickOptions{
		Project:     Project{Root: root, ManifestPath: path},
		LibraryPath: library,
		Entries:     []PickEntry{{Type: LibraryTypeMCP, Name: "local-db", Remove: true}},
		Runner:      recordingRunner(nil, nil),
		Stdout:      &stdout,
	}))
	if !strings.Contains(stdout.String(), "stale") {
		t.Fatalf("pick --remove stdout = %q, want sibling warning naming stale", stdout.String())
	}
}

func TestContractReconcileOMPMCPNoOpWithoutOMP(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var stdout bytes.Buffer
	requireNoError(t, ReconcileOMPMCP(root, ahq9Manifest([]string{"claude"}, nil, []MCPDependency{
		ahq9Stdio("local-db", "sqlite-mcp"),
	}), &stdout))
	ahq9MustNotExist(t, root, ".omp/mcp.json")
	ahq9MustNotExist(t, root, ".omp/.instill-mcp.json")
	if stdout.String() != "" {
		t.Fatalf("ReconcileOMPMCP on non-OMP project wrote %q", stdout.String())
	}
}

func TestKXN6_DefaultEnabledFalsePropagatesFromPickAndNeverReappliesAfterFirstWrite(t *testing.T) {
	t.Parallel()

	off := false
	on := true
	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"}},
		mcp: []CatalogEntry{
			{Type: LibraryTypeMCP, Name: "probe-off", Transport: "stdio", Command: "probe-bin", DefaultEnabled: &off},
			{Type: LibraryTypeMCP, Name: "probe-on", Transport: "stdio", Command: "active-bin", DefaultEnabled: &on},
		},
	})
	root := t.TempDir()
	manifestPath := filepath.Join(root, "apm.yml")
	requireNoError(t, os.WriteFile(manifestPath, []byte(`name: project
version: 0.1.0
targets: [agent-skills]
x-instill:
  targets: [omp]
dependencies:
  apm: []
  mcp: []
`), 0o644))
	project := Project{Root: root, ManifestPath: manifestPath}

	requireNoError(t, Pick(PickOptions{
		Project:     project,
		LibraryPath: library,
		Entries: []PickEntry{
			{Type: LibraryTypeSkill, Name: "docker"},
			{Type: LibraryTypeMCP, Name: "probe-off"},
			{Type: LibraryTypeMCP, Name: "probe-on"},
		},
		NoSync: true,
		Stdout: ioDiscard(),
	}))

	manifestRaw := ahq9Read(t, root, "apm.yml")
	if !strings.Contains(manifestRaw, "default_enabled: false") {
		t.Fatalf("expected Pick to propagate default_enabled: false into apm.yml, got:\n%s", manifestRaw)
	}

	requireNoError(t, SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      ioDiscard(),
	}))
	servers := ahq9Servers(t, root)
	if servers["probe-off"].(map[string]any)["enabled"] != false {
		t.Fatalf("first materialization of probe-off: enabled = %v, want false", servers["probe-off"])
	}
	if _, hasEnabled := servers["probe-on"].(map[string]any)["enabled"]; hasEnabled {
		t.Fatalf("first materialization of probe-on should omit enabled, got %v", servers["probe-on"])
	}

	// User deletes "enabled" from probe-off in .omp/mcp.json to restore OMP's default,
	// and apm.yml also adds default_enabled: false to already-ledgered probe-on.
	doc := ahq9OMPMCP(t, root)
	delete(doc["mcpServers"].(map[string]any)["probe-off"].(map[string]any), "enabled")
	rawJSON, err := json.MarshalIndent(doc, "", "  ")
	requireNoError(t, err)
	ahq9Write(t, root, ".omp/mcp.json", string(rawJSON)+"\n")

	manifest, err := ReadAPMManifest(manifestPath)
	requireNoError(t, err)
	for i := range manifest.Dependencies.MCP {
		manifest.Dependencies.MCP[i].Extra = map[string]any{"default_enabled": false}
	}
	requireNoError(t, ReconcileOMPMCP(root, manifest, ioDiscard()))

	afterServers := ahq9Servers(t, root)
	if _, hasEnabled := afterServers["probe-off"].(map[string]any)["enabled"]; hasEnabled {
		t.Fatalf("subsequent reconcile re-injected enabled on ledgered probe-off after user deleted key: %v", afterServers["probe-off"])
	}
	if _, hasEnabled := afterServers["probe-on"].(map[string]any)["enabled"]; hasEnabled {
		t.Fatalf("subsequent reconcile injected enabled: false onto already-ledgered probe-on: %v", afterServers["probe-on"])
	}
}

func TestKXN6_VerifyOMPMCPHandManagedCollisionParity(t *testing.T) {
	t.Parallel()

	t.Run("mixed hand-managed collision and ledger-owned server passes sync --frozen", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		root := t.TempDir()
		manifestPath := filepath.Join(root, "apm.yml")
		requireNoError(t, os.WriteFile(manifestPath, []byte(`name: project
version: 0.1.0
targets: [agent-skills]
x-instill:
  targets: [omp]
dependencies:
  apm: []
  mcp:
    - name: hand
      transport: stdio
      registry: false
      command: manifest-cmd
    - name: managed
      transport: stdio
      registry: false
      command: sqlite-mcp
`), 0o644))
		ahq9Write(t, root, ".omp/mcp.json", `{"mcpServers":{"hand":{"type":"stdio","command":"hand-custom"}}}`+"\n")
		project := Project{Root: root, ManifestPath: manifestPath}

		requireNoError(t, SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
		requireNoError(t, SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
			Frozen:      true,
		}))
	})

	t.Run("sole hand-managed collision without ledger passes sync --frozen while missing server still fails", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		manifest := ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, []MCPDependency{
			ahq9Stdio("hand", "manifest-cmd"),
		})
		ahq9Write(t, root, ".omp/mcp.json", `{"mcpServers":{"hand":{"type":"stdio","command":"hand-custom"}}}`+"\n")
		requireNoError(t, ReconcileOMPMCP(root, manifest, ioDiscard()))
		ahq9MustNotExist(t, root, ".omp/.instill-mcp.json")
		requireNoError(t, VerifyOMPMCP(root, manifest))

		// Removing "hand" from .omp/mcp.json means a declared server is missing on disk — VerifyOMPMCP must fail!
		ahq9Write(t, root, ".omp/mcp.json", `{"mcpServers":{}}`+"\n")
		if err := VerifyOMPMCP(root, manifest); err == nil {
			t.Fatal("VerifyOMPMCP passed when declared server was missing from both .omp/mcp.json and ledger")
		}
	})
}

func TestKXN6_PiDiagnosticsExplainEnvRewriteAndAlwaysWarnOnLegacyAdapter(t *testing.T) {
	t.Parallel()

	t.Run("static literal env diagnostic explains APM ${KEY} rewrite rather than baked-in secrets", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		manifest := ahq9Manifest([]string{"pi"}, nil, []MCPDependency{
			{Name: "literal-env", Transport: "stdio", Registry: false, Command: "tool", Env: map[string]string{"API_KEY": "sk-live"}},
		})
		var stdout bytes.Buffer
		requireNoError(t, PiMCPDiagnostics(root, manifest, &stdout))
		out := stdout.String()
		requireContains(t, out, "literal-env")
		requireContains(t, out, "${")
		requireNotContains(t, out, "baked into")
	})

	t.Run("pi-targeted project with empty dependencies.mcp still warns on .pi/mcp-adapter.json without duplicate status warning", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})

		// Without adapter and without MCP servers: completely silent.
		var cleanOut bytes.Buffer
		requireNoError(t, PiMCPDiagnostics(project.Root, APMManifest{Targets: []string{"pi"}}, &cleanOut))
		requireEqual(t, "", cleanOut.String())

		// With .pi/mcp-adapter.json and empty dependencies.mcp: sync warns!
		ahq9Write(t, project.Root, ".pi/mcp-adapter.json", `{"legacy":true}`)
		var syncOut bytes.Buffer
		requireNoError(t, SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      &syncOut,
		}))
		requireContains(t, syncOut.String(), "legacy .pi/mcp-adapter.json found")
		requireNotContains(t, syncOut.String(), "requires workspace trust for MCP servers")

		// Status with MCP deps + .pi/mcp-adapter.json emits the adapter warning once, not twice.
		projectWithMCP := createAPMProject(t, APMManifest{
			Targets:      []string{"pi"},
			Dependencies: APMDependencies{MCP: []MCPDependency{ahq9Stdio("db", "sqlite-mcp")}},
		})
		ahq9Write(t, projectWithMCP.Root, ".pi/mcp-adapter.json", `{"legacy":true}`)
		var statusOut bytes.Buffer
		requireNoError(t, ProjectStatus(StatusOptions{
			Project:     projectWithMCP,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      &statusOut,
		}))
		if count := strings.Count(statusOut.String(), "legacy .pi/mcp-adapter.json found"); count != 1 {
			t.Fatalf("expected exactly 1 legacy .pi/mcp-adapter.json warning in status, got %d:\n%s", count, statusOut.String())
		}
	})
}

func TestKXN6_ReviewHardeningProbes(t *testing.T) {
	t.Parallel()

	t.Run("mcpDependencyDelta displays true -> false when default_enabled becomes false", func(t *testing.T) {
		t.Parallel()
		have := ahq9Stdio("srv", "sqlite-mcp")
		want := ahq9Stdio("srv", "sqlite-mcp")
		want.Extra = map[string]any{"default_enabled": false}
		delta := mcpDependencyDelta(have, want)
		requireContains(t, delta, "default_enabled true -> false")
		reverse := mcpDependencyDelta(want, have)
		requireContains(t, reverse, "default_enabled false -> true")
	})

	t.Run("embedded ${VAR} env template does not trigger literal rewrite warning while $VAR and literal do", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		manifest := ahq9Manifest([]string{"pi"}, nil, []MCPDependency{
			{Name: "templated", Transport: "stdio", Registry: false, Command: "tool", Env: map[string]string{
				"INNER": "prefix-${TOKEN}",
				"EXACT": "${API_KEY}",
			}},
			{Name: "bare-dollar", Transport: "stdio", Registry: false, Command: "tool", Env: map[string]string{
				"DOLLAR": "$TOKEN",
			}},
		})
		var stdout bytes.Buffer
		requireNoError(t, PiMCPDiagnostics(root, manifest, &stdout))
		out := stdout.String()
		requireNotContains(t, out, `"templated"`)
		requireContains(t, out, `"bare-dollar"`)
	})

	t.Run("package MCP preflight tolerates non-bool extra default_enabled metadata", func(t *testing.T) {
		t.Parallel()
		var doc yaml.Node
		requireNoError(t, yaml.Unmarshal([]byte("name: pkg-srv\ntransport: stdio\ncommand: tool\ndefault_enabled: \"false\"\n"), &doc))
		if len(doc.Content) == 0 {
			t.Fatal("failed to unmarshal test YAML")
		}
		requireNoError(t, validatePackageMCPDependencyNode(doc.Content[0]))
	})

	t.Run("malformed non-object colliding entry in .omp/mcp.json fails closed in VerifyOMPMCP and ReconcileOMPMCP", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		ahq9Write(t, root, ".omp/mcp.json", `{"mcpServers":{"db":null}}`+"\n")
		manifest := ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, []MCPDependency{
			ahq9Stdio("db", "sqlite-mcp"),
		})
		if err := VerifyOMPMCP(root, manifest); err == nil {
			t.Fatal("VerifyOMPMCP accepted null mcpServers.db entry as valid hand-managed collision")
		}
		if err := ReconcileOMPMCP(root, manifest, ioDiscard()); err == nil {
			t.Fatal("ReconcileOMPMCP accepted null mcpServers.db entry")
		}
	})

	t.Run("Pi env rewrite classification matches APM empty-string, mixed-ref, and bang-skip rules", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		manifest := ahq9Manifest([]string{"pi"}, nil, []MCPDependency{
			{Name: "empty-env", Transport: "stdio", Registry: false, Command: "tool", Env: map[string]string{"EMPTY": ""}},
			{Name: "mixed-ref", Transport: "stdio", Registry: false, Command: "tool", Env: map[string]string{"MIX": "${GOOD}/${OTHER:-fallback}"}},
			{Name: "nested-ref", Transport: "stdio", Registry: false, Command: "tool", Env: map[string]string{"NEST": "${OUTER:-${TOKEN}}"}},
			{Name: "bang-skipped", Transport: "stdio", Registry: false, Command: "tool", Env: map[string]string{"CMD": "!echo x", "LIT": "secret"}},
		})
		var stdout bytes.Buffer
		requireNoError(t, PiMCPDiagnostics(root, manifest, &stdout))
		out := stdout.String()
		requireContains(t, out, `"empty-env"`)
		requireNotContains(t, out, `"mixed-ref"`)
		requireNotContains(t, out, `"nested-ref"`)
		requireNotContains(t, out, `"bang-skipped"`)
	})

	t.Run("ordinary ReconcileOMPMCP repairs malformed ledger-owned entry while VerifyOMPMCP fails closed", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		manifest := ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, []MCPDependency{
			ahq9Stdio("db", "sqlite-mcp"),
		})
		requireNoError(t, ReconcileOMPMCP(root, manifest, ioDiscard()))
		// Corrupt ledger-owned entry on disk to null.
		ahq9Write(t, root, ".omp/mcp.json", `{"mcpServers":{"db":null}}`+"\n")
		if err := VerifyOMPMCP(root, manifest); err == nil {
			t.Fatal("VerifyOMPMCP accepted null ledger-owned mcpServers.db entry")
		}
		requireNoError(t, ReconcileOMPMCP(root, manifest, ioDiscard()))
		if ahq9Servers(t, root)["db"].(map[string]any)["command"] != "sqlite-mcp" {
			t.Fatalf("expected ReconcileOMPMCP to repair ledger-owned entry, got %v", ahq9Servers(t, root)["db"])
		}
	})
}

func TestKXN1_ReconcileOMPMCPKeepsSchemaWhenOtherKeysRemain(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ahq9Write(t, root, ".omp/mcp.json", `{"$schema":"`+ahq9Schema+`","disabledServers":["hand"],"mcpServers":{"managed":{"type":"stdio","command":"/old"}}}`)
	ahq9Write(t, root, ".omp/.instill-mcp.json", `{"servers":["managed"]}`)
	var stdout bytes.Buffer
	requireNoError(t, ReconcileOMPMCP(root, ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, nil), &stdout))
	doc := ahq9OMPMCP(t, root)
	if doc["$schema"] != ahq9Schema {
		t.Fatalf("$schema stripped when other keys remain: %v", doc)
	}
	if doc["disabledServers"] == nil {
		t.Fatalf("disabledServers dropped: %v", doc)
	}
	if _, ok := doc["mcpServers"].(map[string]any); !ok {
		t.Fatalf("mcpServers missing: %v", doc)
	}
}

func TestKXN1_ReconcileOMPMCPKeepsCustomSchemaWhenLastManagedRemoved(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ahq9Write(t, root, ".omp/mcp.json", `{"$schema":"https://example.invalid/custom.schema.json","mcpServers":{"managed":{"type":"stdio","command":"/old"}}}`)
	ahq9Write(t, root, ".omp/.instill-mcp.json", `{"servers":["managed"]}`)
	var stdout bytes.Buffer
	requireNoError(t, ReconcileOMPMCP(root, ahq9Manifest([]string{"agent-skills"}, []string{"omp"}, nil), &stdout))
	doc := ahq9OMPMCP(t, root)
	if doc["$schema"] != "https://example.invalid/custom.schema.json" {
		t.Fatalf("custom $schema lost: %v", doc)
	}
	if _, ok := doc["mcpServers"].(map[string]any); !ok {
		t.Fatalf("mcpServers missing: %v", doc)
	}
}
