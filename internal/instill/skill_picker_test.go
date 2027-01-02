package instill

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestOverwriteWipePathsIncludesConcreteResetSet(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeOverwriteJSON(t, filepath.Join(root, ".pi", ".instill-extensions.json"), map[string]any{
		"entries": []map[string]any{
			{"path": ".pi/extensions/managed.ts", "target": ".agents/skills/x/managed.ts"},
			{"path": "../escape.ts", "target": "x"},
		},
	})
	writeOverwriteJSON(t, filepath.Join(root, ".omp", ".instill-extensions.json"), map[string]any{
		"entries": []map[string]any{
			{"path": ".omp/hooks/hook.ts", "target": ".agents/skills/x/hook.ts"},
		},
	})
	got := overwriteWipePaths(root, APMManifest{Targets: []string{"pi"}})
	for _, want := range []string{
		".pi/mcp.json", ".omp/mcp.json", ".omp/.instill-mcp.json",
		".pi/extensions", ".omp/extensions", ".omp/hooks",
		".pi/extensions/managed.ts", ".omp/hooks/hook.ts",
		".pi/.instill-hooks.json", ".omp/.instill-hooks.json",
		".agents/skills", ".claude/skills", ".codex/skills",
	} {
		if !slices.Contains(got, want) {
			t.Fatalf("wipe paths missing %q: %v", want, got)
		}
	}
	if slices.Contains(got, "../escape.ts") {
		t.Fatalf("wipe paths include escaping ledger entry: %v", got)
	}
}

func TestSkillPickerPrechecksTogglesFiltersAndConfirms(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel([]string{"docker", "golang-cli", "golang-testing"}, []string{"golang-cli"})
	if !model.selected["golang-cli"] {
		t.Fatal("golang-cli not preselected")
	}

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("gt")})
	model = updated.(skillPickerModel)
	if got := strings.Join(model.visibleSkills(), ","); got != "golang-testing" {
		t.Fatalf("visible skills = %q, want golang-testing", got)
	}

	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeySpace})
	model = updated.(skillPickerModel)
	if !model.selected["golang-testing"] {
		t.Fatal("golang-testing not selected after toggle")
	}

	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(skillPickerModel)
	if !model.confirmed {
		t.Fatal("model not confirmed after enter")
	}
}

func TestPickPickerOrdinaryModeDoesNotApplyOnAKey(t *testing.T) {
	t.Parallel()

	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"skill-a", "skill-b"}, selected: []string{"skill-a"}},
	}, LibraryTypeSkill, false, "")
	model.active = true
	model.items = model.itemModel()

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	model = updated.(pickPickerModel)
	if model.confirmed || !model.active {
		t.Fatalf("ordinary picker after 'a': confirmed=%v active=%v, want browsing without applying", model.confirmed, model.active)
	}
}

func TestPickPickerTopLevelShowsLibraryTypesWithCounts(t *testing.T) {
	t.Parallel()

	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"docker", "go"}, selected: []string{"docker"}},
		{typ: LibraryTypePlugin, available: []string{"shortcuts-playground/claude"}, selected: []string{}},
		{typ: LibraryTypeMCP, available: []string{"filesystem", "github", "slack"}, selected: []string{"github", "slack"}},
		{typ: LibraryTypeInstruction, available: []string{"architecture"}, selected: []string{}},
	}, LibraryTypeSkill, false, "")

	view := model.View()
	want := []string{
		"▶ Skills (2 available, 1 installed, 0 staged)",
		"  Plugins (1 available, 0 installed, 0 staged)",
		"  MCP Servers (3 available, 2 installed, 0 staged)",
		"  Instructions (1 available, 0 installed, 0 staged)",
	}
	for _, line := range want {
		if !strings.Contains(view, line) {
			t.Fatalf("view = %q, want line %q", view, line)
		}
	}
}

func TestPickPickerViewShowsProjectRootInBothStages(t *testing.T) {
	t.Parallel()

	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"docker"}},
	}, LibraryTypeSkill, false, "/tmp/instill-project")
	if view := model.View(); !strings.Contains(view, "Project: /tmp/instill-project") {
		t.Fatalf("type-menu view = %q, want project root", view)
	}
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(pickPickerModel)
	if view := model.View(); !strings.Contains(view, "Project: /tmp/instill-project") {
		t.Fatalf("active view = %q, want project root", view)
	}
}

func TestPickPickerInitialTypeStartsOnMCP(t *testing.T) {
	t.Parallel()

	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"docker"}},
		{typ: LibraryTypeMCP, available: []string{"github"}},
		{typ: LibraryTypeInstruction, available: []string{"architecture"}},
	}, LibraryTypeMCP, false, "")

	view := model.View()
	if !strings.Contains(view, "▶ MCP Servers (1 available, 0 installed, 0 staged)") {
		t.Fatalf("view = %q, want MCP row focused", view)
	}
}

func TestPickRefreshDeltasShowsRefChangeForKeptSelection(t *testing.T) {
	t.Parallel()

	entry := CatalogEntry{Type: LibraryTypeSkill, Name: "repo", Path: "skills/repo", Source: "git", Repository: "https://github.com/owner/repo.git", Ref: otherRefreshedRemoteSHA}
	manifest := APMManifest{Dependencies: APMDependencies{APM: []APMDependency{{Git: &GitDependency{Repository: entry.Repository, Path: entry.Path, Ref: otherRemoteSHA}}}}}
	deltas := pickRefreshDeltas(t.TempDir(), t.TempDir(), LibraryTypeSkill, manifest, []CatalogEntry{entry}, nil)
	got, ok := deltas[entry.Name]
	if !ok {
		t.Fatalf("deltas = %#v, want entry for %q", deltas, entry.Name)
	}
	requireEqual(t, "ref "+otherRemoteSHA+" -> "+otherRefreshedRemoteSHA, got)
}

func TestPickRefreshDeltasOmitsUnchangedKeptGitSelection(t *testing.T) {
	t.Parallel()

	entry := CatalogEntry{Type: LibraryTypeSkill, Name: "repo", Path: "skills/repo", Source: "git", Repository: "https://github.com/owner/repo.git", Ref: otherRemoteSHA}
	manifest := APMManifest{Dependencies: APMDependencies{APM: []APMDependency{{Git: &GitDependency{Repository: entry.Repository, Path: entry.Path, Ref: entry.Ref}}}}}
	deltas := pickRefreshDeltas(t.TempDir(), t.TempDir(), LibraryTypeSkill, manifest, []CatalogEntry{entry}, nil)
	if _, ok := deltas[entry.Name]; ok {
		t.Fatalf("deltas = %#v, want no entry for unchanged %q", deltas, entry.Name)
	}
}

func TestPickRefreshDeltasShowsTargetsChangeForKeptGitSelection(t *testing.T) {
	t.Parallel()

	entry := CatalogEntry{Type: LibraryTypeSkill, Name: "repo", Path: "skills/repo", Source: "git", Repository: "https://github.com/owner/repo.git", Ref: otherRemoteSHA}
	manifest := APMManifest{Dependencies: APMDependencies{APM: []APMDependency{{Git: &GitDependency{Repository: entry.Repository, Path: entry.Path, Ref: entry.Ref, Targets: []string{"claude-code"}}}}}}
	deltas := pickRefreshDeltas(t.TempDir(), t.TempDir(), LibraryTypeSkill, manifest, []CatalogEntry{entry}, nil)
	got, ok := deltas[entry.Name]
	if !ok {
		t.Fatalf("deltas = %#v, want entry for %q", deltas, entry.Name)
	}
	requireEqual(t, "targets claude-code -> ", got)
}

func TestPickRefreshDeltasShowsAliasChangeForKeptGitSelection(t *testing.T) {
	t.Parallel()

	entry := CatalogEntry{Type: LibraryTypeSkill, Name: "repo", Path: "skills/repo", Source: "git", Repository: "https://github.com/owner/repo.git", Ref: otherRemoteSHA}
	manifest := APMManifest{Dependencies: APMDependencies{APM: []APMDependency{{Git: &GitDependency{Repository: entry.Repository, Path: entry.Path, Ref: entry.Ref, Alias: "renamed"}}}}}
	deltas := pickRefreshDeltas(t.TempDir(), t.TempDir(), LibraryTypeSkill, manifest, []CatalogEntry{entry}, nil)
	got, ok := deltas[entry.Name]
	if !ok {
		t.Fatalf("deltas = %#v, want entry for %q", deltas, entry.Name)
	}
	requireEqual(t, "alias renamed -> ", got)
}

func TestPickRefreshDeltasShowsExtraChangeForKeptGitSelection(t *testing.T) {
	t.Parallel()

	entry := CatalogEntry{Type: LibraryTypeSkill, Name: "repo", Path: "skills/repo", Source: "git", Repository: "https://github.com/owner/repo.git", Ref: otherRemoteSHA}
	manifest := APMManifest{Dependencies: APMDependencies{APM: []APMDependency{{Git: &GitDependency{Repository: entry.Repository, Path: entry.Path, Ref: entry.Ref, Extra: map[string]any{"custom": "value"}}}}}}
	deltas := pickRefreshDeltas(t.TempDir(), t.TempDir(), LibraryTypeSkill, manifest, []CatalogEntry{entry}, nil)
	got, ok := deltas[entry.Name]
	if !ok {
		t.Fatalf("deltas = %#v, want entry for %q", deltas, entry.Name)
	}
	requireEqual(t, "extra custom=value -> ", got)
}

func TestAPMDependencyDeltaShowsTargetsChangeForLocalOptions(t *testing.T) {
	t.Parallel()

	have := APMDependency{Local: "/library/skills/repo", LocalOptions: &LocalDependencyOptions{Targets: []string{"claude-code"}}}
	want := APMDependency{Local: "/library/skills/repo", LocalOptions: &LocalDependencyOptions{}}
	requireEqual(t, "targets claude-code -> ", apmDependencyDelta(have, want))
}

func TestAPMDependencyDeltaReturnsEmptyWhenOnlyUnrenderedFieldsDiffer(t *testing.T) {
	t.Parallel()

	have := APMDependency{Git: &GitDependency{Repository: "https://github.com/owner/repo.git", Path: "skills/repo", Ref: otherRemoteSHA}}
	want := APMDependency{Git: &GitDependency{Repository: "https://github.com/owner/repo.git", Path: "skills/repo", Ref: otherRemoteSHA}}
	requireEqual(t, "", apmDependencyDelta(have, want))
}

func TestPickRefreshDeltasShowsURLChangeForKeptMCPSelection(t *testing.T) {
	t.Parallel()

	entry := CatalogEntry{Type: LibraryTypeMCP, Name: "github", Transport: "http", URL: "https://new.example.com/mcp"}
	manifest := APMManifest{Dependencies: APMDependencies{MCP: []MCPDependency{{Name: entry.Name, Transport: entry.Transport, URL: "https://old.example.com/mcp"}}}}
	deltas := pickRefreshDeltas(t.TempDir(), t.TempDir(), LibraryTypeMCP, manifest, []CatalogEntry{entry}, nil)
	got, ok := deltas[entry.Name]
	if !ok {
		t.Fatalf("deltas = %#v, want entry for %q", deltas, entry.Name)
	}
	requireEqual(t, "url https://old.example.com/mcp -> https://new.example.com/mcp", got)
}

func TestPickRefreshDeltasShowsTransportChangeForKeptMCPSelection(t *testing.T) {
	t.Parallel()

	entry := CatalogEntry{Type: LibraryTypeMCP, Name: "github", Transport: "http", Command: "github-mcp", Args: []string{"--stdio"}}
	manifest := APMManifest{Dependencies: APMDependencies{MCP: []MCPDependency{{Name: entry.Name, Transport: "stdio", Command: entry.Command, Args: entry.Args}}}}
	deltas := pickRefreshDeltas(t.TempDir(), t.TempDir(), LibraryTypeMCP, manifest, []CatalogEntry{entry}, nil)
	got, ok := deltas[entry.Name]
	if !ok {
		t.Fatalf("deltas = %#v, want entry for %q", deltas, entry.Name)
	}
	requireEqual(t, "transport stdio -> http", got)
}

func TestPickPickerPressingPFocusesPluginTab(t *testing.T) {
	t.Parallel()

	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"docker"}},
		{typ: LibraryTypePlugin, available: []string{"shortcuts-playground/claude"}},
		{typ: LibraryTypeMCP, available: []string{"github"}},
		{typ: LibraryTypeInstruction, available: []string{"architecture"}},
	}, LibraryTypeSkill, false, "")
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
	model = updated.(pickPickerModel)
	if view := model.View(); !strings.Contains(view, "▶ Plugins (1 available, 0 installed, 0 staged)") {
		t.Fatalf("view = %q, want Plugins row focused after p", view)
	}
}

func TestPickPickerOverwriteStartsWithVisibleSelectionAndWarns(t *testing.T) {
	t.Parallel()

	states := []pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"skill-a", "skill-b"}, selected: []string{"skill-a"}},
		{typ: LibraryTypePlugin, available: []string{"plugin-a"}, selected: []string{"plugin-a"}},
		{typ: LibraryTypeMCP, available: []string{"server-a"}},
		{typ: LibraryTypeInstruction, available: []string{"instruction-a"}},
		{typ: LibraryTypePrompt, available: []string{"prompt-a"}},
	}
	model := newPickPickerModel(states, LibraryTypeSkill, true, "")

	for _, state := range model.types {
		for _, want := range states {
			if state.typ == want.typ && !slices.Equal(state.selected, want.selected) {
				t.Errorf("%s selected = %#v, want current selections %#v", state.typ, state.selected, want.selected)
			}
		}
	}
	if view := model.View(); !strings.Contains(view, "WARNING: overwrite") ||
		!strings.Contains(view, "Package/MCP declarations") ||
		!strings.Contains(view, "project Skill/Plugin/MCP/agent/command/rule/hook content") {
		t.Fatalf("overwrite view = %q, want destructive warning", view)
	}
}

func TestPickPickerOverwriteRetainsSelectionsAcrossTypesAndAppliesAll(t *testing.T) {
	t.Parallel()

	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"skill-a", "skill-b"}, selected: []string{"skill-a", "skill-b"}},
		{typ: LibraryTypePlugin, available: []string{"plugin-a"}, selected: []string{"plugin-a"}},
		{typ: LibraryTypeMCP, available: []string{"server-a"}},
		{typ: LibraryTypeInstruction, available: []string{"instruction-a"}},
		{typ: LibraryTypePrompt, available: []string{"prompt-a"}},
	}, LibraryTypeSkill, true, "")
	update := func(key tea.KeyMsg) {
		t.Helper()
		updated, _ := model.Update(key)
		model = updated.(pickPickerModel)
	}

	update(tea.KeyMsg{Type: tea.KeyEnter})
	update(tea.KeyMsg{Type: tea.KeySpace})
	update(tea.KeyMsg{Type: tea.KeyTab})
	if model.active || model.confirmed {
		t.Fatalf("after Tab active = %v confirmed = %v, want menu without applying", model.active, model.confirmed)
	}
	if got := model.types[pickTypeIndex(model.types, LibraryTypeSkill)].selected; !slices.Equal(got, []string{"skill-b"}) {
		t.Fatalf("saved Skills = %#v, want [skill-b]", got)
	}

	update(tea.KeyMsg{Type: tea.KeyDown})
	update(tea.KeyMsg{Type: tea.KeyEnter})
	update(tea.KeyMsg{Type: tea.KeySpace})
	update(tea.KeyMsg{Type: tea.KeyTab})
	if got := model.types[pickTypeIndex(model.types, LibraryTypePlugin)].selected; len(got) != 0 {
		t.Fatalf("saved Plugins = %#v, want empty after toggle", got)
	}

	update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := model.items.selectedSkills(); !slices.Equal(got, []string{"skill-b"}) {
		t.Fatalf("reopened Skills selection = %#v, want [skill-b]", got)
	}
	update(tea.KeyMsg{Type: tea.KeyEnter})
	if model.active || model.confirmed {
		t.Fatalf("after Enter active = %v confirmed = %v, want menu without applying", model.active, model.confirmed)
	}
	update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	if !model.review || model.confirmed {
		t.Fatalf("after a review = %v confirmed = %v, want review screen", model.review, model.confirmed)
	}
	update(tea.KeyMsg{Type: tea.KeyEnter})
	if model.confirmed || model.cancelled {
		t.Fatalf("Enter without typed confirmation confirmed = %v cancelled = %v, want review", model.confirmed, model.cancelled)
	}
	for _, r := range "overwrite" {
		update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	update(tea.KeyMsg{Type: tea.KeyEnter})
	if !model.confirmed || model.cancelled {
		t.Fatalf("confirmed = %v cancelled = %v, want apply only", model.confirmed, model.cancelled)
	}
	if got := model.types[pickTypeIndex(model.types, LibraryTypeSkill)].selected; !slices.Equal(got, []string{"skill-b"}) {
		t.Fatalf("applied Skills = %#v, want [skill-b]", got)
	}
	if got := model.types[pickTypeIndex(model.types, LibraryTypePlugin)].selected; len(got) != 0 {
		t.Fatalf("applied Plugins = %#v, want empty", got)
	}
}

func TestPickPickerOverwriteCancelDoesNotConfirmEditedSelection(t *testing.T) {
	t.Parallel()

	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"skill-a"}, selected: []string{"skill-a"}},
		{typ: LibraryTypePlugin, available: []string{"plugin-a"}, selected: []string{"plugin-a"}},
	}, LibraryTypeSkill, true, "")
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(pickPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeySpace})
	model = updated.(pickPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	model = updated.(pickPickerModel)
	if !model.confirmDiscard || model.cancelled || model.confirmed {
		t.Fatalf("confirmDiscard = %v cancelled = %v confirmed = %v, want discard prompt for staged edits", model.confirmDiscard, model.cancelled, model.confirmed)
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	model = updated.(pickPickerModel)
	if !model.cancelled || model.confirmed {
		t.Fatalf("cancelled = %v confirmed = %v, want cancel without applying edits", model.cancelled, model.confirmed)
	}
}

func TestPickPickerOverwriteSearchEscapeAndApplyShortcuts(t *testing.T) {
	t.Parallel()

	states := []pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"skill-a"}},
		{typ: LibraryTypePlugin, available: []string{"plugin-a"}},
	}
	model := newPickPickerModel(states, LibraryTypeSkill, true, "")
	update := func(key tea.KeyMsg) {
		t.Helper()
		updated, _ := model.Update(key)
		model = updated.(pickPickerModel)
	}

	update(tea.KeyMsg{Type: tea.KeyEnter})
	update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	if !model.items.searchMode || model.items.filter != "a" || model.confirmed {
		t.Fatalf("search mode = %v filter = %q confirmed = %v, want search for a without applying", model.items.searchMode, model.items.filter, model.confirmed)
	}
	update(tea.KeyMsg{Type: tea.KeyEsc})
	if !model.active || model.items.searchMode || model.cancelled || model.confirmed {
		t.Fatalf("after first Escape active=%v search=%v cancelled=%v confirmed=%v, want browse without cancel", model.active, model.items.searchMode, model.cancelled, model.confirmed)
	}
	update(tea.KeyMsg{Type: tea.KeyEsc})
	if model.active || !model.cancelled || model.confirmed {
		t.Fatalf("after second Escape active=%v cancelled=%v confirmed=%v, want menu then cancel on clean exit", model.active, model.cancelled, model.confirmed)
	}

	confirm := func() {
		t.Helper()
		for _, r := range "overwrite" {
			update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
		update(tea.KeyMsg{Type: tea.KeyEnter})
	}

	model = newPickPickerModel(states, LibraryTypeSkill, true, "")
	update = func(key tea.KeyMsg) {
		t.Helper()
		updated, _ := model.Update(key)
		model = updated.(pickPickerModel)
	}
	update(tea.KeyMsg{Type: tea.KeyEnter})
	update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	if !model.review || model.confirmed || model.cancelled {
		t.Fatalf("checklist a review=%v confirmed=%v cancelled=%v, want review screen", model.review, model.confirmed, model.cancelled)
	}
	update(tea.KeyMsg{Type: tea.KeyEnter})
	if model.confirmed || model.cancelled {
		t.Fatalf("checklist a+Enter confirmed=%v cancelled=%v, want review until typed confirmation", model.confirmed, model.cancelled)
	}
	confirm()
	if !model.confirmed || model.cancelled {
		t.Fatalf("checklist typed confirmation confirmed=%v cancelled=%v, want apply", model.confirmed, model.cancelled)
	}

	model = newPickPickerModel(states, LibraryTypeSkill, true, "")
	update = func(key tea.KeyMsg) {
		t.Helper()
		updated, _ := model.Update(key)
		model = updated.(pickPickerModel)
	}
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	model = updated.(pickPickerModel)
	if !model.review || model.confirmed || model.cancelled {
		t.Fatalf("type-menu a review=%v confirmed=%v cancelled=%v, want review screen", model.review, model.confirmed, model.cancelled)
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(pickPickerModel)
	if model.confirmed || model.cancelled {
		t.Fatalf("type-menu a+Enter confirmed=%v cancelled=%v, want review until typed confirmation", model.confirmed, model.cancelled)
	}
	confirm()
	if !model.confirmed || model.cancelled {
		t.Fatalf("type-menu typed confirmation confirmed=%v cancelled=%v, want apply", model.confirmed, model.cancelled)
	}
}

func TestSkillPickerScaffoldShowsTwoPanesAndSwitchesFocus(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel([]string{"docker"}, []string{})
	view := model.View()
	if !strings.Contains(view, "Categories") ||
		!strings.Contains(view, "All") ||
		!strings.Contains(view, "Skills") ||
		!strings.Contains(view, "> [ ] docker") {
		t.Fatalf("view = %q, want category scaffold and focused skill row", view)
	}

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	if model.focusedPane != skillPickerCategoriesPane {
		t.Fatalf("focusedPane = %v, want categories pane", model.focusedPane)
	}
	model.toggleCurrent()
	if model.selected["docker"] {
		t.Fatal("docker selected while category pane focused")
	}

	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)
	if model.focusedPane != skillPickerSkillsPane {
		t.Fatalf("focusedPane = %v, want skills pane", model.focusedPane)
	}
	model.toggleCurrent()
	if !model.selected["docker"] {
		t.Fatal("docker not selected after returning to skills pane")
	}
}

func TestSkillPickerShowsTopLevelCategoriesAlphabetically(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel(
		[]string{"cloud/azure/azure-blob-storage", "cloud/docker", "golang/golang-cli"},
		[]string{},
	)

	view := model.View()
	allIndex := strings.Index(view, "  All")
	cloudIndex := strings.Index(view, "  cloud")
	golangIndex := strings.Index(view, "  golang")
	if allIndex == -1 || cloudIndex == -1 || golangIndex == -1 || allIndex >= cloudIndex || cloudIndex >= golangIndex {
		t.Fatalf("view = %q, want All then alphabetic categories", view)
	}
	if got := strings.Join(model.visibleSkills(), ","); got != "cloud/azure/azure-blob-storage,cloud/docker,golang/golang-cli" {
		t.Fatalf("visible skills = %q, want unfiltered flat list", got)
	}
	if strings.Contains(view, "Unclassified") {
		t.Fatalf("view = %q, want root All without Unclassified", view)
	}
}

func TestSkillPickerCodingUsesUnclassifiedForDirectSkills(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel(
		[]string{
			"coding/microsoft-foundry",
			"coding/dotnet/run-tests",
			"coding/front-end/accessibility",
			"coding/microsoft-foundry/models/deploy-model",
		},
		[]string{},
	)

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)

	if got := strings.Join(model.categoryPath, "/"); got != "coding" {
		t.Fatalf("categoryPath = %q, want coding", got)
	}
	if got := strings.Join(model.categories, ","); got != "Unclassified,dotnet,front-end,microsoft-foundry" {
		t.Fatalf("categories = %q, want Unclassified and coding child categories", got)
	}
	if got := model.selectedCategory(); got != "Unclassified" {
		t.Fatalf("selectedCategory() = %q, want Unclassified", got)
	}
	if got := strings.Join(model.visibleSkills(), ","); got != "coding/microsoft-foundry" {
		t.Fatalf("visible skills = %q, want direct coding skill only", got)
	}

	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)
	if got := strings.Join(model.categoryPath, "/"); got != "coding" {
		t.Fatalf("categoryPath after right on Unclassified = %q, want coding", got)
	}
	if model.focusedPane != skillPickerSkillsPane {
		t.Fatalf("focusedPane = %v, want skills pane", model.focusedPane)
	}

	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	for range 3 {
		updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
		model = updated.(skillPickerModel)
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)

	if got := strings.Join(model.categoryPath, "/"); got != "coding/microsoft-foundry" {
		t.Fatalf("categoryPath = %q, want coding/microsoft-foundry", got)
	}
	if got := strings.Join(model.categories, ","); got != "models" {
		t.Fatalf("categories = %q, want models", got)
	}
	if got := strings.Join(model.visibleSkills(), ","); got != "coding/microsoft-foundry/models/deploy-model" {
		t.Fatalf("visible skills = %q, want deploy-model", got)
	}
}

func TestSkillPickerRealSyntheticNamedCategoriesRemainDrillable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		skills     []string
		wantPath   string
		wantSkills string
	}{
		{
			name:       "root category named All",
			skills:     []string{"docker", "All/models/deploy"},
			wantPath:   "All",
			wantSkills: "All/models/deploy",
		},
		{
			name:       "nested category named Unclassified",
			skills:     []string{"coding/direct", "coding/Unclassified/models/deploy"},
			wantPath:   "coding/Unclassified",
			wantSkills: "coding/Unclassified/models/deploy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			model := newSkillPickerModel(tt.skills, []string{})
			updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyLeft})
			model = updated.(skillPickerModel)
			updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
			model = updated.(skillPickerModel)
			if tt.wantPath == "coding/Unclassified" {
				updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
				model = updated.(skillPickerModel)
				updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
				model = updated.(skillPickerModel)
			}
			updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
			model = updated.(skillPickerModel)

			if got := strings.Join(model.categoryPath, "/"); got != tt.wantPath {
				t.Fatalf("categoryPath = %q, want %q", got, tt.wantPath)
			}
			if got := strings.Join(model.visibleSkills(), ","); got != tt.wantSkills {
				t.Fatalf("visible skills = %q, want %q", got, tt.wantSkills)
			}
		})
	}
}

func TestSkillPickerRealSyntheticNamedLeafUsesNormalFocusBehavior(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel([]string{"All/tool"}, []string{})
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)

	if got := strings.Join(model.categoryPath, "/"); got != "" {
		t.Fatalf("categoryPath = %q, want root path for leaf category", got)
	}
	if model.focusedPane != skillPickerSkillsPane {
		t.Fatalf("focusedPane = %v, want skills pane", model.focusedPane)
	}
	if got := strings.Join(model.visibleSkills(), ","); got != "All/tool" {
		t.Fatalf("visible skills = %q, want All/tool", got)
	}
}

func TestSkillPickerNestedPathWithoutDirectSkillsOmitsUnclassified(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel(
		[]string{
			"product-management/skills/product-strategy",
			"product-management/skills/product-vision",
		},
		[]string{},
	)

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)

	if got := strings.Join(model.categories, ","); got != "skills" {
		t.Fatalf("categories = %q, want only skills", got)
	}
	if got := strings.Join(model.visibleSkills(), ","); got != "product-management/skills/product-strategy,product-management/skills/product-vision" {
		t.Fatalf("visible skills = %q, want product-management skills", got)
	}
}

func TestSkillPickerCategoryNavigationFiltersSkillsAndResetsCursor(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel(
		[]string{"cloud/azure/azure-blob-storage", "cloud/docker", "golang/golang-cli"},
		[]string{},
	)
	model.skillCursor = 2

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(skillPickerModel)

	if model.categoryCursor != 1 {
		t.Fatalf("categoryCursor = %d, want cloud category", model.categoryCursor)
	}
	if model.skillCursor != 0 {
		t.Fatalf("skillCursor = %d, want reset to 0", model.skillCursor)
	}
	if got := strings.Join(model.visibleSkills(), ","); got != "cloud/docker" {
		t.Fatalf("visible skills = %q, want immediate-level skills under cloud", got)
	}
}

func TestSkillPickerAllCategoryShowsAllSkillsBeforeFiltering(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel(
		[]string{"cloud/azure/azure-blob-storage", "cloud/docker", "golang/golang-cli"},
		[]string{},
	)

	if model.selectedCategory() != "All" {
		t.Fatalf("selectedCategory() = %q, want All", model.selectedCategory())
	}
	if got := strings.Join(model.visibleSkills(), ","); got != "cloud/azure/azure-blob-storage,cloud/docker,golang/golang-cli" {
		t.Fatalf("visible skills = %q, want all skills", got)
	}

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(skillPickerModel)
	if got := strings.Join(model.visibleSkills(), ","); got != "cloud/docker" {
		t.Fatalf("visible skills = %q, want only cloud's immediate skills", got)
	}
}

func TestSkillPickerDrillsDownAndNavigatesBack(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel(
		[]string{"cloud/azure/azure-blob-storage", "cloud/server/azure-functions", "cloud/docker", "golang/golang-cli"},
		[]string{},
	)

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)

	if got := strings.Join(model.categoryPath, "/"); got != "cloud" {
		t.Fatalf("categoryPath = %q, want cloud", got)
	}
	if got := strings.Join(model.categories, ","); got != "Unclassified,azure,server" {
		t.Fatalf("categories = %q, want Unclassified plus cloud children", got)
	}
	if got := model.categoryBreadcrumb(); got != "cloud" {
		t.Fatalf("breadcrumb = %q, want cloud", got)
	}
	if got := strings.Join(model.visibleSkills(), ","); got != "cloud/docker" {
		t.Fatalf("visible skills = %q, want unclassified cloud skill", got)
	}
	view := model.View()
	if !strings.Contains(view, "cloud\n") {
		t.Fatalf("view = %q, want cloud breadcrumb", view)
	}

	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	if got := strings.Join(model.categoryPath, "/"); got != "" {
		t.Fatalf("categoryPath = %q, want top level", got)
	}
	if got := strings.Join(model.categories, ","); got != "All,cloud,golang" {
		t.Fatalf("categories = %q, want top-level categories", got)
	}
	if model.categoryCursor != 0 || model.skillCursor != 0 {
		t.Fatalf("categoryCursor = %d skillCursor = %d, want reset", model.categoryCursor, model.skillCursor)
	}
}

func TestSkillPickerGlobalSearchIgnoresDrilledCategoryScope(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel(
		[]string{"cloud/azure/azure-blob-storage", "cloud/server/azure-functions", "golang/golang-azure-helper"},
		[]string{},
	)

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("azure")})
	model = updated.(skillPickerModel)

	if got := strings.Join(model.visibleSkills(), ","); got != "cloud/azure/azure-blob-storage,cloud/server/azure-functions,golang/golang-azure-helper" {
		t.Fatalf("visible skills = %q, want global matches outside drilled category", got)
	}
	view := model.View()
	if strings.Contains(view, "Categories                 Skills") {
		t.Fatalf("view = %q, want flat search mode without category panes", view)
	}
	if !strings.Contains(view, "/azure\n") {
		t.Fatalf("view = %q, want search prompt", view)
	}
}

func TestSkillPickerEscapeLeavesGlobalSearchWithoutCancelling(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel(
		[]string{"cloud/azure/azure-blob-storage", "cloud/server/azure-functions", "golang/golang-azure-helper"},
		[]string{},
	)

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("azure")})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyEsc})
	model = updated.(skillPickerModel)

	if model.cancelled || model.confirmed {
		t.Fatalf("cancelled = %v confirmed = %v, want neither after leaving search", model.cancelled, model.confirmed)
	}
	if got := strings.Join(model.categoryPath, "/"); got != "cloud" {
		t.Fatalf("categoryPath = %q, want previous browse path", got)
	}
	if got := strings.Join(model.categories, ","); got != "azure,server" {
		t.Fatalf("categories = %q, want previous subcategory list", got)
	}
	if got := strings.Join(model.visibleSkills(), ","); got != "cloud/azure/azure-blob-storage" {
		t.Fatalf("visible skills = %q, want browsed category after leaving search", got)
	}
}

func TestSkillPickerRightArrowOnLeafFocusesSkillsPane(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel(
		[]string{"cloud/docker"},
		[]string{},
	)
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)

	if model.focusedPane != skillPickerSkillsPane {
		t.Fatalf("focusedPane = %v, want skills pane", model.focusedPane)
	}
	if got := strings.Join(model.categoryPath, "/"); got != "" {
		t.Fatalf("categoryPath = %q, want no drilldown on leaf", got)
	}
}

func TestSkillPickerSelectsParentSkillWithSubfolders(t *testing.T) {
	t.Parallel()

	// "foo" owns the immediate skill foo/qux and also has the subfolder "bar".
	// Before the fix, drilling into foo to reach bar made foo/qux unreachable.
	model := newSkillPickerModel(
		[]string{"foo/qux", "foo/bar/baz"},
		[]string{},
	)

	// Focus categories and highlight "foo".
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(skillPickerModel)

	// Drill into foo; cursor lands on Unclassified, which lists foo/qux.
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)
	if got := model.selectedCategory(); got != "Unclassified" {
		t.Fatalf("selectedCategory after drilling foo = %q, want Unclassified", got)
	}
	visible := model.visibleSkills()
	if got := strings.Join(visible, ","); got != "foo/qux" {
		t.Fatalf("visible after drilling foo = %q, want direct skill under foo", got)
	}

	// Right on Unclassified focuses the skills pane without drilling further.
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)
	if model.focusedPane != skillPickerSkillsPane {
		t.Fatalf("focusedPane = %v, want skills pane", model.focusedPane)
	}

	// Move to foo/qux and toggle it.
	target := 0
	for i, skill := range visible {
		if skill == "foo/qux" {
			target = i
			break
		}
	}
	for range target {
		updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
		model = updated.(skillPickerModel)
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeySpace})
	model = updated.(skillPickerModel)

	if !model.selected["foo/qux"] {
		t.Fatal("foo/qux not selected; parent skill remained unreachable")
	}
}

func TestBuildCategoryTreeGroupsBySegments(t *testing.T) {
	t.Parallel()

	tree := buildCategoryTree([]string{
		"cloud/azure/azure-cli",
		"cloud/azure/azure-blob-storage",
		"cloud/k8s-helm",
		"docker",
		"golang/golang-cli",
	})

	if got := strings.Join(tree.subcategoryNames(nil), ","); got != "cloud,golang" {
		t.Fatalf("top-level categories = %q, want cloud,golang", got)
	}
	if got := strings.Join(tree.subcategoryNames([]string{"cloud"}), ","); got != "azure" {
		t.Fatalf("cloud subcategories = %q, want azure", got)
	}
	if got := strings.Join(tree.immediateSkills([]string{"cloud"}), ","); got != "cloud/k8s-helm" {
		t.Fatalf("cloud immediate skills = %q, want cloud/k8s-helm", got)
	}
	if got := strings.Join(tree.immediateSkills([]string{"cloud", "azure"}), ","); got != "cloud/azure/azure-blob-storage,cloud/azure/azure-cli" {
		t.Fatalf("cloud/azure immediate skills = %q, want both azure skills sorted", got)
	}
	if got := strings.Join(tree.immediateSkills(nil), ","); got != "docker" {
		t.Fatalf("root immediate skills = %q, want docker", got)
	}
}

func TestSkillPickerDrillsThreeLevels(t *testing.T) {
	t.Parallel()

	// azure has both an immediate skill (azure-cli) and a deeper subcategory
	// (compute), so it is genuinely drillable.
	model := newSkillPickerModel(
		[]string{"cloud/azure/compute/azure-vm", "cloud/azure/azure-cli", "cloud/k8s-helm", "docker"},
		[]string{},
	)

	// Focus categories, highlight "cloud" at the top level. The skills pane
	// shows cloud's own immediate skills before drilling.
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(skillPickerModel)
	if got := strings.Join(model.visibleSkills(), ","); got != "cloud/k8s-helm" {
		t.Fatalf("visible at cloud (highlighted) = %q, want cloud/k8s-helm", got)
	}

	// Drill into cloud; cursor lands on Unclassified, preserving its direct skill.
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)
	if got := strings.Join(model.categories, ","); got != "Unclassified,azure" {
		t.Fatalf("categories at cloud = %q, want Unclassified,azure", got)
	}
	if got := model.selectedCategory(); got != "Unclassified" {
		t.Fatalf("selectedCategory after drilling cloud = %q, want Unclassified", got)
	}
	if got := strings.Join(model.visibleSkills(), ","); got != "cloud/k8s-helm" {
		t.Fatalf("visible after drilling cloud = %q, want direct cloud skill", got)
	}

	// Move to subcategory "azure" and drill into it (it has subcategory compute).
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(skillPickerModel)
	if got := model.categoryBreadcrumb(); got != "cloud > azure" {
		t.Fatalf("breadcrumb = %q, want 'cloud > azure'", got)
	}
	if got := strings.Join(model.categories, ","); got != "Unclassified,compute" {
		t.Fatalf("categories at cloud/azure = %q, want Unclassified,compute", got)
	}
	if got := strings.Join(model.visibleSkills(), ","); got != "cloud/azure/azure-cli" {
		t.Fatalf("visible after drilling azure = %q, want direct cloud/azure skill", got)
	}
}

func TestSkillPickerTogglesOffPrecheckedSkill(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel([]string{"docker", "golang-cli"}, []string{"docker"})
	model.toggleCurrent()
	if model.selected["docker"] {
		t.Fatal("docker remains selected after toggle")
	}
	if got := strings.Join(model.selectedSkills(), ","); got != "" {
		t.Fatalf("selected skills = %q, want none", got)
	}
}

func TestSkillPickerDropsStaleManifestSkillsFromSelection(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel([]string{"docker"}, []string{"docker", "missing"})
	if got := strings.Join(model.selectedSkills(), ","); got != "docker" {
		t.Fatalf("selected skills = %q, want docker only", got)
	}
}

func TestSkillPickerCancelDoesNotApplySelection(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel([]string{"docker"}, []string{"docker"})
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyEsc})
	model = updated.(skillPickerModel)
	if !model.cancelled || model.confirmed {
		t.Fatalf("cancelled = %v confirmed = %v, want cancelled only", model.cancelled, model.confirmed)
	}
}

func TestSkillPickerQCancelDoesNotConfirm(t *testing.T) {
	t.Parallel()

	model := newSkillPickerModel([]string{"docker"}, []string{"docker"})
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	model = updated.(skillPickerModel)
	if !model.cancelled || model.confirmed {
		t.Fatalf("cancelled = %v confirmed = %v, want q cancel only", model.cancelled, model.confirmed)
	}
}

func TestSkillPickerHandlesLargeLibrary(t *testing.T) {
	t.Parallel()

	skills := make([]string, 0, 220)
	for i := range 220 {
		skills = append(skills, "skill-"+strconv.Itoa(i))
	}
	model := newSkillPickerModel(skills, []string{})
	for range 219 {
		updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyDown})
		model = updated.(skillPickerModel)
	}
	if model.skillCursor != 219 {
		t.Fatalf("skillCursor = %d, want 219", model.skillCursor)
	}
	model.toggleCurrent()
	if got := strings.Join(model.selectedSkills(), ","); got != "skill-219" {
		t.Fatalf("selected = %q, want skill-219", got)
	}
}

func TestCurrentProjectSkillSelectionRecognizesRelocatedSkill(t *testing.T) {
	t.Parallel()

	entry := CatalogEntry{
		Type: LibraryTypeSkill,
		Name: "productivity/todo-cli",
		Path: "productivity/todo-cli/SKILL.md",
	}
	library := createCatalogLibrary(t, catalogLibrarySeed{skills: []CatalogEntry{entry}})
	oldPath := filepath.Join(library, "skills", "todo-cli")
	manifest := APMManifest{Dependencies: APMDependencies{APM: localDependencies(oldPath)}}

	selected, err := currentProjectTypeSelection(Project{}, library, LibraryTypeSkill, manifest, []CatalogEntry{entry})
	requireNoError(t, err)
	requireEqual(t, []string{entry.Name}, selected)

	project := createAPMProject(t, manifest)
	legacySelected, err := currentProjectSkills(project, library)
	requireNoError(t, err)
	requireEqual(t, []string{entry.Name}, legacySelected)
}

func TestApplySkillSelectionWritesDiffAndReconciles(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{
			{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"},
			{Type: LibraryTypeSkill, Name: "golang-cli", Path: "golang-cli/SKILL.md"},
			{Type: LibraryTypeSkill, Name: "golang-testing", Path: "golang-testing/SKILL.md"},
		},
	})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(
				filepath.Join(library, "skills", "docker"),
				filepath.Join(library, "skills", "golang-cli"),
			),
		},
	})
	calls := []string{}
	if err := ApplySkillSelection(SkillSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Skills:      []string{"golang-testing", "golang-cli"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("ApplySkillSelection() error = %v", err)
	}

	manifest, err := ReadAPMManifest(project.ManifestPath)
	if err != nil {
		t.Fatalf("ReadAPMManifest() error = %v", err)
	}
	requireEqual(t, localDependencies(
		filepath.Join(library, "skills", "golang-cli"),
		filepath.Join(library, "skills", "golang-testing"),
	), manifest.Dependencies.APM)
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --root " + project.Root,
		"apm prune",
		"apm compile --root " + project.Root,
	})
}

func TestApplySkillSelectionWritesAPMManifestAndRunsAPMPruneOnRemoval(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{
			{
				Type: LibraryTypeSkill,
				Name: "docker",
				Path: "docker/SKILL.md",
			},
			{
				Type: LibraryTypeSkill,
				Name: "golang-cli",
				Path: "golang-cli/SKILL.md",
			},
			{
				Type: LibraryTypeSkill,
				Name: "golang-testing",
				Path: "golang-testing/SKILL.md",
			},
		},
	})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(
				filepath.Join(library, "skills", "docker"),
				filepath.Join(library, "skills", "golang-cli"),
			),
		},
	})
	calls := []string{}

	err := ApplySkillSelection(SkillSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Skills:      []string{"golang-cli", "golang-testing"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	})
	requireNoError(t, err)

	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, readErr)
	requireEqual(t, localDependencies(
		filepath.Join(library, "skills", "golang-cli"),
		filepath.Join(library, "skills", "golang-testing"),
	), manifest.Dependencies.APM)
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --root " + project.Root,
		"apm prune",
		"apm compile --root " + project.Root,
	})
}

func TestApplySkillSelectionRemovesStaleManifestSkillOnConfirm(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{
			{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"},
		},
	})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(
				filepath.Join(library, "skills", "docker"),
				filepath.Join(library, "skills", "missing"),
			),
		},
	})
	calls := []string{}
	if err := ApplySkillSelection(SkillSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Skills:      []string{"docker"},
		Runner:      recordingRunner(&calls, nil),
		Stdout:      &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("ApplySkillSelection() error = %v", err)
	}

	manifest, err := ReadAPMManifest(project.ManifestPath)
	if err != nil {
		t.Fatalf("ReadAPMManifest() error = %v", err)
	}
	requireEqual(t, localDependencies(filepath.Join(library, "skills", "docker")), manifest.Dependencies.APM)
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --root " + project.Root,
		"apm prune",
		"apm compile --root " + project.Root,
	})
}

func TestRunPickSkillsTUILoadsSelectedSkillsFromAPMManifest(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{
			{
				Type: LibraryTypeSkill,
				Name: "docker",
				Path: "docker/SKILL.md",
			},
			{
				Type: LibraryTypeSkill,
				Name: "golang-cli",
				Path: "golang-cli/SKILL.md",
			},
		},
	})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(filepath.Join(library, "skills", "docker")),
		},
	})

	stdin, err := os.Open(os.DevNull)
	requireNoError(t, err)
	t.Cleanup(func() {
		requireNoError(t, stdin.Close())
	})

	captured := []string{}
	calls := []string{}
	err = RunPickSkillsTUI(PickSkillsTUIOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdin:       stdin,
		Stdout:      ioDiscard(),
		IsTTY: func(*os.File) bool {
			return true
		},
		SelectSkills: func(_ []string, selected []string, _ *os.File, _ io.Writer) ([]string, bool, error) {
			captured = append([]string{}, selected...)
			return nil, false, nil
		},
	})
	requireNoError(t, err)
	assertCommands(t, calls, []string{"apm --version"})
	requireEqual(t, []string{"docker"}, captured)
}

func TestRunPickSkillsTUIStopsBeforeStateWorkWhenAPMUnavailable(t *testing.T) {
	t.Parallel()

	projectRoot := t.TempDir()
	stdin, err := os.Open(os.DevNull)
	requireNoError(t, err)
	t.Cleanup(func() {
		requireNoError(t, stdin.Close())
	})

	calls := []string{}
	selectCalled := false
	err = RunPickSkillsTUI(PickSkillsTUIOptions{
		Project: Project{
			Root:         projectRoot,
			ManifestPath: filepath.Join(projectRoot, "apm.yml"),
		},
		LibraryPath: t.TempDir(),
		Runner: func(name string, args ...string) ([]byte, error) {
			calls = append(calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
			return nil, NewExitError(ExitEnvironment, "error: apm missing")
		},
		Stdin:  stdin,
		Stdout: ioDiscard(),
		Stderr: ioDiscard(),
		IsTTY: func(*os.File) bool {
			return true
		},
		SelectSkills: func(_ []string, _ []string, _ *os.File, _ io.Writer) ([]string, bool, error) {
			selectCalled = true
			return nil, false, nil
		},
	})
	if err == nil {
		t.Fatal("RunPickSkillsTUI() error = nil, want apm availability failure")
	}
	if ExitCode(err) != ExitEnvironment {
		t.Fatalf("ExitCode(err) = %d, want %d", ExitCode(err), ExitEnvironment)
	}
	requireEqual(t, []string{"apm --version"}, calls)
	if selectCalled {
		t.Fatal("SelectSkills called, want EnsureAPM failure before TUI state work")
	}
}

func TestRunPickSkillsTUINonTTYExitsTwoWithoutManifestChanges(t *testing.T) {
	t.Parallel()

	library := createLibrary(t, "docker", "golang-cli")
	project := createProject(t, []string{"docker"})
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("Open(os.DevNull) error = %v", err)
	}
	t.Cleanup(func() {
		if err := stdin.Close(); err != nil {
			t.Fatalf("Close(stdin) error = %v", err)
		}
	})

	err = RunPickSkillsTUI(PickSkillsTUIOptions{
		Project:     project,
		LibraryPath: library,
		Stdin:       stdin,
		Stdout:      ioDiscard(),
	})
	if err == nil {
		t.Fatal("RunPickSkillsTUI() error = nil, want non-TTY error")
	}
	if ExitCode(err) != ExitEnvironment {
		t.Fatalf("ExitCode(err) = %d, want %d", ExitCode(err), ExitEnvironment)
	}

	manifest, readErr := ReadManifest(project.ManifestPath)
	if readErr != nil {
		t.Fatalf("ReadManifest() error = %v", readErr)
	}
	if got := strings.Join(manifest.Skills, ","); got != "docker" {
		t.Fatalf("manifest skills = %q, want unchanged docker", got)
	}
}

func TestPickPickerStagedEditsSurviveTypeSwitch(t *testing.T) {
	t.Parallel()
	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"skill-a", "skill-b"}, selected: []string{"skill-a"}},
		{typ: LibraryTypeMCP, available: []string{"db"}, selected: []string{}},
	}, LibraryTypeSkill, false, "/project")
	update := func(msg tea.Msg) {
		updated, _ := model.Update(msg)
		model = updated.(pickPickerModel)
	}
	update(tea.KeyMsg{Type: tea.KeyEnter})
	update(tea.KeyMsg{Type: tea.KeySpace})
	update(tea.KeyMsg{Type: tea.KeyDown})
	update(tea.KeyMsg{Type: tea.KeySpace})
	update(tea.KeyMsg{Type: tea.KeyTab})
	update(tea.KeyMsg{Type: tea.KeyDown})
	update(tea.KeyMsg{Type: tea.KeyDown})
	update(tea.KeyMsg{Type: tea.KeyEnter})
	update(tea.KeyMsg{Type: tea.KeySpace})
	update(tea.KeyMsg{Type: tea.KeyTab})
	if got := model.types[0].selected; !slices.Equal(got, []string{"skill-b"}) {
		t.Fatalf("skill staged = %v, want [skill-b]", got)
	}
	if got := model.types[2].selected; !slices.Equal(got, []string{"db"}) {
		t.Fatalf("mcp staged = %v, want [db]", got)
	}
	if model.stagedChangeCount() != 3 {
		t.Fatalf("stagedChangeCount = %d, want 3", model.stagedChangeCount())
	}
}

func TestPickPickerReviewShowsCanonicalChangesAndDeltas(t *testing.T) {
	t.Parallel()
	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"docker", "golang-cli"}, selected: []string{"docker"}, deltas: map[string]string{"docker": "old -> new"}},
		{typ: LibraryTypeMCP, available: []string{"local-db"}, selected: []string{"local-db"}},
	}, LibraryTypeSkill, false, "/project")
	update := func(msg tea.Msg) {
		updated, _ := model.Update(msg)
		model = updated.(pickPickerModel)
	}
	update(tea.KeyMsg{Type: tea.KeyEnter})
	update(tea.KeyMsg{Type: tea.KeyDown})
	update(tea.KeyMsg{Type: tea.KeySpace})
	update(tea.KeyMsg{Type: tea.KeyTab})
	update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	if !model.review {
		t.Fatal("review not open")
	}
	view := model.View()
	for _, want := range []string{"Project: /project", "Review changes", "+ skill:golang-cli", "Auto-refresh kept Library selections:", "~ skill:docker old -> new"} {
		if !strings.Contains(view, want) {
			t.Fatalf("review view missing %q:\n%s", want, view)
		}
	}
	update(tea.KeyMsg{Type: tea.KeyEsc})
	if model.review || model.confirmed || model.cancelled {
		t.Fatalf("Esc from review: review=%v confirmed=%v cancelled=%v, want editing", model.review, model.confirmed, model.cancelled)
	}
	update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	if !model.confirmed {
		t.Fatal("y in review did not confirm")
	}
}

func TestPickPickerDirtyCancelRequiresConfirmation(t *testing.T) {
	t.Parallel()
	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"skill-a"}, selected: []string{}},
	}, LibraryTypeSkill, false, "")
	update := func(msg tea.Msg) {
		updated, _ := model.Update(msg)
		model = updated.(pickPickerModel)
	}
	update(tea.KeyMsg{Type: tea.KeyEnter})
	update(tea.KeyMsg{Type: tea.KeySpace})
	update(tea.KeyMsg{Type: tea.KeyTab})
	update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	if !model.confirmDiscard || model.cancelled {
		t.Fatalf("dirty q: confirmDiscard=%v cancelled=%v, want discard prompt", model.confirmDiscard, model.cancelled)
	}
	if !strings.Contains(model.View(), "Discard 1 staged changes? [y/N]") {
		t.Fatalf("discard view = %q", model.View())
	}
	update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	if model.confirmDiscard || model.cancelled {
		t.Fatalf("n: confirmDiscard=%v cancelled=%v, want back to editing", model.confirmDiscard, model.cancelled)
	}
	update(tea.KeyMsg{Type: tea.KeyEsc})
	if !model.confirmDiscard {
		t.Fatal("dirty Esc did not prompt")
	}
	update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if !model.cancelled {
		t.Fatal("Ctrl+C in discard prompt did not exit")
	}
}

func TestPickPickerCleanCancelExitsImmediately(t *testing.T) {
	t.Parallel()
	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"skill-a"}, selected: []string{}},
	}, LibraryTypeSkill, false, "")
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	model = updated.(pickPickerModel)
	if !model.cancelled || model.confirmDiscard {
		t.Fatalf("clean q: cancelled=%v confirmDiscard=%v, want immediate exit", model.cancelled, model.confirmDiscard)
	}
}

func TestSkillPickerMissingEntriesArePreselectedAndToggleable(t *testing.T) {
	t.Parallel()
	model := newSkillPickerModelWithMeta([]string{"docker"}, []string{"docker", "gone"}, []string{"gone"}, nil)
	if !model.selected["gone"] {
		t.Fatal("missing entry not pre-selected")
	}
	if !strings.Contains(model.View(), "gone [missing from library]") {
		t.Fatalf("view missing badge:\n%s", model.View())
	}
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(skillPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeySpace})
	model = updated.(skillPickerModel)
	if model.selected["gone"] {
		t.Fatal("missing entry was not unselected")
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeySpace})
	model = updated.(skillPickerModel)
	if !model.selected["gone"] {
		t.Fatal("missing entry was not reselected")
	}
}

func TestSkillPickerMissingEntryToggleSurvivesSaveCurrentItems(t *testing.T) {
	t.Parallel()
	states := []pickTypeState{{typ: LibraryTypeSkill, available: []string{"docker"}, selected: []string{"docker", "gone"}, missing: []string{"gone"}}}
	model := newPickPickerModel(states, LibraryTypeSkill, false, "")
	model.items = newSkillPickerModelWithMeta([]string{"docker"}, []string{"docker", "gone"}, []string{"gone"}, nil)
	updated, _ := model.items.Update(tea.KeyMsg{Type: tea.KeyDown})
	model.items = updated.(skillPickerModel)
	updated, _ = model.items.Update(tea.KeyMsg{Type: tea.KeySpace})
	model.items = updated.(skillPickerModel)
	model.saveCurrentItems()
	if slices.Contains(model.types[0].selected, "gone") {
		t.Fatalf("deselected orphan restored by saveCurrentItems: %v", model.types[0].selected)
	}
}

func TestMCPDependencyDeltaReportsEnvAndHeaderChangesRedacted(t *testing.T) {
	t.Parallel()
	have := MCPDependency{Name: "srv", Transport: "stdio", Registry: false, Command: "srv", Env: map[string]string{"MODE": "${MODE}", "OLD_KEY": "old-secret"}, Extra: map[string]any{"headers": map[string]any{"X-Env": "${TOKEN}", "X-Old": "old-secret"}}}
	want := MCPDependency{Name: "srv", Transport: "stdio", Registry: false, Command: "srv", Env: map[string]string{"MODE": "literal-secret", "API_KEY": "${API_KEY}"}, Extra: map[string]any{"headers": map[string]any{"X-Env": "literal-secret", "Authorization": "Bearer ${TOKEN}"}}}
	delta := mcpDependencyDelta(have, want)
	for _, wantPart := range []string{"env +API_KEY", "env ~MODE:${MODE}-><redacted>", "env -OLD_KEY", "header +Authorization", "header ~X-Env:${TOKEN}-><redacted>", "header -X-Old"} {
		if !strings.Contains(delta, wantPart) {
			t.Fatalf("delta %q missing %q", delta, wantPart)
		}
	}
	for _, secret := range []string{"literal-secret", "old-secret"} {
		if strings.Contains(delta, secret) {
			t.Fatalf("delta %q leaks %q", delta, secret)
		}
	}
}

func TestFormatExtraMapRedactsEnvAndHeaderValues(t *testing.T) {
	t.Parallel()
	got := formatExtraMap(map[string]any{"env": map[string]any{"API_KEY": "literal-secret", "MODE": "${MODE}"}, "headers": map[string]any{"Authorization": "Bearer literal-secret"}})
	if strings.Contains(got, "literal-secret") {
		t.Fatalf("formatExtraMap leaks secret: %s", got)
	}
	if !strings.Contains(got, "MODE=${MODE}") {
		t.Fatalf("formatExtraMap dropped placeholder: %s", got)
	}
}

func TestPickRefreshDeltasReportsNonAliasedMCPChange(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	library := createCatalogLibrary(t, catalogLibrarySeed{mcp: []CatalogEntry{{Name: "srv", Transport: "stdio", Command: "new-cmd"}}})
	manifest := APMManifest{Dependencies: APMDependencies{MCP: []MCPDependency{{Name: "srv", Transport: "stdio", Registry: false, Command: "old-cmd"}}}}
	entries, err := LoadCatalog(library, LibraryTypeMCP)
	requireNoError(t, err)
	deltas := pickRefreshDeltas(root, library, LibraryTypeMCP, manifest, entries, nil)
	if deltas["srv"] == "" {
		t.Fatalf("non-aliased changed MCP produced no delta: %v", deltas)
	}
}

func TestLoadPickTypeStatesSkipsAliasedMCPDelta(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	library := createCatalogLibrary(t, catalogLibrarySeed{mcp: []CatalogEntry{{Name: "kept", Transport: "stdio", Command: "new-cmd"}, {Name: "other", Transport: "stdio", Command: "other"}}})
	manifestPath := filepath.Join(root, "apm.yml")
	requireNoError(t, os.WriteFile(manifestPath, []byte("name: project\nversion: 1.0.0\nx-server: &existing {name: kept, transport: stdio, command: node}\ndependencies:\n  mcp: [*existing]\n"), 0o644))
	project := Project{Root: root, ManifestPath: manifestPath, SymlinkDir: filepath.Join(root, ".claude", "skills"), AgentsSymlinkDir: filepath.Join(root, ".agents", "skills")}
	states, err := loadPickTypeStates(project, library)
	requireNoError(t, err)
	for _, state := range states {
		if state.typ != LibraryTypeMCP {
			continue
		}
		if _, ok := state.deltas["kept"]; ok {
			t.Fatalf("loadPickTypeStates produced aliased MCP delta: %v", state.deltas)
		}
	}
}

func TestSkillPickerBadgesRenderForLocalOnlyAndMachineBound(t *testing.T) {
	t.Parallel()
	model := newSkillPickerModelWithMeta([]string{"local-skill"}, []string{}, nil, map[string]string{"local-skill": "local-only"})
	if !strings.Contains(model.View(), "local-skill (local-only)") {
		t.Fatalf("view missing local-only badge:\n%s", model.View())
	}
	mcp := newSkillPickerModelWithMeta([]string{"local-db"}, []string{}, nil, map[string]string{"local-db": "machine-bound"})
	if !strings.Contains(mcp.View(), "local-db (machine-bound)") {
		t.Fatalf("view missing machine-bound badge:\n%s", mcp.View())
	}
}

func TestPickBadgesPortabilityParity(t *testing.T) {
	root := t.TempDir()
	library := t.TempDir()
	// Local-external skill whose expanded path is outside the project.
	home := t.TempDir()
	t.Setenv("HOME", home)
	skillBadges := pickBadges(root, library, LibraryTypeSkill, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "external", Path: filepath.Join(home, "external-skill", "SKILL.md"), Source: "local"},
		{Type: LibraryTypeSkill, Name: "git-skill", Path: "x/SKILL.md", Source: "git", Repository: "https://example.com/x.git"},
	})
	if skillBadges["external"] != "local-only" {
		t.Fatalf("skillBadges = %v, want external local-only", skillBadges)
	}
	if _, ok := skillBadges["git-skill"]; ok {
		t.Fatalf("git skill badged: %v", skillBadges)
	}
	pluginBadges := pickBadges(root, library, LibraryTypePlugin, []CatalogEntry{
		{Type: LibraryTypePlugin, Name: "external-plugin", Path: filepath.Join(home, "external-plugin", "plugin.json"), Source: "local"},
	})
	if pluginBadges["external-plugin"] != "local-only" {
		t.Fatalf("pluginBadges = %v, want external-plugin local-only", pluginBadges)
	}
	mcpBadges := pickBadges(root, library, LibraryTypeMCP, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "abs", Transport: "stdio", Command: "/usr/local/bin/server"},
		{Type: LibraryTypeMCP, Name: "sse-loop", Transport: "sse", URL: "http://localhost:8080/sse"},
		{Type: LibraryTypeMCP, Name: "npx", Transport: "stdio", Command: "npx", Args: []string{"-y", "pkg"}},
		{Type: LibraryTypeMCP, Name: "remote", Transport: "http", URL: "https://mcp.example.com/server"},
	})
	if mcpBadges["abs"] != "machine-bound" || mcpBadges["sse-loop"] != "machine-bound" {
		t.Fatalf("mcpBadges = %v, want abs and sse-loop machine-bound", mcpBadges)
	}
	if _, ok := mcpBadges["npx"]; ok {
		t.Fatalf("bare npx badged: %v", mcpBadges)
	}
	if _, ok := mcpBadges["remote"]; ok {
		t.Fatalf("remote badged: %v", mcpBadges)
	}
}

func TestPickPickerRefreshOverwritePreviewOnReview(t *testing.T) {
	t.Parallel()
	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"skill-a", "skill-b"}, selected: []string{"skill-a", "skill-b"}},
		{typ: LibraryTypePlugin, available: []string{"plugin-a"}, selected: []string{"plugin-a"}},
		{typ: LibraryTypeMCP, available: []string{"server-a"}},
		{typ: LibraryTypeInstruction, available: []string{"instruction-a"}},
	}, LibraryTypeSkill, true, "")
	model.previewBuilder = func(states []pickTypeState) ([]string, error) {
		var lines []string
		for _, s := range states {
			for _, sel := range s.selected {
				lines = append(lines, string(s.typ)+":"+sel)
			}
		}
		return lines, nil
	}
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	model = updated.(pickPickerModel)
	if !model.review {
		t.Fatal("review not entered")
	}
	view := model.View()
	if !strings.Contains(view, "skill:skill-a") || !strings.Contains(view, "skill:skill-b") {
		t.Fatalf("preview not refreshed from staged selections:\n%s", view)
	}
	// Deselect skill-b in the staged state and re-enter review.
	model.review = false
	model.types[0].selected = []string{"skill-a"}
	model.items = model.itemModel()
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	model = updated.(pickPickerModel)
	view = model.View()
	if strings.Contains(view, "  skill:skill-b") {
		t.Fatalf("preview still lists deselected skill:\n%s", view)
	}
	if !strings.Contains(view, "skill:skill-a") {
		t.Fatalf("preview lost retained skill:\n%s", view)
	}
}

func TestPickPickerTypeListReviewDoesNotCorruptMCP(t *testing.T) {
	t.Parallel()
	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"skill-a"}, selected: []string{"skill-a"}},
		{typ: LibraryTypeMCP, available: []string{"server-a"}, selected: []string{"server-a"}},
	}, LibraryTypeSkill, true, "")
	model.previewBuilder = func(states []pickTypeState) ([]string, error) {
		var lines []string
		for _, s := range states {
			for _, sel := range s.selected {
				lines = append(lines, string(s.typ)+":"+sel)
			}
		}
		return lines, nil
	}
	// Enter the Skills item pane, then leave it via Tab (saving skills).
	// The pane starts with skill-a selected; deselect it so the cached
	// item model differs from the staged MCP selection.
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(pickPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeySpace})
	model = updated.(pickPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyTab})
	model = updated.(pickPickerModel)
	if len(model.types[0].selected) != 0 {
		t.Fatalf("skills not deselected: %v", model.types[0].selected)
	}
	// Move highlight to MCP (two rows down: plugin in between) without
	// entering the pane, then press a.
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(pickPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(pickPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	model = updated.(pickPickerModel)
	if !model.review {
		t.Fatal("review not entered")
	}
	if !slices.Equal(model.types[2].selected, []string{"server-a"}) {
		t.Fatalf("MCP selection corrupted by stale item model: %v", model.types[1].selected)
	}
	view := model.View()
	if !strings.Contains(view, "mcp:server-a") || strings.Contains(view, "  mcp:skill-a") {
		t.Fatalf("preview built from corrupted state:\n%s", view)
	}
}

func TestPickPickerIncrementalReviewSavesItemToggle(t *testing.T) {
	t.Parallel()
	model := newPickPickerModel([]pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"skill-a"}, selected: []string{}},
		{typ: LibraryTypeMCP, available: []string{"server-a"}, selected: []string{}},
	}, LibraryTypeSkill, false, "")
	// Enter the Skills item pane and toggle skill-a on.
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(pickPickerModel)
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeySpace})
	model = updated.(pickPickerModel)
	// Pressing a from the item pane must save the toggle into the
	// staged state before Review renders, even in incremental pick.
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	model = updated.(pickPickerModel)
	if !model.review {
		t.Fatal("review not entered")
	}
	if !slices.Equal(model.types[0].selected, []string{"skill-a"}) {
		t.Fatalf("incremental pick toggle not saved before Review: %v", model.types[0].selected)
	}
}
