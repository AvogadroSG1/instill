package instill

import (
	"context"
	"encoding/json"
	"path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

type RemotePluginOptions struct {
	Path       string
	Ref        string
	BranchOnly bool
}

// AddRemotePlugin adds a remote plugin with default discovery and HEAD
// pinning.
func AddRemotePlugin(ctx context.Context, root, repository string, runner CommandRunner) error {
	return AddRemotePluginWithOptions(ctx, root, repository, runner, RemotePluginOptions{})
}

// AddRemotePluginWithOptions adds a remote plugin honoring an explicit
// package path and ref. Re-adding the same package (by stable identity)
// through a different transport URL is a no-op: the first add wins.
func AddRemotePluginWithOptions(ctx context.Context, root, repository string, runner CommandRunner, options RemotePluginOptions) error {
	boundedCtx, cancel := context.WithTimeout(ctx, remoteGitTimeout)
	defer cancel()
	entry, err := resolveRemotePlugin(boundedCtx, repository, runner, options)
	if err != nil {
		return err
	}
	if err := boundedContextError(boundedCtx, entry.Repository); err != nil {
		return err
	}
	return withRootLocks(boundedCtx, []string{root}, func(ctx context.Context, held *heldLocks) error {
		if err := boundedContextError(ctx, entry.Repository); err != nil {
			return err
		}
		entries, err := LoadCatalog(root, LibraryTypePlugin)
		if err != nil {
			return err
		}
		for _, existing := range entries {
			if existing.Source == "git" && stableCatalogGitIdentity(existing) == stableCatalogGitIdentity(entry) {
				return nil
			}
			if existing.Name == entry.Name {
				return NewExitError(ExitGeneral, "error: plugin already exists: "+entry.Name)
			}
		}
		skillEntries, err := LoadCatalog(root, LibraryTypeSkill)
		if err != nil {
			return err
		}
		for _, existing := range skillEntries {
			if existing.Source == "git" && stableCatalogGitIdentity(existing) == stableCatalogGitIdentity(entry) {
				return NewExitError(ExitGeneral, "error: remote package already exists in skill catalog: "+existing.Name)
			}
		}
		return writeCatalogLocked(ctx, held, root, LibraryTypePlugin, append(entries, entry))
	})
}

// UpdateRemotePlugin re-resolves a remote plugin from its stored repository
// and path, preserving the entry when the resolved ref is unchanged.
func UpdateRemotePlugin(ctx context.Context, root, name string, runner CommandRunner) error {
	boundedCtx, cancel := context.WithTimeout(ctx, remoteGitTimeout)
	defer cancel()
	entries, err := LoadCatalog(root, LibraryTypePlugin)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name != name {
			continue
		}
		if entry.Source == pluginMarketplaceSource {
			return NewExitError(ExitGeneral, "error: plugin is marketplace-sourced; refresh with 'instill library update plugin-marketplace "+entry.Category+"'")
		}
		if entry.Source != "git" {
			return NewExitError(ExitGeneral, "error: plugin is not remotely sourced: "+name)
		}
		updated, err := resolveRemotePlugin(boundedCtx, entry.Repository, runner, RemotePluginOptions{Path: entry.Path})
		if err != nil {
			return err
		}
		if err := boundedContextError(boundedCtx, updated.Repository); err != nil {
			return err
		}
		snapshot := entry
		return withRootLocks(boundedCtx, []string{root}, func(ctx context.Context, held *heldLocks) error {
			emitMutationTestEvent("revalidation:remote-plugin:" + name)
			if err := boundedContextError(ctx, updated.Repository); err != nil {
				return err
			}
			lockedEntries, err := LoadCatalog(root, LibraryTypePlugin)
			if err != nil {
				return err
			}
			lockedIndex := -1
			for index, locked := range lockedEntries {
				if locked.Name == name {
					lockedIndex = index
					if !catalogRowSnapshotEqual(snapshot, locked) {
						return concurrentCatalogConflict("plugin", name)
					}
					updated.Category = locked.Category
					if locked.Description != "" {
						updated.Description = locked.Description
					}
					break
				}
			}
			if lockedIndex < 0 {
				return concurrentCatalogConflict("plugin", name)
			}
			if exactCatalogGitIdentity(updated) == exactCatalogGitIdentity(lockedEntries[lockedIndex]) {
				return nil
			}
			skillEntries, err := LoadCatalog(root, LibraryTypeSkill)
			if err != nil {
				return err
			}
			if err := requireNoCrossTypeGitCollision([]CatalogEntry{updated}, skillEntries, LibraryTypeSkill); err != nil {
				return err
			}
			lockedEntries[lockedIndex] = updated
			return writeCatalogLocked(ctx, held, root, LibraryTypePlugin, lockedEntries)
		})
	}
	return NewExitError(ExitGeneral, "error: unknown plugin: "+name)
}

var remotePluginManifests = []string{
	".claude-plugin/plugin.json",
	".codex-plugin/plugin.json",
	"plugin.json",
	"apm.yml",
}

var remotePluginMarketplaceIndexes = []string{
	".claude-plugin/marketplace.json",
	".github/plugin/marketplace.json",
	".agents/plugins/marketplace.json",
}

func resolveRemotePlugin(ctx context.Context, repository string, runner CommandRunner, options RemotePluginOptions) (CatalogEntry, error) {
	entry, snapshot, err := resolveRemotePluginSnapshot(ctx, repository, runner, options)
	if snapshot != nil {
		snapshot.close()
	}
	return entry, err
}

// resolveRemotePluginSnapshot resolves the ref and returns the open
// snapshot so a missing pinned subpath can be rediscovered at the same
// commit without a second ref lookup. The caller owns closing it.
func resolveRemotePluginSnapshot(ctx context.Context, repository string, runner CommandRunner, options RemotePluginOptions) (CatalogEntry, *gitSnapshot, error) {
	parsed, err := parseGitRepository(repository)
	if err != nil {
		return CatalogEntry{}, nil, err
	}
	name := lastPathSegment(parsed.repoPath)
	if name == "" {
		return CatalogEntry{}, nil, NewExitError(ExitGeneral, "error: repository "+repository+" does not name a plugin")
	}
	snapshot, tracking, err := openGitSnapshotWithTracking(ctx, repository, options.Ref, runner, true, resolveOptions{BranchOnly: options.BranchOnly})
	if err != nil {
		return CatalogEntry{}, nil, err
	}
	entry, err := locateRemotePlugin(snapshot, parsed.cloneURL, name, tracking, options.Path)
	if err != nil {
		return CatalogEntry{Type: LibraryTypePlugin, Name: name, Source: "git", Repository: parsed.cloneURL, Ref: snapshot.sha, RefTracking: tracking}, snapshot, err
	}
	return entry, snapshot, nil
}

// locateRemotePlugin finds the plugin package in an already-resolved
// snapshot. A pinned Path is probed directly; otherwise the root
// manifests or the single discovered package wins.
func locateRemotePlugin(snapshot *gitSnapshot, cloneURL, name, tracking, pinnedPath string) (CatalogEntry, error) {
	packagePath := "."
	if pinnedPath != "" {
		packagePath = normalizedGitPath(pinnedPath)
		if packagePath == "" {
			return CatalogEntry{}, NewExitError(ExitGeneral, "error: invalid --path "+pinnedPath)
		}
	}
	if description, found, err := probePluginManifests(snapshot, packagePath); err != nil {
		return CatalogEntry{}, err
	} else if found {
		return CatalogEntry{Type: LibraryTypePlugin, Name: name, Path: packagePath, Source: "git", Repository: cloneURL, Ref: snapshot.sha, RefTracking: tracking, Description: description}, nil
	}
	if pinnedPath != "" {
		return CatalogEntry{}, NewExitError(ExitGeneral, "error: remote plugin is missing .claude-plugin/plugin.json, .codex-plugin/plugin.json, plugin.json, or apm.yml at "+packagePath+" in "+snapshot.sha)
	}
	discovered, ok, err := discoverPluginPackage(snapshot)
	if err != nil {
		return CatalogEntry{}, err
	}
	if ok {
		if description, found, err := probePluginManifests(snapshot, discovered); err != nil {
			return CatalogEntry{}, err
		} else if found {
			return CatalogEntry{Type: LibraryTypePlugin, Name: name, Path: discovered, Source: "git", Repository: cloneURL, Ref: snapshot.sha, RefTracking: tracking, Description: description}, nil
		}
	}
	for _, index := range remotePluginMarketplaceIndexes {
		if snapshot.fileExists(index) {
			return CatalogEntry{}, NewExitError(ExitGeneral, "error: remote repository is a plugin marketplace; add it with 'instill library add plugin-marketplace "+cloneURL+"'")
		}
	}
	return CatalogEntry{}, NewExitError(ExitGeneral, "error: remote plugin is missing .claude-plugin/plugin.json, .codex-plugin/plugin.json, plugin.json, or apm.yml at "+snapshot.sha)
}

// probePluginManifests looks for an APM-installable plugin manifest inside
// packagePath, returning its description when one is found.
func probePluginManifests(snapshot *gitSnapshot, packagePath string) (string, bool, error) {
	for _, rel := range remotePluginManifests {
		file := rel
		if packagePath != "" && packagePath != "." {
			file = path.Join(packagePath, rel)
		}
		if !snapshot.fileExists(file) {
			continue
		}
		data, err := snapshot.regularFile(file)
		if err != nil {
			if isBoundedContextError(err) {
				return "", false, err
			}
			return "", false, NewExitError(ExitGeneral, "error: malformed remote plugin manifest: "+file)
		}
		if rel == "apm.yml" {
			var meta struct {
				Description string `yaml:"description"`
			}
			if err := yaml.Unmarshal(data, &meta); err != nil {
				return "", false, NewExitError(ExitGeneral, "error: malformed remote plugin manifest: apm.yml")
			}
			return strings.TrimSpace(meta.Description), true, nil
		}
		var meta pluginMetadataFile
		if err := json.Unmarshal(data, &meta); err != nil {
			return "", false, NewExitError(ExitGeneral, "error: malformed remote plugin manifest: "+file)
		}
		return strings.TrimSpace(meta.Description), true, nil
	}
	return "", false, nil
}

// discoverPluginPackage scans the tree for a single directory holding an
// APM-installable plugin manifest. Codex-only bundles (only
// .codex-plugin/plugin.json) are skipped and reported.
func discoverPluginPackage(snapshot *gitSnapshot) (string, bool, error) {
	files, err := snapshot.listFiles()
	if err != nil {
		return "", false, err
	}
	seen := map[string]bool{}
	var candidates []string
	codexOnly := false
	for _, file := range files {
		for _, rel := range []string{".claude-plugin/plugin.json", "plugin.json", "apm.yml"} {
			if strings.HasSuffix(file, "/"+rel) {
				if dir := strings.TrimSuffix(file, "/"+rel); dir != "" && dir != "." && !seen[dir] {
					seen[dir] = true
					candidates = append(candidates, dir)
				}
			}
		}
		if strings.HasSuffix(file, "/.codex-plugin/plugin.json") {
			codexOnly = true
		}
	}
	switch len(candidates) {
	case 0:
		if codexOnly {
			return "", false, NewExitError(ExitGeneral, "error: remote repository contains only Codex plugin bundles (.codex-plugin/plugin.json) with no project-scope APM-installable manifest")
		}
		return "", false, nil
	case 1:
		return candidates[0], true, nil
	default:
		sort.Strings(candidates)
		return "", false, NewExitError(ExitGeneral, "error: remote repository contains multiple plugin packages ("+strings.Join(candidates, ", ")+"); specify --path")
	}
}

func isCanonicalRemotePlugin(entry CatalogEntry) bool {
	if !isCanonicalRemoteRepository(entry.Repository) {
		return false
	}
	parsed, err := parseGitRepository(entry.Repository)
	if err != nil || parsed.repoPath == "" {
		return false
	}
	if entry.MarketplaceFormat != "" {
		// Marketplace-sourced git pins carry <marketplace>/<plugin> names.
		// Category is user-curated and may differ from the marketplace name.
		prefix, rest, ok := strings.Cut(entry.Name, "/")
		return ok && validMarketplaceName(prefix) && validMarketplacePluginName(rest) &&
			isCanonicalRemotePluginPath(entry.Path)
	}
	return lastPathSegment(parsed.repoPath) == entry.Name && isCanonicalRemotePluginPath(entry.Path)
}

func isCanonicalRemotePluginPath(path string) bool {
	normalized := normalizedGitPath(path)
	return normalized != "" && (path == "." || path == normalized)
}
