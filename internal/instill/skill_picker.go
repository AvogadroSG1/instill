package instill

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"gopkg.in/yaml.v3"
)

const (
	skillPickerPageSize             = 15
	skillPickerAllCategory          = "All"
	skillPickerUnclassifiedCategory = "Unclassified"
)

type skillPickerPane int

const (
	skillPickerCategoriesPane skillPickerPane = iota
	skillPickerSkillsPane
)

// PickTUIOptions configures the interactive typed library picker.
type PickTUIOptions struct {
	Project     Project
	LibraryPath string
	InitialType LibraryType
	Overwrite   bool
	NoSync      bool
	Targets     []string
	TargetsSet  bool
	Stdin       *os.File
	Stdout      io.Writer
	Stderr      io.Writer
	IsTTY       func(*os.File) bool
	Runner      CommandRunner
}

// PickSkillsTUIOptions configures the interactive skill picker.
type PickSkillsTUIOptions struct {
	Project      Project
	LibraryPath  string
	Runner       CommandRunner
	Stdin        *os.File
	Stdout       io.Writer
	Stderr       io.Writer
	IsTTY        func(*os.File) bool
	SelectSkills func(available []string, selected []string, stdin *os.File, output io.Writer) ([]string, bool, error)
}

// RunPickTUI lets a user choose project library entries interactively.
func RunPickTUI(opts PickTUIOptions) error {
	if err := ValidateLibraryType(opts.InitialType); err != nil {
		return err
	}
	if opts.Stdin == nil || !IsTerminal(opts.Stdin) {
		return NewExitError(ExitEnvironment, "error: pick TUI requires a terminal")
	}
	// Defer EnsureAPM to Pick so unchanged interactive picks make no APM calls.

	states, err := loadPickTypeStates(opts.Project, opts.LibraryPath)
	if err != nil {
		return err
	}

	output := opts.Stderr
	if output == nil {
		output = io.Discard
	}

	var originalStates []pickTypeState
	if !opts.Overwrite {
		originalStates = normalizePickTypeStates(states)
	}
	var previewBuilder func([]pickTypeState) ([]string, error)
	if opts.Overwrite {
		previewBuilder = func(staged []pickTypeState) ([]string, error) {
			return overwritePreviewLines(opts, staged)
		}
	}
	states, confirmed, err := runPickPickerProgram(states, opts.InitialType, opts.Overwrite, opts.Project.Root, previewBuilder, opts.Stdin, output)
	if err != nil {
		return NewExitError(ExitGeneral, "error: pick TUI failed: "+err.Error())
	}
	if !confirmed {
		return nil
	}
	if opts.Overwrite {
		selection := ProjectSelection{}
		for _, state := range states {
			switch state.typ {
			case LibraryTypeSkill:
				selection.Skills = state.selected
			case LibraryTypePlugin:
				selection.Plugins = state.selected
			case LibraryTypeMCP:
				selection.MCPs = state.selected
			case LibraryTypeInstruction:
				selection.Instructions = state.selected
			}
		}
		return ApplyProjectSelection(ProjectSelectionOptions{
			Project:     opts.Project,
			LibraryPath: opts.LibraryPath,
			Selection:   selection,
			Targets:     opts.Targets,
			TargetsSet:  opts.TargetsSet,
			Runner:      opts.Runner,
			Stdout:      opts.Stdout,
			Stdin:       opts.Stdin,
			Stderr:      opts.Stderr,
			IsTTY:       opts.IsTTY,
		})
	}

	var entries []PickEntry
	for _, state := range states {
		previous, ok := pickStateByType(originalStates, state.typ)
		if !ok {
			return NewExitError(ExitGeneral, "error: invalid library type: "+string(state.typ))
		}
		selected := state.selected
		add, remove := selectionDiff(previous.selected, selected)
		for _, name := range add {
			entries = append(entries, PickEntry{Type: state.typ, Name: name})
		}
		for _, name := range remove {
			entries = append(entries, PickEntry{Type: state.typ, Name: name, Remove: true})
		}
		// Only refresh kept entries whose changes appeared in the review.
		for _, name := range selected {
			if state.deltas[name] == "" || !slices.Contains(previous.selected, name) {
				continue
			}
			entries = append(entries, PickEntry{Type: state.typ, Name: name})
		}
	}
	if len(entries) == 0 {
		return nil
	}
	if _, statErr := os.Stat(opts.Project.ManifestPath); os.IsNotExist(statErr) && !opts.TargetsSet && len(opts.Targets) == 0 {
		detected := DetectHarnessTargets(opts.Project.Root)
		defaults, err := DefaultTargets()
		if err != nil {
			return err
		}
		if len(normalizeStringSlice(append(append([]string{}, detected...), defaults...))) == 0 {
			selectedTargets, confirmed, err := RunTargetPickerTUI(TargetPickerOptions{
				Available: DefaultAvailableTargets,
				Selected:  detected,
				Stdin:     opts.Stdin,
				Stdout:    opts.Stdout,
				Stderr:    opts.Stderr,
			})
			if err != nil {
				return err
			}
			if !confirmed {
				return nil
			}
			opts.Targets = selectedTargets
			opts.TargetsSet = true
		}
	}
	return Pick(PickOptions{
		Project:     opts.Project,
		LibraryPath: opts.LibraryPath,
		Entries:     entries,
		Targets:     opts.Targets,
		TargetsSet:  opts.TargetsSet,
		Runner:      opts.Runner,
		Stdout:      opts.Stdout,
		Stdin:       opts.Stdin,
		Stderr:      opts.Stderr,
		IsTTY:       opts.IsTTY,
		NoSync:      opts.NoSync,
	})
}

// RunPickSkillsTUI lets a user choose project skills interactively.
func RunPickSkillsTUI(opts PickSkillsTUIOptions) error {
	isTTY := opts.IsTTY
	if isTTY == nil {
		isTTY = IsTerminal
	}
	if opts.Stdin == nil || !isTTY(opts.Stdin) {
		return NewExitError(ExitEnvironment, "error: pick-skills TUI requires a terminal")
	}
	if err := EnsureAPM(opts.Runner); err != nil {
		return err
	}

	librarySkills, err := ListLibrarySkills(opts.LibraryPath, opts.Stderr)
	if err != nil {
		return err
	}
	selectedSkills, err := currentProjectSkills(opts.Project, opts.LibraryPath)
	if err != nil {
		return err
	}

	output := opts.Stderr
	if output == nil {
		output = io.Discard
	}

	selectSkills := opts.SelectSkills
	if selectSkills == nil {
		selectSkills = runSkillPickerProgram
	}
	selected, confirmed, err := selectSkills(librarySkills, selectedSkills, opts.Stdin, output)
	if err != nil {
		return NewExitError(ExitGeneral, "error: pick-skills TUI failed: "+err.Error())
	}
	if !confirmed {
		return nil
	}
	return ApplySkillSelection(SkillSelectionOptions{
		Project:     opts.Project,
		LibraryPath: opts.LibraryPath,
		Skills:      selected,
		Runner:      opts.Runner,
		Stdout:      opts.Stdout,
		Stdin:       opts.Stdin,
		Stderr:      opts.Stderr,
		IsTTY:       opts.IsTTY,
	})
}

type pickTypeState struct {
	typ       LibraryType
	available []string
	selected  []string
	entries   []CatalogEntry
	missing   []string
	badges    map[string]string
	deltas    map[string]string
}

type pickPickerModel struct {
	root           string
	types          []pickTypeState
	initial        []pickTypeState
	typeCursor     int
	active         bool
	review         bool
	confirmDiscard bool
	ctrlCOnce      bool
	overwrite      bool
	wipePaths      []string
	// previewBuilder recomputes the overwrite destruction preview from
	// the current staged selections when Review opens. It is set only
	// by RunPickTUI; tests that drive the model directly leave it nil
	// and keep the static wipe set.
	previewBuilder func(states []pickTypeState) ([]string, error)
	previewErr     error
	items          skillPickerModel
	confirmed      bool
	cancelled      bool
	confirmBuffer  string
}

// refreshOverwritePreview recomputes m.wipePaths from the staged
// selections at Review-entry time, so deselecting an installed entry
// is reflected in the destruction plan. On error the static wipe set
// is kept and the error is recorded for the View. fromItems must be
// true only when entering Review from an active item pane: the cached
// m.items belongs to the pane's type, and saving it into the
// highlighted type when already in the type list would corrupt that
// type's staged selection with another type's names.
func (m *pickPickerModel) refreshOverwritePreview(fromItems bool) {
	// Save staged item toggles before anything else: incremental
	// (non-overwrite) pick must persist them before Review renders,
	// even though no preview is built in that mode.
	if fromItems {
		m.saveCurrentItems()
	}
	if !m.overwrite || m.previewBuilder == nil {
		return
	}
	lines, err := m.previewBuilder(m.types)
	if err != nil {
		m.previewErr = err
		return
	}
	m.previewErr = nil
	m.wipePaths = lines
}

// overwriteWipePaths computes the concrete project paths an overwrite reset
// wipes for this project, mirroring prepareProjectOverwrite: every audited
// primitive directory and legacy skills namespace, the Pi/OMP MCP files,
// ledger-tracked extension/hook entries, and the declarative hook indexes.
// It is best-effort: unreadable ledgers or unresolvable targets fall back
// to the always-managed Pi/OMP paths so the review never hides a wipe.
// overwritePreviewLines builds the overwrite confirmation preview from
// the current pick states (the staged selection) and the on-disk
// manifest, using the real MCP catalog and the exact selection
// construction buildProjectSelectionPlan uses. Errors are returned so
// the caller can surface them instead of silently substituting an
// approximate static wipe list.
func overwritePreviewLines(opts PickTUIOptions, states []pickTypeState) ([]string, error) {
	document, err := loadManifestDocument(opts.Project.ManifestPath)
	if err != nil {
		if _, statErr := os.Stat(opts.Project.ManifestPath); statErr != nil && os.IsNotExist(statErr) {
			// Fresh project: seed the in-memory document with the
			// effective targets exactly as execution does, so the
			// preview validates the same targets Apply will use
			// instead of reporting missing targets.
			targets, targetErr := ResolveProjectTargets(opts.Project.Root, opts.Targets, opts.TargetsSet)
			if targetErr != nil {
				return nil, targetErr
			}
			if seedErr := seedImplicitManifestTargets(document, opts.Project.Root, targets); seedErr != nil {
				return nil, seedErr
			}
		} else {
			return nil, err
		}
	}
	// An existing but targetless manifest gets the same effective
	// target seeding before the preview is built.
	if len(document.projection.Targets) == 0 && (document.projection.XInstill == nil || len(document.projection.XInstill.Targets) == 0) {
		targets, targetErr := ResolveProjectTargets(opts.Project.Root, opts.Targets, opts.TargetsSet)
		if targetErr != nil {
			return nil, targetErr
		}
		if seedErr := seedImplicitManifestTargets(document, opts.Project.Root, targets); seedErr != nil {
			return nil, seedErr
		}
	}
	skills, plugins, err := loadTypedPackageCatalogs(opts.LibraryPath)
	if err != nil {
		return nil, err
	}
	mcps, err := LoadCatalog(opts.LibraryPath, LibraryTypeMCP)
	if err != nil {
		return nil, err
	}
	skillState, _ := pickStateByType(states, LibraryTypeSkill)
	pluginState, _ := pickStateByType(states, LibraryTypePlugin)
	mcpState, _ := pickStateByType(states, LibraryTypeMCP)
	instructionState, _ := pickStateByType(states, LibraryTypeInstruction)
	desired, err := applySkillPick(nil, opts.LibraryPath, catalogEntriesByName(skills), skillState.selected, nil)
	if err != nil {
		return nil, err
	}
	pluginDesired, err := applyPluginPick(nil, opts.LibraryPath, catalogEntriesByName(plugins), pluginState.selected, nil)
	if err != nil {
		return nil, err
	}
	desired = normalizeAPMDependencies(append(desired, pluginDesired...))
	selectedMCP, err := applyMCPPick(nil, catalogEntriesByName(mcps), mcpState.selected, nil)
	if err != nil {
		return nil, err
	}
	relocations := apmDependencyRelocations(document.projection.Dependencies.APM, opts.LibraryPath, skills, plugins)
	selection := ProjectSelection{
		Skills:       skillState.selected,
		Plugins:      pluginState.selected,
		MCPs:         mcpState.selected,
		Instructions: instructionState.selected,
	}
	plan, err := computeOverwritePreviewPlan(ProjectSelectionOptions{Project: opts.Project, LibraryPath: opts.LibraryPath}, document, desired, relocations, mcps, selectedMCP, selection)
	if err != nil {
		return nil, err
	}
	return plan.lines(), nil
}

func overwriteWipePaths(root string, manifest APMManifest) []string {
	set := map[string]struct{}{}
	add := func(rel string) {
		if rel = filepath.ToSlash(filepath.Clean(rel)); rel != "." && rel != "" {
			set[rel] = struct{}{}
		}
	}
	for _, paths := range overwritePrimitiveDirectories {
		for _, rel := range paths {
			add(rel)
		}
	}
	for _, rel := range overwriteLegacySkills {
		add(rel)
	}
	for _, rel := range []string{".pi/mcp.json", ".omp/mcp.json", ".omp/.instill-mcp.json", ".pi/extensions", ".omp/extensions", ".omp/hooks"} {
		add(rel)
	}
	for _, harness := range []string{"pi", "omp"} {
		if ledger, err := loadLedger(ledgerPath(root, harness)); err == nil {
			for _, entry := range ledger.Entries {
				rel := filepath.ToSlash(filepath.Clean(entry.Path))
				if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
					continue
				}
				if strings.HasPrefix(rel, "."+harness+"/") {
					add(rel)
				}
			}
		}
		add("." + harness + "/.instill-hooks.json")
	}
	if targets, err := resolveOverwriteTargets(root, overwriteAPMTargets(manifest.Targets)); err == nil {
		for _, target := range targets {
			for _, rel := range overwritePrimitiveDirectories[target] {
				add(rel)
			}
		}
	}
	paths := make([]string, 0, len(set))
	for rel := range set {
		paths = append(paths, rel)
	}
	sort.Strings(paths)
	return paths
}

func runSkillPickerProgram(available []string, selected []string, stdin *os.File, output io.Writer) ([]string, bool, error) {
	program := tea.NewProgram(
		newSkillPickerModel(available, selected),
		tea.WithInput(stdin),
		tea.WithOutput(output),
	)
	finalModel, err := program.Run()
	if err != nil {
		return nil, false, err
	}

	model, ok := finalModel.(skillPickerModel)
	if !ok || !model.confirmed {
		return nil, false, nil
	}
	return model.selectedSkills(), true, nil
}

func runPickPickerProgram(states []pickTypeState, initialType LibraryType, overwrite bool, root string, previewBuilder func([]pickTypeState) ([]string, error), stdin *os.File, output io.Writer) ([]pickTypeState, bool, error) {
	model := newPickPickerModel(states, initialType, overwrite, root)
	model.previewBuilder = previewBuilder
	program := tea.NewProgram(
		model,
		tea.WithOutput(output),
	)
	finalModel, err := program.Run()
	if err != nil {
		return nil, false, err
	}

	model, ok := finalModel.(pickPickerModel)
	if !ok || !model.confirmed {
		return nil, false, nil
	}
	if model.active {
		model.saveCurrentItems()
	}
	return model.types, true, nil
}

func loadPickTypeStates(project Project, libraryPath string) ([]pickTypeState, error) {
	doc, err := loadManifestDocument(project.ManifestPath)
	if err != nil {
		return nil, err
	}
	manifest := doc.projection
	aliasedMCP := aliasedMCPDependencyNames(doc.document)

	skills, plugins, err := loadTypedPackageCatalogs(libraryPath)
	if err != nil {
		return nil, err
	}
	if err := checkRetiredLibraryMarketplaces(libraryPath, project.Root, manifest.Dependencies.APM); err != nil {
		return nil, err
	}
	if projectHasPi(project.Root) {
		if err := rejectLegacyPiOnlyTargets(manifest); err != nil {
			return nil, err
		}
	}
	states := make([]pickTypeState, 0, len(pickLibraryTypes()))
	for _, typ := range pickLibraryTypes() {
		var entries []CatalogEntry
		switch typ {
		case LibraryTypeSkill:
			entries = skills
		case LibraryTypePlugin:
			entries = plugins
		default:
			entries, err = LoadCatalog(libraryPath, typ)
			if err != nil {
				return nil, err
			}
		}
		available := catalogEntryNames(entries)
		selected, err := currentProjectTypeSelection(project, libraryPath, typ, manifest, entries)
		if err != nil {
			return nil, err
		}
		state := pickTypeState{
			typ:       typ,
			available: available,
			selected:  selected,
			entries:   entries,
			badges:    pickBadges(project.Root, libraryPath, typ, entries),
			deltas:    pickRefreshDeltas(project.Root, libraryPath, typ, manifest, entries, aliasedMCP),
		}
		state.missing = missingSelections(state.available, state.selected)
		states = append(states, state)
	}
	return states, nil
}

func aliasedMCPDependencyNames(document *yaml.Node) map[string]struct{} {
	names := make(map[string]struct{})
	if document == nil {
		return names
	}
	root, err := apmManifestMapping(document)
	if err != nil {
		return names
	}
	dependencies := derefYAMLNode(mappingValue(root, "dependencies"))
	if dependencies == nil || dependencies.Kind != yaml.MappingNode {
		return names
	}
	mcp := derefYAMLNode(mappingValue(dependencies, "mcp"))
	if mcp == nil || mcp.Kind != yaml.SequenceNode {
		return names
	}
	for _, node := range mcp.Content {
		if node.Kind != yaml.AliasNode {
			continue
		}
		if dependency, ok := projectMCPDependency(derefYAMLNode(node)); ok && dependency.Name != "" {
			names[dependency.Name] = struct{}{}
		}
	}
	return names
}

func missingSelections(available []string, selected []string) []string {
	availableSet := make(map[string]struct{}, len(available))
	for _, name := range available {
		availableSet[name] = struct{}{}
	}
	var missing []string
	for _, name := range normalizeStringSlice(selected) {
		if _, ok := availableSet[name]; !ok {
			missing = append(missing, name)
		}
	}
	return missing
}

func pickBadges(projectRoot, libraryPath string, typ LibraryType, entries []CatalogEntry) map[string]string {
	badges := make(map[string]string)
	for _, entry := range entries {
		switch typ {
		case LibraryTypeSkill, LibraryTypePlugin:
			if entry.Source == "git" {
				continue
			}
			var dep APMDependency
			if typ == LibraryTypeSkill {
				dep = skillDependencyFromCatalog(libraryPath, entry)
			} else {
				dep = pluginDependencyFromCatalog(libraryPath, entry)
			}
			if dep.Local != "" {
				if portable, _ := classifyLocalAPMPortability(projectRoot, localRawPath(dep)); !portable {
					badges[entry.Name] = "local-only"
				}
			}
		case LibraryTypeMCP:
			if portable, _ := classifyMCPPortability(entry.Name, entry.Transport, entry.Command, entry.Args, entry.URL); !portable {
				badges[entry.Name] = "machine-bound"
			}
		}
	}
	return badges
}

func pickRefreshDeltas(root string, libraryPath string, typ LibraryType, manifest APMManifest, entries []CatalogEntry, aliasedMCP map[string]struct{}) map[string]string {
	deltas := make(map[string]string)
	for _, entry := range entries {
		switch typ {
		case LibraryTypeSkill, LibraryTypePlugin:
			var want APMDependency
			if typ == LibraryTypeSkill {
				want = skillDependencyFromCatalog(libraryPath, entry)
			} else {
				want = pluginDependencyFromCatalog(libraryPath, entry)
			}
			for _, have := range manifest.Dependencies.APM {
				if apmDependenciesEqual(have, want) {
					continue
				}
				if have.stableIdentity() == want.stableIdentity() {
					if delta := apmDependencyDelta(have, want); delta != "" {
						deltas[entry.Name] = delta
					}
					break
				}
				if have.Git == nil && want.Git == nil {
					if matched, ok := matchCatalogEntryForLocalDependency(libraryPath, typ, have.Local, entries); ok && matched.Name == entry.Name {
						deltas[entry.Name] = "local " + have.Local + " -> " + want.Local
						break
					}
				}
			}
		case LibraryTypeMCP:
			if _, aliased := aliasedMCP[entry.Name]; aliased {
				continue
			}
			want := mcpDependencyFromCatalog(entry)
			for _, have := range manifest.Dependencies.MCP {
				if have.Name != entry.Name {
					continue
				}
				if delta := mcpDependencyDelta(have, want); delta != "" {
					deltas[entry.Name] = delta
				}
				break
			}
		case LibraryTypeInstruction:
			source := filepath.Join(libraryPath, libraryTypeDir(typ), entry.Path)
			destination := projectContentPath(root, typ, entry.Name)
			if destination == "" {
				continue
			}
			oldSHA, oldErr := fileSHA256(destination)
			newSHA, newErr := fileSHA256(source)
			if oldErr == nil && newErr == nil && oldSHA != newSHA {
				deltas[entry.Name] = "sha256 " + shortSHA(oldSHA) + " -> " + shortSHA(newSHA)
			}
		}
	}
	return deltas
}

// apmDependencyDelta renders the field that actually differs between two
// dependencies with the same stable identity (repository and path for Git
// dependencies, cleaned local path otherwise). The identity itself is
// equal by construction, so rendering it would show a meaningless "X -> X".
// It returns "" when no rendered field differs, so the caller emits no
// delta instead of an identical-identity rendering.
func apmDependencyDelta(have, want APMDependency) string {
	if have.Git != nil && want.Git != nil {
		if have.Git.Ref != want.Git.Ref {
			return "ref " + have.Git.Ref + " -> " + want.Git.Ref
		}
		if have.Git.Repository != want.Git.Repository {
			return "git " + have.Git.Repository + " -> " + want.Git.Repository
		}
		if have.Git.Path != want.Git.Path {
			return "git path " + have.Git.Path + " -> " + want.Git.Path
		}
		if have.Git.Alias != want.Git.Alias {
			return "alias " + have.Git.Alias + " -> " + want.Git.Alias
		}
		if !slices.Equal(have.Git.Targets, want.Git.Targets) {
			return "targets " + strings.Join(have.Git.Targets, ",") + " -> " + strings.Join(want.Git.Targets, ",")
		}
		if !reflect.DeepEqual(have.Git.Extra, want.Git.Extra) {
			return "extra " + formatExtraMap(have.Git.Extra) + " -> " + formatExtraMap(want.Git.Extra)
		}
	}
	if have.Local != want.Local {
		return "local " + have.Local + " -> " + want.Local
	}
	if (have.LocalOptions == nil) != (want.LocalOptions == nil) {
		return "local options " + formatLocalOptions(have.LocalOptions) + " -> " + formatLocalOptions(want.LocalOptions)
	}
	if have.LocalOptions != nil && want.LocalOptions != nil {
		if have.LocalOptions.Alias != want.LocalOptions.Alias {
			return "alias " + have.LocalOptions.Alias + " -> " + want.LocalOptions.Alias
		}
		if !slices.Equal(have.LocalOptions.Skills, want.LocalOptions.Skills) {
			return "skills " + strings.Join(have.LocalOptions.Skills, ",") + " -> " + strings.Join(want.LocalOptions.Skills, ",")
		}
		if !slices.Equal(have.LocalOptions.Targets, want.LocalOptions.Targets) {
			return "targets " + strings.Join(have.LocalOptions.Targets, ",") + " -> " + strings.Join(want.LocalOptions.Targets, ",")
		}
		if !reflect.DeepEqual(have.LocalOptions.Extra, want.LocalOptions.Extra) {
			return "extra " + formatExtraMap(have.LocalOptions.Extra) + " -> " + formatExtraMap(want.LocalOptions.Extra)
		}
	}
	return ""
}

// Show every change that Apply will make, without exposing credential values.
func mcpDependencyDelta(have, want MCPDependency) string {
	var changes []string
	if have.Command != want.Command || !slices.Equal(have.Args, want.Args) {
		changes = append(changes, fmt.Sprintf("%s %s -> %s %s", have.Command, strings.Join(have.Args, " "), want.Command, strings.Join(want.Args, " ")))
	}
	if have.URL != want.URL {
		changes = append(changes, "url "+have.URL+" -> "+want.URL)
	}
	if have.Transport != want.Transport {
		changes = append(changes, "transport "+have.Transport+" -> "+want.Transport)
	}
	if mcpDefaultEnabledFalse(have) != mcpDefaultEnabledFalse(want) {
		changes = append(changes, fmt.Sprintf("default_enabled %t -> %t", !mcpDefaultEnabledFalse(have), !mcpDefaultEnabledFalse(want)))
	}
	if delta := stringMapDelta("env", have.Env, want.Env); delta != "" {
		changes = append(changes, delta)
	}
	if delta := stringMapDelta("header", mcpHeadersMap(have), mcpHeadersMap(want)); delta != "" {
		changes = append(changes, delta)
	}
	return strings.Join(changes, ", ")
}

func mcpHeadersMap(dep MCPDependency) map[string]string {
	headers, _ := dep.Extra["headers"].(map[string]any)
	out := make(map[string]string, len(headers))
	for key, value := range headers {
		out[key] = fmt.Sprintf("%v", value)
	}
	return out
}

func stringMapDelta(label string, have, want map[string]string) string {
	keys := make([]string, 0, len(have)+len(want))
	if len(have)+len(want) == 0 {
		return ""
	}
	for key := range have {
		keys = append(keys, key)
	}
	for key := range want {
		if _, ok := have[key]; !ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		haveValue, haveOK := have[key]
		wantValue, wantOK := want[key]
		switch {
		case haveOK && !wantOK:
			parts = append(parts, label+" -"+key)
		case !haveOK && wantOK:
			parts = append(parts, label+" +"+key)
		case haveValue != wantValue:
			parts = append(parts, fmt.Sprintf("%s ~%s:%s->%s", label, key, redactSecretValue(haveValue), redactSecretValue(wantValue)))
		}
	}
	return strings.Join(parts, ", ")
}

var pickerPlaceholder = regexp.MustCompile(`^\$\{(?:(?:env|input):)?[A-Za-z_][A-Za-z0-9_.-]*\}$`)

func redactSecretValue(value string) string {
	if pickerPlaceholder.MatchString(value) {
		return value
	}
	return "<redacted>"
}

// formatExtraMap renders an inline Extra map deterministically (sorted
// keys) so delta strings are stable across runs.
func formatExtraMap(extra map[string]any) string {
	if len(extra) == 0 {
		return ""
	}
	keys := make([]string, 0, len(extra))
	for key := range extra {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		if strings.EqualFold(key, "env") || strings.EqualFold(key, "headers") {
			parts = append(parts, key+"="+formatRedactedStringMap(extra[key]))
			continue
		}
		parts = append(parts, key+"="+fmt.Sprintf("%v", extra[key]))
	}
	return strings.Join(parts, ",")
}

func formatRedactedStringMap(value any) string {
	switch typed := value.(type) {
	case map[string]string:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			parts = append(parts, key+"="+redactSecretValue(typed[key]))
		}
		return strings.Join(parts, ",")
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			parts = append(parts, key+"="+redactSecretValue(fmt.Sprintf("%v", typed[key])))
		}
		return strings.Join(parts, ",")
	default:
		return "<redacted>"
	}
}

// formatLocalOptions renders a LocalDependencyOptions for the nil-vs-set
// delta case; nil renders as "".
func formatLocalOptions(options *LocalDependencyOptions) string {
	if options == nil {
		return ""
	}
	parts := []string{
		"alias=" + options.Alias,
		"skills=" + strings.Join(options.Skills, ","),
		"targets=" + strings.Join(options.Targets, ","),
		"extra=" + formatExtraMap(options.Extra),
	}
	return strings.Join(parts, " ")
}

// apmDependenciesEqual compares dependencies by value, dereferencing the
// Git and LocalOptions pointers, so a manifest entry parsed from disk
// compares equal to a freshly built catalog dependency with the same
// fields. Struct == would always report inequality for pointer-bearing
// dependencies even when every field matches.
func apmDependenciesEqual(have, want APMDependency) bool {
	if have.Local != want.Local {
		return false
	}
	if (have.Git == nil) != (want.Git == nil) {
		return false
	}
	if have.Git != nil && !reflect.DeepEqual(*have.Git, *want.Git) {
		return false
	}
	if (have.LocalOptions == nil) != (want.LocalOptions == nil) {
		return false
	}
	if have.LocalOptions != nil && !reflect.DeepEqual(*have.LocalOptions, *want.LocalOptions) {
		return false
	}
	return true
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func currentProjectTypeSelection(project Project, libraryPath string, typ LibraryType, manifest APMManifest, entries []CatalogEntry) ([]string, error) {
	switch typ {
	case LibraryTypeSkill:
		return ownedDependencyNames(manifest.Dependencies.APM, libraryPath, typ, entries), nil
	case LibraryTypePlugin:
		return ownedDependencyNames(manifest.Dependencies.APM, libraryPath, typ, entries), nil
	case LibraryTypeMCP:
		selected := make([]string, 0, len(manifest.Dependencies.MCP))
		catalog := catalogEntriesByName(entries)
		for _, dependency := range manifest.Dependencies.MCP {
			if _, listed := catalog[dependency.Name]; listed || isSelfDefinedMCPDependency(dependency) {
				selected = append(selected, dependency.Name)
			}
		}
		return normalizeStringSlice(selected), nil
	case LibraryTypeInstruction:
		namesBySanitized := make(map[string]string, len(entries))
		for _, entry := range entries {
			namesBySanitized[sanitizeContentName(entry.Name)] = entry.Name
		}
		return listProjectContentNames(project.Root, typ, namesBySanitized)
	default:
		return nil, NewExitError(ExitGeneral, "error: invalid library type: "+string(typ))
	}
}

func currentProjectSkills(project Project, libraryPath string) ([]string, error) {
	manifest, err := ReadAPMManifest(project.ManifestPath)
	if err != nil {
		return nil, err
	}
	entries, _, err := loadTypedPackageCatalogs(libraryPath)
	if err != nil {
		return nil, err
	}

	return ownedDependencyNames(manifest.Dependencies.APM, libraryPath, LibraryTypeSkill, entries), nil
}

func newPickPickerModel(states []pickTypeState, initialType LibraryType, overwrite bool, root string) pickPickerModel {
	normalized := normalizePickTypeStates(states)
	initial := clonePickTypeStates(normalized)
	if overwrite {
		for i := range normalized {
			missing := make(map[string]struct{}, len(normalized[i].missing))
			for _, name := range normalized[i].missing {
				missing[name] = struct{}{}
			}
			var kept []string
			for _, name := range normalized[i].selected {
				if _, orphaned := missing[name]; !orphaned {
					kept = append(kept, name)
				}
			}
			normalized[i].selected = kept
		}
	}
	cursor := pickTypeIndex(normalized, initialType)
	model := pickPickerModel{
		root:       root,
		types:      normalized,
		initial:    initial,
		typeCursor: cursor,
		overwrite:  overwrite,
	}
	if overwrite && root != "" {
		model.wipePaths = overwriteWipePaths(root, APMManifest{})
	}
	model.items = model.itemModel()
	return model
}

func clonePickTypeStates(states []pickTypeState) []pickTypeState {
	cloned := make([]pickTypeState, len(states))
	for i, state := range states {
		state.available = slices.Clone(state.available)
		state.selected = slices.Clone(state.selected)
		state.missing = slices.Clone(state.missing)
		cloned[i] = state
	}
	return cloned
}

func normalizePickTypeStates(states []pickTypeState) []pickTypeState {
	byType := make(map[LibraryType]pickTypeState, len(states))
	for _, state := range states {
		state.available = normalizeStringSlice(state.available)
		state.selected = normalizeStringSlice(state.selected)
		byType[state.typ] = state
	}

	normalized := make([]pickTypeState, 0, len(pickLibraryTypes()))
	for _, typ := range pickLibraryTypes() {
		state := byType[typ]
		state.typ = typ
		normalized = append(normalized, state)
	}
	return normalized
}

func (m pickPickerModel) Init() tea.Cmd {
	return nil
}

func (m pickPickerModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return m, nil
	}
	if m.confirmDiscard {
		switch {
		case key.Type == tea.KeyCtrlC:
			m.cancelled = true
			return m, tea.Quit
		case key.Type == tea.KeyRunes && (key.String() == "y" || key.String() == "Y"):
			m.cancelled = true
			return m, tea.Quit
		case key.Type == tea.KeyRunes && key.String() == "n":
			m.confirmDiscard = false
		case key.Type == tea.KeyEsc:
			m.confirmDiscard = false
		}
		return m, nil
	}
	if m.review {
		switch key.Type {
		case tea.KeyCtrlC:
			if m.ctrlCOnce {
				m.cancelled = true
				return m, tea.Quit
			}
			m.ctrlCOnce = true
			return m, nil
		case tea.KeyEnter:
			if m.overwrite {
				if m.confirmBuffer == "overwrite" {
					m.confirmed = true
					return m, tea.Quit
				}
				return m, nil
			}
			m.confirmed = true
			return m, tea.Quit
		case tea.KeyEsc:
			m.review = false
			m.confirmBuffer = ""
			return m, nil
		case tea.KeyRunes:
			if m.overwrite {
				m.confirmBuffer += key.String()
				return m, nil
			}
			switch key.String() {
			case "y", "Y":
				m.confirmed = true
				return m, tea.Quit
			case "q":
				if m.stagedChangeCount() > 0 {
					m.confirmDiscard = true
					return m, nil
				}
				m.cancelled = true
				return m, tea.Quit
			}
		}
		return m, nil
	}
	if m.active {
		switch key.Type {
		case tea.KeyCtrlC:
			if m.ctrlCOnce {
				m.cancelled = true
				return m, tea.Quit
			}
			m.ctrlCOnce = true
			return m, nil
		case tea.KeyTab:
			m.saveCurrentItems()
			m.active = false
			return m, nil
		case tea.KeyRunes:
			if !m.items.searchMode && key.String() == "a" {
				m.review = true
				m.confirmBuffer = ""
				m.refreshOverwritePreview(true)
				return m, nil
			}
		}
		updated, cmd := m.items.Update(msg)
		m.items = updated.(skillPickerModel)
		if m.items.confirmed {
			m.saveCurrentItems()
			m.active = false
			return m, nil
		}
		if m.items.cancelled {
			m.saveCurrentItems()
			m.active = false
			if m.stagedChangeCount() > 0 {
				m.confirmDiscard = true
				return m, nil
			}
			m.cancelled = true
			return m, tea.Quit
		}
		return m, cmd
	}

	switch key.Type {
	case tea.KeyCtrlC:
		if m.ctrlCOnce {
			m.cancelled = true
			return m, tea.Quit
		}
		m.ctrlCOnce = true
	case tea.KeyEsc:
		if m.stagedChangeCount() > 0 {
			m.confirmDiscard = true
			return m, nil
		}
		m.cancelled = true
		return m, tea.Quit
	case tea.KeyEnter, tea.KeyRight:
		m.active = true
		m.items = m.itemModel()
	case tea.KeyUp:
		m.moveType(-1)
	case tea.KeyDown:
		m.moveType(1)
	case tea.KeyRunes:
		switch key.String() {
		case "q":
			if m.stagedChangeCount() > 0 {
				m.confirmDiscard = true
				return m, nil
			}
			m.cancelled = true
			return m, tea.Quit
		case "a", "r":
			m.review = true
			m.confirmBuffer = ""
			m.refreshOverwritePreview(false)
		case "j":
			m.moveType(1)
		case "k":
			m.moveType(-1)
		case "s":
			m.focusType(LibraryTypeSkill)
		case "l":
			m.focusType(LibraryTypePlugin)
		case "m":
			m.focusType(LibraryTypeMCP)
		case "i":
			m.focusType(LibraryTypeInstruction)
		case "p":
			m.focusType(LibraryTypePlugin)
		}
	}

	return m, nil
}

func (m pickPickerModel) stagedChangeCount() int {
	count := 0
	for i, state := range m.types {
		if i >= len(m.initial) {
			continue
		}
		add, remove := selectionDiff(m.initial[i].selected, state.selected)
		count += len(add) + len(remove)
	}
	return count
}

func (m pickPickerModel) stagedChanges() (adds []string, removes []string) {
	for i, state := range m.types {
		if i >= len(m.initial) {
			continue
		}
		add, remove := selectionDiff(m.initial[i].selected, state.selected)
		for _, name := range add {
			adds = append(adds, string(state.typ)+":"+name)
		}
		for _, name := range remove {
			removes = append(removes, string(state.typ)+":"+name)
		}
	}
	return adds, removes
}

func (m pickPickerModel) keptRefreshDeltas() []string {
	var lines []string
	for i, state := range m.types {
		if i >= len(m.initial) {
			continue
		}
		initialSet := make(map[string]struct{}, len(m.initial[i].selected))
		for _, name := range m.initial[i].selected {
			initialSet[name] = struct{}{}
		}
		availableSet := make(map[string]struct{}, len(state.available))
		for _, name := range state.available {
			availableSet[name] = struct{}{}
		}
		for _, name := range state.selected {
			if _, was := initialSet[name]; !was {
				continue
			}
			if _, ok := availableSet[name]; !ok {
				continue
			}
			if delta, ok := state.deltas[name]; ok {
				lines = append(lines, string(state.typ)+":"+name+" "+delta)
			}
		}
	}
	return lines
}

func (m pickPickerModel) View() string {
	var builder strings.Builder
	if m.root != "" {
		builder.WriteString("Project: " + m.root + "\n")
	}
	if m.overwrite {
		builder.WriteString("WARNING: overwrite replaces the complete project selection. Package/MCP declarations and project Skill/Plugin/MCP/agent/command/rule/hook content not represented by the selection will be removed.\n")
	}
	if m.confirmDiscard {
		_, _ = fmt.Fprintf(&builder, "Discard %d staged changes? [y/N]\n", m.stagedChangeCount())
		return builder.String()
	}
	if m.review {
		builder.WriteString("Review changes\n")
		adds, removes := m.stagedChanges()
		if len(adds) == 0 && len(removes) == 0 {
			builder.WriteString("No staged changes\n")
		} else {
			for _, add := range adds {
				builder.WriteString("+ " + add + "\n")
			}
			for _, remove := range removes {
				builder.WriteString("- " + remove + "\n")
			}
		}
		if deltas := m.keptRefreshDeltas(); len(deltas) > 0 {
			builder.WriteString("Auto-refresh kept Library selections:\n")
			for _, delta := range deltas {
				builder.WriteString("~ " + delta + "\n")
			}
		}
		if m.overwrite {
			if m.previewErr != nil {
				builder.WriteString("overwrite preview unavailable: " + m.previewErr.Error() + "\n")
			}
			builder.WriteString("overwrite will wipe managed project content:\n")
			for _, line := range m.wipePaths {
				builder.WriteString("  " + line + "\n")
			}
			builder.WriteString("Type overwrite and press Enter to apply, Esc returns to editing\n")
			builder.WriteString("Confirmation: " + m.confirmBuffer + "\n")
			return builder.String()
		}
		builder.WriteString("Enter/y applies, Esc returns to editing\n")
		return builder.String()
	}
	if m.active {
		builder.WriteString(pickTypeLabel(m.currentType()) + "\n")
		builder.WriteString(m.items.View())
		builder.WriteString("a opens review, Enter/Tab/Esc saves this type and returns to the type menu\n")
		return builder.String()
	}

	builder.WriteString("Pick library type\n")
	for i, state := range m.types {
		prefix := "  "
		if i == m.typeCursor {
			prefix = "▶ "
		}
		staged := 0
		if i < len(m.initial) {
			add, remove := selectionDiff(m.initial[i].selected, state.selected)
			staged = len(add) + len(remove)
		}
		_, _ = fmt.Fprintf(&builder, "%s%s (%d available, %d installed, %d staged)\n", prefix, pickTypeLabel(state.typ), len(state.available), len(state.selected), staged)
	}
	builder.WriteString("Enter selects type, a/r opens review, s/m/i/p jumps, q/Esc cancels\n")
	return builder.String()
}

func (m *pickPickerModel) moveType(delta int) {
	m.typeCursor += delta
	if m.typeCursor < 0 {
		m.typeCursor = 0
	}
	if m.typeCursor >= len(m.types) {
		m.typeCursor = len(m.types) - 1
	}
}

func (m *pickPickerModel) focusType(typ LibraryType) {
	m.typeCursor = pickTypeIndex(m.types, typ)
}

func (m pickPickerModel) currentType() LibraryType {
	if m.typeCursor < 0 || m.typeCursor >= len(m.types) {
		return LibraryTypeSkill
	}
	return m.types[m.typeCursor].typ
}

func (m pickPickerModel) currentState() pickTypeState {
	if m.typeCursor < 0 || m.typeCursor >= len(m.types) {
		return pickTypeState{typ: LibraryTypeSkill}
	}
	return m.types[m.typeCursor]
}
func (m *pickPickerModel) saveCurrentItems() {
	if m.typeCursor < 0 || m.typeCursor >= len(m.types) {
		return
	}
	m.types[m.typeCursor].selected = m.items.selectedSkills()
}

func (m pickPickerModel) itemModel() skillPickerModel {
	state := m.currentState()
	items := newSkillPickerModelWithMeta(state.available, state.selected, state.missing, state.badges)
	items.overwrite = m.overwrite
	return items
}

func pickTypeIndex(states []pickTypeState, typ LibraryType) int {
	for i, state := range states {
		if state.typ == typ {
			return i
		}
	}
	return 0
}

func pickStateByType(states []pickTypeState, typ LibraryType) (pickTypeState, bool) {
	for _, state := range states {
		if state.typ == typ {
			return state, true
		}
	}
	return pickTypeState{}, false
}

func selectionDiff(previous []string, next []string) ([]string, []string) {
	previousSet := make(map[string]struct{}, len(previous))
	for _, name := range normalizeStringSlice(previous) {
		previousSet[name] = struct{}{}
	}
	nextSet := make(map[string]struct{}, len(next))
	for _, name := range normalizeStringSlice(next) {
		nextSet[name] = struct{}{}
	}

	add := make([]string, 0)
	for name := range nextSet {
		if _, ok := previousSet[name]; !ok {
			add = append(add, name)
		}
	}
	remove := make([]string, 0)
	for name := range previousSet {
		if _, ok := nextSet[name]; !ok {
			remove = append(remove, name)
		}
	}
	return normalizeStringSlice(add), normalizeStringSlice(remove)
}

func catalogEntryNames(entries []CatalogEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name)
	}
	return normalizeStringSlice(names)
}

func pickLibraryTypes() []LibraryType {
	return []LibraryType{LibraryTypeSkill, LibraryTypePlugin, LibraryTypeMCP, LibraryTypeInstruction}
}

func pickTypeLabel(typ LibraryType) string {
	switch typ {
	case LibraryTypeSkill:
		return "Skills"
	case LibraryTypePlugin:
		return "Plugins"
	case LibraryTypeMCP:
		return "MCP Servers"
	case LibraryTypeInstruction:
		return "Instructions"
	default:
		return string(typ)
	}
}

type skillPickerModel struct {
	skills         []string
	selected       map[string]bool
	missing        map[string]bool
	overwrite      bool
	badges         map[string]string
	categories     []string
	tree           *categoryNode
	categoryPath   []string
	categoryCursor int
	skillCursor    int
	searchCursor   int
	focusedPane    skillPickerPane
	filter         string
	searchMode     bool
	confirmed      bool
	cancelled      bool
}

// categoryNode is a node in the tree derived from skill-name path segments.
// children maps a subcategory segment to its node; skills holds the full names
// of skills that live directly at this node's level.
type categoryNode struct {
	children map[string]*categoryNode
	skills   []string
}

// buildCategoryTree groups skill names by their path segments. A skill
// "a/b/leaf" registers "leaf" as an immediate skill of node a/b and ensures
// category nodes a and a/b exist. A flat skill "docker" becomes an immediate
// skill of the root (surfaced only under "All").
func buildCategoryTree(skills []string) *categoryNode {
	root := &categoryNode{children: map[string]*categoryNode{}}
	for _, skill := range skills {
		segs := strings.Split(skill, "/")
		node := root
		for _, seg := range segs[:len(segs)-1] {
			child, ok := node.children[seg]
			if !ok {
				child = &categoryNode{children: map[string]*categoryNode{}}
				node.children[seg] = child
			}
			node = child
		}
		node.skills = append(node.skills, skill)
	}
	return root
}

func (n *categoryNode) nodeAt(path []string) *categoryNode {
	cur := n
	for _, seg := range path {
		next, ok := cur.children[seg]
		if !ok {
			return nil
		}
		cur = next
	}
	return cur
}

// subcategoryNames returns the sorted child-category names at path.
func (n *categoryNode) subcategoryNames(path []string) []string {
	node := n.nodeAt(path)
	if node == nil {
		return nil
	}
	names := make([]string, 0, len(node.children))
	for name := range node.children {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// immediateSkills returns the sorted skill names that live directly at path.
func (n *categoryNode) immediateSkills(path []string) []string {
	node := n.nodeAt(path)
	if node == nil {
		return nil
	}
	out := append([]string{}, node.skills...)
	sort.Strings(out)
	return out
}

func newSkillPickerModel(skills []string, selected []string) skillPickerModel {
	return newSkillPickerModelWithMeta(skills, selected, nil, nil)
}

func newSkillPickerModelWithMeta(skills []string, selected []string, missing []string, badges map[string]string) skillPickerModel {
	available := make(map[string]struct{}, len(skills))
	for _, skill := range skills {
		available[skill] = struct{}{}
	}
	missingSet := make(map[string]bool, len(missing))
	for _, name := range missing {
		missingSet[name] = true
		if _, ok := available[name]; !ok {
			available[name] = struct{}{}
		}
	}
	all := append([]string{}, skills...)
	for _, name := range missing {
		if !slices.Contains(all, name) {
			all = append(all, name)
		}
	}
	selection := make(map[string]bool, len(selected))
	for _, skill := range selected {
		if _, ok := available[skill]; ok {
			selection[skill] = true
		}
	}
	tree := buildCategoryTree(all)
	return skillPickerModel{
		skills:      all,
		selected:    selection,
		missing:     missingSet,
		badges:      badges,
		tree:        tree,
		categories:  categoryPaneEntries(tree.subcategoryNames(nil)),
		focusedPane: skillPickerSkillsPane,
	}
}

func categoryPaneEntries(categories []string) []string {
	entries := make([]string, 0, len(categories)+1)
	entries = append(entries, skillPickerAllCategory)
	if len(categories) == 0 {
		return entries
	}
	return append(entries, categories...)
}

func (m skillPickerModel) Init() tea.Cmd {
	return nil
}

func (m skillPickerModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return m, nil
	}

	switch key.Type {
	case tea.KeyCtrlC:
		m.cancelled = true
		return m, tea.Quit
	case tea.KeyEsc:
		if m.searchMode {
			m.searchMode = false
			m.filter = ""
			m.searchCursor = 0
			return m, nil
		}
		m.cancelled = true
		return m, tea.Quit
	case tea.KeyEnter:
		m.confirmed = true
		return m, tea.Quit
	case tea.KeyLeft:
		if m.searchMode {
			break
		}
		if m.focusedPane == skillPickerCategoriesPane && len(m.categoryPath) > 0 {
			m.categoryPath = m.categoryPath[:len(m.categoryPath)-1]
			m.categories = m.categoriesForPath()
			m.categoryCursor = 0
			m.skillCursor = 0
			break
		}
		m.focusedPane = skillPickerCategoriesPane
	case tea.KeyRight:
		if m.searchMode {
			break
		}
		if m.focusedPane == skillPickerCategoriesPane && m.selectedCategoryHasChildren() {
			m.categoryPath = append(m.categoryPath, m.selectedCategory())
			m.categories = m.categoriesForPath()
			m.categoryCursor = 0
			m.skillCursor = 0
			break
		}
		m.focusedPane = skillPickerSkillsPane
	case tea.KeyUp:
		m.move(-1)
	case tea.KeyDown:
		m.move(1)
	case tea.KeyBackspace:
		if m.searchMode && m.filter != "" {
			m.filter = m.filter[:len(m.filter)-1]
			m.clampCursor()
		}
	case tea.KeySpace:
		m.toggleCurrent()
	case tea.KeyRunes:
		switch key.String() {
		case "/":
			if m.searchMode {
				m.filter += key.String()
				m.clampCursor()
				break
			}
			m.searchMode = true
			m.filter = ""
			m.searchCursor = 0
		case "q":
			if m.searchMode {
				m.filter += key.String()
				m.clampCursor()
				break
			}
			m.cancelled = true
			return m, tea.Quit
		case "j":
			if m.searchMode {
				m.filter += key.String()
				m.clampCursor()
				break
			}
			m.move(1)
		case "k":
			if m.searchMode {
				m.filter += key.String()
				m.clampCursor()
				break
			}
			m.move(-1)
		default:
			if m.searchMode {
				m.filter += key.String()
				m.clampCursor()
			}
		}
	}

	return m, nil
}

func (m skillPickerModel) View() string {
	visible := m.visibleSkills()
	var builder strings.Builder
	_, _ = fmt.Fprintf(&builder, "Select skills (%d selected)\n", len(m.selectedSkills()))
	if m.searchMode {
		builder.WriteString("/" + m.filter + "\n")
		for _, line := range m.searchPaneLines(visible) {
			builder.WriteString(line + "\n")
		}
		builder.WriteString("Enter confirms, space toggles, Esc returns to browse\n")
		return builder.String()
	}
	if breadcrumb := m.categoryBreadcrumb(); breadcrumb != "" {
		builder.WriteString(breadcrumb + "\n")
	}

	categoryLines := m.categoryPaneLines()
	skillLines := m.skillPaneLines(visible)
	maxLines := len(categoryLines)
	if len(skillLines) > maxLines {
		maxLines = len(skillLines)
	}

	builder.WriteString("Categories                 Skills\n")
	for i := range maxLines {
		category := ""
		if i < len(categoryLines) {
			category = categoryLines[i]
		}
		skill := ""
		if i < len(skillLines) {
			skill = skillLines[i]
		}
		_, _ = fmt.Fprintf(&builder, "%-26s %s\n", category, skill)
	}
	builder.WriteString("Left/right changes pane, enter confirms, space toggles, / searches, q/Esc cancels\n")
	return builder.String()
}

func (m *skillPickerModel) move(delta int) {
	if m.searchMode {
		visible := m.visibleSkills()
		if len(visible) == 0 {
			m.searchCursor = 0
			return
		}
		m.searchCursor += delta
		m.clampCursor()
		return
	}

	if m.focusedPane == skillPickerCategoriesPane {
		previous := m.categoryCursor
		m.categoryCursor += delta
		if m.categoryCursor < 0 {
			m.categoryCursor = 0
		}
		if m.categoryCursor >= len(m.categories) {
			m.categoryCursor = len(m.categories) - 1
		}
		if m.categoryCursor != previous {
			m.skillCursor = 0
		}
		return
	}

	visible := m.visibleSkills()
	if len(visible) == 0 {
		m.skillCursor = 0
		return
	}
	m.skillCursor += delta
	m.clampCursor()
}

func (m *skillPickerModel) clampCursor() {
	visible := m.visibleSkills()
	if len(visible) == 0 {
		if m.searchMode {
			m.searchCursor = 0
			return
		}
		m.skillCursor = 0
		return
	}
	if m.searchMode {
		if m.searchCursor < 0 {
			m.searchCursor = 0
		}
		if m.searchCursor >= len(visible) {
			m.searchCursor = len(visible) - 1
		}
		return
	}
	if m.skillCursor < 0 {
		m.skillCursor = 0
	}
	if m.skillCursor >= len(visible) {
		m.skillCursor = len(visible) - 1
	}
}

func (m *skillPickerModel) toggleCurrent() {
	if !m.searchMode && m.focusedPane != skillPickerSkillsPane {
		return
	}
	visible := m.visibleSkills()
	if len(visible) == 0 {
		return
	}
	cursor := m.skillCursor
	if m.searchMode {
		cursor = m.searchCursor
	}
	skill := visible[cursor]
	if m.overwrite && m.missing[skill] {
		return
	}
	m.selected[skill] = !m.selected[skill]
	if !m.selected[skill] {
		delete(m.selected, skill)
	}
}

func (m skillPickerModel) categoryPaneLines() []string {
	lines := make([]string, 0, len(m.categories))
	for i, category := range m.categories {
		prefix := "  "
		if m.focusedPane == skillPickerCategoriesPane && i == m.categoryCursor {
			prefix = "> "
		}
		lines = append(lines, prefix+category)
	}
	return lines
}

func (m skillPickerModel) skillPaneLines(visible []string) []string {
	if len(visible) == 0 {
		return []string{"No matching skills"}
	}

	start := 0
	if m.skillCursor >= skillPickerPageSize {
		start = m.skillCursor - skillPickerPageSize + 1
	}
	end := start + skillPickerPageSize
	if end > len(visible) {
		end = len(visible)
	}

	lines := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		prefix := "  "
		if m.focusedPane == skillPickerSkillsPane && i == m.skillCursor {
			prefix = "> "
		}
		marker := "[ ]"
		if m.selected[visible[i]] {
			marker = "[✓]"
		}
		label := visible[i]
		if m.missing[visible[i]] {
			label += " [missing from library]"
		} else if badge, ok := m.badges[visible[i]]; ok {
			label += " (" + badge + ")"
		}
		lines = append(lines, prefix+marker+" "+label)
	}
	return lines
}

func (m skillPickerModel) searchPaneLines(visible []string) []string {
	if len(visible) == 0 {
		return []string{"No matching skills"}
	}
	start := 0
	if m.searchCursor >= skillPickerPageSize {
		start = m.searchCursor - skillPickerPageSize + 1
	}
	end := start + skillPickerPageSize
	if end > len(visible) {
		end = len(visible)
	}
	lines := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		prefix := "  "
		if i == m.searchCursor {
			prefix = "> "
		}
		marker := "[ ]"
		if m.selected[visible[i]] {
			marker = "[✓]"
		}
		label := visible[i]
		if m.missing[visible[i]] {
			label += " [missing from library]"
		} else if badge, ok := m.badges[visible[i]]; ok {
			label += " (" + badge + ")"
		}
		lines = append(lines, prefix+marker+" "+label)
	}
	return lines
}

func (m skillPickerModel) visibleSkills() []string {
	if m.searchMode {
		return fuzzyFilterSkills(m.skills, m.filter)
	}
	return m.visibleCategorySkills()
}

func (m skillPickerModel) visibleCategorySkills() []string {
	category := m.selectedCategory()
	if category == "" {
		return m.skillsUnderPath(m.categoryPath)
	}
	if m.selectedCategoryIsSynthetic() {
		if len(m.categoryPath) == 0 {
			return m.skillsUnderPath(m.categoryPath)
		}
		return m.tree.immediateSkills(m.categoryPath)
	}
	path := append(append([]string{}, m.categoryPath...), category)
	return m.tree.immediateSkills(path)
}

// skillsUnderPath returns the skills that live at path or in any descendant
// category beneath it, preserving the original skill ordering. An empty path
// returns every skill.
func (m skillPickerModel) skillsUnderPath(path []string) []string {
	if len(path) == 0 {
		return append([]string{}, m.skills...)
	}
	prefix := strings.Join(path, "/") + "/"
	out := make([]string, 0, len(m.skills))
	for _, skill := range m.skills {
		if strings.HasPrefix(skill, prefix) {
			out = append(out, skill)
		}
	}
	return out
}

func (m skillPickerModel) selectedCategory() string {
	if m.categoryCursor < 0 || m.categoryCursor >= len(m.categories) {
		return ""
	}
	return m.categories[m.categoryCursor]
}

func (m skillPickerModel) selectedCategoryHasChildren() bool {
	category := m.selectedCategory()
	if category == "" || m.selectedCategoryIsSynthetic() {
		return false
	}
	path := append(append([]string{}, m.categoryPath...), category)
	node := m.tree.nodeAt(path)
	if node == nil {
		return false
	}
	return len(node.children) > 0
}

func (m skillPickerModel) selectedCategoryIsSynthetic() bool {
	if m.categoryCursor != 0 {
		return false
	}
	if len(m.categoryPath) == 0 {
		return true
	}
	return len(m.tree.immediateSkills(m.categoryPath)) > 0
}

func (m skillPickerModel) categoriesForPath() []string {
	subs := m.tree.subcategoryNames(m.categoryPath)
	if len(m.categoryPath) == 0 {
		return categoryPaneEntries(subs)
	}
	if len(m.tree.immediateSkills(m.categoryPath)) == 0 {
		return subs
	}
	return append([]string{skillPickerUnclassifiedCategory}, subs...)
}

func (m skillPickerModel) categoryBreadcrumb() string {
	if len(m.categoryPath) == 0 {
		return ""
	}
	return strings.Join(m.categoryPath, " > ")
}

func skillInSelectedCategory(categories map[string][]string, selectedCategory string, skillName string) bool {
	for category, skills := range categories {
		if category != selectedCategory && !strings.HasPrefix(category, selectedCategory+"/") {
			continue
		}
		for _, skill := range skills {
			if skill == skillName {
				return true
			}
		}
	}
	return false
}

func (m skillPickerModel) selectedSkills() []string {
	skills := make([]string, 0, len(m.selected))
	for skill := range m.selected {
		skills = append(skills, skill)
	}
	return normalizeSkills(skills)
}

func fuzzyFilterSkills(skills []string, filter string) []string {
	filter = strings.ToLower(strings.TrimSpace(filter))
	if filter == "" {
		return append([]string{}, skills...)
	}

	filtered := make([]string, 0, len(skills))
	for _, skill := range skills {
		if fuzzyMatches(strings.ToLower(skill), filter) {
			filtered = append(filtered, skill)
		}
	}
	return filtered
}

func fuzzyMatches(value string, filter string) bool {
	next := 0
	for _, char := range value {
		if next < len(filter) && char == rune(filter[next]) {
			next++
		}
	}
	return next == len(filter)
}
