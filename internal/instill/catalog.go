package instill

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

type LibraryType string

const (
	LibraryTypeSkill       LibraryType = "skill"
	LibraryTypePlugin      LibraryType = "plugin"
	LibraryTypeMCP         LibraryType = "mcp"
	LibraryTypeInstruction LibraryType = "instruction"
	LibraryTypePrompt      LibraryType = "prompt"
)

// ValidateLibraryType reports whether typ is a supported library type.
// Prompt was retired: model prompts as skills instead.
func ValidateLibraryType(typ LibraryType) error {
	switch typ {
	case LibraryTypeSkill, LibraryTypePlugin, LibraryTypeMCP, LibraryTypeInstruction:
		return nil
	case LibraryTypePrompt:
		return NewExitError(ExitGeneral, "error: library type prompt has been retired; model prompts as skills instead")
	default:
		return NewExitError(ExitGeneral, "error: invalid library type: "+string(typ))
	}
}

const localExternalSource = "local"

type CatalogEntry struct {
	Type              LibraryType
	Name              string
	Category          string
	Path              string
	Transport         string
	Command           string
	Args              []string
	URL               string
	Env               []string
	Headers           []string
	ApplyTo           string
	Description       string
	DefaultEnabled    *bool
	Source            string
	Repository        string
	Ref               string
	MarketplaceFormat PluginMarketplaceFormat
	// RefTracking records how a git pin was chosen at add time: "fixed" for a
	// literal tag or 40-character SHA, "branch" for a branch name. Empty is
	// the branch-tracking default. A fixed pin is a no-op for update unless
	// UpdateOptions.Ref is explicitly passed.
	RefTracking string
}

func matchCatalogEntryForLocalDependency(libraryPath string, typ LibraryType, localPath string, catalog []CatalogEntry) (CatalogEntry, bool) {
	var typeDir string
	switch typ {
	case LibraryTypeSkill:
		typeDir = "skills"
	case LibraryTypePlugin:
		typeDir = "plugins"
	default:
		return CatalogEntry{}, false
	}

	typeRoot := filepath.Clean(filepath.Join(libraryPath, typeDir))
	expandedLocal := filepath.Clean(expandPathLeadingHome(localPath))
	cleanLocal := filepath.Clean(localPath)
	candidates := localRelativeCandidates(libraryPath, typ, localPath)

	var (
		exact, exactRel, suffix, leaf, rootCandidate                          CatalogEntry
		exactCount, exactRelCount, suffixCount, leafCount, rootCandidateCount int
	)

	for _, entry := range catalog {
		if entry.Type != typ || entry.Source == "git" {
			continue
		}

		var canonicalPath string
		switch typ {
		case LibraryTypeSkill:
			canonicalPath = filepath.Clean(skillDependencyPath(libraryPath, entry))
		case LibraryTypePlugin:
			canonicalPath = filepath.Clean(pluginDependencyPath(libraryPath, entry))
		}
		if entry.Source == localExternalSource {
			if cleanLocal == canonicalPath || expandedLocal == canonicalPath {
				exact = entry
				exactCount++
			}
			continue
		}
		if canonicalPath != typeRoot && !isUnderDir(typeRoot, canonicalPath) {
			continue
		}
		rootCandidate = entry
		rootCandidateCount++
		canonicalRelative, err := filepath.Rel(typeRoot, canonicalPath)
		if err != nil {
			continue
		}

		// 1. Exact match (with or without home expansion)
		if cleanLocal == canonicalPath || expandedLocal == canonicalPath {
			exact = entry
			exactCount++
			continue
		}

		// 2. Exact relative path match against candidate relative paths
		matchedExactRel := false
		for _, cand := range candidates {
			if filepath.Clean(cand) == filepath.Clean(canonicalRelative) {
				exactRel = entry
				exactRelCount++
				matchedExactRel = true
				break
			}
		}
		if matchedExactRel {
			continue
		}

		// 3. Trailing segments match (>= 2 common trailing segments)
		maxTrailing := 0
		for _, cand := range candidates {
			if t := commonTrailingPathSegments(cand, canonicalRelative); t > maxTrailing {
				maxTrailing = t
			}
		}
		if maxTrailing >= 2 {
			suffix = entry
			suffixCount++
			continue
		}

		// 4. Leaf match (single segment base name)
		if len(candidates) > 0 {
			for _, cand := range candidates {
				if filepath.Base(cand) == filepath.Base(canonicalRelative) {
					leaf = entry
					leafCount++
					break
				}
			}
		}
	}

	if exactCount == 1 {
		return exact, true
	}
	if exactCount > 1 {
		return CatalogEntry{}, false
	}
	if exactRelCount == 1 {
		return exactRel, true
	}
	if exactRelCount > 1 {
		return CatalogEntry{}, false
	}
	if cleanLocal == typeRoot || expandedLocal == typeRoot {
		if rootCandidateCount != 1 {
			return CatalogEntry{}, false
		}
		hasMarker, err := catalogRootMarkerExists(typeRoot, typ)
		if err != nil || hasMarker {
			return CatalogEntry{}, false
		}
		return rootCandidate, true
	}
	if suffixCount == 1 {
		return suffix, true
	}
	if suffixCount > 1 {
		return CatalogEntry{}, false
	}
	if leafCount == 1 {
		return leaf, true
	}
	return CatalogEntry{}, false
}

func localRelativeCandidates(libraryPath string, typ LibraryType, localPath string) []string {
	var typeDir string
	switch typ {
	case LibraryTypeSkill:
		typeDir = "skills"
	case LibraryTypePlugin:
		typeDir = "plugins"
	default:
		return nil
	}

	typeRoot := filepath.Clean(filepath.Join(libraryPath, typeDir))
	expandedLocal := filepath.Clean(expandPathLeadingHome(localPath))
	cleanLocal := filepath.Clean(localPath)

	var candidates []string
	seen := make(map[string]struct{})
	addCandidate := func(rel string) {
		rel = filepath.Clean(rel)
		if rel == "." || rel == "" || strings.HasPrefix(rel, "..") {
			return
		}
		if _, ok := seen[rel]; !ok {
			seen[rel] = struct{}{}
			candidates = append(candidates, rel)
		}
	}

	for _, path := range []string{cleanLocal, expandedLocal} {
		if isUnderDir(typeRoot, path) {
			if rel, err := filepath.Rel(typeRoot, path); err == nil {
				addCandidate(rel)
			}
		}
		slashPath := filepath.ToSlash(path)
		marker := "/" + typeDir + "/"
		idx := strings.Index(slashPath, marker)
		for idx != -1 {
			rel := slashPath[idx+len(marker):]
			addCandidate(filepath.FromSlash(rel))
			nextIdx := strings.Index(slashPath[idx+len(marker):], marker)
			if nextIdx == -1 {
				break
			}
			idx += len(marker) + nextIdx
		}
		if strings.HasPrefix(slashPath, typeDir+"/") {
			addCandidate(filepath.FromSlash(strings.TrimPrefix(slashPath, typeDir+"/")))
		}
	}
	return candidates
}

func expandPathLeadingHome(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.Getenv("HOME")
	}
	if home != "" {
		if path == "~" || path == "$HOME" || path == "${HOME}" {
			return home
		}
		if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, "~\\") {
			return filepath.Join(home, path[2:])
		}
		if strings.HasPrefix(path, "$HOME/") || strings.HasPrefix(path, "$HOME\\") {
			return filepath.Join(home, path[6:])
		}
		if strings.HasPrefix(path, "${HOME}/") || strings.HasPrefix(path, "${HOME}\\") {
			return filepath.Join(home, path[8:])
		}
	}
	return path
}

func catalogRootMarkerExists(typeRoot string, typ LibraryType) (bool, error) {
	markers := []string{catalogMarkerFileName(typ)}
	if typ == LibraryTypePlugin {
		markers = []string{
			"plugin.json",
			filepath.Join(".claude-plugin", "plugin.json"),
			filepath.Join(".codex-plugin", "plugin.json"),
		}
	}
	for _, marker := range markers {
		if _, err := os.Stat(filepath.Join(typeRoot, marker)); err == nil {
			return true, nil
		} else if !os.IsNotExist(err) {
			return false, err
		}
	}
	return false, nil
}

func commonTrailingPathSegments(first, second string) int {
	firstSegments := strings.Split(filepath.ToSlash(filepath.Clean(first)), "/")
	secondSegments := strings.Split(filepath.ToSlash(filepath.Clean(second)), "/")

	matched := 0
	for i, j := len(firstSegments)-1, len(secondSegments)-1; i >= 0 && j >= 0; i, j = i-1, j-1 {
		if firstSegments[i] != secondSegments[j] {
			break
		}
		matched++
	}
	return matched
}

// loadCatalogUnvalidated parses a catalog CSV without entry validation, so
// callers can report retired or otherwise unsupported rows with their own
// error. Structural problems (unreadable file, bad CSV, invalid header,
// unparsable row) still error.
func loadCatalogUnvalidated(root string, typ LibraryType) ([]CatalogEntry, error) {
	path, headers, err := catalogFileSpecResolved(root, typ)
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(path) //nolint:gosec // Catalog path is resolved under the selected library root.
	if err != nil {
		if os.IsNotExist(err) {
			return []CatalogEntry{}, nil
		}
		return nil, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot read catalog: %v", err))
	}

	reader := csv.NewReader(bytes.NewReader(data))
	reader.FieldsPerRecord = -1
	rows, err := reader.ReadAll()
	if err != nil {
		return nil, NewExitError(ExitGeneral, fmt.Sprintf("error: malformed catalog: %v", err))
	}
	if len(rows) == 0 {
		return []CatalogEntry{}, nil
	}
	if !catalogHeadersValid(typ, rows[0], headers) {
		return nil, NewExitError(ExitGeneral, "error: malformed catalog: invalid header")
	}

	entries := make([]CatalogEntry, 0, max(0, len(rows)-1))
	for _, row := range rows[1:] {
		entry, err := parseCatalogRow(typ, row)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}

	sortCatalogEntries(entries)
	return entries, nil
}

func LoadCatalog(root string, typ LibraryType) ([]CatalogEntry, error) {
	emitMutationTestEvent("dependent-read:catalog:" + string(typ))
	entries, err := loadCatalogUnvalidated(root, typ)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if err := validateCatalogEntry(root, entry); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func catalogExists(root string, typ LibraryType) (bool, error) {
	path, _, err := catalogFileSpecResolved(root, typ)
	if err != nil {
		return false, err
	}

	info, err := os.Stat(path) //nolint:gosec // Catalog path is resolved under the selected library root.
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot read catalog: %v", err))
	}
	return !info.IsDir(), nil
}

func WriteCatalog(root string, typ LibraryType, entries []CatalogEntry) error {
	return withRootLocks(context.Background(), []string{root}, func(ctx context.Context, held *heldLocks) error {
		return writeCatalogLocked(ctx, held, root, typ, entries)
	})
}

func writeCatalogLocked(ctx context.Context, held *heldLocks, root string, typ LibraryType, entries []CatalogEntry) error {
	if err := held.requireContext(ctx, root); err != nil {
		return err
	}
	return writeCatalogRawLocked(ctx, held, root, typ, entries)
}

func writeCatalogRawLocked(ctx context.Context, held *heldLocks, root string, typ LibraryType, entries []CatalogEntry) error {
	if err := held.requireContext(ctx, root); err != nil {
		return err
	}
	path, headers, err := catalogFileSpec(root, typ)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot write catalog: %v", err))
	}

	normalized := append([]CatalogEntry{}, entries...)
	for i := range normalized {
		normalized[i].Type = typ
		if err := validateCatalogEntry(root, normalized[i]); err != nil {
			return err
		}
	}
	sortCatalogEntries(normalized)

	var buf bytes.Buffer
	writer := csv.NewWriter(&buf)
	if err := writer.Write(headers); err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot write catalog: %v", err))
	}
	for _, entry := range normalized {
		if err := writer.Write(formatCatalogRow(entry)); err != nil {
			return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot write catalog: %v", err))
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot write catalog: %v", err))
	}

	if err := writeFileAtomic(path, buf.Bytes(), 0o644); err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot write catalog: %v", err))
	}
	// Keep the singular <type>/catalog.csv alias byte-identical for
	// skill/plugin catalogs so readers using either directory name
	// observe the same catalog. The plural path remains canonical.
	if typ == LibraryTypeSkill || typ == LibraryTypePlugin {
		alt := filepath.Join(root, string(typ), "catalog.csv")
		if alt != path {
			if err := os.MkdirAll(filepath.Dir(alt), 0o750); err != nil { //nolint:gosec // Alias path is derived from the selected library root.
				return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot write catalog: %v", err))
			}
			if err := writeFileAtomic(alt, buf.Bytes(), 0o644); err != nil {
				return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot write catalog: %v", err))
			}
		}
	}
	return nil
}

func ScanLibrary(root string, stdout io.Writer) error {
	return withRootLocks(context.Background(), []string{root}, func(ctx context.Context, held *heldLocks) error {
		return scanLibraryTypesLocked(ctx, held, root, stdout, []LibraryType{LibraryTypeSkill, LibraryTypePlugin, LibraryTypeMCP, LibraryTypeInstruction})
	})
}

// ScanLibraryType rebuilds one typed catalog without changing other catalog files.
func ScanLibraryType(root string, typ LibraryType, stdout io.Writer) error {
	return withRootLocks(context.Background(), []string{root}, func(ctx context.Context, held *heldLocks) error {
		return scanLibraryTypesLocked(ctx, held, root, stdout, []LibraryType{typ})
	})
}

func scanLibraryTypesLocked(ctx context.Context, held *heldLocks, root string, stdout io.Writer, types []LibraryType) error {
	if err := held.requireContext(ctx, root); err != nil {
		return err
	}
	if stdout == nil {
		stdout = io.Discard
	}

	for _, typ := range types {
		hadCatalog, err := catalogExists(root, typ)
		if err != nil {
			return err
		}

		existing, err := LoadCatalog(root, typ)
		if err != nil {
			return err
		}

		discovered, err := discoverCatalogEntries(root, typ)
		if err != nil {
			return err
		}

		existingByName := make(map[string]CatalogEntry, len(existing))
		existingByPath := make(map[string]CatalogEntry, len(existing))
		for _, entry := range existing {
			existingByName[entry.Name] = entry
			if strings.TrimSpace(entry.Path) != "" {
				existingByPath[entry.Path] = entry
			}
		}

		merged := make([]CatalogEntry, 0, len(discovered)+len(existing))
		preservedNames := make(map[string]struct{}, len(discovered))
		for _, entry := range discovered {
			current, ok := existingByName[entry.Name]
			if !ok && strings.TrimSpace(entry.Path) != "" {
				current, ok = existingByPath[entry.Path]
			}
			if ok {
				mergedEntry := mergeCatalogEntry(current, entry)
				if hadCatalog && mergedEntry.Category != current.Category {
					oldCat := current.Category
					if oldCat == "" {
						oldCat = "none"
					}
					newCat := mergedEntry.Category
					if newCat == "" {
						newCat = "none"
					}
					if err := writeLine(stdout, fmt.Sprintf("updated: %s (category: %s -> %s)", mergedEntry.Name, oldCat, newCat)); err != nil {
						return NewExitError(ExitFilesystem, "error: cannot write output: "+err.Error())
					}
				}
				entry = mergedEntry
			} else {
				if hadCatalog {
					if err := writeLine(stdout, "added: "+entry.Name); err != nil {
						return NewExitError(ExitFilesystem, "error: cannot write output: "+err.Error())
					}
				}
			}
			if err := validateCatalogEntry(root, entry); err != nil {
				if typ == LibraryTypeMCP && !ok {
					return NewExitError(ExitGeneral, fmt.Sprintf(
						"error: malformed mcp config: %s: %s",
						entry.Path,
						strings.TrimPrefix(ErrorMessage(err), "error: malformed catalog: "),
					))
				}
				return err
			}
			merged = append(merged, entry)
			preservedNames[entry.Name] = struct{}{}
		}

		for _, entry := range existing {
			if _, ok := preservedNames[entry.Name]; ok {
				continue
			}
			if (typ == LibraryTypeSkill || typ == LibraryTypePlugin) && entry.Source == "git" {
				merged = append(merged, entry)
				continue
			}
			exists, err := catalogContentExists(root, entry)
			if err != nil {
				return err
			}
			if exists && entry.Source == localExternalSource {
				merged = append(merged, entry)
				continue
			}
			if !exists {
				if err := writeLine(stdout, "removed: "+entry.Name+" (content not found)"); err != nil {
					return NewExitError(ExitFilesystem, "error: cannot write output: "+err.Error())
				}
			}
		}

		if err := writeCatalogLocked(ctx, held, root, typ, merged); err != nil {
			return err
		}
	}
	return nil
}

func AddCatalogEntry(root string, entry CatalogEntry) error {
	return withRootLocks(context.Background(), []string{root}, func(ctx context.Context, held *heldLocks) error {
		if err := validateCatalogEntry(root, entry); err != nil {
			return err
		}
		entries, err := LoadCatalog(root, entry.Type)
		if err != nil {
			return err
		}
		if entry.Type == LibraryTypeMCP {
			path, err := mcpConfigMarkerPath(root, entry.Name)
			if err != nil {
				return err
			}
			if _, err := os.Lstat(path); os.IsNotExist(err) {
				if err := writeMCPConfigMarkerLocked(ctx, held, root, entry); err != nil {
					return err
				}
			} else if err != nil {
				return NewExitError(ExitFilesystem, "error: cannot read mcp config: "+err.Error())
			}
		}
		entries = append(entries, entry)
		return writeCatalogLocked(ctx, held, root, entry.Type, entries)
	})
}

func AddLocalCatalogEntry(ctx context.Context, root string, entry CatalogEntry, localPath string) error {
	if entry.Type != LibraryTypeSkill && entry.Type != LibraryTypePlugin {
		return NewExitError(ExitGeneral, "error: --local-path is only supported for skills and plugins")
	}

	trimmed := strings.TrimSpace(localPath)
	if trimmed == "" {
		return NewExitError(ExitGeneral, "error: local path is required")
	}
	absDir, err := filepath.Abs(expandPathLeadingHome(trimmed))
	if err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot resolve local path: %v", err))
	}
	absDir = filepath.Clean(absDir)

	info, err := os.Stat(absDir)
	if err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot inspect local path: %v", err))
	}
	if !info.IsDir() {
		return NewExitError(ExitGeneral, "error: local path is not a directory: "+localPath)
	}

	absRoot, err := filepath.Abs(root)
	if err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot resolve library path: %v", err))
	}
	if isInOrUnderDir(filepath.Join(absRoot, libraryTypeDir(entry.Type)), absDir) {
		return NewExitError(ExitGeneral, "error: path is inside the library; run 'instill library scan' instead")
	}

	var markerPath string
	switch entry.Type {
	case LibraryTypeSkill:
		markerPath = filepath.Join(absDir, "SKILL.md")
		markerInfo, statErr := os.Stat(markerPath)
		if statErr != nil || markerInfo.IsDir() {
			return NewExitError(ExitGeneral, "error: local skill is missing SKILL.md: "+absDir)
		}
	case LibraryTypePlugin:
		var ok bool
		markerPath, ok = pluginMarkerPath(absDir)
		if !ok {
			return NewExitError(ExitGeneral, "error: local plugin is missing plugin.json: "+absDir)
		}
		if markerInfo, statErr := os.Stat(markerPath); statErr != nil || markerInfo.IsDir() {
			return NewExitError(ExitGeneral, "error: local plugin is missing plugin.json: "+absDir)
		}
		if strings.TrimSpace(entry.Description) == "" {
			if meta, metaErr := loadPluginMetadata(markerPath); metaErr == nil && strings.TrimSpace(meta.Description) != "" {
				entry.Description = meta.Description
			}
		}
	}

	entry.Path = contractHomePath(markerPath)
	if strings.TrimSpace(entry.Name) == "" {
		entry.Name = filepath.Base(absDir)
	}
	if strings.TrimSpace(entry.Category) == "" {
		category := filepath.ToSlash(filepath.Dir(entry.Name))
		if category != "." {
			entry.Category = category
		}
	}
	entry.Source = localExternalSource

	if err := validateCatalogEntry(root, entry); err != nil {
		return err
	}

	return withRootLocks(ctx, []string{root}, func(ctx context.Context, held *heldLocks) error {
		entries, err := LoadCatalog(root, entry.Type)
		if err != nil {
			return err
		}
		for _, existing := range entries {
			if existing.Name == entry.Name {
				return NewExitError(ExitGeneral, "error: "+string(entry.Type)+" already exists: "+entry.Name)
			}
			if existing.Source == "git" {
				continue
			}
			var existingDir string
			if entry.Type == LibraryTypeSkill {
				existingDir = filepath.Clean(skillDependencyPath(absRoot, existing))
			} else {
				existingDir = filepath.Clean(pluginDependencyPath(absRoot, existing))
			}
			if existingDir == absDir {
				return NewExitError(ExitGeneral, "error: local "+string(entry.Type)+" already exists: "+existing.Name)
			}
		}
		entries = append(entries, entry)
		return writeCatalogLocked(ctx, held, root, entry.Type, entries)
	})
}

func contractHomePath(absPath string) string {
	cleanAbs := filepath.Clean(absPath)
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.Getenv("HOME")
	}
	if home != "" {
		cleanHome := filepath.Clean(home)
		if isUnderDir(cleanHome, cleanAbs) {
			if rel, err := filepath.Rel(cleanHome, cleanAbs); err == nil {
				return "~/" + filepath.ToSlash(rel)
			}
		}
	}
	return filepath.ToSlash(cleanAbs)
}

func isExternalLocalCatalogPath(path string, typ LibraryType) bool {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" || trimmed != path {
		return false
	}
	slashPath := filepath.ToSlash(path)
	for _, segment := range strings.Split(slashPath, "/") {
		if segment == ".." {
			return false
		}
	}
	if !strings.HasPrefix(slashPath, "~/") && !filepath.IsAbs(filepath.FromSlash(path)) {
		return false
	}
	base := filepath.Base(filepath.FromSlash(path))
	switch typ {
	case LibraryTypeSkill:
		return base == "SKILL.md"
	case LibraryTypePlugin:
		return base == "plugin.json"
	default:
		return false
	}
}

// isBareLocalCatalogPath accepts a library-relative local skill path
// (a single non-empty segment without separators or traversal) for
// catalog rows that predate external-path validation. External
// ~/absolute paths are handled by isExternalLocalCatalogPath.
func isBareLocalCatalogPath(path string) bool {
	if path == "" || path != strings.TrimSpace(path) {
		return false
	}
	if strings.ContainsAny(path, "/\\") || path == "." || path == ".." {
		return false
	}
	return true
}

func ShowCatalog(root string, typ LibraryType, filter string, stdout io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}

	entries, err := LoadCatalog(root, typ)
	if err != nil {
		return err
	}

	filter = strings.ToLower(filter)
	visible := 0
	for _, entry := range entries {
		if filter != "" && !strings.Contains(strings.ToLower(entry.Name), filter) {
			continue
		}
		if err := writeLine(stdout, entry.Name); err != nil {
			return NewExitError(ExitFilesystem, "error: cannot write output: "+err.Error())
		}
		visible++
	}

	return writeLine(stdout, fmt.Sprintf("%d entries", visible))
}

func catalogFileSpec(root string, typ LibraryType) (string, []string, error) {
	switch typ {
	case LibraryTypeSkill:
		return filepath.Join(root, "skills", "catalog.csv"), []string{"name", "category", "path", "source", "repository", "ref", "description"}, nil
	case LibraryTypePlugin:
		return filepath.Join(root, "plugins", "catalog.csv"), []string{"name", "category", "path", "source", "repository", "ref", "description", "marketplace_format"}, nil
	case LibraryTypeMCP:
		return filepath.Join(root, "mcp", "catalog.csv"), []string{"name", "transport", "command", "args", "url", "env", "headers", "description", "default_enabled"}, nil
	case LibraryTypeInstruction:
		return filepath.Join(root, "instructions", "catalog.csv"), []string{"name", "apply_to", "path", "description"}, nil
	case LibraryTypePrompt:
		return filepath.Join(root, "prompts", "catalog.csv"), []string{"name", "path", "description"}, nil
	default:
		return "", nil, NewExitError(ExitGeneral, "error: invalid library type: "+string(typ))
	}
}

// catalogFileSpecResolved returns the catalog path, preferring the
// canonical plural directory and falling back to the singular directory
// (<type>/catalog.csv) when only that legacy location exists.
func catalogFileSpecResolved(root string, typ LibraryType) (string, []string, error) {
	path, headers, err := catalogFileSpec(root, typ)
	if err != nil {
		return "", nil, err
	}
	if _, err := os.Stat(path); err == nil {
		return path, headers, nil
	}
	alt := filepath.Join(root, string(typ), "catalog.csv")
	if _, err := os.Stat(alt); err == nil { //nolint:gosec // Alias path is derived from the selected library root.
		return alt, headers, nil
	}
	return path, headers, nil
}

func parseCatalogRow(typ LibraryType, row []string) (CatalogEntry, error) {
	entry := CatalogEntry{Type: typ}
	switch typ {
	case LibraryTypeSkill:
		if len(row) == 4 {
			entry.Name, entry.Category, entry.Path, entry.Description = row[0], row[1], row[2], row[3]
			break
		}
		if len(row) != 7 && len(row) != 8 {
			return CatalogEntry{}, NewExitError(ExitGeneral, "error: malformed catalog: invalid skill row")
		}
		entry.Name, entry.Category, entry.Path = row[0], row[1], row[2]
		entry.Source, entry.Repository, entry.Ref, entry.Description = row[3], row[4], row[5], row[6]
		if len(row) == 8 {
			entry.RefTracking = row[7]
		}
	case LibraryTypePlugin:
		if len(row) == 4 {
			entry.Name, entry.Category, entry.Path, entry.Description = row[0], row[1], row[2], row[3]
			break
		}
		if len(row) != 7 && len(row) != 8 && len(row) != 9 {
			return CatalogEntry{}, NewExitError(ExitGeneral, fmt.Sprintf("error: malformed catalog: invalid %s row", typ))
		}
		entry.Name, entry.Category, entry.Path = row[0], row[1], row[2]
		entry.Source, entry.Repository, entry.Ref, entry.Description = row[3], row[4], row[5], row[6]
		if len(row) >= 8 && row[7] != "" {
			entry.MarketplaceFormat = PluginMarketplaceFormat(row[7])
		}
		if len(row) == 9 {
			entry.RefTracking = row[8]
		}
	case LibraryTypeMCP:
		if len(row) != 7 && len(row) != 8 && len(row) != 9 {
			return CatalogEntry{}, NewExitError(ExitGeneral, "error: malformed catalog: invalid mcp row")
		}
		entry.Name = row[0]
		entry.Transport = row[1]
		entry.Command = row[2]
		entry.Args = splitCSVList(row[3])
		entry.URL = row[4]
		entry.Env = splitCSVList(row[5])
		defaultIndex := -1
		switch len(row) {
		case 7:
			entry.Description = row[6]
		case 8:
			entry.Description = row[6]
			defaultIndex = 7
		case 9:
			entry.Headers = splitCSVList(row[6])
			entry.Description = row[7]
			defaultIndex = 8
		}
		if defaultIndex == -1 {
			break
		}
		switch strings.TrimSpace(row[defaultIndex]) {
		case "":
		case "true":
			entry.DefaultEnabled = new(true)
		case "false":
			entry.DefaultEnabled = new(false)
		default:
			return CatalogEntry{}, NewExitError(ExitGeneral, "error: malformed catalog: default_enabled must be true, false, or empty")
		}
	case LibraryTypeInstruction:
		if len(row) != 4 {
			return CatalogEntry{}, NewExitError(ExitGeneral, "error: malformed catalog: invalid instruction row")
		}
		entry.Name = row[0]
		entry.ApplyTo = row[1]
		entry.Path = row[2]
		entry.Description = row[3]
	case LibraryTypePrompt:
		if len(row) != 3 {
			return CatalogEntry{}, NewExitError(ExitGeneral, "error: malformed catalog: invalid prompt row")
		}
		entry.Name = row[0]
		entry.Path = row[1]
		entry.Description = row[2]
	default:
		return CatalogEntry{}, NewExitError(ExitGeneral, "error: invalid library type: "+string(typ))
	}

	return entry, nil
}

func retiredMarketplaceMirrorError(root string, entry CatalogEntry) error {
	for _, candidate := range retiredMirrorCandidates(root, entry) {
		if isRetiredMarketplaceMirrorPath(root, candidate) {
			return NewExitError(ExitGeneral, fmt.Sprintf("error: clean-slate pre-flight: %s catalog entry %s references a retired marketplaces path", entry.Type, entry.Name))
		}
	}
	return nil
}

// retiredMirrorCandidates resolves a relative catalog path strictly under
// its type root. Only "local" rows may additionally resolve library-root
// relative, for legacy relative local paths.
func retiredMirrorCandidates(root string, entry CatalogEntry) []string {
	raw := expandPathLeadingHome(filepath.FromSlash(entry.Path))
	if filepath.IsAbs(raw) {
		return []string{raw}
	}
	if entry.Source == "git" {
		// Repository-relative paths never refer to the local Library.
		return nil
	}
	var typeDir string
	switch entry.Type {
	case LibraryTypeSkill:
		typeDir = "skills"
	case LibraryTypePlugin:
		typeDir = "plugins"
	default:
		return []string{filepath.Join(root, raw)}
	}
	candidates := []string{filepath.Join(root, typeDir, raw)}
	if entry.Source == localExternalSource {
		candidates = append(candidates, filepath.Join(root, raw))
	}
	return candidates
}

func validateCatalogEntry(root string, entry CatalogEntry) error {
	if entry.DefaultEnabled != nil && entry.Type != LibraryTypeMCP {
		return NewExitError(ExitGeneral, "error: malformed catalog: default_enabled is only supported for mcp")
	}
	if strings.TrimSpace(entry.Name) == "" {
		return NewExitError(ExitGeneral, "error: malformed catalog: name is required")
	}
	if entry.RefTracking != "" && entry.RefTracking != "fixed" && entry.RefTracking != "branch" && !validBranchTracking(entry.RefTracking) {
		return NewExitError(ExitGeneral, "error: malformed catalog: invalid ref_tracking: "+entry.RefTracking)
	}
	if entry.Type == LibraryTypeSkill || (entry.Type == LibraryTypePlugin && entry.Source != pluginMarketplaceSource) {
		if err := retiredMarketplaceMirrorError(root, entry); err != nil {
			return err
		}
	}

	switch entry.Type {
	case LibraryTypeSkill:
		if !IsValidSkillName(entry.Name) {
			return NewExitError(ExitGeneral, "error: malformed catalog: invalid skill name: "+entry.Name)
		}
		if strings.TrimSpace(entry.Path) == "" {
			return NewExitError(ExitGeneral, "error: malformed catalog: path is required")
		}
		switch entry.Source {
		case "":
			return nil
		case localExternalSource:
			if entry.Repository != "" || entry.Ref != "" || !isExternalLocalCatalogPath(entry.Path, LibraryTypeSkill) && !isBareLocalCatalogPath(entry.Path) {
				return NewExitError(ExitGeneral, "error: malformed catalog: local skill requires an absolute or ~/ path to SKILL.md")
			}
			return nil
		case "git":
			if (!isCanonicalRemoteSkill(entry) && !isSkillRepoRemoteSkill(root, entry)) || !isFullGitSHA(entry.Ref) {
				return NewExitError(ExitGeneral, "error: malformed catalog: remote skill requires git repository and full commit SHA")
			}
		default:
			return NewExitError(ExitGeneral, "error: malformed catalog: remote skill requires git repository and full commit SHA")
		}
	case LibraryTypePlugin:
		if strings.TrimSpace(entry.Name) == "" {
			return NewExitError(ExitGeneral, "error: malformed catalog: name is required")
		}
		if strings.TrimSpace(entry.Path) == "" {
			return NewExitError(ExitGeneral, "error: malformed catalog: path is required")
		}
		switch entry.Source {
		case "":
			return nil
		case localExternalSource:
			if entry.Repository != "" || entry.Ref != "" || entry.MarketplaceFormat != "" || !isExternalLocalCatalogPath(entry.Path, LibraryTypePlugin) {
				return NewExitError(ExitGeneral, "error: malformed catalog: local plugin requires an absolute or ~/ path to plugin.json")
			}
			return nil
		case pluginMarketplaceSource:
			return NewExitError(ExitGeneral, "error: malformed catalog: retired marketplace plugin source; re-add the marketplace with 'instill library add plugin-marketplace'")
		case "git":
			if entry.MarketplaceFormat != "" && entry.MarketplaceFormat != PluginMarketplaceFormatClaude && entry.MarketplaceFormat != PluginMarketplaceFormatCodex {
				return NewExitError(ExitGeneral, "error: malformed catalog: invalid marketplace format: "+string(entry.MarketplaceFormat))
			}
			if !isCanonicalRemotePlugin(entry) || !isFullGitSHA(entry.Ref) {
				return NewExitError(ExitGeneral, "error: malformed catalog: remote plugin requires git repository, normalized path, and full commit SHA")
			}
		default:
			return NewExitError(ExitGeneral, "error: malformed catalog: invalid plugin source: "+entry.Source)
		}
	case LibraryTypeMCP:
		switch entry.Transport {
		case "stdio":
			if strings.TrimSpace(entry.Command) == "" {
				return NewExitError(ExitGeneral, "error: malformed catalog: command is required for stdio transport")
			}
		case "http", "sse":
			if strings.TrimSpace(entry.URL) == "" {
				return NewExitError(ExitGeneral, "error: malformed catalog: url is required for "+entry.Transport+" transport")
			}
		default:
			return NewExitError(ExitGeneral, "error: malformed catalog: invalid transport: "+entry.Transport)
		}
		if len(entry.Headers) > 0 {
			if entry.Transport != "http" && entry.Transport != "sse" {
				return NewExitError(ExitGeneral, "error: malformed catalog: headers require http or sse transport")
			}
			for _, header := range entry.Headers {
				key, _, ok := strings.Cut(header, "=")
				if !ok || strings.TrimSpace(key) == "" || strings.ContainsAny(key, " \t\r\n") || strings.ContainsAny(header, "\r\n\x00") {
					return NewExitError(ExitGeneral, "error: malformed catalog: headers must be KEY=VALUE entries")
				}
			}
		}
	case LibraryTypeInstruction, LibraryTypePrompt:
		if strings.TrimSpace(entry.Path) == "" {
			return NewExitError(ExitGeneral, "error: malformed catalog: path is required")
		}
	default:
		return NewExitError(ExitGeneral, "error: invalid library type: "+string(entry.Type))
	}

	return nil
}

// validBranchTracking reports whether tracking is "branch:<name>" for a
// well-formed refs/heads/<name> component.
func validBranchTracking(tracking string) bool {
	name, ok := strings.CutPrefix(tracking, "branch:")
	if !ok || name == "" || name == "." || name == ".." || strings.Contains(name, "..") ||
		strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") ||
		strings.HasSuffix(name, ".lock") || strings.Contains(name, "//") || strings.Contains(name, "/.") ||
		strings.Contains(name, "@{") {
		return false
	}
	for _, component := range strings.Split(name, "/") {
		if component == "" || strings.HasPrefix(component, ".") || strings.HasSuffix(component, ".") || strings.HasSuffix(component, ".lock") {
			return false
		}
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) || strings.ContainsRune("~^:?*[\\", r) {
			return false
		}
	}
	return true
}

func formatCatalogRow(entry CatalogEntry) []string {
	switch entry.Type {
	case LibraryTypeSkill:
		row := []string{entry.Name, entry.Category, entry.Path, entry.Source, entry.Repository, entry.Ref, entry.Description}
		if entry.RefTracking != "" {
			row = append(row, entry.RefTracking)
		}
		return row
	case LibraryTypePlugin:
		row := []string{entry.Name, entry.Category, entry.Path, entry.Source, entry.Repository, entry.Ref, entry.Description, string(entry.MarketplaceFormat)}
		if entry.RefTracking != "" {
			row = append(row, entry.RefTracking)
		}
		return row
	case LibraryTypeMCP:
		defaultEnabled := ""
		if entry.DefaultEnabled != nil {
			if *entry.DefaultEnabled {
				defaultEnabled = "true"
			} else {
				defaultEnabled = "false"
			}
		}
		return []string{
			entry.Name,
			entry.Transport,
			entry.Command,
			strings.Join(entry.Args, ","),
			entry.URL,
			strings.Join(entry.Env, ","),
			strings.Join(entry.Headers, ","),
			entry.Description,
			defaultEnabled,
		}
	case LibraryTypeInstruction:
		return []string{entry.Name, entry.ApplyTo, entry.Path, entry.Description}
	case LibraryTypePrompt:
		return []string{entry.Name, entry.Path, entry.Description}
	default:
		return nil
	}
}

func splitCSVList(value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}

	parts := strings.Split(value, ",")
	items := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			items = append(items, part)
		}
	}
	if len(items) == 0 {
		return nil
	}
	return items
}

func sortCatalogEntries(entries []CatalogEntry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Name != entries[j].Name {
			return entries[i].Name < entries[j].Name
		}
		if entries[i].Category != entries[j].Category {
			return entries[i].Category < entries[j].Category
		}
		return entries[i].Path < entries[j].Path
	})
}

func discoverCatalogEntries(root string, typ LibraryType) ([]CatalogEntry, error) {
	base, _, err := catalogFileSpec(root, typ)
	if err != nil {
		return nil, err
	}
	baseDir := filepath.Dir(base)
	marker := catalogMarkerFileName(typ)
	entries := make([]CatalogEntry, 0)

	if _, err := os.Stat(baseDir); err != nil {
		if os.IsNotExist(err) {
			return entries, nil
		}
		return nil, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot read library: %v", err))
	}

	err = filepath.WalkDir(baseDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() && typ == LibraryTypePlugin && path == filepath.Join(baseDir, "marketplaces") {
			// Retired marketplace mirrors are never catalog entries; a
			// leftover mirror from a pre-mirrorless library must not be
			// resurrected as local plugin rows.
			return filepath.SkipDir
		}
		if d.IsDir() {
			// Once an entry root is found, do not descend into its subtree: a
			// marker file (SKILL.md, INSTRUCTION.md, PROMPT.md, config.json)
			// nested below another entry's root (e.g. bundled examples or
			// fixtures) must not become its own catalog entry, and must not
			// abort the scan if it is malformed.
			if typ != LibraryTypePlugin && path != baseDir {
				if _, statErr := os.Stat(filepath.Join(filepath.Dir(path), marker)); statErr == nil {
					return filepath.SkipDir
				}
			}
			// Plugin markers live either flat at the root (R/plugin.json) or
			// nested under R/.claude-plugin/plugin.json or
			// R/.codex-plugin/plugin.json. Prune any directory whose parent
			// is a plugin root, except the marker directory itself, which
			// must still be entered so its plugin.json file is visited.
			if typ == LibraryTypePlugin && path != baseDir {
				base := filepath.Base(path)
				if base != ".claude-plugin" && base != ".codex-plugin" {
					if isPluginRoot(filepath.Dir(path)) {
						return filepath.SkipDir
					}
				}
			}
			return nil
		}
		if d.Name() != marker {
			return nil
		}

		relPath, err := filepath.Rel(baseDir, path)
		if err != nil {
			return err
		}
		relPath = filepath.ToSlash(relPath)
		var name string
		if typ == LibraryTypePlugin {
			dir := filepath.Dir(path)
			baseName := filepath.Base(dir)
			if baseName == ".claude-plugin" || baseName == ".codex-plugin" {
				dir = filepath.Dir(dir)
			}
			relDir, err := filepath.Rel(baseDir, dir)
			if err != nil {
				return err
			}
			name = filepath.ToSlash(relDir)
			if name == "." {
				name = filepath.Base(dir)
			}
		} else {
			name = strings.TrimSuffix(relPath, "/"+marker)
		}
		entry := CatalogEntry{
			Type: typ,
			Name: name,
			Path: relPath,
		}
		if typ == LibraryTypeSkill || typ == LibraryTypePlugin {
			entry.Category = filepath.ToSlash(filepath.Dir(name))
			if entry.Category == "." {
				entry.Category = ""
			}
		}
		if typ == LibraryTypePlugin {
			if meta, err := loadPluginMetadata(path); err == nil && strings.TrimSpace(meta.Description) != "" {
				entry.Description = meta.Description
			}
		}
		if typ == LibraryTypeMCP {
			parsed, err := loadMCPConfig(path)
			if err != nil {
				return err
			}
			entry.Transport = parsed.Transport
			entry.Command = parsed.Command
			entry.Args = parsed.Args
			entry.URL = parsed.URL
			entry.Env = parsed.Env
			entry.Headers = parsed.Headers
			entry.Description = parsed.Description
			entry.DefaultEnabled = parsed.DefaultEnabled
		}
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		return nil, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot read library: %v", err))
	}

	sortCatalogEntries(entries)
	return entries, nil
}

// isPluginRoot reports whether dir is a plugin root, i.e. it directly
// contains a plugin.json marker, either flat (dir/plugin.json) or nested
// under a .claude-plugin/ or .codex-plugin/ subdirectory.
func isPluginRoot(dir string) bool {
	_, ok := pluginMarkerPath(dir)
	return ok
}

// pluginMarkerPath returns the first plugin marker under dir, checking
// dir/.claude-plugin/plugin.json, dir/.codex-plugin/plugin.json, then dir/plugin.json.
func pluginMarkerPath(dir string) (string, bool) {
	for _, candidate := range []string{
		filepath.Join(dir, ".claude-plugin", "plugin.json"),
		filepath.Join(dir, ".codex-plugin", "plugin.json"),
		filepath.Join(dir, "plugin.json"),
	} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, true
		}
	}
	return "", false
}

func mergeCatalogEntry(existing CatalogEntry, discovered CatalogEntry) CatalogEntry {
	merged := existing
	if merged.DefaultEnabled == nil {
		merged.DefaultEnabled = discovered.DefaultEnabled
	}
	merged.Type = discovered.Type
	if strings.TrimSpace(merged.Name) == "" {
		merged.Name = discovered.Name
	}
	if strings.TrimSpace(merged.Path) == "" || merged.Name == discovered.Name {
		merged.Path = discovered.Path
	}
	if strings.TrimSpace(merged.Category) == "" {
		merged.Category = discovered.Category
	} else if discovered.Category != "" && merged.Name == discovered.Name {
		defaultCat := filepath.ToSlash(filepath.Dir(existing.Name))
		if defaultCat == "." {
			defaultCat = ""
		}
		if existing.Category == defaultCat || existing.Category == filepath.Base(existing.Name) {
			merged.Category = discovered.Category
		}
	}
	return merged
}

func catalogContentExists(root string, entry CatalogEntry) (bool, error) {
	if (entry.Type == LibraryTypeSkill || entry.Type == LibraryTypePlugin) && entry.Source == "git" {
		return true, nil
	}
	path, err := catalogContentPath(root, entry)
	if err != nil {
		return false, err
	}
	info, err := os.Stat(path) //nolint:gosec // Scan probes marker metadata from the selected library catalog, including intentional external paths.
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot read library: %v", err))
	}
	return !info.IsDir(), nil
}

func catalogHeadersValid(typ LibraryType, got, current []string) bool {
	if equalStringSlices(got, current) {
		return true
	}
	if typ == LibraryTypeMCP {
		return equalStringSlices(got, []string{"name", "transport", "command", "args", "url", "env", "description"}) ||
			equalStringSlices(got, []string{"name", "transport", "command", "args", "url", "env", "description", "default_enabled"})
	}
	if typ == LibraryTypePlugin && equalStringSlices(got, []string{"name", "category", "path", "source", "repository", "ref", "description"}) {
		return true
	}
	return (typ == LibraryTypeSkill || typ == LibraryTypePlugin) && equalStringSlices(got, []string{"name", "category", "path", "description"})
}

func catalogContentPath(root string, entry CatalogEntry) (string, error) {
	if entry.Source == localExternalSource {
		return filepath.Clean(expandPathLeadingHome(filepath.FromSlash(entry.Path))), nil
	}
	path, _, err := catalogFileSpec(root, entry.Type)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), filepath.FromSlash(entry.Path)), nil
}

func catalogMarkerFileName(typ LibraryType) string {
	switch typ {
	case LibraryTypeSkill:
		return "SKILL.md"
	case LibraryTypePlugin:
		return "plugin.json"
	case LibraryTypeMCP:
		return "config.json"
	case LibraryTypeInstruction:
		return "INSTRUCTION.md"
	case LibraryTypePrompt:
		return "PROMPT.md"
	default:
		return ""
	}
}

type pluginMetadataFile struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

func loadPluginMetadata(path string) (pluginMetadataFile, error) {
	data, err := os.ReadFile(path) //nolint:gosec // Scan reads marker files under the selected library root.
	if err != nil {
		return pluginMetadataFile{}, err
	}
	var meta pluginMetadataFile
	if len(bytes.TrimSpace(data)) == 0 {
		return meta, nil
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return pluginMetadataFile{}, nil
	}
	return meta, nil
}

type mcpConfigFile struct {
	Transport      string               `json:"transport"`
	Command        string               `json:"command"`
	Args           []string             `json:"args"`
	URL            string               `json:"url"`
	Env            []string             `json:"env"`
	Headers        []string             `json:"headers"`
	Description    string               `json:"description"`
	DefaultEnabled *bool                `json:"default_enabled,omitempty"`
	MCPServers     map[string]mcpServer `json:"mcpServers,omitempty"`
}

func loadMCPConfig(path string) (mcpConfigFile, error) {
	data, err := os.ReadFile(path) //nolint:gosec // Scan reads marker files under the selected library root.
	if err != nil {
		return mcpConfigFile{}, err
	}
	var config mcpConfigFile
	if len(bytes.TrimSpace(data)) == 0 {
		return config, nil
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return mcpConfigFile{}, NewExitError(ExitGeneral, fmt.Sprintf("error: malformed mcp config: %v", err))
	}
	if config.MCPServers != nil {
		name := filepath.Base(filepath.Dir(path))
		server, ok := config.MCPServers[name]
		if !ok {
			return mcpConfigFile{}, NewExitError(
				ExitGeneral,
				fmt.Sprintf("error: malformed mcp config: mcpServers has no server %q", name),
			)
		}
		entry := catalogEntryFromMCPServer(name, server, false)
		config.Transport = entry.Transport
		config.Command = entry.Command
		config.Args = entry.Args
		config.URL = entry.URL
		config.Env = entry.Env
		config.Headers = entry.Headers
	}
	return config, nil
}

func equalStringSlices(left []string, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
