package instill

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// Contract for instill-ahq.12: interactive-only instill pick --overwrite.
// Current-selection starting point with orphaned entries marked for removal,
// concrete destruction summary with typed confirmation, pre-flight lockfile
// audit, scoped Pi/OMP overlay reset, and fail-closed post-install
// verification. Main-authored; the implementer must not edit this file.

func ahq12OverwriteStates() []pickTypeState {
	return []pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"skill-a", "skill-b"}, selected: []string{"skill-a", "orphan-skill"}, missing: []string{"orphan-skill"}},
		{typ: LibraryTypePlugin, available: []string{"plugin-a"}, selected: []string{"plugin-a"}},
		{typ: LibraryTypeMCP, available: []string{"server-a"}},
		{typ: LibraryTypeInstruction, available: []string{"instruction-a"}, selected: []string{"instruction-a"}},
	}
}

func ahq12Update(t *testing.T, model pickPickerModel, key tea.KeyMsg) pickPickerModel {
	t.Helper()
	updated, _ := model.Update(key)
	return updated.(pickPickerModel)
}

func ahq12TypeRunes(t *testing.T, model pickPickerModel, word string) pickPickerModel {
	t.Helper()
	for _, r := range word {
		model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	return model
}

func TestContractPickOverwriteStartsFromCurrentSelections(t *testing.T) {
	t.Parallel()

	model := newPickPickerModel(ahq12OverwriteStates(), LibraryTypeSkill, true, "/tmp/ahq12-project")
	skill := model.types[pickTypeIndex(model.types, LibraryTypeSkill)]
	if slices.Contains(skill.selected, "orphan-skill") {
		t.Fatalf("overwrite selected = %#v, want orphan-skill excluded (marked for removal)", skill.selected)
	}
	if !slices.Contains(skill.missing, "orphan-skill") {
		t.Fatalf("overwrite missing = %#v, want orphan-skill marked", skill.missing)
	}
	initial := model.initial[pickTypeIndex(model.initial, LibraryTypeSkill)]
	if !slices.Contains(initial.selected, "orphan-skill") || !slices.Contains(initial.selected, "skill-a") {
		t.Fatalf("overwrite initial = %#v, want current selections including orphan-skill as the diff baseline", initial.selected)
	}
	if view := model.View(); !strings.Contains(view, "Project: /tmp/ahq12-project") {
		t.Fatalf("overwrite view = %q, want project root", view)
	}
}

func TestContractPickOverwriteOrphanCannotBeKept(t *testing.T) {
	t.Parallel()

	model := newPickPickerModel(ahq12OverwriteStates(), LibraryTypeSkill, true, "")
	model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyEnter})
	model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	model = ahq12TypeRunes(t, model, "orphan")
	model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeySpace})
	if model.items.selected["orphan-skill"] {
		t.Fatal("orphan-skill re-selected after Space, want it unkeepable on overwrite")
	}
	model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyTab})
	skill := model.types[pickTypeIndex(model.types, LibraryTypeSkill)]
	if slices.Contains(skill.selected, "orphan-skill") {
		t.Fatalf("saved Skills = %#v, want orphan-skill removed", skill.selected)
	}
}

func TestContractPickOverwriteReviewShowsDestructionSummary(t *testing.T) {
	t.Parallel()

	model := newPickPickerModel(ahq12OverwriteStates(), LibraryTypeSkill, true, "/tmp/ahq12-project")
	model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyEnter})
	model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	model = ahq12TypeRunes(t, model, "skill-b")
	model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeySpace})
	model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyTab})
	model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	if !model.review || model.confirmed {
		t.Fatalf("review = %v confirmed = %v, want destruction review without applying", model.review, model.confirmed)
	}
	view := model.View()
	for _, want := range []string{
		"Project: /tmp/ahq12-project",
		"+ skill:skill-b",
		"- skill:orphan-skill",
		".pi/mcp.json",
		".omp/mcp.json",
		".omp/.instill-mcp.json",
		".pi/extensions",
		".omp/extensions",
		".omp/hooks",
		"overwrite",
	} {
		if !strings.Contains(view, want) {
			t.Fatalf("destruction review = %q, want %q", view, want)
		}
	}
	if strings.Contains(view, "Enter/y applies") {
		t.Fatalf("destruction review = %q, want typed confirmation instead of Enter/y shortcut", view)
	}
}

func TestContractPickOverwriteRequiresTypedConfirmation(t *testing.T) {
	t.Parallel()

	toReview := func(t *testing.T) pickPickerModel {
		t.Helper()
		model := newPickPickerModel(ahq12OverwriteStates(), LibraryTypeSkill, true, "")
		return ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	}

	t.Run("Enter and y do not apply", func(t *testing.T) {
		t.Parallel()
		model := toReview(t)
		model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyEnter})
		if model.confirmed {
			t.Fatal("Enter confirmed overwrite, want typed confirmation")
		}
		model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
		if model.confirmed {
			t.Fatal("'y' confirmed overwrite, want typed confirmation")
		}
	})

	t.Run("typing overwrite then Enter applies", func(t *testing.T) {
		t.Parallel()
		model := toReview(t)
		model = ahq12TypeRunes(t, model, "overwrite")
		if model.confirmed {
			t.Fatal("typing overwrite confirmed before Enter, want Enter to submit")
		}
		model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyEnter})
		if !model.confirmed || model.cancelled {
			t.Fatalf("confirmed = %v cancelled = %v, want apply after typing overwrite", model.confirmed, model.cancelled)
		}
	})

	t.Run("wrong text does not apply and Esc returns to editing", func(t *testing.T) {
		t.Parallel()
		model := toReview(t)
		model = ahq12TypeRunes(t, model, "overwrit")
		model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyEnter})
		if model.confirmed {
			t.Fatal("partial confirmation text applied, want verbatim overwrite")
		}
		model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyEsc})
		if model.review || model.confirmed || model.cancelled {
			t.Fatalf("after Esc review = %v confirmed = %v cancelled = %v, want back to editing", model.review, model.confirmed, model.cancelled)
		}
	})

	t.Run("double Ctrl+C cancels without confirming", func(t *testing.T) {
		t.Parallel()
		model := toReview(t)
		model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyCtrlC})
		if model.cancelled || model.confirmed {
			t.Fatalf("first Ctrl+C cancelled = %v confirmed = %v, want no exit yet", model.cancelled, model.confirmed)
		}
		model = ahq12Update(t, model, tea.KeyMsg{Type: tea.KeyCtrlC})
		if !model.cancelled || model.confirmed {
			t.Fatalf("second Ctrl+C cancelled = %v confirmed = %v, want clean cancel", model.cancelled, model.confirmed)
		}
	})
}

// ahq12Runner records APM calls and replays scripted audit responses in
// order, delegating install/prune/compile to the stateful fixture runner.
type ahq12Runner struct {
	*overwriteStatefulRunner
	calls      []string
	auditQueue [][]byte
}

func ahq12NewRunner(t *testing.T, root, library string) *ahq12Runner {
	t.Helper()
	return &ahq12Runner{overwriteStatefulRunner: newOverwriteStatefulRunner(t, root, library)}
}

func (r *ahq12Runner) Run(name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, strings.Join(append([]string{name}, args...), " "))
	if name != "apm" {
		return nil, fmt.Errorf("unexpected executable %q", name)
	}
	if len(args) == 1 && args[0] == "--version" {
		return []byte("apm 1.0.2\n"), nil
	}
	if len(args) == 0 {
		return nil, errors.New("missing APM command")
	}
	switch args[0] {
	case "install":
		return nil, r.installFromManifest()
	case "prune":
		return nil, r.pruneUnselectedPackages()
	case "compile":
		return nil, r.compileProject()
	case "audit":
		if len(r.auditQueue) > 0 {
			resp := r.auditQueue[0]
			r.auditQueue = r.auditQueue[1:]
			return resp, nil
		}
		return []byte(`{"schema_version":1,"passed":true,"complete":true,"checks":[],"summary":{"total":0,"passed":0,"failed":0,"warned":0,"not_run":0},"policy":{}}`), nil
	default:
		return nil, fmt.Errorf("unexpected APM command %q", args[0])
	}
}

func (r *ahq12Runner) hasCall(verb string) bool {
	for _, call := range r.calls {
		if strings.HasPrefix(call, "apm "+verb+" ") || call == "apm "+verb {
			return true
		}
	}
	return false
}

func (r *ahq12Runner) firstAuditCall() string {
	for _, call := range r.calls {
		if strings.HasPrefix(call, "apm audit") {
			return call
		}
	}
	return ""
}

func ahq12AuditPassing() []byte {
	return []byte(`{"schema_version":1,"passed":true,"complete":true,"checks":[],"summary":{"total":0,"passed":0,"failed":0,"warned":0,"not_run":0},"policy":{}}`)
}

func ahq12AuditLockfileFormatError() []byte {
	return []byte(`{"schema_version":1,"passed":false,"complete":true,"checks":[{"name":"lockfile","passed":false,"message":"LockfileFormatError: apm.lock.yaml is malformed","details":["apm.lock.yaml is malformed; delete it and run apm install to regenerate the lockfile"],"remediation":null}],"summary":{"total":1,"passed":0,"failed":1,"warned":0,"not_run":0},"policy":{}}`)
}

func ahq12AuditFailing(checkName string) []byte {
	return []byte(fmt.Sprintf(`{"schema_version":1,"passed":false,"complete":true,"checks":[{"name":%q,"passed":false,"message":"check failed","details":[],"remediation":null}],"summary":{"total":1,"passed":0,"failed":1,"warned":0,"not_run":0},"policy":{}}`, checkName))
}

func ahq12Snapshot(t *testing.T, paths ...string) map[string][]byte {
	t.Helper()
	snap := make(map[string][]byte, len(paths))
	for _, path := range paths {
		data, err := os.ReadFile(path) //nolint:gosec // Test fixture paths.
		if err != nil {
			t.Fatalf("snapshot %s: %v", path, err)
		}
		snap[path] = data
	}
	return snap
}

func ahq12RequireUnchanged(t *testing.T, snap map[string][]byte) {
	t.Helper()
	for path, want := range snap {
		got, err := os.ReadFile(path) //nolint:gosec // Test fixture paths.
		if err != nil {
			t.Fatalf("%s changed (read error): %v", path, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s changed: got %q, want %q", path, got, want)
		}
	}
}

func TestContractPickOverwritePreflightLockfileFormatErrorAbortsUntouched(t *testing.T) {
	t.Parallel()

	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "chosen-skill", Path: "chosen-skill/SKILL.md", Description: "selected"},
	})
	project := overwriteTestProject(t, []byte(`name: lockfile-test
version: 0.1.0
targets: [claude]
dependencies:
  apm: [../foreign]
  mcp: []
`))
	staleSkill := filepath.Join(project.Root, ".agents", "skills", "stale-skill", "SKILL.md")
	writeOverwriteFile(t, staleSkill, []byte("stale skill"), 0644)
	mcpJSON := filepath.Join(project.Root, ".mcp.json")
	writeOverwriteJSON(t, mcpJSON, map[string]any{"mcpServers": map[string]any{"manual": map[string]any{"command": "/manual"}}})
	lockfile := filepath.Join(project.Root, "apm.lock.yaml")
	writeOverwriteFile(t, lockfile, []byte("version: 1\npackages: [unclosed\n"), 0644)
	snap := ahq12Snapshot(t, staleSkill, mcpJSON, lockfile)
	manifestBefore := ahq12Snapshot(t, ProjectAPMPath(project.Root))

	runner := ahq12NewRunner(t, project.Root, library)
	runner.auditQueue = [][]byte{ahq12AuditLockfileFormatError()}
	var output bytes.Buffer
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Selection:   ProjectSelection{Skills: []string{"chosen-skill"}},
		Runner:      runner.Run,
		Stdout:      &output,
	})
	if err == nil {
		t.Fatal("ApplyProjectSelection() = nil, want pre-flight LockfileFormatError abort")
	}
	combined := err.Error() + "\n" + output.String()
	if !strings.Contains(combined, "LockfileFormatError") {
		t.Fatalf("error+output = %q, want LockfileFormatError surfaced", combined)
	}
	if !strings.Contains(combined, "apm install") {
		t.Fatalf("error+output = %q, want APM recovery guidance (apm install)", combined)
	}
	if runner.hasCall("install") || runner.hasCall("prune") || runner.hasCall("compile") {
		t.Fatalf("runner calls = %#v, want no install/prune/compile before pre-flight abort", runner.calls)
	}
	auditCall := runner.firstAuditCall()
	if auditCall == "" {
		t.Fatalf("runner calls = %#v, want a pre-flight apm audit", runner.calls)
	}
	for _, flag := range []string{"--ci", "--no-policy", "--no-drift", "-f", "json"} {
		if !strings.Contains(auditCall, flag) {
			t.Fatalf("pre-flight audit call = %q, want flag %q", auditCall, flag)
		}
	}
	ahq12RequireUnchanged(t, snap)
	ahq12RequireUnchanged(t, manifestBefore)
	if strings.Contains(output.String(), "ok: replaced project selection") {
		t.Fatalf("aborted overwrite printed success: %q", output.String())
	}
}

func TestContractPickOverwriteMissingLockfileProceedsAndDropsUnmanaged(t *testing.T) {
	t.Parallel()

	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "new-server", Transport: "stdio", Command: "/usr/bin/true", Args: []string{"new"}},
	})
	project := overwriteTestProject(t, []byte(`name: missing-lockfile
version: 0.1.0
targets: [claude]
dependencies:
  apm: [../foreign]
  mcp:
    - name: foreign-server
      transport: stdio
      command: /old/foreign
`))
	runner := ahq12NewRunner(t, project.Root, library)
	var output bytes.Buffer
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Selection:   ProjectSelection{MCPs: []string{"new-server"}},
		Runner:      runner.Run,
		Stdout:      &output,
	})
	if err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v, want missing lockfile to proceed", err)
	}
	if !strings.Contains(output.String(), "ok: replaced project selection") {
		t.Fatalf("output = %q, want success line", output.String())
	}
	if _, err := os.Lstat(filepath.Join(project.Root, "apm.lock.yaml")); !os.IsNotExist(err) {
		t.Fatalf("apm.lock.yaml created by Instill (stat err = %v), want Instill to never create it", err)
	}
	manifest, err := ReadAPMManifest(ProjectAPMPath(project.Root))
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Dependencies.APM) != 0 {
		t.Fatalf("manifest APM deps = %#v, want unmanaged foreign dependency dropped", manifest.Dependencies.APM)
	}
	if len(manifest.Dependencies.MCP) != 1 || manifest.Dependencies.MCP[0].Name != "new-server" {
		t.Fatalf("manifest MCP deps = %#v, want only new-server", manifest.Dependencies.MCP)
	}
}

func TestContractPickOverwriteStaleLockfileProceedsUntouched(t *testing.T) {
	t.Parallel()

	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "new-server", Transport: "stdio", Command: "/usr/bin/true", Args: []string{"new"}},
	})
	project := overwriteTestProject(t, []byte(`name: stale-lockfile
version: 0.1.0
targets: [claude]
dependencies:
  apm: []
  mcp: []
`))
	lockfile := filepath.Join(project.Root, "apm.lock.yaml")
	writeOverwriteFile(t, lockfile, []byte("this is not: [valid yaml"), 0644)
	snap := ahq12Snapshot(t, lockfile)

	runner := ahq12NewRunner(t, project.Root, library)
	runner.auditQueue = [][]byte{ahq12AuditPassing()}
	var output bytes.Buffer
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Selection:   ProjectSelection{MCPs: []string{"new-server"}},
		Runner:      runner.Run,
		Stdout:      &output,
	})
	if err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v, want stale lockfile to proceed", err)
	}
	ahq12RequireUnchanged(t, snap)
}

func TestContractPickOverwritePostInstallAuditFailureFailsClosed(t *testing.T) {
	t.Parallel()

	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "new-server", Transport: "stdio", Command: "/usr/bin/true", Args: []string{"new"}},
	})
	project := overwriteTestProject(t, []byte(`name: audit-failure
version: 0.1.0
targets: [claude]
dependencies:
  apm: []
  mcp: []
`))
	runner := ahq12NewRunner(t, project.Root, library)
	runner.auditQueue = [][]byte{ahq12AuditPassing(), ahq12AuditFailing("lockfile")}
	var output bytes.Buffer
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Selection:   ProjectSelection{MCPs: []string{"new-server"}},
		Runner:      runner.Run,
		Stdout:      &output,
	})
	if err == nil || !strings.Contains(err.Error(), "apm audit failed") {
		t.Fatalf("ApplyProjectSelection() error = %v, want post-install apm audit failure", err)
	}
	if strings.Contains(output.String(), "ok: replaced project selection") {
		t.Fatalf("failed verification printed success: %q", output.String())
	}
	if !runner.hasCall("install") || !runner.hasCall("compile") {
		t.Fatalf("runner calls = %#v, want install and compile to have run before verification", runner.calls)
	}
}

func TestContractPickOverwriteOMPOnlyInstallCompileAndOverlay(t *testing.T) {
	t.Parallel()

	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "new-server", Transport: "stdio", Command: "/usr/bin/true", Args: []string{"new"}},
	})
	project := overwriteTestProject(t, []byte(`name: omp-only
version: 0.1.0
targets: [agent-skills]
x-instill:
  targets: [omp]
dependencies:
  apm: []
  mcp:
    - name: old-server
      transport: stdio
      command: /old
`))
	runner := ahq12NewRunner(t, project.Root, library)
	var output bytes.Buffer
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Selection:   ProjectSelection{MCPs: []string{"new-server"}},
		Runner:      runner.Run,
		Stdout:      &output,
	})
	if err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v, want OMP-only overwrite to succeed", err)
	}
	var installCall, compileCall string
	for _, call := range runner.calls {
		if strings.HasPrefix(call, "apm install") {
			installCall = call
		}
		if strings.HasPrefix(call, "apm compile") {
			compileCall = call
		}
	}
	if !strings.Contains(installCall, "--only=apm") {
		t.Fatalf("install call = %q, want --only=apm on OMP-only", installCall)
	}
	if !strings.Contains(compileCall, "--target") || !strings.Contains(compileCall, "pi") {
		t.Fatalf("compile call = %q, want --target pi on OMP-only", compileCall)
	}
	ompMCP := ahq12ReadIfExists(t, filepath.Join(project.Root, ".omp", "mcp.json"))
	if !strings.Contains(ompMCP, "new-server") {
		t.Fatalf(".omp/mcp.json = %q, want reconciled new-server", ompMCP)
	}
	ledger := ahq12ReadIfExists(t, filepath.Join(project.Root, ".omp", ".instill-mcp.json"))
	if !strings.Contains(ledger, "new-server") {
		t.Fatalf(".omp/.instill-mcp.json = %q, want ledger entry for new-server", ledger)
	}
	finalManifest, err := ReadAPMManifest(ProjectAPMPath(project.Root))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyOMPMCP(project.Root, finalManifest); err != nil {
		t.Fatalf("VerifyOMPMCP() error = %v, want reconciled OMP overlay to verify", err)
	}
}

func TestContractPickOverwriteOMPOnlyConfigConsistencyWaiverApplies(t *testing.T) {
	t.Parallel()

	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "new-server", Transport: "stdio", Command: "/usr/bin/true", Args: []string{"new"}},
	})
	project := overwriteTestProject(t, []byte(`name: omp-waiver
version: 0.1.0
targets: [agent-skills]
x-instill:
  targets: [omp]
dependencies:
  apm: []
  mcp: []
`))
	runner := ahq12NewRunner(t, project.Root, library)
	runner.auditQueue = [][]byte{ahq12AuditPassing(), ahq12AuditFailing("config-consistency")}
	var output bytes.Buffer
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Selection:   ProjectSelection{MCPs: []string{"new-server"}},
		Runner:      runner.Run,
		Stdout:      &output,
	})
	if err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v, want OMP-only config-consistency waiver to pass verification", err)
	}
	if !strings.Contains(output.String(), "ok: replaced project selection") {
		t.Fatalf("output = %q, want success line", output.String())
	}
}

func TestContractPickOverwritePiResetsMCPAndPreservesUnmanaged(t *testing.T) {
	t.Parallel()

	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "chosen-server", Transport: "stdio", Command: "/usr/bin/true", Args: []string{"chosen"}},
	})
	project := overwriteTestProject(t, []byte(`name: pi-overwrite
version: 0.1.0
targets: [pi]
dependencies:
  apm: []
  mcp:
    - name: old-server
      transport: stdio
      command: /old
`))
	piMCP := filepath.Join(project.Root, ".pi", "mcp.json")
	writeOverwriteJSON(t, piMCP, map[string]any{"mcpServers": map[string]any{"stale-server": map[string]any{"command": "/stale"}}})
	adapter := filepath.Join(project.Root, ".pi", "mcp-adapter.json")
	writeOverwriteFile(t, adapter, []byte(`{"adapter":"legacy-sentinel"}`), 0644)
	prompt := filepath.Join(project.Root, ".apm", "prompts", "keep.prompt.md")
	writeOverwriteFile(t, prompt, []byte("hand-authored prompt"), 0644)
	manualExt := filepath.Join(project.Root, ".pi", "extensions", "manual.ts")
	writeOverwriteFile(t, manualExt, []byte("// hand-authored extension"), 0644)
	managedExt := filepath.Join(project.Root, ".pi", "extensions", "managed.ts")
	writeOverwriteFile(t, managedExt, []byte("// managed extension"), 0644)
	writeOverwriteJSON(t, filepath.Join(project.Root, ".pi", ".instill-extensions.json"), map[string]any{
		"entries": []map[string]any{{"path": ".pi/extensions/managed.ts", "target": ".agents/skills/x/managed.ts"}},
	})
	snap := ahq12Snapshot(t, adapter, prompt, manualExt)

	runner := ahq12NewRunner(t, project.Root, library)
	var output bytes.Buffer
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Selection:   ProjectSelection{MCPs: []string{"chosen-server"}},
		Runner:      runner.Run,
		Stdout:      &output,
	})
	if err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v, want Pi overwrite to succeed", err)
	}
	if got := ahq12ReadIfExists(t, piMCP); strings.Contains(got, "stale-server") {
		t.Fatalf(".pi/mcp.json = %q, want stale-server reset", got)
	}
	ahq12RequireUnchanged(t, snap)
	if _, err := os.Lstat(managedExt); !os.IsNotExist(err) {
		t.Fatalf("managed extension %s still present (stat err = %v), want ledger-tracked entry wiped", managedExt, err)
	}
	if !strings.Contains(output.String(), "pi --approve") && !strings.Contains(output.String(), "/trust") {
		t.Fatalf("output = %q, want Pi workspace-trust diagnostic", output.String())
	}
}

func ahq12ReadIfExists(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // Test fixture path.
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatalf("ReadFile(%s) error = %v", path, err)
	}
	return string(data)
}

func TestContractPickOverwritePreflightLockfileFormatErrorTopLevelErrors(t *testing.T) {
	t.Parallel()
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "chosen-skill", Path: "chosen-skill/SKILL.md", Description: "selected"},
	})
	project := overwriteTestProject(t, []byte("name: lockfile-test\nversion: 0.1.0\ntargets: [claude]\ndependencies:\n  apm: [../foreign]\n  mcp: []\n"))
	runner := ahq12NewRunner(t, project.Root, library)
	runner.auditQueue = [][]byte{[]byte(`{"schema_version":1,"passed":false,"complete":true,"checks":[],"errors":[{"code":"LockfileFormatError","message":"apm.lock.yaml is malformed"}],"summary":{"total":0,"passed":0,"failed":0,"warned":0,"not_run":0},"policy":{}}`)}
	var output bytes.Buffer
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Selection:   ProjectSelection{Skills: []string{"chosen-skill"}},
		Runner:      runner.Run,
		Stdout:      &output,
	})
	if err == nil {
		t.Fatal("ApplyProjectSelection() = nil, want top-level LockfileFormatError abort")
	}
	if !strings.Contains(ErrorMessage(err), "LockfileFormatError") || !strings.Contains(ErrorMessage(err), "apm install") {
		t.Fatalf("error = %q, want LockfileFormatError + apm install", ErrorMessage(err))
	}
	if runner.hasCall("install") {
		t.Fatalf("runner calls = %#v, want no install before pre-flight abort", runner.calls)
	}
}

func TestContractPickOverwritePreflightLockfileExistsInvalidYAML(t *testing.T) {
	t.Parallel()
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "chosen-skill", Path: "chosen-skill/SKILL.md", Description: "selected"},
	})
	project := overwriteTestProject(t, []byte("name: lockfile-test\nversion: 0.1.0\ntargets: [claude]\ndependencies:\n  apm: [../foreign]\n  mcp: []\n"))
	runner := ahq12NewRunner(t, project.Root, library)
	runner.auditQueue = [][]byte{[]byte(`{"schema_version":1,"passed":false,"complete":true,"checks":[{"name":"lockfile-exists","passed":false,"message":"bad","details":["invalid lockfile yaml"]}],"summary":{"total":1,"passed":0,"failed":1,"warned":0,"not_run":0},"policy":{}}`)}
	var output bytes.Buffer
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Selection:   ProjectSelection{Skills: []string{"chosen-skill"}},
		Runner:      runner.Run,
		Stdout:      &output,
	})
	if err == nil {
		t.Fatal("ApplyProjectSelection() = nil, want lockfile-exists invalid YAML abort")
	}
	if !strings.Contains(ErrorMessage(err), "LockfileFormatError") {
		t.Fatalf("error = %q, want LockfileFormatError", ErrorMessage(err))
	}
}
