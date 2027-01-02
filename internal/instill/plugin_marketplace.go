package instill

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

const (
	pluginMarketplaceSource           = "marketplace"
	maxMarketplaceMetadataBytes int64 = 1 << 20
	maxMarketplacePlugins             = 256
	maxMarketplaceNameLength          = 128
)

var marketplaceNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// PluginMarketplaceFormat identifies the publisher format used to discover plugins.
type PluginMarketplaceFormat string

// PluginMarketplaceFormatClaude selects Claude marketplace metadata.
const PluginMarketplaceFormatClaude PluginMarketplaceFormat = "claude"

// PluginMarketplaceFormatCodex selects Codex marketplace metadata.
const PluginMarketplaceFormatCodex PluginMarketplaceFormat = "codex"

// PluginMarketplaceOptions configures one repository-backed marketplace import.
// Format may be empty when the repository contains exactly one supported index.
type PluginMarketplaceOptions struct {
	// LibraryPath is the root of the configured Library.
	LibraryPath string
	// Repository is a Git repository identifier (owner/repo shorthand or a
	// full Git URL).
	Repository string
	// Format selects an index explicitly; empty detects the sole supported index.
	Format PluginMarketplaceFormat
	// Runner executes the Git operations used to resolve the repository snapshot.
	Runner CommandRunner
	// Stdout receives the import report.
	Stdout io.Writer
}

type marketplaceFile struct {
	Name    string                  `json:"name"`
	Plugins []marketplaceFilePlugin `json:"plugins"`
}

type marketplaceFilePlugin struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Source      json.RawMessage `json:"source"`
}

type codexMarketplaceSource struct {
	Type string `json:"source"`
	Path string `json:"path"`
}

type pluginMarketplaceSourceRef struct {
	repository string
	format     PluginMarketplaceFormat
	ref        string
	branchOnly bool
}

// marketplaceDownload is the result of resolving a marketplace repository
// into an ephemeral snapshot. No disk mirror is created: entries are direct
// git pins into the marketplace repository.
type marketplaceDownload struct {
	name, url, sha, tracking string
	format                   PluginMarketplaceFormat
	entries                  []CatalogEntry
	skipped                  []string
	githubIndex              bool
}

// AddPluginMarketplace resolves the default-branch commit of one plugin
// marketplace and catalogs its installable plugins as direct git pins.
// Nothing is copied into the library.
func AddPluginMarketplace(ctx context.Context, options PluginMarketplaceOptions) error {
	root := options.LibraryPath
	boundedCtx, cancel := context.WithTimeout(ctx, remoteGitTimeout)
	defer cancel()
	dl, err := downloadPluginMarketplace(
		boundedCtx,
		pluginMarketplaceSourceRef{repository: options.Repository, format: options.Format},
		options.Runner,
	)
	if err != nil {
		return err
	}
	if err := boundedContextError(boundedCtx, dl.url); err != nil {
		return err
	}
	err = withRootLocks(boundedCtx, []string{root}, func(ctx context.Context, held *heldLocks) error {
		if err := boundedContextError(ctx, dl.url); err != nil {
			return err
		}
		plugins, err := LoadCatalog(root, LibraryTypePlugin)
		if err != nil {
			return err
		}
		if len(marketplaceRows(plugins, dl.name)) > 0 {
			return NewExitError(ExitGeneral, "error: plugin marketplace already exists: "+dl.name+"; run 'instill library update plugin-marketplace "+dl.name+"'")
		}
		if existing := marketplaceRowsForRepository(plugins, dl.url); len(existing) > 0 {
			return NewExitError(ExitGeneral, "error: plugin marketplace repository already exists: "+repositoryDisplayName(dl.url))
		}
		if err := requireNoPluginNameCollision(plugins, dl.entries); err != nil {
			return err
		}
		skillEntries, err := LoadCatalog(root, LibraryTypeSkill)
		if err != nil {
			return err
		}
		if err := requireNoCrossTypeGitCollision(dl.entries, skillEntries, LibraryTypeSkill); err != nil {
			return err
		}
		for i := range dl.entries {
			dl.entries[i].RefTracking = dl.tracking
		}
		return writeCatalogLocked(ctx, held, root, LibraryTypePlugin, append(plugins, dl.entries...))
	})
	if err != nil {
		return err
	}
	return writeMarketplaceReport(options.Stdout, append(dl.skipped, fmt.Sprintf("added plugin marketplace %s from %s at %s: %d plugins", dl.name, repositoryDisplayName(dl.url), dl.sha[:12], len(dl.entries))))
}

// UpdatePluginMarketplace re-resolves a marketplace's plugins as direct git
// pins at the latest default-branch commit of the repository they came from.
func UpdatePluginMarketplace(ctx context.Context, root, name string, runner CommandRunner, stdout io.Writer) error {
	plugins, err := LoadCatalog(root, LibraryTypePlugin)
	if err != nil {
		return err
	}
	current := marketplaceRows(plugins, name)
	if len(current) == 0 {
		return NewExitError(ExitGeneral, "error: unknown plugin marketplace: "+name)
	}
	source := pluginMarketplaceSourceRef{
		repository: current[0].Repository,
		format:     current[0].MarketplaceFormat,
	}
	boundedCtx, cancel := context.WithTimeout(ctx, remoteGitTimeout)
	defer cancel()
	dl, err := downloadPluginMarketplace(boundedCtx, source, runner)
	if err != nil {
		return err
	}
	if dl.name != name {
		return NewExitError(ExitGeneral, "error: plugin marketplace name changed from "+name+" to "+dl.name+"; remove it from the catalog and add it again")
	}
	if err := boundedContextError(boundedCtx, dl.url); err != nil {
		return err
	}
	err = withRootLocks(boundedCtx, []string{root}, func(ctx context.Context, held *heldLocks) error {
		if err := boundedContextError(ctx, dl.url); err != nil {
			return err
		}
		locked, err := LoadCatalog(root, LibraryTypePlugin)
		if err != nil {
			return err
		}
		lockedCurrent := marketplaceRows(locked, name)
		if len(lockedCurrent) == 0 {
			return concurrentCatalogConflict("plugin marketplace", name)
		}
		for _, row := range lockedCurrent {
			if row.Repository != current[0].Repository || row.MarketplaceFormat != current[0].MarketplaceFormat {
				return concurrentCatalogConflict("plugin marketplace", name)
			}
		}
		others := make([]CatalogEntry, 0, len(locked))
		for _, entry := range locked {
			if !isMarketplaceEntry(entry, name) {
				others = append(others, entry)
			}
		}
		if err := requireNoPluginNameCollision(others, dl.entries); err != nil {
			return err
		}
		skillEntries, err := LoadCatalog(root, LibraryTypeSkill)
		if err != nil {
			return err
		}
		if err := requireNoCrossTypeGitCollision(dl.entries, skillEntries, LibraryTypeSkill); err != nil {
			return err
		}
		for i := range dl.entries {
			dl.entries[i].RefTracking = dl.tracking
		}
		return writeCatalogLocked(ctx, held, root, LibraryTypePlugin, append(others, dl.entries...))
	})
	if err != nil {
		return err
	}
	return writeMarketplaceReport(stdout, append(dl.skipped, fmt.Sprintf("updated plugin marketplace %s to %s: %d plugins", name, dl.sha[:12], len(dl.entries))))
}

// downloadPluginMarketplace checks out the commit for source.ref (or the
// default-branch HEAD when ref is empty) into an ephemeral temporary
// directory outside the library, resolves its plugins, and removes the
// checkout. Reachability validation is always on, so an explicit
// --ref <40-char-sha> pin cannot bypass origin-reachability checks.
func downloadPluginMarketplace(ctx context.Context, source pluginMarketplaceSourceRef, runner CommandRunner) (*marketplaceDownload, error) {
	if source.format != "" && source.format != PluginMarketplaceFormatClaude && source.format != PluginMarketplaceFormatCodex {
		return nil, NewExitError(ExitGeneral, "error: unsupported plugin marketplace format: "+string(source.format))
	}
	snapshot, tracking, err := openGitSnapshotWithTracking(ctx, source.repository, source.ref, runner, true, resolveOptions{BranchOnly: source.branchOnly})
	if err != nil {
		return nil, err
	}
	defer snapshot.close()

	staging, err := os.MkdirTemp("", "instill-marketplace-")
	if err != nil {
		return nil, NewExitError(ExitFilesystem, "error: cannot create plugin marketplace staging directory: "+err.Error())
	}
	defer func() { _ = os.RemoveAll(staging) }()
	if err := snapshot.checkoutTo(staging); err != nil {
		return nil, err
	}

	format, metadataPath, err := locateMarketplaceMetadata(staging, source.format)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(metadataPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, NewExitError(ExitGeneral, "error: remote marketplace metadata is not a regular file: "+filepath.ToSlash(strings.TrimPrefix(metadataPath, staging+string(filepath.Separator))))
	}
	if info.Size() > maxMarketplaceMetadataBytes {
		return nil, NewExitError(ExitGeneral, "error: remote marketplace metadata exceeds size limit")
	}
	data, err := os.ReadFile(metadataPath) //nolint:gosec // Path is inside the staging directory created above.
	if err != nil {
		return nil, NewExitError(ExitGeneral, "error: malformed remote marketplace metadata")
	}
	var mf marketplaceFile
	if len(bytes.TrimSpace(data)) == 0 || json.Unmarshal(data, &mf) != nil {
		return nil, NewExitError(ExitGeneral, "error: malformed remote marketplace metadata")
	}
	if !validMarketplaceName(mf.Name) {
		return nil, NewExitError(ExitGeneral, "error: remote marketplace name is missing or invalid")
	}
	if len(mf.Plugins) > maxMarketplacePlugins {
		return nil, NewExitError(ExitGeneral, "error: remote marketplace contains too many plugins")
	}
	seen := make(map[string]struct{}, len(mf.Plugins))
	for _, plugin := range mf.Plugins {
		if !validMarketplacePluginName(plugin.Name) {
			return nil, NewExitError(ExitGeneral, "error: remote marketplace plugin name is invalid")
		}
		if _, ok := seen[plugin.Name]; ok {
			return nil, NewExitError(ExitGeneral, "error: duplicate remote marketplace plugin name: "+plugin.Name)
		}
		seen[plugin.Name] = struct{}{}
	}

	stagingReal, err := filepath.EvalSymlinks(staging)
	if err != nil {
		return nil, NewExitError(ExitFilesystem, "error: cannot resolve plugin marketplace staging directory: "+err.Error())
	}
	dl := &marketplaceDownload{name: mf.Name, url: snapshot.url, sha: snapshot.sha, tracking: tracking, format: format, githubIndex: strings.HasPrefix(filepath.ToSlash(strings.TrimPrefix(metadataPath, staging+string(filepath.Separator))), ".github/plugin/")}
	for _, plugin := range mf.Plugins {
		entry, reason := dl.resolvePlugin(stagingReal, staging, plugin)
		if reason != "" {
			dl.skipped = append(dl.skipped, fmt.Sprintf("skipped: %s (%s)", plugin.Name, reason))
			continue
		}
		dl.entries = append(dl.entries, entry)
	}
	if len(dl.entries) == 0 {
		if len(dl.skipped) > 0 {
			return dl, NewExitError(ExitGeneral, "error: remote marketplace has no installable plugins: "+strings.Join(dl.skipped, "; "))
		}
		return nil, NewExitError(ExitGeneral, "error: remote marketplace has no installable plugins")
	}
	return dl, nil
}

// resolvePlugin maps one marketplace plugin to a direct git catalog row, or
// returns the reason it cannot be installed from the marketplace tree.
func (dl *marketplaceDownload) resolvePlugin(stagingReal, staging string, plugin marketplaceFilePlugin) (CatalogEntry, string) {
	source, reason := marketplacePluginSourcePath(plugin.Source, dl.format)
	if reason != "" {
		return CatalogEntry{}, reason
	}
	rel, err := normalizeMarketplaceSource(source)
	if err != nil {
		return CatalogEntry{}, "invalid source path"
	}
	dir := filepath.Join(staging, filepath.FromSlash(rel))
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return CatalogEntry{}, "source not found"
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil || !isInOrUnderDir(stagingReal, realDir) {
		return CatalogEntry{}, "source outside marketplace"
	}
	marker, reason := marketplacePluginManifest(dir, dl.format, plugin.Name, dl.githubIndex)
	if reason != "" {
		return CatalogEntry{}, reason
	}
	description := plugin.Description
	if strings.TrimSpace(description) == "" {
		if meta, err := loadPluginMetadata(marker); err == nil {
			description = meta.Description
		}
	}
	return CatalogEntry{
		Type:              LibraryTypePlugin,
		Name:              dl.name + "/" + plugin.Name,
		Category:          dl.name,
		Path:              rel,
		Source:            "git",
		Repository:        dl.url,
		Ref:               dl.sha,
		Description:       description,
		MarketplaceFormat: dl.format,
	}, ""
}

func locateMarketplaceMetadata(staging string, requested PluginMarketplaceFormat) (PluginMarketplaceFormat, string, error) {
	type candidate struct {
		format PluginMarketplaceFormat
		path   string
		rel    string
		info   os.FileInfo
	}

	candidates := make([]candidate, 0, 3)
	for _, format := range []PluginMarketplaceFormat{PluginMarketplaceFormatClaude, PluginMarketplaceFormatCodex} {
		for _, rel := range marketplaceMetadataPaths(format) {
			path := filepath.Join(staging, filepath.FromSlash(rel))
			info, err := os.Lstat(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return "", "", NewExitError(ExitFilesystem, "error: cannot inspect remote marketplace metadata: "+err.Error())
			}
			candidates = append(candidates, candidate{format: format, path: path, rel: rel, info: info})
		}
	}

	if requested != "" {
		for _, candidate := range candidates {
			if candidate.format == requested {
				if !candidate.info.Mode().IsRegular() {
					return "", "", NewExitError(ExitGeneral, "error: remote marketplace metadata is not a regular file: "+candidate.rel)
				}
				return candidate.format, candidate.path, nil
			}
		}
		return "", "", NewExitError(ExitGeneral, "error: remote marketplace metadata is missing: "+marketplaceMetadataPath(requested))
	}

	if len(candidates) == 0 {
		return "", "", NewExitError(ExitGeneral, "error: remote marketplace metadata is missing: expected .claude-plugin/marketplace.json, .github/plugin/marketplace.json, or .agents/plugins/marketplace.json")
	}
	formats := map[PluginMarketplaceFormat]struct{}{}
	for _, candidate := range candidates {
		formats[candidate.format] = struct{}{}
	}
	if len(formats) > 1 {
		return "", "", NewExitError(ExitGeneral, "error: remote marketplace format is ambiguous; pass --format claude or --format codex")
	}
	if !candidates[0].info.Mode().IsRegular() {
		return "", "", NewExitError(ExitGeneral, "error: remote marketplace metadata is not a regular file: "+candidates[0].rel)
	}
	return candidates[0].format, candidates[0].path, nil
}

func marketplaceMetadataPaths(format PluginMarketplaceFormat) []string {
	switch format {
	case PluginMarketplaceFormatClaude:
		return []string{".claude-plugin/marketplace.json", ".github/plugin/marketplace.json"}
	case PluginMarketplaceFormatCodex:
		return []string{".agents/plugins/marketplace.json"}
	default:
		return nil
	}
}

func marketplaceMetadataPath(format PluginMarketplaceFormat) string {
	paths := marketplaceMetadataPaths(format)
	if len(paths) == 0 {
		return ""
	}
	return paths[0]
}

func marketplacePluginSourcePath(raw json.RawMessage, format PluginMarketplaceFormat) (string, string) {
	if len(raw) == 0 {
		return "", "invalid source path"
	}
	switch format {
	case PluginMarketplaceFormatClaude:
		var source string
		if err := json.Unmarshal(raw, &source); err != nil {
			return "", "external source"
		}
		return source, ""
	case PluginMarketplaceFormatCodex:
		var source codexMarketplaceSource
		if err := json.Unmarshal(raw, &source); err != nil || source.Type == "" {
			return "", "invalid source path"
		}
		if source.Type != "local" {
			return "", "external source"
		}
		return source.Path, ""
	default:
		return "", "invalid source path"
	}
}

func marketplacePluginManifest(dir string, format PluginMarketplaceFormat, pluginName string, githubIndex bool) (string, string) {
	// Format-specific primary manifest takes precedence: a valid primary
	// manifest accepts the bundle even if an alternate manifest differs.
	switch format {
	case PluginMarketplaceFormatClaude:
		if githubIndex {
			if p := filepath.Join(dir, ".github", "plugin", "plugin.json"); fileExistsInDir(dir, ".github/plugin/plugin.json") {
				manifest, _, malformed := readPluginManifestStrict(p)
				if malformed || strings.TrimSpace(manifest.Name) == "" {
					return "", "invalid plugin manifest"
				}
				return p, ""
			}
		}
		if p := filepath.Join(dir, ".claude-plugin", "plugin.json"); fileExistsInDir(dir, ".claude-plugin/plugin.json") {
			manifest, _, malformed := readPluginManifestStrict(p)
			if malformed || strings.TrimSpace(manifest.Name) == "" {
				return "", "invalid plugin manifest"
			}
			return p, ""
		}
		// No Claude primary: fall through to the APM-installable gate.
	case PluginMarketplaceFormatCodex:
		// Codex bundles are gated below: installable only with an APM
		// marker other than .codex-plugin/plugin.json alone.
	}
	// APM-installable gate: at least one APM 1.0.2 installable package
	// manifest marker. A bundle with only .codex-plugin/plugin.json is
	// Codex-only and must be skipped.
	var found string
	for _, rel := range apmInstallableMarkers {
		if fileExistsInDir(dir, rel) {
			found = filepath.Join(dir, filepath.FromSlash(rel))
			break
		}
	}
	if found == "" {
		if _, err := os.Lstat(filepath.Join(dir, ".codex-plugin", "plugin.json")); err == nil {
			return "", "codex-only bundle: only .codex-plugin/plugin.json, no APM-installable manifest"
		}
		return "", "no plugin manifest"
	}
	// Malformed JSON in any present JSON manifest marker is an error,
	// never silently treated as absent.
	for _, rel := range []string{"plugin.json", ".claude-plugin/plugin.json", ".github/plugin/plugin.json", ".cursor-plugin/plugin.json", ".codex-plugin/plugin.json"} {
		if fileExistsInDir(dir, rel) {
			if _, _, malformed := readPluginManifestStrict(filepath.Join(dir, filepath.FromSlash(rel))); malformed {
				return "", "invalid plugin manifest"
			}
		}
	}
	portable, hasPortable := readPluginManifestLenient(filepath.Join(dir, "plugin.json"))
	compat, hasCompat := readPluginManifestLenient(filepath.Join(dir, ".codex-plugin", "plugin.json"))
	// Codex portable/compat manifests must carry a nonblank name.
	if format == PluginMarketplaceFormatCodex {
		if hasPortable && strings.TrimSpace(portable.Name) == "" {
			return "", "invalid plugin manifest"
		}
		if hasCompat && strings.TrimSpace(compat.Name) == "" {
			return "", "invalid plugin manifest"
		}
	}
	// Codex portable/compat conflict and name checks apply only when a
	// Codex manifest is present alongside an installable marker.
	if hasPortable && hasCompat && portable.Name != "" && compat.Name != "" && portable.Name != compat.Name {
		return "", "conflicting plugin manifests"
	}
	if hasPortable && portable.Name != "" && portable.Name != pluginName {
		return "", "plugin manifest name mismatch"
	}
	if hasCompat && compat.Name != "" && compat.Name != pluginName {
		return "", "plugin manifest name mismatch"
	}
	// Installable JSON manifests selected as the bundle's manifest must
	// carry a nonblank name (same rule as Codex/Claude primaries).
	for _, rel := range []string{".github/plugin/plugin.json", ".cursor-plugin/plugin.json"} {
		if fileExistsInDir(dir, rel) {
			if manifest, ok, _ := readPluginManifestStrict(filepath.Join(dir, filepath.FromSlash(rel))); ok && strings.TrimSpace(manifest.Name) == "" {
				return "", "invalid plugin manifest"
			}
		}
	}
	// Prefer the format-primary JSON manifest for description extraction:
	// Codex prefers the portable root plugin.json over the compat manifest.
	preference := []string{".claude-plugin/plugin.json", ".github/plugin/plugin.json", ".cursor-plugin/plugin.json", "plugin.json", ".codex-plugin/plugin.json"}
	if format == PluginMarketplaceFormatCodex {
		preference = []string{"plugin.json", ".codex-plugin/plugin.json", ".claude-plugin/plugin.json", ".github/plugin/plugin.json", ".cursor-plugin/plugin.json"}
	}
	for _, rel := range preference {
		if fileExistsInDir(dir, rel) {
			return filepath.Join(dir, filepath.FromSlash(rel)), ""
		}
	}
	return found, ""
}

var apmInstallableMarkers = []string{
	"plugin.json",
	".claude-plugin/plugin.json",
	".github/plugin/plugin.json",
	".cursor-plugin/plugin.json",
	"apm.yml",
	"SKILL.md",
}

func fileExistsInDir(dir, rel string) bool {
	info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel)))
	return err == nil && info.Mode().IsRegular()
}

// readPluginManifestLenient parses a JSON manifest without requiring a
// name, so manifests that omit name (common in fixtures) still validate.
// Non-object JSON (null, arrays, primitives) is not a manifest.
func readPluginManifestLenient(path string) (pluginMetadataFile, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return pluginMetadataFile{}, false
	}
	data, err := os.ReadFile(path) //nolint:gosec // Path is inside the checked-out repository staging tree.
	if err != nil {
		return pluginMetadataFile{}, false
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return pluginMetadataFile{}, false
	}
	var manifest pluginMetadataFile
	if json.Unmarshal(data, &manifest) != nil {
		return pluginMetadataFile{}, false
	}
	return manifest, true
}

// readPluginManifestStrict distinguishes missing from malformed JSON:
// ok=false/malformed=false when absent, malformed=true on invalid JSON
// or non-object JSON (null, arrays, primitives).
func readPluginManifestStrict(path string) (pluginMetadataFile, bool, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return pluginMetadataFile{}, false, false
	}
	data, err := os.ReadFile(path) //nolint:gosec // Path is inside the checked-out repository staging tree.
	if err != nil {
		return pluginMetadataFile{}, true, true
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return pluginMetadataFile{}, true, true
	}
	var manifest pluginMetadataFile
	if json.Unmarshal(data, &manifest) != nil {
		return pluginMetadataFile{}, true, true
	}
	return manifest, true, false
}

// requireNoCrossTypeGitCollision rejects any candidate whose canonical
// (host/repo, subpath) identity is already claimed by an entry in the
// other catalog. Candidates that are themselves updates of an existing
// row in the same catalog are not checked against that catalog here;
// callers pass the other catalog only.
func requireNoCrossTypeGitCollision(candidates, other []CatalogEntry, otherType LibraryType) error {
	for _, cand := range candidates {
		if cand.Source != "git" {
			continue
		}
		for _, existing := range other {
			if existing.Source == "git" && stableCatalogGitIdentity(existing) == stableCatalogGitIdentity(cand) {
				return NewExitError(ExitGeneral, "error: remote package already exists in "+string(otherType)+" catalog: "+existing.Name+" (same git repository and subpath as "+cand.Name+")")
			}
		}
	}
	return nil
}

// isMarketplaceEntry reports whether entry is a marketplace-sourced plugin
// belonging to marketplace name. Membership is immutable source metadata:
// a non-empty MarketplaceFormat plus a <marketplace>/<plugin> name prefix.
// Category is user-curated and must not gate membership.
func isMarketplaceEntry(entry CatalogEntry, name string) bool {
	return entry.Source == "git" && entry.MarketplaceFormat != "" &&
		strings.HasPrefix(entry.Name, name+"/") && validMarketplacePluginName(strings.TrimPrefix(entry.Name, name+"/"))
}

func marketplaceRows(entries []CatalogEntry, name string) []CatalogEntry {
	var rows []CatalogEntry
	for _, entry := range entries {
		if isMarketplaceEntry(entry, name) {
			rows = append(rows, entry)
		}
	}
	return rows
}

func marketplaceRowsForRepository(entries []CatalogEntry, repository string) []CatalogEntry {
	var rows []CatalogEntry
	for _, entry := range entries {
		if entry.Source == "git" && entry.MarketplaceFormat != "" && entry.Repository == repository {
			if prefix, _, ok := strings.Cut(entry.Name, "/"); ok && validMarketplaceName(prefix) {
				rows = append(rows, entry)
			}
		}
	}
	return rows
}

func requireNoPluginNameCollision(existing, entries []CatalogEntry) error {
	names := make(map[string]struct{}, len(existing))
	for _, entry := range existing {
		names[entry.Name] = struct{}{}
	}
	for _, entry := range entries {
		if _, ok := names[entry.Name]; ok {
			return NewExitError(ExitGeneral, "error: plugin already exists: "+entry.Name)
		}
	}
	return nil
}

// repositoryDisplayName renders a clone URL for reports: the owner/repo
// shorthand for GitHub repositories, the URL itself otherwise.
func repositoryDisplayName(url string) string {
	if parsed, err := parseGitRepository(url); err == nil && strings.EqualFold(parsed.host, "github.com") {
		return parsed.repoPath
	}
	return url
}

func writeMarketplaceReport(stdout io.Writer, lines []string) error {
	for _, line := range lines {
		if err := writeLine(stdout, line); err != nil {
			return NewExitError(ExitFilesystem, "error: cannot write output: "+err.Error())
		}
	}
	return nil
}

// validMarketplacePluginName reports whether name is usable as a marketplace
// plugin name. Names containing "/" are rejected because the picker derives
// categories from "/" separated names.
func validMarketplacePluginName(name string) bool {
	if name == "" || len(name) > maxMarketplaceNameLength || strings.TrimSpace(name) != name || strings.Contains(name, "/") {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func validMarketplaceName(name string) bool {
	return len(name) <= maxMarketplaceNameLength && marketplaceNamePattern.MatchString(name)
}

func normalizeMarketplaceSource(source string) (string, error) {
	if source == "." || source == "./" {
		return ".", nil
	}
	return normalizeRepositoryRelativePath(source)
}

func normalizeRepositoryRelativePath(source string) (string, error) {
	if source == "" || strings.HasPrefix(source, "/") || strings.Contains(source, ":") || strings.Contains(source, "\\") || strings.ContainsRune(source, '\x00') {
		return "", NewExitError(ExitGeneral, "error: marketplace plugin source must be a repository-local slash path")
	}
	for _, segment := range strings.Split(source, "/") {
		if segment == ".." {
			return "", NewExitError(ExitGeneral, "error: marketplace plugin source must not contain ..")
		}
	}
	normalized := path.Clean(source)
	if normalized == "." || strings.HasPrefix(normalized, "../") {
		return "", NewExitError(ExitGeneral, "error: marketplace plugin source must be a repository-local slash path")
	}
	return normalized, nil
}
