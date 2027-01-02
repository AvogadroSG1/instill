package instill

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/smm-h/go-toml-edit"
	"github.com/tailscale/hujson"
	"gopkg.in/yaml.v3"
)

type overwriteFile struct {
	path          string
	before, after []byte
	mode          os.FileMode
	remove        bool
	// symlink marks a remove-only entry whose before bytes are the
	// Readlink target, verified and removed without the writable-MCP
	// symlink refusal (managed extensions are installed as symlinks).
	symlink bool
}

type overwriteDirectory struct {
	path    string
	before  []byte
	existed bool
}

type projectOverwritePlan struct {
	root            string
	directories     []overwriteDirectory
	files           []overwriteFile
	resolvedTargets []string
	// piActive/ompActive reflect the manifest being overwritten (before
	// state); the overwrite preserves targets, so they also describe the
	// after state. They gate .pi/.omp resets.
	piActive  bool
	ompActive bool
}

var overwriteTargetAliases = map[string]string{"agents": "copilot", "agy": "antigravity"}
var overwriteAllTargets = []string{"claude", "codex", "copilot", "cursor", "gemini", "grok-build", "kiro", "opencode", "windsurf"}
var overwriteDetection = []struct{ dir, target string }{
	{".antigravity", "antigravity"}, {".claude", "claude"}, {".codex", "codex"},
	{".cursor", "cursor"}, {".gemini", "gemini"}, {".hermes", "hermes"},
	{".kiro", "kiro"}, {".omp", "omp"}, {".opencode", "opencode"}, {".windsurf", "windsurf"},
	{".github", "copilot"}, {".vscode", "vscode"}, {".grok", "grok-build"},
}
var overwritePrimitiveDirectories = map[string][]string{
	"agent-skills": {".agents/skills"}, "antigravity": {".agents/rules", ".agents/skills"},
	"claude": {".claude/rules", ".claude/agents", ".claude/commands", ".claude/skills", ".claude/hooks"},
	"codex":  {".codex/agents", ".agents/skills"}, "copilot": {".github/instructions", ".github/prompts", ".github/agents", ".github/hooks", ".github/extensions", ".agents/skills"}, "vscode": {".github/instructions", ".github/prompts", ".github/agents", ".github/hooks", ".github/extensions", ".agents/skills"},
	"cursor": {".cursor/rules", ".cursor/agents", ".cursor/commands", ".cursor/hooks", ".agents/skills"}, "gemini": {".gemini/commands", ".gemini/hooks", ".agents/skills"}, "grok-bot": {"agent-data/workflows"},
	"grok-build": {".grok/rules", ".grok/agents", ".grok/commands", ".grok/skills"}, "grok-cloud": {".grok/skills"}, "hermes": {".agents/skills"}, "openclaw": {".agents/skills"},
	"kiro": {".kiro/agents", ".kiro/steering", ".kiro/prompts", ".kiro/skills", ".kiro/hooks"}, "opencode": {".opencode/agents", ".opencode/commands", ".opencode/plugins", ".agents/skills"}, "windsurf": {".windsurf/rules", ".windsurf/workflows", ".windsurf/hooks", ".agents/skills"},
}
var overwriteLegacySkills = []string{".codex/skills", ".github/skills", ".cursor/skills", ".gemini/skills", ".opencode/skills", ".windsurf/skills"}

// prepareOverwriteReset builds the reset plan from the current on-disk
// state, without mutating anything. It is the single source of truth for
// both the TUI confirmation preview and the destructive apply: the
// preview renders plan.directories/plan.files, and apply executes them.
func prepareOverwriteReset(opts ProjectSelectionOptions, manifest APMManifest, mcpCatalog []CatalogEntry, document *manifestDocument) (*projectOverwritePlan, error) {
	root, err := filepath.Abs(opts.Project.Root)
	if err != nil {
		return nil, filesystemError("error: cannot resolve project root", err)
	}
	root = filepath.Clean(root)
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return nil, filesystemError("error: cannot inspect project root: "+root, err)
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return nil, filesystemError("error: project root is not a real directory: " + root)
	}
	plan := &projectOverwritePlan{root: root, piActive: piTargetActive(manifest), ompActive: ompActive(manifest)}
	declaredTargets := manifest.Targets
	if len(declaredTargets) > 0 {
		declaredTargets = overwriteAPMTargets(declaredTargets)
	}
	targets, err := resolveOverwriteTargets(root, declaredTargets)
	if err != nil {
		return nil, err
	}
	for _, target := range targets {
		if target == "antigravity" || target == "codex" {
			if err := validateOverwriteSSETarget(opts.LibraryPath, root, target, manifest.Dependencies, opts.Runner); err != nil {
				return nil, err
			}
			break
		}
	}
	for _, target := range targets {
		if target == "windsurf" || target == "hermes" {
			return nil, NewExitError(ExitEnvironment, "error: pick --overwrite cannot reset user-global MCP targets; remove windsurf/hermes from project targets")
		}
	}
	plan.resolvedTargets = targets
	if err := validateOverwriteTargetRoots(root, targets); err != nil {
		return nil, err
	}
	if projectHasPi(root) {
		catalog := catalogEntriesByName(mcpCatalog)
		for _, dependency := range manifest.Dependencies.MCP {
			entry, ok := catalog[dependency.Name]
			if !ok {
				return nil, NewExitError(ExitGeneral, "error: overwrite MCP "+dependency.Name+" is missing from the Library catalog")
			}
			if err := validateOverwritePiMCPEntry(entry); err != nil {
				return nil, NewExitError(ExitGeneral, "error: root MCP "+dependency.Name+": "+err.Error())
			}
		}
	}
	dirs := make(map[string]struct{})
	// Clear every audited namespace, including outputs from formerly selected targets.
	for _, paths := range overwritePrimitiveDirectories {
		for _, rel := range paths {
			dirs[filepath.Clean(rel)] = struct{}{}
		}
	}
	for _, rel := range overwriteLegacySkills {
		dirs[rel] = struct{}{}
	}
	for rel := range dirs {
		path := filepath.Join(root, rel)
		if err := checkOverwritePath(root, path, opts.LibraryPath, opts.Selection, manifest.Dependencies.APM); err != nil {
			return nil, err
		}
		snapshot, err := snapshotOverwriteDirectory(path)
		if err != nil {
			return nil, err
		}
		plan.directories = append(plan.directories, snapshot)
	}
	for _, rel := range []string{".apm/instructions", ".apm/prompts"} {
		path := filepath.Join(root, rel)
		if err := checkOverwritePath(root, path, opts.LibraryPath, opts.Selection, manifest.Dependencies.APM); err != nil {
			return nil, err
		}
		for current := path; current != root && strings.HasPrefix(current, root+string(filepath.Separator)); current = filepath.Dir(current) {
			info, e := os.Lstat(current)
			if e == nil && info.Mode()&os.ModeSymlink != 0 {
				return nil, filesystemError("error: refusing symlinked overwrite parent: " + current)
			}
			if e != nil && !os.IsNotExist(e) {
				return nil, filesystemError("error: cannot inspect overwrite parent: "+current, e)
			}
		}
	}
	if err := plan.prepareConfigResets(opts, manifest); err != nil {
		return nil, err
	}
	if err := plan.prepareContextResets(document); err != nil {
		return nil, err
	}
	return plan, nil
}

// prepareProjectOverwrite is the execution entry point: it prepares the
// reset plan and additionally fails closed on unledgered hook-index
// conflicts the post-reset reconcile would otherwise hit after writes.
func prepareProjectOverwrite(opts ProjectSelectionOptions, manifest APMManifest, mcpCatalog []CatalogEntry, document *manifestDocument) (*projectOverwritePlan, error) {
	plan, err := prepareOverwriteReset(opts, manifest, mcpCatalog, document)
	if err != nil {
		return nil, err
	}
	if err := checkUnledgeredHookIndexConflicts(opts, manifest, plan.piActive, plan.ompActive, document); err != nil {
		return nil, err
	}
	return plan, nil
}

// checkUnledgeredHookIndexConflicts fails before any destructive write
// when an active harness has a user-owned (unledgered) .instill-hooks.json
// and a selected package would produce declarative hooks for it.
// reconcileExtensions would otherwise hit this as a non-TTY collision
// only after the manifest and resets have already been applied. Hook
// discovery uses the exact discoverBundle parser/filter: only valid
// command hooks for bridge-mapped events count, and native extensions
// suppress declarative hooks per bundle.
func checkUnledgeredHookIndexConflicts(opts ProjectSelectionOptions, manifest APMManifest, piActive, ompActive bool, document *manifestDocument) error {
	for _, harness := range []string{"pi", "omp"} {
		active := piActive && harness == "pi" || ompActive && harness == "omp"
		if !active {
			continue
		}
		path := indexPath(opts.Project.Root, harness)
		if _, err := os.Lstat(path); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return filesystemError("error: cannot inspect "+path, err)
		}
		ledger, err := loadLedger(ledgerPath(opts.Project.Root, harness))
		if err != nil {
			return err
		}
		tracked := false
		for _, entry := range ledger.Entries {
			if entry.Path == "."+harness+"/.instill-hooks.json" {
				tracked = true
				break
			}
		}
		if tracked {
			continue
		}
		// Local packages: inspect the resolved source directory.
		for _, dep := range manifest.Dependencies.APM {
			if dep.Git != nil || dep.Local == "" {
				continue
			}
			dir := resolveOverwriteLocalDepDir(opts.Project.Root, opts.LibraryPath, dep.Local)
			if dir == "" {
				continue
			}
			if packageProducesDeclarativeHooks(dir) {
				return NewExitError(ExitGeneral, "error: overwrite would replace unledgered hook index "+filepath.ToSlash(filepath.Join("."+harness, ".instill-hooks.json"))+" for selected package "+dep.Local+"; remove or adopt the index first")
			}
		}
		// Git-backed packages: inspect any already-installed or
		// Library-cached copy. A brand-new uncached remote cannot be
		// inspected pre-install; reconcileExtensions preserves the
		// unledgered index in that case (see below), so no partial
		// write leaks.
		for _, dep := range manifest.Dependencies.APM {
			if dep.Git == nil {
				continue
			}
			for _, dir := range gitPackageCandidateDirs(opts.Project.Root, opts.LibraryPath, dep.Git) {
				if packageProducesDeclarativeHooks(dir) {
					return NewExitError(ExitGeneral, "error: overwrite would replace unledgered hook index "+filepath.ToSlash(filepath.Join("."+harness, ".instill-hooks.json"))+" for selected package "+dep.Git.Repository+"; remove or adopt the index first")
				}
			}
		}
	}
	return nil
}

// packageProducesDeclarativeHooks reports whether discoverBundle would
// yield declarative hooks for the bundle at dir: it parses hooks/hooks.json
// and .apm/hooks/*.json with parseHookFile and suppresses the result when
// the bundle ships a native extension (any layout), exactly as
// discoverExtensions does.
func packageProducesDeclarativeHooks(dir string) bool {
	if _, err := os.Stat(dir); err != nil {
		return false
	}
	bundle := bundleRoot{abs: dir, rel: dir, pkg: filepath.Base(dir)}
	_, native, hooks, err := discoverBundle(bundle, io.Discard)
	if err != nil {
		// Unparseable hook files fail closed in discoverExtensions too;
		// treat as a conflict so the unledgered index is not silently
		// replaced by a failing reconcile.
		return true
	}
	return !native && len(hooks) > 0
}

// gitPackageCandidateDirs returns only the installed apm_modules copy
// of the selected Git dependency itself, at its repo/subpath install
// path. Library paths are never treated as Git checkouts (a root-level
// dependency's Path "." would otherwise resolve to the Library root).
// Unrelated packages are never scanned, so a deselected hook-bearing
// package cannot cause a false rejection.
func gitPackageCandidateDirs(root, libraryPath string, git *GitDependency) []string {
	var dirs []string
	seen := map[string]struct{}{}
	add := func(dir string) {
		if _, dup := seen[dir]; dup {
			return
		}
		seen[dir] = struct{}{}
		if info, err := os.Stat(dir); err == nil && info.IsDir() { //nolint:gosec // dir is constructed from the selected dependency's repo/path under the project root.
			dirs = append(dirs, dir)
		}
	}
	if key, ok := canonicalGitRepositoryKey(git.Repository); ok {
		parts := strings.Split(key, "/")
		if len(parts) >= 2 {
			repoDir := filepath.Join(append([]string{root, "apm_modules", parts[len(parts)-2], parts[len(parts)-1]}, strings.Split(strings.Trim(git.Path, "/"), "/")...)...)
			add(repoDir)
			// A root-level package installs directly under the repo dir.
			if git.Path == "" || git.Path == "." {
				add(filepath.Join(root, "apm_modules", parts[len(parts)-2], parts[len(parts)-1]))
			}
		}
	}
	return dirs
}

func resolveOverwriteLocalDepDir(root, libraryPath, local string) string {
	local = strings.TrimSpace(local)
	if local == "" {
		return ""
	}
	if strings.HasPrefix(local, "$LIBRARY") || strings.HasPrefix(local, "${LIBRARY}") {
		if libraryPath == "" {
			return ""
		}
		rest := strings.TrimPrefix(strings.TrimPrefix(local, "${LIBRARY}"), "$LIBRARY")
		return filepath.Join(libraryPath, filepath.FromSlash(strings.TrimPrefix(rest, "/")))
	}
	if filepath.IsAbs(local) {
		return local
	}
	expanded := expandPathLeadingHome(local)
	if filepath.IsAbs(expanded) {
		return expanded
	}
	return filepath.Join(root, expanded)
}

// resetPaths renders the plan's directories and files as sorted,
// project-relative slash paths. Directories are listed only when they
// exist (a nonexistent namespace needs no reset); files are listed only
// when they exist (prepare* only appends existing files).
func (p *projectOverwritePlan) resetPaths() []string {
	set := map[string]struct{}{}
	add := func(abs string) {
		rel, err := filepath.Rel(p.root, abs)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return
		}
		set[filepath.ToSlash(filepath.Clean(rel))] = struct{}{}
	}
	for _, dir := range p.directories {
		if dir.existed {
			add(dir.path)
		}
	}
	for _, file := range p.files {
		add(file.path)
	}
	paths := make([]string, 0, len(set))
	for rel := range set {
		paths = append(paths, rel)
	}
	sort.Strings(paths)
	return paths
}
func validateOverwriteSSETarget(libraryPath, root, target string, selected APMDependencies, runner CommandRunner) error {
	unsupported := func(name, path string) error {
		message := fmt.Sprintf("error: pick --overwrite target %s does not support sse transport for MCP server %q", target, name)
		if path != "" {
			message += " declared in " + path
		}
		return NewExitError(ExitGeneral, message)
	}
	rootNames := make(map[string]struct{}, len(selected.MCP))
	for _, server := range selected.MCP {
		if server.Transport == "sse" {
			return unsupported(server.Name, "")
		}
		rootNames[server.Name] = struct{}{}
	}

	// Selected local packages are scanned on disk. Git-pinned packages are
	// never materialized under the Library, so they are scanned from an
	// ephemeral checkout of the pinned {repository, path, ref} instead.
	gitEntries := map[string]CatalogEntry{}
	if libraryPath != "" {
		if plugins, err := LoadCatalog(libraryPath, LibraryTypePlugin); err == nil {
			for _, entry := range plugins {
				if entry.Source == "git" {
					gitEntries[entry.Repository+"\x00"+remotePackageGitPath(entry.Path)+"\x00"+entry.Ref] = entry
				}
			}
		}
	}
	for _, dependency := range selected.APM {
		var source string
		var cleanup func()
		if dependency.Local != "" {
			source = filepath.FromSlash(dependency.Local)
		} else if dependency.Git != nil {
			entry, ok := gitEntries[dependency.Git.Repository+"\x00"+dependency.Git.Path+"\x00"+dependency.Git.Ref]
			if !ok {
				continue
			}
			var err error
			source, cleanup, err = checkoutGitDependency(dependency.Git, entry, runner)
			if err != nil {
				return err
			}
			defer cleanup()
		} else {
			continue
		}
		if dependency.Local != "" && !filepath.IsAbs(source) {
			source = expandPathLeadingHome(source)
			if !filepath.IsAbs(source) {
				source = filepath.Join(root, source)
			}
		}
		path := ProjectAPMPath(source)
		if _, statErr := os.Stat(path); statErr == nil {
			document, err := loadManifestDocument(path)
			if err != nil {
				return newExitErrorWithCause(ExitCode(err), fmt.Sprintf("error: cannot read selected package manifest %s: %s", path, ErrorMessage(err)), err)
			}
			servers, err := packageMCPDependencies(document)
			if err != nil {
				return newExitErrorWithCause(ExitGeneral, fmt.Sprintf("error: invalid MCP dependencies in selected package manifest %s: %v", path, err), err)
			}
			for _, server := range servers {
				if _, shadowed := rootNames[server.Name]; shadowed {
					continue
				}
				transport := server.Transport
				if transport == "" {
					transport, _ = server.Extra["type"].(string)
				}
				if strings.TrimSpace(transport) == "sse" {
					return unsupported(server.Name, path)
				}
			}
			continue
		} else if !os.IsNotExist(statErr) {
			return filesystemError("error: cannot inspect selected package manifest: "+path, statErr)
		}
		native, path, err := overwritePluginMCPServers(source)
		if err != nil {
			return err
		}
		var firstSSE string
		for name, raw := range native {
			if _, shadowed := rootNames[name]; shadowed || name == "" || firstSSE != "" && name >= firstSSE {
				continue
			}
			var server struct {
				Command string `json:"command"`
				URL     string `json:"url"`
				Type    string `json:"type"`
			}
			if json.Unmarshal(raw, &server) == nil && strings.TrimSpace(server.Command) == "" && strings.TrimSpace(server.URL) != "" && strings.TrimSpace(server.Type) == "sse" {
				firstSSE = name
			}
		}
		if firstSSE != "" {
			return unsupported(firstSSE, path)
		}
	}
	return nil
}

// checkoutGitDependency materializes the pinned package at dependency's
// repository-relative path into an ephemeral directory outside the Library
// and returns the package root plus a cleanup that removes it. The catalog
// entry's Path is repository-relative (".", "plugins/acme-tool", ...), never
// a Library-relative plugin manifest path, so the checkout is the only
// faithful source. The pinned ref is fetched without reachability
// validation: the catalog already pins a full commit SHA.
func checkoutGitDependency(dependency *GitDependency, entry CatalogEntry, runner CommandRunner) (string, func(), error) {
	noop := func() {}
	repository, packagePath, ref := dependency.Repository, dependency.Path, dependency.Ref
	if strings.TrimSpace(repository) == "" {
		repository = entry.Repository
	}
	if packagePath == "" {
		packagePath = remotePackageGitPath(entry.Path)
	}
	if strings.TrimSpace(ref) == "" {
		ref = entry.Ref
	}
	rel, err := normalizeRepositoryRelativePath(packagePath)
	if err != nil {
		if packagePath == "" || packagePath == "." {
			rel = "."
		} else {
			return "", noop, err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteGitTimeout)
	snapshot, _, err := openGitSnapshotWithOptions(ctx, repository, ref, runner, false)
	if err != nil {
		cancel()
		return "", noop, err
	}
	staging, err := os.MkdirTemp("", "instill-overwrite-")
	if err != nil {
		snapshot.close()
		cancel()
		return "", noop, NewExitError(ExitFilesystem, "error: cannot create overwrite staging directory: "+err.Error())
	}
	cleanup := func() {
		_ = os.RemoveAll(staging)
		snapshot.close()
		cancel()
	}
	if err := snapshot.checkoutTo(staging); err != nil {
		cleanup()
		return "", noop, err
	}
	source := staging
	if rel != "." {
		source = filepath.Join(staging, filepath.FromSlash(rel))
		if info, statErr := os.Stat(source); statErr != nil || !info.IsDir() {
			cleanup()
			return "", noop, NewExitError(ExitGeneral, "error: pinned package path not found in remote repository: "+packagePath)
		}
	}
	return source, cleanup, nil
}

func overwritePluginMCPServers(root string) (map[string]json.RawMessage, string, error) {
	// The flat manifest takes precedence over the nested marker in APM 0.39.0.
	hasMarker := false
	for _, marker := range []string{"plugin.json", ".claude-plugin/plugin.json", ".codex-plugin/plugin.json"} {
		path := filepath.Join(root, marker)
		manifest, err := readOverwritePluginMCPObject(root, path)
		if err != nil {
			return nil, "", err
		}
		if manifest == nil {
			continue
		}
		hasMarker = true
		if raw := manifest["mcpServers"]; len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
			if raw[0] == '{' {
				servers, err := mcpJSONObject(path, raw, "mcpServers")
				return servers, path, err
			}
			// Explicit file references are not auto-discovered defaults.
			return nil, "", nil
		}
		break
	}
	if !hasMarker {
		return nil, "", nil
	}
	// APM uses the first valid nonempty default server map; an inline map bypasses it.
	for _, fallback := range []string{"mcp.json", ".mcp.json", filepath.Join(".github", ".mcp.json")} {
		path := filepath.Join(root, fallback)
		servers, err := readOverwritePluginMCPObject(root, path)
		if err != nil {
			if ExitCode(err) == ExitGeneral {
				// APM skips invalid optional MCP JSON and tries the next default.
				continue
			}
			return nil, "", err
		}
		if raw, wrapped := servers["mcpServers"]; wrapped {
			if len(raw) == 0 || raw[0] != '{' {
				continue
			}
			servers, err = mcpJSONObject(path, raw, "mcpServers")
			if err != nil {
				continue
			}
		} else {
			for _, server := range servers {
				if len(server) == 0 || server[0] != '{' {
					servers = nil
					break
				}
			}
		}
		if len(servers) > 0 {
			return servers, path, nil
		}
	}
	return nil, "", nil
}

func readOverwritePluginMCPObject(pkgRoot, path string) (map[string]json.RawMessage, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, filesystemError("error: cannot inspect selected package file: "+path, err)
	}
	target := path
	if info.Mode()&os.ModeSymlink != 0 {
		resolvedRoot, rootErr := filepath.EvalSymlinks(pkgRoot)
		if rootErr != nil {
			return nil, nil
		}
		resolvedTarget, linkErr := filepath.EvalSymlinks(path)
		if linkErr != nil || !isInOrUnderDir(resolvedRoot, resolvedTarget) {
			return nil, nil
		}
		targetInfo, statErr := os.Stat(resolvedTarget)
		if statErr != nil || !targetInfo.Mode().IsRegular() {
			return nil, nil
		}
		target = resolvedTarget
	} else if !info.Mode().IsRegular() {
		return nil, nil
	}
	data, err := os.ReadFile(target) //nolint:gosec // Inspect known MCP files contained in the selected package.
	if err != nil {
		return nil, filesystemError("error: cannot read selected package file: "+path, err)
	}
	return mcpJSONObject(path, data, "root")
}

// overwriteAPMTargets maps APM targets that overwrite resets through the
// shared .agents/skills namespace onto agent-skills. This is strictly a
// reset-namespace mapping: it must never be persisted back to apm.yml,
// where pi stays a native target and omp stays under x-instill.
func overwriteAPMTargets(targets []string) []string {
	mapped := make([]string, 0, len(targets))
	for _, target := range normalizeStringSlice(targets) {
		if target == "pi" || target == "omp" {
			mapped = append(mapped, "agent-skills")
			continue
		}
		mapped = append(mapped, target)
	}
	return normalizeStringSlice(mapped)
}

func resolveOverwriteTargets(root string, declared []string) ([]string, error) {
	values := append([]string(nil), declared...)
	if len(values) == 0 {
		for _, item := range overwriteDetection {
			path := filepath.Join(root, item.dir)
			info, err := os.Lstat(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, filesystemError("error: cannot inspect project target directory: "+path, err)
			}
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return nil, filesystemError("error: project target path is not a real directory: " + path)
			}
			values = append(values, item.target)
		}
		if len(values) == 0 && projectHasPi(root) {
			values = []string{"agent-skills"}
		}
	}
	set := map[string]struct{}{}
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if alias := overwriteTargetAliases[value]; alias != "" {
			value = alias
		}
		if value == "all" {
			for _, t := range overwriteAllTargets {
				set[t] = struct{}{}
			}
			continue
		}
		switch value {
		case "pi", "omp":
			// Native pi / instill-owned omp reset through .agents/skills.
			set["agent-skills"] = struct{}{}
			continue
		case "claude", "codex", "copilot", "cursor", "gemini", "grok-build", "kiro", "opencode", "windsurf", "vscode", "antigravity", "agent-skills", "hermes":
			set[value] = struct{}{}
		default:
			return nil, NewExitError(ExitEnvironment, "error: unsupported project target for pick --overwrite: "+value)
		}
	}
	out := make([]string, 0, len(set))
	for target := range set {
		out = append(out, target)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil, NewExitError(ExitEnvironment, "error: pick --overwrite requires project targets; run 'instill targets' first")
	}
	return out, nil
}

func checkOverwritePath(root, path, library string, selection ProjectSelection, dependencies []APMDependency) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	rootInfo, rootErr := os.Lstat(root)
	if rootErr != nil {
		return filesystemError("error: cannot inspect project root: "+root, rootErr)
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 {
		return filesystemError("error: refusing symlinked project root: " + root)
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filesystemError("error: overwrite path escapes project: " + path)
	}
	for current := filepath.Dir(abs); current != root && strings.HasPrefix(current, root+string(filepath.Separator)); current = filepath.Dir(current) {
		info, e := os.Lstat(current)
		if e == nil && info.Mode()&os.ModeSymlink != 0 {
			return filesystemError("error: refusing symlinked overwrite parent: " + current)
		}
		if e != nil && !os.IsNotExist(e) {
			return e
		}
	}
	resetPath, err := canonicalOverwritePath(abs)
	if err != nil {
		return err
	}
	sources := make([]string, 0, 1+len(dependencies))
	if library != "" {
		sources = append(sources, library)
		for _, selection := range []struct {
			dir   string
			names []string
		}{
			{"skills", selection.Skills}, {"plugins", selection.Plugins}, {"mcp", selection.MCPs},
			{"instructions", selection.Instructions}, {"prompts", selection.Prompts},
		} {
			for _, name := range selection.names {
				sources = append(sources, filepath.Join(library, selection.dir, filepath.FromSlash(name)))
			}
		}
	}
	for _, dependency := range dependencies {
		if dependency.Git != nil || dependency.Local == "" {
			continue
		}
		source := expandPathLeadingHome(dependency.Local)
		if !filepath.IsAbs(source) {
			source = filepath.Join(root, source)
		}
		sources = append(sources, source)
	}
	for _, source := range sources {
		canonicalSource, err := canonicalOverwritePath(source)
		if err != nil {
			return err
		}
		if overwritePathsOverlap(resetPath, canonicalSource) {
			return filesystemError("error: overwrite reset overlaps the Library or a selected source: " + path)
		}
	}
	return nil
}

func canonicalOverwritePath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	candidate := filepath.Clean(absolute)
	var suffix []string
	for {
		resolved, resolveErr := filepath.EvalSymlinks(candidate)
		if resolveErr == nil {
			for index := len(suffix) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, suffix[index])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(resolveErr) {
			return "", filesystemError("error: cannot resolve overwrite source: "+path, resolveErr)
		}
		info, lstatErr := os.Lstat(candidate)
		if lstatErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", filesystemError("error: cannot resolve symlinked overwrite source: "+path, resolveErr)
		}
		if lstatErr != nil && !os.IsNotExist(lstatErr) {
			return "", filesystemError("error: cannot inspect overwrite source: "+path, lstatErr)
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			return "", filesystemError("error: cannot resolve overwrite source: "+path, resolveErr)
		}
		suffix = append(suffix, filepath.Base(candidate))
		candidate = parent
	}
}

func overwritePathsOverlap(first, second string) bool {
	return first == second || strings.HasPrefix(first, second+string(filepath.Separator)) || strings.HasPrefix(second, first+string(filepath.Separator))
}

func (p *projectOverwritePlan) prepareConfigResets(opts ProjectSelectionOptions, manifest APMManifest) error {
	jsonNamespaces := map[string][]string{".mcp.json": {"mcpServers"}, ".github/mcp.json": {"mcpServers"}, ".vscode/mcp.json": {"servers"}, ".cursor/mcp.json": {"mcpServers"}, ".gemini/settings.json": {"mcpServers", "hooks"}, ".agents/mcp_config.json": {"mcpServers"}, ".kiro/settings/mcp.json": {"mcpServers"}, "opencode.json": {"mcp", "plugins"}, "opencode.jsonc": {"mcp", "plugins"}, ".opencode/opencode.json": {"mcp", "plugins"}, ".opencode/opencode.jsonc": {"mcp", "plugins"}, ".claude/settings.json": {"hooks"}, ".cursor/hooks.json": {"hooks"}, ".codex/hooks.json": {"hooks"}, ".windsurf/hooks.json": {"hooks"}, ".agents/hooks.json": {"apm"}}
	if piExclusiveMode() {
		if info, err := os.Lstat(filepath.Join(p.root, ".pi")); err == nil && info.IsDir() {
			return NewExitError(ExitEnvironment, "error: pick --overwrite requires Pi project MCP configuration; exclusive mode ignores it")
		}
	}
	for rel, keys := range jsonNamespaces {
		path := filepath.Join(p.root, rel)
		data, mode, err := readMCPFile(path, true)
		if err != nil {
			return err
		}
		if data == nil {
			continue
		}
		value, _, err := parseMCPJSON(path, data)
		if err != nil {
			return err
		}
		next := value.Pack()
		for _, key := range keys {
			v, object, err := parseMCPJSON(path, next)
			if err != nil {
				return err
			}
			raw, exists := object[key]
			if !exists {
				continue
			}
			if key != "plugins" {
				if _, err := mcpJSONObject(path, raw, key); err != nil {
					return err
				}
				raw = []byte("{}")
			} else {
				var entries []json.RawMessage
				if err := json.Unmarshal(raw, &entries); err != nil || len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '[' {
					return mcpConfigurationError(path, "plugins must be an array")
				}
				raw = []byte("[]")
			}
			_, err = patchMCPMember(&v, "/"+mcpJSONPointer(key), raw)
			if err != nil {
				return mcpConfigurationError(path, err.Error())
			}
			next = v.Pack()
		}
		p.files = append(p.files, overwriteFile{path: path, before: data, after: next, mode: mode})
	}
	for _, rel := range []string{".github/copilot/settings.local.json", ".github/copilot/settings.json"} {
		path := filepath.Join(p.root, rel)
		data, mode, err := readMCPFile(path, true)
		if err != nil {
			return err
		}
		if data == nil {
			continue
		}
		value, object, err := parseMCPJSON(path, data)
		if err != nil {
			return err
		}
		if raw, exists := object["enabledPlugins"]; exists {
			var entries map[string]json.RawMessage
			if err := json.Unmarshal(raw, &entries); err != nil || entries == nil || len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
				return mcpConfigurationError(path, "enabledPlugins must be an object of boolean values")
			}
			for name, rawEnabled := range entries {
				var enabled bool
				trimmed := bytes.TrimSpace(rawEnabled)
				if name == "" || (string(trimmed) != "true" && string(trimmed) != "false") || json.Unmarshal(rawEnabled, &enabled) != nil {
					return mcpConfigurationError(path, "enabledPlugins must be an object of boolean values")
				}
			}
			_, err = patchMCPMember(&value, "/enabledPlugins", []byte("{}"))
			if err != nil {
				return mcpConfigurationError(path, err.Error())
			}
		}
		if raw, exists := object["extraKnownMarketplaces"]; exists {
			marketplaces, err := mcpJSONObject(path, raw, "extraKnownMarketplaces")
			if err != nil {
				return err
			}
			if _, exists := marketplaces["apm"]; exists {
				_, err = patchMCPMember(&value, "/extraKnownMarketplaces/apm", nil)
				if err != nil {
					return mcpConfigurationError(path, err.Error())
				}
			}
		}
		p.files = append(p.files, overwriteFile{path: path, before: data, after: value.Pack(), mode: mode})
	}
	path := filepath.Join(p.root, ".codex", "config.toml")
	doc, before, mode, err := readCodexWritableDocument(path)
	if err != nil {
		return err
	}
	if doc != nil {
		entry, exists := doc.Root().Get("mcp_servers")
		if exists {
			record, ok := entry.Record()
			if !ok {
				return malformedCodex(path, "mcp_servers", fmt.Errorf("must be a table"))
			}
			var names []string
			for child := range record.Entries() {
				names = append(names, child.Key())
			}
			for _, name := range names {
				removePath := tomledit.JoinPath([]tomledit.PathSegment{{Kind: tomledit.SegmentKey, Key: "mcp_servers"}, {Kind: tomledit.SegmentKey, Key: name}})
				if err := doc.Delete(removePath); err != nil {
					return malformedCodex(path, "mcp_servers."+name, err)
				}
			}
		}
		p.files = append(p.files, overwriteFile{path: path, before: before, after: doc.Bytes(), mode: mode})
	}
	for _, rel := range []string{".agents/apm-hooks.json", ".claude/apm-hooks.json", ".cursor/apm-hooks.json", ".codex/apm-hooks.json", ".gemini/apm-hooks.json", ".windsurf/apm-hooks.json"} {
		path := filepath.Join(p.root, rel)
		data, mode, err := readMCPFile(path, true)
		if err != nil {
			return err
		}
		if data != nil {
			p.files = append(p.files, overwriteFile{path: path, before: data, mode: mode, remove: true})
		}
	}
	if err := p.preparePiOMPResets(opts, manifest); err != nil {
		return err
	}
	return nil
}

func (p *projectOverwritePlan) harnessActive(harness string) bool {
	switch harness {
	case "pi":
		return p.piActive
	case "omp":
		return p.ompActive
	}
	return false
}

func (p *projectOverwritePlan) preparePiOMPResets(opts ProjectSelectionOptions, manifest APMManifest) error {
	// .pi resets are gated strictly on an active pi target, .omp resets
	// strictly on an active omp target. Undeclared .pi/.omp files in e.g.
	// a Claude-only project are never touched. .pi/mcp-adapter.json is
	// legacy and is never touched.
	if p.piActive {
		path := filepath.Join(p.root, ".pi", "mcp.json")
		data, mode, err := readMCPFile(path, true)
		if err != nil {
			return err
		}
		if data != nil {
			p.files = append(p.files, overwriteFile{path: path, before: data, mode: mode, remove: true})
		}
	}
	if p.ompActive {
		if err := p.prepareOMPMCPReset(opts, manifest); err != nil {
			return err
		}
	}
	for _, harness := range []string{"pi", "omp"} {
		if !p.harnessActive(harness) {
			continue
		}
		if err := p.prepareExtensionLedgerResets(harness); err != nil {
			return err
		}
	}
	return nil
}

// prepareOMPMCPReset resets only ledger-owned servers in .omp/mcp.json,
// preserving hand-managed servers and unrelated top-level keys. The
// .omp/.instill-mcp.json ownership ledger is removed with it; the file
// itself is removed only if nothing user-owned remains.
// prepareOMPMCPReset resets only ledger-owned servers in .omp/mcp.json,
// preserving hand-managed servers and unrelated top-level keys. The
// .omp/.instill-mcp.json ownership ledger is removed with it; the file
// itself is removed only if no servers and no other top-level keys
// (other than $schema) remain. Any existing .omp/mcp.json is parsed and
// validated up front so malformed input fails before destructive writes.
func (p *projectOverwritePlan) prepareOMPMCPReset(opts ProjectSelectionOptions, manifest APMManifest) error {
	mcpPath := filepath.Join(p.root, ompMCPFileName)
	ledgerPath := filepath.Join(p.root, ompMCPLedgerName)
	owned, ledgerExisted, err := readOMPMCPLedger(ledgerPath)
	if err != nil {
		return err
	}
	data, mode, err := readMCPFile(mcpPath, true)
	if err != nil {
		return err
	}
	if data != nil {
		// A whitespace-only file is an empty object, matching
		// readOMPMCPDocument; normalize before any parse so the
		// downstream hujson patches see a valid document.
		if len(bytes.TrimSpace(data)) == 0 {
			data = []byte("{}")
		}
		_, object, err := parseMCPJSON(mcpPath, data)
		if err != nil {
			return err
		}
		if raw, exists := object["mcpServers"]; exists {
			if _, err := mcpJSONObject(mcpPath, raw, "mcpServers"); err != nil {
				return err
			}
		}
	}
	if data != nil && len(owned) > 0 {
		value, _, err := parseMCPJSON(mcpPath, data)
		if err != nil {
			return err
		}
		names := make([]string, 0, len(owned))
		for name := range owned {
			names = append(names, name)
		}
		sort.Strings(names)
		next := value.Pack()
		for _, name := range names {
			v, _, err := parseMCPJSON(mcpPath, next)
			if err != nil {
				return err
			}
			if _, err := patchMCPMember(&v, "/mcpServers/"+mcpJSONPointer(name), nil); err != nil {
				return mcpConfigurationError(mcpPath, err.Error())
			}
			next = v.Pack()
		}
		_, object, err := parseMCPJSON(mcpPath, next)
		if err != nil {
			return err
		}
		if raw, exists := object["mcpServers"]; exists {
			if servers, err := mcpJSONObject(mcpPath, raw, "mcpServers"); err == nil && len(servers) == 0 {
				v, _, err := parseMCPJSON(mcpPath, next)
				if err != nil {
					return err
				}
				if _, err := patchMCPMember(&v, "/mcpServers", nil); err != nil {
					return mcpConfigurationError(mcpPath, err.Error())
				}
				next = v.Pack()
				// Never strip $schema when keeping the file: ReconcileOMPMCP
				// only adds it to new files, so stripping would lose it.
				// The file is removed only when nothing at all remains,
				// including a custom (non-generated) $schema.
				_, remaining, err := parseMCPJSON(mcpPath, next)
				if err != nil {
					return err
				}
				_, hasSchema := remaining["$schema"]
				schemaCustom := false
				if hasSchema {
					var rawSchema string
					if err := json.Unmarshal(remaining["$schema"], &rawSchema); err == nil && rawSchema != ompMCPSchema {
						schemaCustom = true
					}
				}
				if len(remaining) == 0 || (!schemaCustom && len(remaining) == 1 && hasSchema) {
					p.files = append(p.files, overwriteFile{path: mcpPath, before: data, mode: mode, remove: true})
				} else {
					p.files = append(p.files, overwriteFile{path: mcpPath, before: data, after: next, mode: mode})
				}
			} else {
				p.files = append(p.files, overwriteFile{path: mcpPath, before: data, after: next, mode: mode})
			}
		} else {
			p.files = append(p.files, overwriteFile{path: mcpPath, before: data, after: next, mode: mode})
		}
	}
	// No ledger-owned servers: leave .omp/mcp.json entirely alone.
	if ledgerExisted {
		ledgerData, ledgerMode, err := readMCPFile(ledgerPath, true)
		if err != nil {
			return err
		}
		if ledgerData != nil {
			p.files = append(p.files, overwriteFile{path: ledgerPath, before: ledgerData, mode: ledgerMode, remove: true})
		}
	}
	// Raw-byte parity check with ReconcileOMPMCP (readOMPMCPDocument
	// parses with hujson.Parse on raw bytes): a retained file that
	// reconciliation would reject (e.g. BOM-prefixed) must fail here
	// before destructive writes. A file scheduled for removal is
	// deleted outright, so its raw bytes never reach reconciliation
	// and are not gated.
	if data != nil {
		removed := false
		for _, file := range p.files {
			if file.path == mcpPath && file.remove {
				removed = true
				break
			}
		}
		if !removed {
			if _, err := parseOMPMCPDocBytes(data); err != nil {
				return err
			}
		}
	}
	// Validate retained-server collisions against the post-reset file
	// and the final selected MCP servers, before any destructive write:
	// a non-object hand-managed entry colliding with a selected server
	// must fail here, not in ReconcileOMPMCP after resets.
	if err := validateRetainedOMPMCP(mcpPath, p, manifest, opts); err != nil {
		return err
	}
	return nil
}

// validateRetainedOMPMCP replays the post-reset .omp/mcp.json (the
// planned after-state, or the current file when no reset entry exists)
// through the same collision/shape validation ReconcileOMPMCP performs.
func validateRetainedOMPMCP(mcpPath string, p *projectOverwritePlan, manifest APMManifest, opts ProjectSelectionOptions) error {
	if !ompActive(manifest) {
		return nil
	}
	desired := ompMCPDesiredServers(manifest, io.Discard)
	if len(desired) == 0 {
		return nil
	}
	var retained []byte
	scheduled := false
	for _, file := range p.files {
		if file.path == mcpPath {
			scheduled = true
			if file.remove {
				// The file is already scheduled for removal: the
				// retained state is empty. Do not re-read the
				// original from disk — its (now deleted) entries
				// cannot collide with the final selection.
				retained = nil
			} else {
				retained = file.after
			}
			break
		}
	}
	if !scheduled {
		data, _, err := readMCPFile(mcpPath, true)
		if err != nil {
			return err
		}
		retained = data
	}
	if retained == nil {
		return nil
	}
	doc, err := parseOMPMCPDocBytes(retained)
	if err != nil {
		return err
	}
	servers, err := parseOMPMCPServers(doc, true, mcpPath)
	if err != nil {
		return err
	}
	// After the reset, no servers remain ledger-owned: the ledger file
	// is removed by the reset plan. Treat every retained server as
	// hand-managed for collision purposes.
	return filterHandManagedOMPMCPCollisions(mcpPath, desired, map[string]struct{}{}, servers, io.Discard)
}

func parseOMPMCPDocBytes(data []byte) (map[string]any, error) {
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]any{}, nil
	}
	value, err := hujson.Parse(data)
	if err != nil {
		return nil, NewExitError(ExitGeneral, fmt.Sprintf("error: malformed %s: %v", ompMCPFileName, err))
	}
	value.Standardize()
	var doc map[string]any
	if err := json.Unmarshal(value.Pack(), &doc); err != nil || doc == nil {
		return nil, NewExitError(ExitGeneral, fmt.Sprintf("error: malformed %s: root must be a JSON object", ompMCPFileName))
	}
	return doc, nil
}

func (p *projectOverwritePlan) prepareExtensionLedgerResets(harness string) error {
	ledger, err := loadLedger(ledgerPath(p.root, harness))
	if err != nil {
		return err
	}
	for _, entry := range ledger.Entries {
		if entry.Path == "" {
			continue
		}
		rel := filepath.Clean(entry.Path)
		if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return NewExitError(ExitGeneral, "error: extension ledger entry outside project: "+entry.Path)
		}
		if !strings.HasPrefix(rel, "."+harness+string(filepath.Separator)) {
			continue
		}
		// Generated instill-sync entries stay on disk and in the ledger
		// while their harness remains active; reconcileExtensions
		// preserves them and sync --frozen verifies them.
		if _, generated := isGeneratedLedgerEntry(entry); generated {
			continue
		}
		path := filepath.Join(p.root, rel)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return filesystemError("error: cannot inspect extension ledger entry: "+path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return filesystemError("error: cannot inspect extension ledger entry: "+path, err)
			}
			p.files = append(p.files, overwriteFile{path: path, before: []byte(target), mode: info.Mode().Perm(), remove: true, symlink: true})
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, mode, err := readMCPFile(path, true)
		if err != nil {
			return err
		}
		if data != nil {
			p.files = append(p.files, overwriteFile{path: path, before: data, mode: mode, remove: true})
		}
	}
	// The hook index is reset only when ledger-tracked (handled above via
	// its ledger entry); an unledgered .instill-hooks.json is preserved.
	// If the ledger itself is being removed (no non-generated entries
	// remain) and the ledger file exists, schedule its removal so the
	// preview lists it: reconcileExtensions deletes an active harness's
	// ledger when no managed entries remain.
	if p.shouldRemoveExtensionLedger(harness, ledger) {
		path := ledgerPath(p.root, harness)
		data, mode, err := readMCPFile(path, true)
		if err != nil {
			return err
		}
		if data != nil {
			p.files = append(p.files, overwriteFile{path: path, before: data, mode: mode, remove: true})
		}
	}
	return nil
}

// shouldRemoveExtensionLedger reports whether reconcileExtensions would
// delete this harness's ledger after the reset. Generated instill-sync
// entries are carried through by reconcile (mergeGeneratedLedgerEntries),
// so a ledger holding any generated entry survives; a ledger with only
// non-generated entries (all reset above) ends with no desired entries
// and is deleted. An empty ledger file is likewise removed.
func (p *projectOverwritePlan) shouldRemoveExtensionLedger(harness string, ledger extensionLedger) bool {
	for _, entry := range ledger.Entries {
		if _, generated := isGeneratedLedgerEntry(entry); generated {
			return false
		}
	}
	return true
}

func (p *projectOverwritePlan) prepareContextResets(document *manifestDocument) error {
	agentsPath := filepath.Join(p.root, "AGENTS.md")
	startMarker, endMarker, managed, err := overwriteManagedMarkers(document)
	if err != nil {
		return err
	}
	if managed {
		data, mode, err := readMCPFile(agentsPath, true)
		if err != nil {
			return err
		}
		if data != nil {
			next, err := clearManagedContextSection(data, startMarker, endMarker)
			if err != nil {
				return NewExitError(ExitFilesystem, "error: malformed managed AGENTS.md section: "+err.Error())
			}
			p.files = append(p.files, overwriteFile{path: agentsPath, before: data, after: next, mode: mode})
		}
	}
	markers := map[string][]string{
		"CLAUDE.md": {"<!-- Generated by APM CLI -->"}, "GEMINI.md": {"<!-- Generated by APM CLI -->"},
		".github/copilot-instructions.md": {"<!-- Generated by APM CLI from .apm/ primitives -->"},
	}
	if !managed {
		markers["AGENTS.md"] = []string{"<!-- Generated by APM CLI from .apm/ primitives -->", "<!-- Generated by APM CLI from distributed .apm/ primitives -->"}
	}
	for rel, headers := range markers {
		path := filepath.Join(p.root, rel)
		data, mode, err := readMCPFile(path, true)
		if err != nil {
			return err
		}
		if data == nil {
			continue
		}
		lines := bytes.Split(data, []byte("\n"))
		generated := false
		for i := 0; i < len(lines) && i < 5; i++ {
			for _, header := range headers {
				if bytes.Equal(bytes.TrimSpace(lines[i]), []byte(header)) {
					generated = true
				}
			}
		}
		if generated {
			p.files = append(p.files, overwriteFile{path: path, before: data, mode: mode, remove: true})
		}
	}
	return nil
}

func overwriteManagedMarkers(document *manifestDocument) (string, string, bool, error) {
	root, err := apmManifestMapping(document.document)
	if err != nil {
		return "", "", false, err
	}
	compilation := mappingValue(root, "compilation")
	if compilation == nil {
		return "", "", false, nil
	}
	agents := mappingValue(compilation, "agents_md")
	if agents == nil {
		return "", "", false, nil
	}
	mode := mappingValue(agents, "mode")
	if mode == nil || mode.Value != "managed_section" {
		return "", "", false, nil
	}
	start, end := mappingValue(agents, "start_marker"), mappingValue(agents, "end_marker")
	if start == nil || end == nil || start.Kind != yaml.ScalarNode || end.Kind != yaml.ScalarNode || start.Value == "" || end.Value == "" {
		return "", "", false, NewExitError(ExitFilesystem, "error: managed AGENTS.md requires start_marker and end_marker")
	}
	return start.Value, end.Value, true, nil
}

func clearManagedContextSection(data []byte, start, end string) ([]byte, error) {
	startBytes, endBytes := []byte(start), []byte(end)
	if bytes.Count(data, startBytes) != 1 || bytes.Count(data, endBytes) != 1 {
		return nil, fmt.Errorf("expected exactly one configured marker pair")
	}
	startAt, endAt := bytes.Index(data, startBytes), bytes.Index(data, endBytes)
	if startAt >= endAt {
		return nil, fmt.Errorf("markers are missing or out of order")
	}
	startLineEnd := bytes.IndexByte(data[startAt+len(startBytes):], '\n')
	if startLineEnd < 0 {
		return nil, fmt.Errorf("start marker is not a complete line")
	}
	startLineEnd += startAt + len(startBytes) + 1
	endLineStart := bytes.LastIndex(data[:endAt], []byte("\n")) + 1
	if endLineStart < startLineEnd || !bytes.HasPrefix(data[endLineStart:], endBytes) {
		return nil, fmt.Errorf("markers are not on distinct lines")
	}
	next := make([]byte, 0, len(data)-(endLineStart-startLineEnd))
	next = append(next, data[:startLineEnd]...)
	next = append(next, data[endLineStart:]...)
	return next, nil
}

func (p *projectOverwritePlan) apply(ctx context.Context, held *heldLocks) error {
	if held == nil {
		return filesystemError("error: project lock is required for overwrite reset")
	}
	if err := held.requireContext(ctx, p.root); err != nil {
		return err
	}
	// Detect concurrent edits before the first destructive namespace mutation.
	for _, file := range p.files {
		if file.symlink {
			if err := verifyOverwriteSymlink(file); err != nil {
				return err
			}
			continue
		}
		current, _, err := readMCPFile(file.path, true)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, file.before) {
			return filesystemError("error: project configuration changed during overwrite: " + file.path)
		}
	}
	for _, directory := range p.directories {
		current, err := snapshotOverwriteDirectory(directory.path)
		if err != nil {
			return err
		}
		if current.existed != directory.existed || !bytes.Equal(current.before, directory.before) {
			return filesystemError("error: overwrite namespace changed during preparation: " + directory.path)
		}
	}
	for _, directory := range p.directories {
		if directory.existed {
			if err := clearOverwriteDirectory(directory.path); err != nil {
				return err
			}
		}
	}
	for _, file := range p.files {
		if file.symlink {
			if err := verifyOverwriteSymlink(file); err != nil {
				return err
			}
			if err := os.Remove(file.path); err != nil && !os.IsNotExist(err) {
				return filesystemError("error: cannot remove project configuration: "+file.path, err)
			}
			continue
		}
		current, _, err := readMCPFile(file.path, true)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, file.before) {
			return filesystemError("error: project configuration changed during overwrite: " + file.path)
		}
		if file.remove {
			if err := os.Remove(file.path); err != nil && !os.IsNotExist(err) {
				return filesystemError("error: cannot remove project configuration: "+file.path, err)
			}
			continue
		}
		if err := writeMCPFile(file.path, file.before, file.after, file.mode); err != nil {
			return err
		}
	}
	return nil
}

// verifyOverwriteSymlink confirms a remove-only entry is still the symlink
// captured at preparation time, without following it.
func verifyOverwriteSymlink(file overwriteFile) error {
	info, err := os.Lstat(file.path)
	if os.IsNotExist(err) {
		return filesystemError("error: project configuration changed during overwrite: " + file.path)
	}
	if err != nil {
		return filesystemError("error: cannot inspect overwrite symlink: "+file.path, err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return filesystemError("error: project configuration changed during overwrite: " + file.path)
	}
	target, err := os.Readlink(file.path)
	if err != nil {
		return filesystemError("error: cannot inspect overwrite symlink: "+file.path, err)
	}
	if !bytes.Equal([]byte(target), file.before) {
		return filesystemError("error: project configuration changed during overwrite: " + file.path)
	}
	return nil
}
func snapshotOverwriteDirectory(path string) (overwriteDirectory, error) {
	snapshot := overwriteDirectory{path: path}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return snapshot, nil
	}
	if err != nil {
		return snapshot, filesystemError("error: cannot inspect overwrite namespace: "+path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return snapshot, filesystemError("error: refusing symlinked overwrite namespace: " + path)
	}
	if !info.IsDir() {
		return snapshot, filesystemError("error: overwrite namespace is not a directory: " + path)
	}
	hash := sha256.New()
	var visit func(string, string) error
	visit = func(current, relative string) error {
		entry, err := os.Lstat(current)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(hash, "%s\x00%o\x00%d\x00%d\x00", relative, entry.Mode(), entry.Size(), entry.ModTime().UnixNano())
		if entry.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(current)
			if err != nil {
				return err
			}
			_, _ = hash.Write([]byte(target))
			return nil
		}
		if entry.IsDir() {
			children, err := os.ReadDir(current)
			if err != nil {
				return err
			}
			for _, child := range children {
				childRelative := filepath.Join(relative, child.Name())
				if err := visit(filepath.Join(current, child.Name()), childRelative); err != nil {
					return err
				}
			}
			return nil
		}
		if entry.Mode().IsRegular() {
			content, err := os.ReadFile(current) //nolint:gosec // current is a non-symlink regular file inside the locked project namespace.
			if err != nil {
				return err
			}
			_, _ = hash.Write(content)
		}
		return nil
	}
	if err := visit(path, "."); err != nil {
		return snapshot, filesystemError("error: cannot snapshot overwrite namespace: "+path, err)
	}
	snapshot.existed = true
	snapshot.before = hash.Sum(nil)
	return snapshot, nil
}
func clearOverwriteDirectory(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return filesystemError("error: cannot inspect overwrite namespace: "+path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return filesystemError("error: refusing unsafe overwrite namespace: " + path)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return filesystemError("error: cannot read overwrite namespace: "+path, err)
	}
	for _, entry := range entries {
		child := filepath.Join(path, entry.Name())
		info, err := os.Lstat(child)
		if err != nil {
			return filesystemError("error: cannot inspect overwrite entry: "+child, err)
		}
		if info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			if err := clearOverwriteDirectory(child); err != nil {
				return err
			}
			if err := os.Remove(child); err != nil {
				return filesystemError("error: cannot remove overwrite entry: "+child, err)
			}
		} else if err := os.Remove(child); err != nil {
			return filesystemError("error: cannot remove overwrite entry: "+child, err)
		}
	}
	return nil
}

func packageMCPDependencies(document *manifestDocument) ([]MCPDependency, error) {
	root, err := apmManifestMapping(document.document)
	if err != nil {
		return nil, err
	}
	dependencies := mappingValue(root, "dependencies")
	if dependencies == nil || dependencies.Tag == "!!null" {
		return nil, nil
	}
	if dependencies.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("dependencies must be a mapping")
	}
	mcp := mappingValue(dependencies, "mcp")
	if mcp == nil || mcp.Tag == "!!null" {
		return nil, nil
	}
	if mcp.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("dependencies.mcp must be a list")
	}
	result := make([]MCPDependency, 0, len(mcp.Content))
	for index, node := range mcp.Content {
		if err := validatePackageMCPDependencyNode(node); err != nil {
			return nil, fmt.Errorf("unsupported dependencies.mcp declaration at index %d: %w", index, err)
		}
		dependency, ok := projectMCPDependency(node)
		if !ok {
			return nil, fmt.Errorf("unsupported dependencies.mcp declaration at index %d; expected a mapping with a name", index)
		}
		result = append(result, dependency)
	}
	return result, nil
}
func validatePackageMCPDependencyNode(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("expected an object")
	}
	for _, key := range []string{"name", "transport", "command", "url"} {
		value := mappingValue(node, key)
		if value == nil || value.Tag == "!!null" {
			continue
		}
		if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
			return fmt.Errorf("%s must be a string", key)
		}
		if key == "name" && strings.TrimSpace(value.Value) == "" {
			return fmt.Errorf("name must be a non-empty string")
		}
	}
	if args := mappingValue(node, "args"); args != nil && args.Tag != "!!null" {
		if args.Kind != yaml.SequenceNode {
			return fmt.Errorf("args must be a list of strings")
		}
		for _, value := range args.Content {
			if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
				return fmt.Errorf("args must be a list of strings")
			}
		}
	}
	for _, key := range []string{"env", "headers"} {
		values := mappingValue(node, key)
		if values == nil || values.Tag == "!!null" {
			continue
		}
		if values.Kind != yaml.MappingNode {
			return fmt.Errorf("%s must be a mapping of strings", key)
		}
		for index := 0; index+1 < len(values.Content); index += 2 {
			entryKey, value := values.Content[index], values.Content[index+1]
			if entryKey.Kind != yaml.ScalarNode || entryKey.Tag != "!!str" || value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
				return fmt.Errorf("%s must be a mapping of strings", key)
			}
		}
	}
	if registry := mappingValue(node, "registry"); registry != nil && registry.Tag != "!!null" {
		if registry.Kind != yaml.ScalarNode || registry.Tag != "!!str" && registry.Tag != "!!bool" {
			return fmt.Errorf("registry must be a boolean or string")
		}
	}
	return nil
}

func validateOverwritePiMCPEntry(entry CatalogEntry) error {
	switch entry.Transport {
	case "stdio":
		if strings.TrimSpace(entry.Command) == "" {
			return fmt.Errorf("stdio definition has no command")
		}
	case "http", "sse":
		if strings.TrimSpace(entry.URL) == "" {
			return fmt.Errorf("%s definition has no URL", entry.Transport)
		}
	default:
		return fmt.Errorf("cannot represent transport %q in Pi", entry.Transport)
	}
	return nil
}

// overwritePreviewPlan is the pre-computed, renderable destruction plan
// for the TUI overwrite confirmation. It mirrors prepareProjectOverwrite
// without mutating anything.
type overwritePreviewPlan struct {
	TargetChanges []string
	DroppedDeps   []string
	Paths         []string
}

// computeOverwritePreviewPlan derives the confirmation preview from the
// same prepared reset plan execution uses, so preview and apply cannot
// drift. Dropped dependencies are computed from the actual
// dependencies.apm YAML nodes against the final selection, mirroring
// replaceAPM retention exactly. On any preparation error it returns the
// error so the caller can surface it instead of silently substituting an
// approximate static wipe list.
func computeOverwritePreviewPlan(opts ProjectSelectionOptions, document *manifestDocument, desired []APMDependency, relocations map[string]string, mcpCatalog []CatalogEntry, selectedMCP []MCPDependency, selection ProjectSelection) (overwritePreviewPlan, error) {
	manifest := document.projection
	plan := overwritePreviewPlan{}
	declared := normalizeStringSlice(manifest.Targets)
	for _, t := range declared {
		if t == "pi" {
			plan.TargetChanges = append(plan.TargetChanges, "pi -> agent-skills (reset namespace only; pi stays in targets:)")
		}
	}
	if manifest.XInstill != nil {
		for _, t := range normalizeStringSlice(manifest.XInstill.Targets) {
			if t == "omp" {
				plan.TargetChanges = append(plan.TargetChanges, "omp -> agent-skills (reset namespace only; omp stays in x-instill.targets)")
			}
		}
	}
	plan.DroppedDeps = droppedAPMDependencies(document, desired, relocations)
	// Use the exact execution inputs: the real MCP catalog and the
	// staged selection (built the same way as buildProjectSelectionPlan).
	// Apply the staged APM replacement to a fresh copy of the
	// in-memory document so SSE preflight in prepareOverwriteReset
	// validates the replacement dependencies.apm, exactly as
	// execution does after replaceAPM — deselecting an SSE plugin
	// clears the error and newly selecting one surfaces it. The
	// preview manifest also carries the staged MCP dependencies so
	// OMP retained-server validation sees the final selection.
	// Reuse the caller's document (which may carry first-use target
	// seeding that exists only in memory) rather than reloading from
	// disk, then apply the staged APM replacement to it.
	previewDocument := document
	if err := previewDocument.replaceAPM(desired, relocations); err != nil {
		return overwritePreviewPlan{}, err
	}
	previewDocument.refreshProjection()
	previewManifest := previewDocument.projection
	previewManifest.Dependencies.MCP = selectedMCP
	previewOpts := opts
	previewOpts.Selection = selection
	reset, err := prepareOverwriteReset(previewOpts, previewManifest, mcpCatalog, previewDocument)
	if err != nil {
		return overwritePreviewPlan{}, err
	}
	plan.Paths = reset.resetPaths()
	// Instruction removals happen via projectContentSnapshot.publish,
	// not via reset directories/files: list every existing instruction
	// file that the staged selection does not retain.
	plan.Paths = append(plan.Paths, instructionRemovalPaths(opts.Project.Root, selection.Instructions)...)
	plan.Paths = sortUniqueStrings(plan.Paths)
	return plan, nil
}

func sortUniqueStrings(values []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(values))
	for _, v := range values {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// instructionRemovalPaths lists existing .apm/instructions/*.instructions.md
// files whose instruction is not in the staged selection. publish() removes
// every non-retained instruction file, so the preview must name them.
func instructionRemovalPaths(root string, selected []string) []string {
	kept := map[string]struct{}{}
	for _, name := range selected {
		kept[sanitizeContentName(name)+".instructions.md"] = struct{}{}
	}
	matches, err := filepath.Glob(filepath.Join(root, ".apm", "instructions", "*.instructions.md"))
	if err != nil {
		return nil
	}
	var out []string
	for _, match := range matches {
		if _, ok := kept[filepath.Base(match)]; ok {
			continue
		}
		if rel, err := filepath.Rel(root, match); err == nil {
			out = append(out, filepath.ToSlash(rel))
		}
	}
	return out
}

// droppedAPMDependencies lists, in manifest order, the dependencies.apm
// entries replaceAPM would remove for the given desired selection:
// unsupported nodes, locals not in desiredLocals (or a relocation
// canonical match), and Git entries whose stable identity is not
// desired. Labels come from the node itself.
func droppedAPMDependencies(document *manifestDocument, desired []APMDependency, relocations map[string]string) []string {
	root, err := apmManifestMapping(document.document)
	if err != nil {
		return nil
	}
	dependencies := mappingValue(root, "dependencies")
	if dependencies == nil || dependencies.Kind != yaml.MappingNode {
		return nil
	}
	sequence := mappingValue(dependencies, "apm")
	if sequence == nil || sequence.Kind != yaml.SequenceNode {
		return nil
	}
	desiredByStable := make(map[string]APMDependency, len(desired))
	desiredLocals := make(map[string]APMDependency, len(desired))
	for _, dependency := range desired {
		if dependency.Git != nil {
			desiredByStable[dependency.stableIdentity()] = dependency
			continue
		}
		desiredLocals[filepath.Clean(dependency.Local)] = dependency
	}
	// Mirror replaceAPM's first pass: record which locals have an
	// object-form (mapping) entry. A duplicate scalar is only dropped
	// when no mapping-form entry exists for that local.
	hasObjectForLocal := make(map[string]bool)
	type rawEntry struct {
		node       *yaml.Node
		dependency APMDependency
		supported  bool
	}
	raw := make([]rawEntry, 0, len(sequence.Content))
	for _, node := range sequence.Content {
		dependency, supported := projectAPMDependency(node, document.dir(), false)
		if supported && dependency.Git == nil && node.Kind == yaml.MappingNode {
			key := filepath.Clean(dependency.Local)
			if wanted, ok := desiredLocals[key]; ok {
				hasObjectForLocal[filepath.Clean(wanted.Local)] = true
			} else if canonicalPath, found := relocations[key]; found {
				if wanted, ok := desiredLocals[filepath.Clean(canonicalPath)]; ok {
					hasObjectForLocal[filepath.Clean(wanted.Local)] = true
				}
			}
		}
		raw = append(raw, rawEntry{node: node, dependency: dependency, supported: supported})
	}
	var dropped []string
	matched := make(map[string]struct{}, len(desired))
	for _, item := range raw {
		if !item.supported {
			dropped = append(dropped, nodeText(item.node))
			continue
		}
		if item.dependency.Git != nil {
			if _, ok := desiredByStable[item.dependency.stableIdentity()]; !ok {
				dropped = append(dropped, item.dependency.Git.Repository)
				continue
			}
			matched[item.dependency.stableIdentity()] = struct{}{}
			continue
		}
		key := filepath.Clean(item.dependency.Local)
		wanted, ok := desiredLocals[key]
		if !ok {
			if canonicalPath, found := relocations[key]; found {
				wanted, ok = desiredLocals[filepath.Clean(canonicalPath)]
			}
		}
		if !ok {
			dropped = append(dropped, item.dependency.Local)
			continue
		}
		canonicalKey := filepath.Clean(wanted.Local)
		matchKey := "local:" + canonicalKey
		if _, duplicate := matched[matchKey]; duplicate && !hasObjectForLocal[canonicalKey] {
			dropped = append(dropped, item.dependency.Local)
			continue
		}
		matched[matchKey] = struct{}{}
	}
	return dropped
}

func nodeText(node *yaml.Node) string {
	if node == nil {
		return ""
	}
	switch node.Kind {
	case yaml.ScalarNode:
		return node.Value
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == "id" {
				return node.Content[i+1].Value
			}
		}
		return "unsupported dependency"
	default:
		return "unsupported dependency"
	}
}

func (p overwritePreviewPlan) lines() []string {
	var out []string
	for _, change := range p.TargetChanges {
		out = append(out, "target change: "+change)
	}
	for _, dep := range p.DroppedDeps {
		out = append(out, "dropped unmanaged dependency: "+dep)
	}
	out = append(out, p.Paths...)
	return out
}
