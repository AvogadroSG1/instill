package instill

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type SyncOptions struct {
	Project     Project
	LibraryPath string
	Runner      CommandRunner
	Stdout      io.Writer
	Stdin       *os.File
	Stderr      io.Writer
	IsTTY       func(*os.File) bool
	Frozen      bool
}

type StatusOptions struct {
	Project     Project
	LibraryPath string
	Runner      CommandRunner
	Stdout      io.Writer
	Portable    bool
}

// SyncProject preflights the manifest, then installs and reconciles the project.
// Frozen sync only verifies managed outputs after installation.
func SyncProject(opts SyncOptions) error {
	if err := EnsureAPM(opts.Runner); err != nil {
		return err
	}
	return withRootLocks(context.Background(), []string{opts.LibraryPath, opts.Project.Root}, func(ctx context.Context, held *heldLocks) error {
		return syncProjectLocked(ctx, held, opts)
	})
}

func syncProjectLocked(ctx context.Context, held *heldLocks, opts SyncOptions) error {
	if err := held.requireContext(ctx, opts.LibraryPath); err != nil {
		return err
	}
	if err := held.requireContext(ctx, opts.Project.Root); err != nil {
		return err
	}
	manifest, err := ReadAPMManifest(opts.Project.ManifestPath)
	if err != nil {
		return err
	}
	if err := syncPreflight(opts, manifest); err != nil {
		return err
	}
	if err := reconcileProjectLocked(ctx, held, opts, manifest, nil); err != nil {
		return err
	}
	if opts.Stdout != nil {
		return writeLine(opts.Stdout, "ok: synced")
	}
	return nil
}

// Pick reports an install-specific rollback notice without retrying installation.
type syncInstallError struct{ error }

func (e *syncInstallError) Unwrap() error { return e.error }

// Both sync and incremental Apply arrive here with the project lock held.
// The caller owns manifest publication, rollback and success output.
func reconcileProjectLocked(ctx context.Context, held *heldLocks, opts SyncOptions, manifest APMManifest, mcpRollback *contentSnapshot) error {
	installArgs := []string{"install", "--no-frozen", "--root", opts.Project.Root}
	if opts.Frozen {
		installArgs[1] = "--frozen"
	}
	ompOnly := ompActive(manifest) && onlyAgentSkillsBacking(manifest.Targets)
	if ompOnly && len(manifest.Dependencies.MCP) > 0 {
		installArgs = []string{installArgs[0], installArgs[1], "--only=apm", "--root", opts.Project.Root}
	}
	if err := runSyncInstallLocked(ctx, held, opts.Runner, opts.Project.Root, installArgs...); err != nil {
		return &syncInstallError{err}
	}
	if opts.Frozen {
		if err := VerifyOMPMCP(opts.Project.Root, manifest); err != nil {
			return err
		}
		if err := verifyExtensionsFrozen(opts.Project.Root, manifest, opts.Stdout); err != nil {
			return err
		}
		return PiMCPDiagnostics(opts.Project.Root, manifest, opts.Stdout)
	}
	if err := runAPMPruneLocked(ctx, held, opts.Runner, opts.Project.Root); err != nil {
		return err
	}
	if ompOnly {
		if err := runAPMCompileLocked(ctx, held, opts.Runner, opts.Project.Root, "pi"); err != nil {
			return err
		}
	} else if err := runAPMCompileLocked(ctx, held, opts.Runner, opts.Project.Root); err != nil {
		return err
	}
	if mcpRollback != nil && ompActive(manifest) {
		snapshot, err := snapshotOMPMCP(opts.Project.Root)
		if err != nil {
			return err
		}
		*mcpRollback = snapshot
	}
	if err := ReconcileOMPMCP(opts.Project.Root, manifest, opts.Stdout); err != nil {
		return err
	}
	if err := reconcileExtensions(extensionReconcileOptions{Root: opts.Project.Root, Manifest: manifest, Stdout: opts.Stdout, Stderr: opts.Stderr, Stdin: opts.Stdin, IsTTY: opts.IsTTY}); err != nil {
		return err
	}
	return PiMCPDiagnostics(opts.Project.Root, manifest, opts.Stdout)
}

func ompActive(manifest APMManifest) bool {
	return manifest.XInstill != nil && containsString(manifest.XInstill.Targets, "omp")
}

// onlyAgentSkillsBacking reports whether the top-level targets carry no
// APM target beyond the agent-skills backing synthesized for omp.
func onlyAgentSkillsBacking(targets []string) bool {
	for _, target := range normalizeStringSlice(targets) {
		if target != "agent-skills" {
			return false
		}
	}
	return true
}

// runSyncInstallLocked runs a sync install under the held project lock,
// honoring the --frozen/--no-frozen choice instead of the plain install.
func runSyncInstallLocked(ctx context.Context, held *heldLocks, runner CommandRunner, root string, args ...string) error {
	if err := held.requireContext(ctx, root); err != nil {
		return err
	}
	if runner == nil {
		runner = defaultCommandRunner
	}
	if err := runCommand(runner, "apm", args...); err != nil {
		return wrapCommandError("apm", err)
	}
	return nil
}

func syncPreflight(opts SyncOptions, manifest APMManifest) error {
	pluginCatalog, err := loadCatalogUnvalidated(opts.LibraryPath, LibraryTypePlugin)
	if err != nil {
		return err
	}
	skillCatalog, err := loadCatalogUnvalidated(opts.LibraryPath, LibraryTypeSkill)
	if err != nil {
		return err
	}
	// Structural catalog problems (bad header, unparsable row) reject the
	// sync before any APM command beyond the version probe.
	if _, err := loadCatalogUnvalidated(opts.LibraryPath, LibraryTypeMCP); err != nil {
		return err
	}
	if _, err := loadCatalogUnvalidated(opts.LibraryPath, LibraryTypeInstruction); err != nil {
		return err
	}
	if err := checkRetiredLibraryMarketplaces(opts.LibraryPath, opts.Project.Root, manifest.Dependencies.APM); err != nil {
		return err
	}
	if err := checkRetiredCatalogMirrors(opts.LibraryPath, pluginCatalog, skillCatalog); err != nil {
		return err
	}
	for _, dependency := range manifest.Dependencies.APM {
		if dependency.Git != nil || dependency.Local == "" {
			continue
		}
		resolved := expandPathLeadingHome(dependency.Local)
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(opts.Project.Root, resolved)
		}
		if _, err := os.Stat(resolved); err != nil {
			if os.IsNotExist(err) {
				return NewExitError(ExitGeneral, fmt.Sprintf("error: clean-slate pre-flight: local dependency %s does not exist", dependency.Local))
			}
			return NewExitError(ExitFilesystem, fmt.Sprintf("error: clean-slate pre-flight: cannot inspect local dependency %s: %v", dependency.Local, err))
		}
	}
	if projectHasPi(opts.Project.Root) {
		if err := rejectLegacyPiOnlyTargets(manifest); err != nil {
			return err
		}
	}
	return nil
}

func canonicalExistingPrefixPath(path string) string {
	cleaned := filepath.Clean(path)
	if cleaned == "" {
		return cleaned
	}
	remaining := []string{}
	current := cleaned
	for {
		if _, err := os.Lstat(current); err == nil { //nolint:gosec // Probing existence of a caller-supplied library or project path to canonicalize its ancestor.
			break
		}
		parent := filepath.Dir(current)
		if parent == current {
			return cleaned
		}
		remaining = append([]string{filepath.Base(current)}, remaining...)
		current = parent
	}
	resolved, err := filepath.EvalSymlinks(current)
	if err != nil {
		return cleaned
	}
	return filepath.Join(append([]string{resolved}, remaining...)...)
}

func isRetiredMarketplaceMirrorPath(libraryPath, candidateAbs string) bool {
	lexicalMirrorRoot := filepath.Join(filepath.Clean(expandPathLeadingHome(libraryPath)), "plugins", "marketplaces")
	canonicalMirrorRoot := canonicalExistingPrefixPath(lexicalMirrorRoot)
	if isInOrUnderDir(lexicalMirrorRoot, filepath.Clean(candidateAbs)) {
		return true
	}
	return isInOrUnderDir(canonicalMirrorRoot, canonicalExistingPrefixPath(candidateAbs))
}

func checkRetiredLibraryMarketplaces(libraryPath, projectRoot string, apmDeps []APMDependency) error {
	for _, dependency := range apmDeps {
		if dependency.Git != nil || dependency.Local == "" {
			continue
		}
		resolved := expandPathLeadingHome(dependency.Local)
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(projectRoot, resolved)
		}
		if isRetiredMarketplaceMirrorPath(libraryPath, resolved) {
			return NewExitError(ExitGeneral, fmt.Sprintf("error: clean-slate pre-flight: local dependency %s references a retired marketplaces path", dependency.Local))
		}
	}
	return nil
}

// Sync reads raw catalogs; pick already performs this check during catalog validation.
func checkRetiredCatalogMirrors(libraryPath string, pluginCatalog, skillCatalog []CatalogEntry) error {
	for _, catalog := range [][]CatalogEntry{pluginCatalog, skillCatalog} {
		for _, entry := range catalog {
			if entry.Type == LibraryTypePlugin && entry.Source == pluginMarketplaceSource {
				return NewExitError(ExitGeneral, fmt.Sprintf("error: clean-slate pre-flight: plugin catalog entry %s references a retired marketplaces path", entry.Name))
			}
			if err := retiredMarketplaceMirrorError(libraryPath, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

func rejectLegacyPiOnlyTargets(manifest APMManifest) error {
	if ompActive(manifest) {
		return nil
	}
	if len(normalizeStringSlice(manifest.Targets)) > 0 && onlyAgentSkillsBacking(manifest.Targets) {
		return NewExitError(ExitGeneral, "error: clean-slate pre-flight: legacy Pi-only targets: [agent-skills] detected with .pi/; migrate to targets: [pi] (or add omp to x-instill.targets if targeting Oh My Pi)")
	}
	return nil
}

func apmDependencyRelocations(current []APMDependency, libraryPath string, skillCatalog []CatalogEntry, pluginCatalog []CatalogEntry) map[string]string {
	var relocations map[string]string
	for _, dependency := range current {
		if dependency.Git != nil {
			continue
		}
		originalPath := filepath.Clean(dependency.Local)
		entry, matched := matchCatalogEntryForLocalDependency(libraryPath, LibraryTypeSkill, dependency.Local, skillCatalog)
		canonicalPath := ""
		if matched {
			canonicalPath = filepath.Clean(skillDependencyFromCatalog(libraryPath, entry).Local)
		} else if entry, matched = matchCatalogEntryForLocalDependency(libraryPath, LibraryTypePlugin, dependency.Local, pluginCatalog); matched {
			canonicalPath = filepath.Clean(pluginDependencyFromCatalog(libraryPath, entry).Local)
		}
		if canonicalPath == "" || canonicalPath == originalPath {
			continue
		}
		if relocations == nil {
			relocations = make(map[string]string)
		}
		relocations[originalPath] = canonicalPath
	}
	return relocations
}

func ProjectStatus(opts StatusOptions) error {
	if err := EnsureAPM(opts.Runner); err != nil {
		return err
	}
	manifest, err := ReadAPMManifest(opts.Project.ManifestPath)
	if err != nil {
		return err
	}
	if opts.Portable {
		if err := checkPortable(manifest, opts.Project.Root); err != nil {
			return err
		}
	}
	skillCatalog, err := LoadCatalog(opts.LibraryPath, LibraryTypeSkill)
	if err != nil {
		return err
	}
	pluginCatalog, err := LoadCatalog(opts.LibraryPath, LibraryTypePlugin)
	if err != nil {
		return err
	}
	mcpCatalog, err := LoadCatalog(opts.LibraryPath, LibraryTypeMCP)
	if err != nil {
		return err
	}
	instructionCatalog, err := LoadCatalog(opts.LibraryPath, LibraryTypeInstruction)
	if err != nil {
		return err
	}
	if err := writeLine(opts.Stdout, statusSectionLibrary); err != nil {
		return err
	}
	if err := reportSkillStatus(opts.Stdout, opts.LibraryPath, manifest.Dependencies.APM, skillCatalog, pluginCatalog); err != nil {
		return err
	}
	if err := reportPluginStatus(opts.Stdout, opts.LibraryPath, manifest.Dependencies.APM, pluginCatalog); err != nil {
		return err
	}
	if err := reportMCPStatus(opts.Stdout, manifest.Dependencies.MCP, mcpCatalog); err != nil {
		return err
	}
	if err := reportContentStatus(opts.Stdout, opts.Project.Root, opts.LibraryPath, LibraryTypeInstruction, instructionCatalog); err != nil {
		return err
	}
	if err := reportPortableFlags(opts.Stdout, opts.Project.Root, opts.LibraryPath, manifest); err != nil {
		return err
	}
	if err := writeLine(opts.Stdout, statusSectionInstall); err != nil {
		return err
	}
	if err := reportStatusAudit(opts.Stdout, opts.Runner, opts.Project.Root, manifest, opts.LibraryPath); err != nil {
		return err
	}
	if err := writeLine(opts.Stdout, statusSectionOverlays); err != nil {
		return err
	}
	return reportStatusOverlays(opts.Stdout, opts.Runner, opts.Project.Root, manifest)
}

func fileSHA256(path string) (string, error) {
	data, err := os.ReadFile(path) //nolint:gosec // Hashing source files from the selected library is intentional.
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", NewExitError(ExitFilesystem, "error: cannot hash file: "+err.Error())
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func reportSkillStatus(stdout io.Writer, libraryPath string, dependencies []APMDependency, catalog []CatalogEntry, pluginCatalog []CatalogEntry) error {
	librarySkills := make(map[string]CatalogEntry, len(catalog))
	dependencyToName := make(map[string]string, len(catalog))
	for _, entry := range catalog {
		librarySkills[entry.Name] = entry
		dependencyToName[skillDependencyFromCatalog(libraryPath, entry).stableIdentity()] = entry.Name
	}

	pluginsRoot := filepath.Join(libraryPath, "plugins")
	projectSkills := make(map[string]struct{}, len(dependencies))
	for _, dependency := range dependencies {
		key := dependency.stableIdentity()
		name, ok := dependencyToName[key]
		if !ok {
			if dependency.Git != nil {
				continue
			}
			if entry, matched := matchCatalogEntryForLocalDependency(libraryPath, LibraryTypeSkill, dependency.Local, catalog); matched {
				name = entry.Name
			} else {
				if isUnderDir(pluginsRoot, dependency.Local) {
					continue
				}
				if _, matchedPlugin := matchCatalogEntryForLocalDependency(libraryPath, LibraryTypePlugin, dependency.Local, pluginCatalog); matchedPlugin {
					continue
				}
				name = skillDependencyName(libraryPath, dependency.Local)
			}
		}
		projectSkills[name] = struct{}{}
		entry, inCatalog := librarySkills[name]
		if inCatalog && dependency.Git != nil && dependency.identity() != skillDependencyFromCatalog(libraryPath, entry).identity() {
			if err := writeLine(stdout, "update available: skill "+name); err != nil {
				return err
			}
		}
		if !inCatalog {
			if err := writeLine(stdout, "removed from library: skill "+name); err != nil {
				return err
			}
		}
	}
	for _, entry := range catalog {
		if _, ok := projectSkills[entry.Name]; ok {
			continue
		}
		if err := writeLine(stdout, "available in library: skill "+entry.Name); err != nil {
			return err
		}
	}
	return nil
}

func reportPluginStatus(stdout io.Writer, libraryPath string, dependencies []APMDependency, catalog []CatalogEntry) error {
	if len(catalog) == 0 {
		return nil
	}
	libraryPlugins := make(map[string]CatalogEntry, len(catalog))
	dependencyToName := make(map[string]string, len(catalog))
	for _, entry := range catalog {
		libraryPlugins[entry.Name] = entry
		dependencyToName[pluginDependencyFromCatalog(libraryPath, entry).stableIdentity()] = entry.Name
	}

	pluginsRoot := filepath.Join(libraryPath, "plugins")
	projectPlugins := make(map[string]struct{}, len(dependencies))
	for _, dependency := range dependencies {
		name, ok := dependencyToName[dependency.stableIdentity()]
		if !ok {
			if dependency.Git != nil {
				continue
			}
			if entry, matched := matchCatalogEntryForLocalDependency(libraryPath, LibraryTypePlugin, dependency.Local, catalog); matched {
				name = entry.Name
			} else {
				if !isUnderDir(pluginsRoot, dependency.Local) {
					continue
				}
				name = pluginDependencyName(libraryPath, dependency.Local)
			}
		}
		projectPlugins[name] = struct{}{}
		entry, inCatalog := libraryPlugins[name]
		if inCatalog && dependency.Git != nil && dependency.identity() != pluginDependencyFromCatalog(libraryPath, entry).identity() {
			if err := writeLine(stdout, "update available: plugin "+name); err != nil {
				return err
			}
		}
		if !inCatalog {
			if err := writeLine(stdout, "removed from library: plugin "+name); err != nil {
				return err
			}
		}
	}
	for _, entry := range catalog {
		if _, ok := projectPlugins[entry.Name]; ok {
			continue
		}
		if err := writeLine(stdout, "available in library: plugin "+entry.Name); err != nil {
			return err
		}
	}
	return nil
}

func isUnderDir(parent string, child string) bool {
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	if err != nil {
		return false
	}
	rel = filepath.Clean(rel)
	return rel != "." && !strings.HasPrefix(rel, "..")
}

func isInOrUnderDir(parent string, child string) bool {
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func reportMCPStatus(stdout io.Writer, dependencies []MCPDependency, catalog []CatalogEntry) error {
	libraryMCP := make(map[string]CatalogEntry, len(catalog))
	for _, entry := range catalog {
		libraryMCP[entry.Name] = entry
	}

	projectMCP := make(map[string]struct{}, len(dependencies))
	for _, dependency := range dependencies {
		projectMCP[dependency.Name] = struct{}{}
		if _, ok := libraryMCP[dependency.Name]; !ok {
			if err := writeLine(stdout, "removed from library: mcp "+dependency.Name); err != nil {
				return err
			}
		}
	}
	for _, entry := range catalog {
		if _, ok := projectMCP[entry.Name]; ok {
			continue
		}
		if err := writeLine(stdout, "available in library: mcp "+entry.Name); err != nil {
			return err
		}
	}
	return nil
}

func reportContentStatus(stdout io.Writer, projectRoot string, libraryPath string, typ LibraryType, catalog []CatalogEntry) error {
	catalogByName := make(map[string]CatalogEntry, len(catalog))
	catalogBySanitizedName := make(map[string]string, len(catalog))
	for _, entry := range catalog {
		catalogByName[entry.Name] = entry
		catalogBySanitizedName[sanitizeContentName(entry.Name)] = entry.Name
	}

	projectContent, err := listProjectContentNames(projectRoot, typ, catalogBySanitizedName)
	if err != nil {
		return err
	}

	installedNames := make(map[string]struct{}, len(projectContent))
	for _, name := range projectContent {
		installedNames[name] = struct{}{}
		if _, ok := catalogByName[name]; !ok {
			if err := writeLine(stdout, "removed from library: "+string(typ)+" "+name); err != nil {
				return err
			}
		}
	}

	for _, entry := range catalog {
		if _, ok := installedNames[entry.Name]; ok {
			continue
		}
		if err := writeLine(stdout, "available in library: "+string(typ)+" "+entry.Name); err != nil {
			return err
		}
	}

	for _, name := range projectContent {
		catalogEntry, ok := catalogByName[name]
		if !ok {
			continue
		}
		projectHash, hashErr := fileSHA256(projectContentPath(projectRoot, typ, name))
		if hashErr != nil {
			return hashErr
		}
		libraryHash, hashErr := fileSHA256(filepath.Join(libraryPath, libraryTypeDir(typ), catalogEntry.Path))
		if hashErr != nil {
			return hashErr
		}
		if projectHash != "" && libraryHash != "" && projectHash != libraryHash {
			if err := writeLine(stdout, "hash mismatch: "+string(typ)+" "+name); err != nil {
				return err
			}
		}
	}
	return nil
}

func listProjectContentNames(projectRoot string, typ LibraryType, catalogBySanitizedName map[string]string) ([]string, error) {
	pattern := projectContentGlob(projectRoot, typ)
	if pattern == "" {
		return nil, nil
	}
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, NewExitError(ExitFilesystem, "error: cannot inspect project content: "+err.Error())
	}
	names := make([]string, 0, len(matches))
	for _, match := range matches {
		base := filepath.Base(match)
		suffix := projectContentSuffix(typ)
		if !strings.HasSuffix(base, suffix) {
			continue
		}
		sanitizedName := strings.TrimSuffix(base, suffix)
		if name, ok := catalogBySanitizedName[sanitizedName]; ok {
			names = append(names, name)
			continue
		}
		names = append(names, sanitizedName)
	}
	return names, nil
}

func projectContentGlob(projectRoot string, typ LibraryType) string {
	if typ == LibraryTypeInstruction {
		return filepath.Join(projectRoot, ".apm", "instructions", "*.instructions.md")
	}
	return ""
}

func projectContentSuffix(typ LibraryType) string {
	if typ == LibraryTypeInstruction {
		return ".instructions.md"
	}
	return ""
}
