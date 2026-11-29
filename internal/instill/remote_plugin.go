package instill

import (
	"context"
	"encoding/json"
	"strings"

	"gopkg.in/yaml.v3"
)

func AddRemotePlugin(ctx context.Context, root, repository string, runner CommandRunner) error {
	boundedCtx, cancel := context.WithTimeout(ctx, remoteGitTimeout)
	defer cancel()
	entry, err := resolveRemotePlugin(boundedCtx, repository, runner)
	if err != nil {
		return err
	}
	// Deterministically classify an already-done bounded context as ExitGeneral
	// before entering withRootLocks, rather than letting it fall into ADR-0006
	// lock-acquisition classification (ADR 0007).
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
			if existing.Name == entry.Name {
				return NewExitError(ExitGeneral, "error: plugin already exists: "+entry.Name)
			}
			if existing.Source == "git" && stableCatalogGitIdentity(existing) == stableCatalogGitIdentity(entry) {
				return NewExitError(ExitGeneral, "error: remote package already exists: "+existing.Name)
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
		updated, err := resolveRemotePlugin(boundedCtx, ownerRepoFromURL(entry.Repository), runner)
		if err != nil {
			return err
		}
		// Deterministically classify an already-done bounded context as
		// ExitGeneral before entering withRootLocks (ADR 0007).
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
			lockedEntries[lockedIndex] = updated
			return writeCatalogLocked(ctx, held, root, LibraryTypePlugin, lockedEntries)
		})
	}
	return NewExitError(ExitGeneral, "error: unknown plugin: "+name)
}

func resolveRemotePlugin(ctx context.Context, repository string, runner CommandRunner) (CatalogEntry, error) {
	snapshot, url, err := openGitSnapshot(ctx, repository, runner)
	if err != nil {
		return CatalogEntry{}, err
	}
	defer snapshot.close()
	parts := strings.Split(ownerRepoFromURL(url), "/")
	name := parts[1]

	jsonCandidates := []string{
		".claude-plugin/plugin.json",
		".codex-plugin/plugin.json",
		"plugin.json",
	}
	for _, candidate := range jsonCandidates {
		data, err := snapshot.regularFile(candidate, maxMarketplaceMetadataBytes)
		if err == nil {
			var meta pluginMetadataFile
			if err := json.Unmarshal(data, &meta); err != nil {
				return CatalogEntry{}, NewExitError(ExitGeneral, "error: malformed remote plugin manifest: "+candidate)
			}
			return CatalogEntry{
				Type:        LibraryTypePlugin,
				Name:        name,
				Path:        ".",
				Source:      "git",
				Repository:  url,
				Ref:         snapshot.sha,
				Description: strings.TrimSpace(meta.Description),
			}, nil
		}
		if isBoundedContextError(err) {
			return CatalogEntry{}, err
		}
	}

	data, err := snapshot.regularFile("apm.yml", maxMarketplaceMetadataBytes)
	if err == nil {
		var meta struct {
			Description string `yaml:"description"`
		}
		if err := yaml.Unmarshal(data, &meta); err != nil {
			return CatalogEntry{}, NewExitError(ExitGeneral, "error: malformed remote plugin manifest: apm.yml")
		}
		return CatalogEntry{
			Type:        LibraryTypePlugin,
			Name:        name,
			Path:        ".",
			Source:      "git",
			Repository:  url,
			Ref:         snapshot.sha,
			Description: strings.TrimSpace(meta.Description),
		}, nil
	}
	if isBoundedContextError(err) {
		return CatalogEntry{}, err
	}

	return CatalogEntry{}, NewExitError(ExitGeneral, "error: remote plugin is missing .claude-plugin/plugin.json, .codex-plugin/plugin.json, plugin.json, or apm.yml at "+snapshot.sha)
}

func isCanonicalRemotePlugin(entry CatalogEntry) bool {
	if !canonicalGitHubRepository(entry.Repository) {
		return false
	}
	repository := ownerRepoFromURL(entry.Repository)
	parts := strings.Split(repository, "/")
	return entry.Repository == "https://github.com/"+repository+".git" &&
		entry.Name == parts[1] && entry.Path == "." && entry.MarketplaceFormat == ""
}
