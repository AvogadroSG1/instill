package instill

import (
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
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
	Targets     []string
	TargetsSet  bool
	Stdin       *os.File
	Stdout      io.Writer
	Stderr      io.Writer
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
	if err := EnsureAPM(opts.Runner); err != nil {
		return err
	}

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
	states, typ, confirmed, err := runPickPickerProgram(states, opts.InitialType, opts.Overwrite, opts.Project.Root, opts.Stdin, output)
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
		})
	}

	state, ok := pickStateByType(states, typ)
	if !ok {
		return NewExitError(ExitGeneral, "error: invalid library type: "+string(typ))
	}
	previous, ok := pickStateByType(originalStates, typ)
	if !ok {
		return NewExitError(ExitGeneral, "error: invalid library type: "+string(typ))
	}
	selected := preserveHiddenSelections(previous.available, previous.selected, state.selected)
	add, remove := selectionDiff(previous.selected, selected)
	if len(add) == 0 && len(remove) == 0 {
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
		Add:         add,
		Remove:      remove,
		Type:        typ,
		Targets:     opts.Targets,
		TargetsSet:  opts.TargetsSet,
		Runner:      opts.Runner,
		Stdout:      opts.Stdout,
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
	})
}

type pickTypeState struct {
	typ       LibraryType
	available []string
	selected  []string
}

type pickPickerModel struct {
	root       string
	types      []pickTypeState
	typeCursor int
	active     bool
	overwrite  bool
	items      skillPickerModel
	confirmed  bool
	cancelled  bool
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

func runPickPickerProgram(states []pickTypeState, initialType LibraryType, overwrite bool, root string, stdin *os.File, output io.Writer) ([]pickTypeState, LibraryType, bool, error) {
	program := tea.NewProgram(
		newPickPickerModel(states, initialType, overwrite, root),
		tea.WithInput(stdin),
		tea.WithOutput(output),
	)
	finalModel, err := program.Run()
	if err != nil {
		return nil, "", false, err
	}

	model, ok := finalModel.(pickPickerModel)
	if !ok || !model.confirmed {
		return nil, "", false, nil
	}
	model.saveCurrentItems()
	return model.types, model.currentType(), true, nil
}

func loadPickTypeStates(project Project, libraryPath string) ([]pickTypeState, error) {
	manifest, err := ReadAPMManifest(project.ManifestPath)
	if err != nil {
		if _, statErr := os.Stat(project.ManifestPath); statErr != nil && os.IsNotExist(statErr) {
			manifest = APMManifest{}
		} else {
			return nil, err
		}
	}

	skills, plugins, err := loadTypedPackageCatalogs(libraryPath)
	if err != nil {
		return nil, err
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
		states = append(states, pickTypeState{
			typ:       typ,
			available: available,
			selected:  selected,
		})
	}
	return states, nil
}

func currentProjectTypeSelection(project Project, libraryPath string, typ LibraryType, manifest APMManifest, entries []CatalogEntry) ([]string, error) {
	switch typ {
	case LibraryTypeSkill:
		return ownedDependencyNames(manifest.Dependencies.APM, libraryPath, typ, entries), nil
	case LibraryTypePlugin:
		return ownedDependencyNames(manifest.Dependencies.APM, libraryPath, typ, entries), nil
	case LibraryTypeMCP:
		selected := make([]string, 0, len(manifest.Dependencies.MCP))
		for _, dependency := range manifest.Dependencies.MCP {
			selected = append(selected, dependency.Name)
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
	if overwrite {
		for i := range normalized {
			normalized[i].selected = slices.Clone(normalized[i].available)
		}
	}
	cursor := pickTypeIndex(normalized, initialType)
	model := pickPickerModel{
		root:       root,
		types:      normalized,
		typeCursor: cursor,
		overwrite:  overwrite,
	}
	model.items = model.itemModel()
	return model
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

	if m.active {
		switch key.Type {
		case tea.KeyCtrlC:
			m.cancelled = true
			return m, tea.Quit
		case tea.KeyTab:
			if m.overwrite {
				m.saveCurrentItems()
				m.active = false
				return m, nil
			}
		case tea.KeyRunes:
			if m.overwrite && !m.items.searchMode && key.String() == "a" {
				m.saveCurrentItems()
				m.confirmed = true
				return m, tea.Quit
			}
		}
		updated, cmd := m.items.Update(msg)
		m.items = updated.(skillPickerModel)
		if m.items.confirmed {
			m.saveCurrentItems()
			m.confirmed = true
		}
		if m.items.cancelled {
			m.cancelled = true
		}
		return m, cmd
	}

	switch key.Type {
	case tea.KeyCtrlC, tea.KeyEsc:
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
			m.cancelled = true
			return m, tea.Quit
		case "a":
			if m.overwrite {
				m.confirmed = true
				return m, tea.Quit
			}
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
		}
	}

	return m, nil
}

func (m pickPickerModel) View() string {
	var builder strings.Builder
	if m.root != "" {
		builder.WriteString("Project: " + m.root + "\n")
	}
	if m.overwrite {
		builder.WriteString("WARNING: overwrite replaces the complete project selection. Package/MCP declarations and project Skill/Plugin/MCP/agent/command/rule/hook content not represented by the selection will be removed.\n")
	}
	if m.active {
		builder.WriteString(pickTypeLabel(m.currentType()) + "\n")
		builder.WriteString(m.items.View())
		builder.WriteString("a applies selection\n")
		if m.overwrite {
			builder.WriteString("Tab saves this type and returns to the type menu\n")
		}
		return builder.String()
	}

	builder.WriteString("Pick library type\n")
	for i, state := range m.types {
		prefix := "  "
		if i == m.typeCursor {
			prefix = "▶ "
		}
		_, _ = fmt.Fprintf(&builder, "%s%s (%d available, %d installed)\n", prefix, pickTypeLabel(state.typ), len(state.available), len(state.selected))
	}
	builder.WriteString("Enter selects type, s/m/i/p jumps, q/Esc cancels\n")
	if m.overwrite {
		builder.WriteString("a applies the complete selection\n")
	}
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
	return newSkillPickerModel(state.available, state.selected)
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

func preserveHiddenSelections(available []string, previous []string, selected []string) []string {
	availableSet := make(map[string]struct{}, len(available))
	for _, name := range normalizeStringSlice(available) {
		availableSet[name] = struct{}{}
	}
	next := append([]string{}, selected...)
	for _, name := range normalizeStringSlice(previous) {
		if _, visible := availableSet[name]; visible {
			continue
		}
		next = append(next, name)
	}
	return normalizeStringSlice(next)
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
	available := make(map[string]struct{}, len(skills))
	for _, skill := range skills {
		available[skill] = struct{}{}
	}
	selection := make(map[string]bool, len(selected))
	for _, skill := range selected {
		if _, ok := available[skill]; ok {
			selection[skill] = true
		}
	}
	tree := buildCategoryTree(skills)
	return skillPickerModel{
		skills:      append([]string{}, skills...),
		selected:    selection,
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
		lines = append(lines, prefix+marker+" "+visible[i])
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
		lines = append(lines, prefix+marker+" "+visible[i])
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
