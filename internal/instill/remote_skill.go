package instill

import (
	"context"
	"path"
	"sort"
	"strings"
)

// RemoteSkillOptions controls a remote skill add. Path and Ref are optional:
// an empty Path triggers default discovery, and an empty Ref pins the
// repository HEAD.
type RemoteSkillOptions struct {
	Path       string
	Ref        string
	BranchOnly bool
}

// AddRemoteSkill adds a remote skill with default discovery and HEAD pinning.
func AddRemoteSkill(ctx context.Context, root, repository string, runner CommandRunner) error {
	return AddRemoteSkillWithOptions(ctx, root, repository, runner, RemoteSkillOptions{})
}

// AddRemoteSkillWithOptions adds a remote skill honoring an explicit package
// path and ref. Re-adding the same package (by stable identity) through a
// different transport URL is a no-op: the first add wins.
func AddRemoteSkillWithOptions(ctx context.Context, root, repository string, runner CommandRunner, options RemoteSkillOptions) error {
	boundedCtx, cancel := context.WithTimeout(ctx, remoteGitTimeout)
	defer cancel()
	entry, err := resolveRemoteSkill(boundedCtx, repository, runner, options)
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
		entries, err := LoadCatalog(root, LibraryTypeSkill)
		if err != nil {
			return err
		}
		for _, existing := range entries {
			if existing.Source == "git" && stableCatalogGitIdentity(existing) == stableCatalogGitIdentity(entry) {
				return nil
			}
			if existing.Name == entry.Name {
				return NewExitError(ExitGeneral, "error: skill already exists: "+entry.Name)
			}
		}
		pluginEntries, err := LoadCatalog(root, LibraryTypePlugin)
		if err != nil {
			return err
		}
		for _, existing := range pluginEntries {
			if existing.Source == "git" && stableCatalogGitIdentity(existing) == stableCatalogGitIdentity(entry) {
				return NewExitError(ExitGeneral, "error: remote package already exists in plugin catalog: "+existing.Name)
			}
		}
		return writeCatalogLocked(ctx, held, root, LibraryTypeSkill, append(entries, entry))
	})
}

// UpdateRemoteSkill re-resolves a remote skill from its stored repository and
// path, preserving the entry when the resolved ref is unchanged.
func UpdateRemoteSkill(ctx context.Context, root, name string, runner CommandRunner) error {
	boundedCtx, cancel := context.WithTimeout(ctx, remoteGitTimeout)
	defer cancel()
	entries, err := LoadCatalog(root, LibraryTypeSkill)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name != name {
			continue
		}
		if entry.Source != "git" {
			return NewExitError(ExitGeneral, "error: skill is not remotely sourced: "+name)
		}
		updated, err := resolveRemoteSkill(boundedCtx, entry.Repository, runner, RemoteSkillOptions{Path: entry.Path})
		if err != nil {
			return err
		}
		if err := boundedContextError(boundedCtx, updated.Repository); err != nil {
			return err
		}
		snapshot := entry
		return withRootLocks(boundedCtx, []string{root}, func(ctx context.Context, held *heldLocks) error {
			emitMutationTestEvent("revalidation:remote-skill:" + name)
			if err := boundedContextError(ctx, updated.Repository); err != nil {
				return err
			}
			lockedEntries, err := LoadCatalog(root, LibraryTypeSkill)
			if err != nil {
				return err
			}
			lockedIndex := -1
			for index, locked := range lockedEntries {
				if locked.Name == name {
					lockedIndex = index
					if !catalogRowSnapshotEqual(snapshot, locked) {
						return concurrentCatalogConflict("skill", name)
					}
					updated.Name = locked.Name
					updated.Category = locked.Category
					updated.Description = locked.Description
					break
				}
			}
			if lockedIndex < 0 {
				return concurrentCatalogConflict("skill", name)
			}
			if exactCatalogGitIdentity(updated) == exactCatalogGitIdentity(lockedEntries[lockedIndex]) {
				return nil
			}
			pluginEntries, err := LoadCatalog(root, LibraryTypePlugin)
			if err != nil {
				return err
			}
			if err := requireNoCrossTypeGitCollision([]CatalogEntry{updated}, pluginEntries, LibraryTypePlugin); err != nil {
				return err
			}
			lockedEntries[lockedIndex] = updated
			return writeCatalogLocked(ctx, held, root, LibraryTypeSkill, lockedEntries)
		})
	}
	return NewExitError(ExitGeneral, "error: unknown skill: "+name)
}

func concurrentCatalogConflict(typ string, name string) error {
	return NewExitError(ExitGeneral, "error: concurrent catalog change for "+typ+" "+name+"; review the current catalog and rerun")
}

func resolveRemoteSkill(ctx context.Context, repository string, runner CommandRunner, options RemoteSkillOptions) (CatalogEntry, error) {
	entry, snapshot, err := resolveRemoteSkillSnapshot(ctx, repository, runner, options)
	if snapshot != nil {
		snapshot.close()
	}
	return entry, err
}

// resolveRemoteSkillSnapshot resolves the ref and returns the open
// snapshot so a missing pinned subpath can be rediscovered at the same
// commit without a second ref lookup. The caller owns closing it.
func resolveRemoteSkillSnapshot(ctx context.Context, repository string, runner CommandRunner, options RemoteSkillOptions) (CatalogEntry, *gitSnapshot, error) {
	parsed, err := parseGitRepository(repository)
	if err != nil {
		return CatalogEntry{}, nil, err
	}
	name := lastPathSegment(parsed.repoPath)
	if options.Path != "" {
		if base := lastPathSegment(normalizedGitPath(options.Path)); base != "" && base != "." {
			name = base
		}
	}
	if name == "" {
		return CatalogEntry{}, nil, NewExitError(ExitGeneral, "error: repository "+repository+" does not name a skill")
	}
	snapshot, tracking, err := openGitSnapshotWithTracking(ctx, repository, options.Ref, runner, true, resolveOptions{BranchOnly: options.BranchOnly})
	if err != nil {
		return CatalogEntry{}, nil, err
	}
	entry, err := locateRemoteSkill(snapshot, parsed.cloneURL, name, tracking, options.Path)
	if err != nil {
		// Preserve the resolved pin/tracking so a caller rediscovering
		// inside this snapshot can rebuild the entry without a lookup.
		return CatalogEntry{Type: LibraryTypeSkill, Name: name, Source: "git", Repository: parsed.cloneURL, Ref: snapshot.sha, RefTracking: tracking}, snapshot, err
	}
	return entry, snapshot, nil
}

// locateRemoteSkill finds the skill package in an already-resolved
// snapshot. A pinned Path is probed directly; otherwise the root
// SKILL.md or the single discovered skill wins.
func locateRemoteSkill(snapshot *gitSnapshot, cloneURL, name, tracking, pinnedPath string) (CatalogEntry, error) {
	var packagePath string
	switch {
	case pinnedPath != "":
		packagePath = normalizedGitPath(pinnedPath)
		if packagePath == "" {
			return CatalogEntry{}, NewExitError(ExitGeneral, "error: invalid --path "+pinnedPath)
		}
		if !snapshot.fileExists(path.Join(packagePath, "SKILL.md")) {
			return CatalogEntry{}, NewExitError(ExitGeneral, "error: remote skill is missing "+path.Join(packagePath, "SKILL.md")+" at "+snapshot.sha)
		}
	case snapshot.fileExists("SKILL.md"):
		packagePath = "."
	default:
		candidates, err := discoverSkillPaths(snapshot)
		if err != nil {
			return CatalogEntry{}, err
		}
		switch len(candidates) {
		case 0:
			return CatalogEntry{}, NewExitError(ExitGeneral, "error: remote skill is missing SKILL.md at "+snapshot.sha)
		case 1:
			packagePath = candidates[0]
		default:
			return CatalogEntry{}, NewExitError(ExitGeneral, "error: remote repository contains multiple skills ("+strings.Join(candidates, ", ")+"); specify --path")
		}
	}
	return CatalogEntry{Type: LibraryTypeSkill, Name: name, Path: packagePath, Source: "git", Repository: cloneURL, Ref: snapshot.sha, RefTracking: tracking}, nil
}

// discoverSkillPaths returns the sorted directories containing a SKILL.md
// anywhere below the repository root.
func discoverSkillPaths(snapshot *gitSnapshot) ([]string, error) {
	files, err := snapshot.listFiles()
	if err != nil {
		return nil, err
	}
	var candidates []string
	for _, file := range files {
		if file == "SKILL.md" || !strings.HasSuffix(file, "/SKILL.md") {
			continue
		}
		candidates = append(candidates, strings.TrimSuffix(file, "/SKILL.md"))
	}
	sort.Strings(candidates)
	return candidates, nil
}

func isCanonicalRemoteSkill(entry CatalogEntry) bool {
	if !isCanonicalRemoteRepository(entry.Repository) {
		return false
	}
	parsed, err := parseGitRepository(entry.Repository)
	if err != nil || parsed.repoPath == "" {
		return false
	}
	// Namespaced names belong to skill repositories only; a standalone
	// remote skill is identified by a single-segment name.
	if strings.Contains(entry.Name, "/") {
		return false
	}
	packagePath := normalizedGitPath(entry.Path)
	return packagePath != "" && (entry.Path == "." || entry.Path == packagePath)
}

func lastPathSegment(repoPath string) string {
	if i := strings.LastIndexByte(repoPath, '/'); i >= 0 {
		return repoPath[i+1:]
	}
	return repoPath
}
