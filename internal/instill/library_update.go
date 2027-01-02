package instill

import (
	"context"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

// UpdateOptions controls a review-gated library update.
type UpdateOptions struct {
	Ref        string
	DryRun     bool
	Yes        bool
	AcceptMove bool
}

// ConfirmUpdate renders a diff-review summary and reports whether the
// update may proceed. A nil ConfirmUpdate means no confirmation mechanism
// is available: a changed pin fails cleanly without mutating the catalog.
type ConfirmUpdate func(summary string) (bool, error)

// gateUpdate renders summary through confirm and reports whether the
// update may mutate. --yes authorizes without prompting; DryRun always
// renders but never mutates; a nil confirm fails cleanly; a decline is
// a nil-error no-op.
func gateUpdate(options UpdateOptions, confirm ConfirmUpdate, summary string) (bool, error) {
	if options.Yes && !options.DryRun {
		return true, nil
	}
	if confirm == nil {
		return false, NewExitError(ExitGeneral, "error: update requires confirmation; pass --yes or run in a terminal to review the pin change")
	}
	ok, err := confirm(summary)
	if err != nil {
		return false, err
	}
	if options.DryRun || !ok {
		return false, nil
	}
	return true, nil
}

// updatePlan is a fully resolved, confirmation-gated catalog mutation
// prepared without holding the library lock. UpdateAllLibrary prepares
// every source first, then commits all plans under one lock so a
// cross-type collision in any source prevents every catalog write.
type updatePlan struct {
	typ       LibraryType
	kind      string
	name      string
	preLocked CatalogEntry
	members   []CatalogEntry
	entry     CatalogEntry
	entries   []CatalogEntry
	tracking  string
	movedFrom map[string]CatalogEntry
	skipped   []string
}

// apply mutates working catalog copies according to the plan, revalidating
// the pre-lock snapshot against the working copies. It returns the new
// catalogs, the replacement entries this plan installs, and whether the
// plan's catalog actually changed.
func (p *updatePlan) apply(root string, skills, plugins []CatalogEntry) ([]CatalogEntry, []CatalogEntry, []CatalogEntry, bool, error) {
	switch p.kind {
	case "remote-skill":
		for i, locked := range skills {
			if locked.Name != p.name {
				continue
			}
			if !catalogRowSnapshotEqual(p.preLocked, locked) {
				return nil, nil, nil, false, concurrentCatalogConflict("skill", p.name)
			}
			p.entry.Name = locked.Name
			p.entry.Category = locked.Category
			p.entry.Description = locked.Description
			if exactCatalogGitIdentity(p.entry) == exactCatalogGitIdentity(locked) && p.entry.RefTracking == locked.RefTracking {
				return skills, plugins, nil, false, nil
			}
			skills[i] = p.entry
			return skills, plugins, []CatalogEntry{p.entry}, true, nil
		}
		return nil, nil, nil, false, concurrentCatalogConflict("skill", p.name)
	case "remote-plugin":
		for i, locked := range plugins {
			if locked.Name != p.name {
				continue
			}
			if !catalogRowSnapshotEqual(p.preLocked, locked) {
				return nil, nil, nil, false, concurrentCatalogConflict("plugin", p.name)
			}
			p.entry.Category = locked.Category
			if locked.Description != "" {
				p.entry.Description = locked.Description
			}
			if exactCatalogGitIdentity(p.entry) == exactCatalogGitIdentity(locked) && p.entry.RefTracking == locked.RefTracking {
				return skills, plugins, nil, false, nil
			}
			plugins[i] = p.entry
			return skills, plugins, []CatalogEntry{p.entry}, true, nil
		}
		return nil, nil, nil, false, concurrentCatalogConflict("plugin", p.name)
	case "skill-repo":
		var lockedMembers []CatalogEntry
		for _, entry := range skills {
			if entry.Source == "git" && isSkillRepoRemoteSkill(root, entry) && (strings.HasPrefix(entry.Name, p.name+"/") || entry.Name == p.name) {
				lockedMembers = append(lockedMembers, entry)
			}
		}
		if len(lockedMembers) != len(p.members) {
			return nil, nil, nil, false, concurrentCatalogConflict("skill-repo", p.name)
		}
		for _, member := range lockedMembers {
			if member.Ref != p.members[0].Ref {
				return nil, nil, nil, false, concurrentCatalogConflict("skill-repo", p.name)
			}
		}
		byName := make(map[string]CatalogEntry, len(lockedMembers))
		for _, member := range lockedMembers {
			byName[member.Name] = member
		}
		var merged []CatalogEntry
		for _, entry := range skills {
			if entry.Source == "git" && isSkillRepoRemoteSkill(root, entry) && (strings.HasPrefix(entry.Name, p.name+"/") || entry.Name == p.name) {
				continue
			}
			merged = append(merged, entry)
		}
		replacements := make([]CatalogEntry, len(p.entries))
		copy(replacements, p.entries)
		for i := range replacements {
			existing, ok := byName[replacements[i].Name]
			if !ok {
				existing, ok = p.movedFrom[replacements[i].Name]
			}
			if ok {
				if existing.Category != "" {
					replacements[i].Category = existing.Category
				}
				if existing.Description != "" {
					replacements[i].Description = existing.Description
				}
			}
			replacements[i].RefTracking = p.tracking
		}
		return append(merged, replacements...), plugins, replacements, true, nil
	case "plugin-marketplace":
		var lockedCurrent []CatalogEntry
		for _, entry := range plugins {
			if isMarketplaceEntry(entry, p.name) {
				lockedCurrent = append(lockedCurrent, entry)
			}
		}
		if len(lockedCurrent) == 0 {
			return nil, nil, nil, false, concurrentCatalogConflict("plugin marketplace", p.name)
		}
		for _, row := range lockedCurrent {
			if row.Repository != p.members[0].Repository || row.MarketplaceFormat != p.members[0].MarketplaceFormat || row.Ref != p.members[0].Ref {
				return nil, nil, nil, false, concurrentCatalogConflict("plugin marketplace", p.name)
			}
		}
		others := make([]CatalogEntry, 0, len(plugins))
		for _, entry := range plugins {
			if !isMarketplaceEntry(entry, p.name) {
				others = append(others, entry)
			}
		}
		if err := requireNoPluginNameCollision(others, p.entries); err != nil {
			return nil, nil, nil, false, err
		}
		byName := make(map[string]CatalogEntry, len(lockedCurrent))
		for _, row := range lockedCurrent {
			byName[row.Name] = row
		}
		entries := make([]CatalogEntry, len(p.entries))
		copy(entries, p.entries)
		for i := range entries {
			if existing, ok := byName[entries[i].Name]; ok {
				if existing.Category != "" {
					entries[i].Category = existing.Category
				}
				if existing.Description != "" {
					entries[i].Description = existing.Description
				}
			}
			entries[i].RefTracking = p.tracking
		}
		return skills, append(others, entries...), entries, true, nil
	}
	return nil, nil, nil, false, fmt.Errorf("unknown update plan kind %q", p.kind)
}

// isFixedPin reports whether entry is pinned to a literal tag or SHA that
// update must not advance unless options.Ref is explicitly passed.
func isFixedPin(entry CatalogEntry, options UpdateOptions) bool {
	return entry.RefTracking == "fixed" && options.Ref == ""
}

// trackedBranchName returns the branch persisted in entry.RefTracking
// ("branch:<name>"), or "" for HEAD, legacy "branch", and fixed pins.
func trackedBranchName(entry CatalogEntry) string {
	if name, ok := strings.CutPrefix(entry.RefTracking, "branch:"); ok && name != "" {
		return name
	}
	return ""
}

// updateTargetRef picks the ref an update resolves: an explicit --ref
// wins, then the tracked branch, then HEAD ("").
func updateTargetRef(entry CatalogEntry, options UpdateOptions) string {
	if options.Ref != "" {
		return options.Ref
	}
	return trackedBranchName(entry)
}

// updateBranchOnly reports whether the target ref came from a stored
// branch:<name> with no explicit --ref override, so resolution must stay
// under refs/heads/ and never fall back to a tag of the same name.
func updateBranchOnly(entry CatalogEntry, options UpdateOptions) bool {
	return options.Ref == "" && trackedBranchName(entry) != ""
}

// updateSummary renders the diff-review summary for a single entry:
// old and new SHAs, commit count and subjects, changed files under the
// package subpath, and bundled MCP/hook/script changes flagged.
func updateSummary(kind, name, oldSHA, newSHA string, count int, subjects, changed []string, subpath string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "update %s %s: %s -> %s\n", kind, name, oldSHA, newSHA)
	if count < 0 {
		fmt.Fprintf(&b, "commit history between %s and %s: (non-fast-forward or shallow boundary)\n", oldSHA, newSHA)
	} else {
		fmt.Fprintf(&b, "%d commit(s) between %s and %s:\n", count, oldSHA, newSHA)
		for _, subject := range subjects {
			fmt.Fprintf(&b, "  - %s\n", subject)
		}
	}
	scope := subpath
	if scope == "" || scope == "." {
		scope = "repository"
	}
	fmt.Fprintf(&b, "changed files under %s:\n", scope)
	var flagged []string
	for _, file := range changed {
		fmt.Fprintf(&b, "  - %s\n", file)
		if isBundledExecutableChange(file) {
			flagged = append(flagged, file)
		}
	}
	if len(flagged) > 0 {
		fmt.Fprintf(&b, "bundled MCP configs, hooks, or scripts changed:\n")
		for _, file := range flagged {
			fmt.Fprintf(&b, "  - %s\n", file)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// isBundledExecutableChange flags changed files that add or modify
// bundled MCP configuration, hooks, or scripts.
func isBundledExecutableChange(file string) bool {
	base := path.Base(file)
	if base == ".mcp.json" || strings.HasPrefix(base, "mcp") && strings.HasSuffix(base, ".json") {
		return true
	}
	for _, segment := range strings.Split(file, "/") {
		if segment == "hooks" || segment == "scripts" {
			return true
		}
	}
	return false
}

// diffReview opens a snapshot fetching both oldSHA and newSHA and renders
// the diff-review summary for subpath via rev-list/log/diff inside it.
func diffReview(ctx context.Context, kind, name, repository string, runner CommandRunner, oldSHA, newSHA, subpath string) (string, error) {
	snapshot, _, err := openGitSnapshotWithSHAs(ctx, repository, []string{oldSHA, newSHA}, runner)
	if err != nil {
		return "", err
	}
	defer snapshot.close()
	count, err := snapshot.commitCount(oldSHA, newSHA)
	if err != nil {
		return "", err
	}
	subjects, err := snapshot.commitSubjects(oldSHA, newSHA)
	if err != nil {
		return "", err
	}
	changed, err := snapshot.changedFiles(oldSHA, newSHA, subpath)
	if err != nil {
		return "", err
	}
	return updateSummary(kind, name, oldSHA, newSHA, count, subjects, changed, subpath), nil
}

// UpdateRemoteSkillWithOptions re-resolves a remote skill from its stored
// repository, gating any pin change on confirm. Skill-repo members are
// refused: they update atomically via UpdateSkillRepo.
func UpdateRemoteSkillWithOptions(ctx context.Context, root, name string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate) error {
	boundedCtx, cancel := context.WithTimeout(ctx, remoteGitTimeout)
	defer cancel()
	plan, err := prepareRemoteSkill(boundedCtx, root, name, runner, options, confirm)
	if err != nil || plan == nil {
		return err
	}
	return commitUpdatePlans(boundedCtx, root, []updatePlan{*plan})
}

func prepareRemoteSkill(ctx context.Context, root, name string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate) (*updatePlan, error) {
	entries, err := LoadCatalog(root, LibraryTypeSkill)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Name != name {
			continue
		}
		if entry.Source != "git" {
			return nil, NewExitError(ExitGeneral, "error: skill is not remotely sourced: "+name)
		}
		if isSkillRepoRemoteSkill(root, entry) {
			return nil, NewExitError(ExitGeneral, "error: skill is a skill-repo member; refresh the whole repository with 'instill library update skill-repo "+strings.SplitN(entry.Name, "/", 2)[0]+"'")
		}
		if isFixedPin(entry, options) {
			return nil, nil
		}
		updated, snapshot, err := resolveRemoteSkillSnapshot(ctx, entry.Repository, runner, RemoteSkillOptions{Path: entry.Path, Ref: updateTargetRef(entry, options), BranchOnly: updateBranchOnly(entry, options)})
		if err != nil && snapshot != nil {
			if strings.Contains(err.Error(), "is missing") && entry.Path != "" && entry.Path != "." {
				if moved, locateErr := locateRemoteSkill(snapshot, updated.Repository, updated.Name, updated.RefTracking, ""); locateErr == nil && moved.Path != entry.Path {
					updated, err = moved, nil
				} else if locateErr != nil {
					snapshot.close()
					return nil, locateErr
				}
			}
		}
		if snapshot != nil {
			snapshot.close()
		}
		if err != nil {
			return nil, err
		}
		if err := boundedContextError(ctx, updated.Repository); err != nil {
			return nil, err
		}
		if updated.Ref == entry.Ref && updated.Path == entry.Path && updated.RefTracking == entry.RefTracking {
			return nil, nil
		}
		if updated.Path != entry.Path && !options.AcceptMove {
			return nil, NewExitError(ExitGeneral, "error: remote skill moved from "+entry.Path+" to "+updated.Path+" at "+updated.Ref+"; rerun with --accept-move to accept the subpath move")
		}
		summary, err := diffReview(ctx, "skill", name, entry.Repository, runner, entry.Ref, updated.Ref, entry.Path)
		if err != nil {
			return nil, err
		}
		proceed, err := gateUpdate(options, confirm, summary)
		if err != nil || !proceed {
			return nil, err
		}
		return &updatePlan{typ: LibraryTypeSkill, kind: "remote-skill", name: name, preLocked: entry, entry: updated}, nil
	}
	return nil, NewExitError(ExitGeneral, "error: unknown skill: "+name)
}

// UpdateRemotePluginWithOptions re-resolves a remote plugin from its
// stored repository, gating any pin change on confirm. Marketplace
// members are refused: they update atomically via
// UpdatePluginMarketplaceWithOptions.
func UpdateRemotePluginWithOptions(ctx context.Context, root, name string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate) error {
	boundedCtx, cancel := context.WithTimeout(ctx, remoteGitTimeout)
	defer cancel()
	plan, err := prepareRemotePlugin(boundedCtx, root, name, runner, options, confirm)
	if err != nil || plan == nil {
		return err
	}
	return commitUpdatePlans(boundedCtx, root, []updatePlan{*plan})
}

func prepareRemotePlugin(ctx context.Context, root, name string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate) (*updatePlan, error) {
	entries, err := LoadCatalog(root, LibraryTypePlugin)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Name != name {
			continue
		}
		if entry.Source == pluginMarketplaceSource {
			return nil, NewExitError(ExitGeneral, "error: plugin is marketplace-sourced; refresh with 'instill library update plugin-marketplace "+entry.Category+"'")
		}
		if entry.Source != "git" {
			return nil, NewExitError(ExitGeneral, "error: plugin is not remotely sourced: "+name)
		}
		if entry.MarketplaceFormat != "" {
			if prefix, _, ok := strings.Cut(entry.Name, "/"); ok {
				return nil, NewExitError(ExitGeneral, "error: plugin is marketplace-sourced; refresh with 'instill library update plugin-marketplace "+prefix+"'")
			}
			return nil, NewExitError(ExitGeneral, "error: plugin is marketplace-sourced; refresh with 'instill library update plugin-marketplace "+entry.Category+"'")
		}
		if isFixedPin(entry, options) {
			return nil, nil
		}
		updated, snapshot, err := resolveRemotePluginSnapshot(ctx, entry.Repository, runner, RemotePluginOptions{Path: entry.Path, Ref: updateTargetRef(entry, options), BranchOnly: updateBranchOnly(entry, options)})
		if err != nil && snapshot != nil {
			if strings.Contains(err.Error(), "is missing") && entry.Path != "" && entry.Path != "." {
				if moved, locateErr := locateRemotePlugin(snapshot, updated.Repository, updated.Name, updated.RefTracking, ""); locateErr == nil && moved.Path != entry.Path {
					updated, err = moved, nil
				} else if locateErr != nil {
					snapshot.close()
					return nil, locateErr
				}
			}
		}
		if snapshot != nil {
			snapshot.close()
		}
		if err != nil {
			return nil, err
		}
		if err := boundedContextError(ctx, updated.Repository); err != nil {
			return nil, err
		}
		if updated.Ref == entry.Ref && updated.Path == entry.Path && updated.RefTracking == entry.RefTracking {
			return nil, nil
		}
		if updated.Path != entry.Path && !options.AcceptMove {
			return nil, NewExitError(ExitGeneral, "error: remote plugin moved from "+entry.Path+" to "+updated.Path+" at "+updated.Ref+"; rerun with --accept-move to accept the subpath move")
		}
		summary, err := diffReview(ctx, "plugin", name, entry.Repository, runner, entry.Ref, updated.Ref, entry.Path)
		if err != nil {
			return nil, err
		}
		proceed, err := gateUpdate(options, confirm, summary)
		if err != nil || !proceed {
			return nil, err
		}
		return &updatePlan{typ: LibraryTypePlugin, kind: "remote-plugin", name: name, preLocked: entry, entry: updated}, nil
	}
	return nil, NewExitError(ExitGeneral, "error: unknown plugin: "+name)
}

// atomicDiff computes added/removed/moved entry names between the old
// and new entry sets, keyed by Name. Moved means same Name, different
// Path. Unmatched old/new pairs sharing a leaf Path segment (e.g. a
// skill moved from skills/old/foo to packages/new/foo) are also
// reported as moves when the pairing is unambiguous. When renames
// carries exact Git rename pairs, an unmatched old/new pair whose
// SKILL.md (or package marker) file was renamed between the two
// directories pairs as a move even when the leaf name changed. The
// returned movedFrom maps each new entry name to the exact old entry
// it was reviewed as a move from, so metadata preservation only ever
// carries curated fields across a reviewed 1-to-1 pairing.
func atomicDiff(oldEntries, newEntries []CatalogEntry, renames map[string]string) (added, removed, moved []string, movedFrom map[string]CatalogEntry) {
	movedFrom = make(map[string]CatalogEntry)
	oldByName := make(map[string]CatalogEntry, len(oldEntries))
	for _, entry := range oldEntries {
		oldByName[entry.Name] = entry
	}
	newNames := make(map[string]bool, len(newEntries))
	matchedOld := make(map[string]bool, len(oldEntries))
	var unmatchedNew []CatalogEntry
	for _, entry := range newEntries {
		newNames[entry.Name] = true
		if old, ok := oldByName[entry.Name]; ok {
			matchedOld[old.Name] = true
			if old.Path != entry.Path {
				moved = append(moved, entry.Name+" ("+old.Path+" -> "+entry.Path+")")
				movedFrom[entry.Name] = old
			}
		} else {
			unmatchedNew = append(unmatchedNew, entry)
		}
	}
	var unmatchedOld []CatalogEntry
	for _, entry := range oldEntries {
		if !matchedOld[entry.Name] {
			unmatchedOld = append(unmatchedOld, entry)
		}
	}
	// Exact Git renames first: pair an unmatched old entry with the
	// unmatched new entry whose directory the old entry's marker file
	// was renamed into. This covers directory renames that change the
	// leaf name, which leaf matching cannot see.
	renamePairedOld := make(map[string]bool, len(unmatchedOld))
	renamePairedNew := make(map[string]bool, len(unmatchedNew))
	if len(renames) > 0 {
		for _, old := range unmatchedOld {
			for _, newEntry := range unmatchedNew {
				if renamePairedNew[newEntry.Name] {
					continue
				}
				if renamePairsPaths(renames, old.Path, newEntry.Path) {
					renamePairedOld[old.Name] = true
					renamePairedNew[newEntry.Name] = true
					moved = append(moved, newEntry.Name+" ("+old.Path+" -> "+newEntry.Path+")")
					movedFrom[newEntry.Name] = old
					break
				}
			}
		}
	}
	var remainingOld, remainingNew []CatalogEntry
	for _, entry := range unmatchedOld {
		if !renamePairedOld[entry.Name] {
			remainingOld = append(remainingOld, entry)
		}
	}
	for _, entry := range unmatchedNew {
		if !renamePairedNew[entry.Name] {
			remainingNew = append(remainingNew, entry)
		}
	}
	// Pair by leaf Path segment only when exactly one unmatched old and
	// one unmatched new entry share that leaf.
	byLeaf := make(map[string][]CatalogEntry, len(remainingOld))
	for _, entry := range remainingOld {
		byLeaf[leafSegment(entry.Path)] = append(byLeaf[leafSegment(entry.Path)], entry)
	}
	pairedOld := make(map[string]bool, len(remainingOld))
	pairedNew := make(map[string]bool, len(remainingNew))
	for _, entry := range remainingNew {
		candidates := byLeaf[leafSegment(entry.Path)]
		if len(candidates) != 1 || pairedOld[candidates[0].Name] {
			continue
		}
		// Require the reverse direction to be unique too.
		reverse := 0
		for _, other := range remainingNew {
			if !pairedNew[other.Name] && leafSegment(other.Path) == leafSegment(entry.Path) {
				reverse++
			}
		}
		if reverse != 1 {
			continue
		}
		old := candidates[0]
		pairedOld[old.Name] = true
		pairedNew[entry.Name] = true
		moved = append(moved, entry.Name+" ("+old.Path+" -> "+entry.Path+")")
		movedFrom[entry.Name] = old
	}
	for _, entry := range remainingNew {
		if !pairedNew[entry.Name] {
			added = append(added, entry.Name)
		}
	}
	for _, entry := range remainingOld {
		if !pairedOld[entry.Name] {
			removed = append(removed, entry.Name)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	sort.Strings(moved)
	return added, removed, moved, movedFrom
}

// renamePairsPaths reports whether renames contains a file rename from
// oldPath's directory to newPath's directory. Any renamed file whose
// parent directory equals oldPath and whose new parent equals newPath
// proves the package directory itself moved.
func renamePairsPaths(renames map[string]string, oldPath, newPath string) bool {
	for oldFile, newFile := range renames {
		if parentDir(oldFile) == oldPath && parentDir(newFile) == newPath {
			return true
		}
	}
	return false
}

func parentDir(p string) string {
	p = strings.Trim(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return "."
}

func leafSegment(p string) string {
	p = strings.Trim(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// atomicSummary renders the diff-review summary for an atomic source:
// old and new SHAs, commit count and subjects, changed files (bundled
// MCP/hook/script changes flagged), plus explicit added/removed/moved
// entry lists.
func atomicSummary(kind, name, oldSHA, newSHA string, count int, subjects, changed []string, added, removed, moved []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "update %s %s: %s -> %s\n", kind, name, oldSHA, newSHA)
	if count < 0 {
		fmt.Fprintf(&b, "commit history between %s and %s: (non-fast-forward or shallow boundary)\n", oldSHA, newSHA)
	} else {
		fmt.Fprintf(&b, "%d commit(s) between %s and %s:\n", count, oldSHA, newSHA)
		for _, subject := range subjects {
			fmt.Fprintf(&b, "  - %s\n", subject)
		}
	}
	fmt.Fprintf(&b, "changed files:\n")
	var flagged []string
	for _, file := range changed {
		fmt.Fprintf(&b, "  - %s\n", file)
		if isBundledExecutableChange(file) {
			flagged = append(flagged, file)
		}
	}
	if len(flagged) > 0 {
		fmt.Fprintf(&b, "bundled MCP configs, hooks, or scripts changed:\n")
		for _, file := range flagged {
			fmt.Fprintf(&b, "  - %s\n", file)
		}
	}
	if len(added) > 0 {
		fmt.Fprintf(&b, "added:\n")
		for _, entry := range added {
			fmt.Fprintf(&b, "  - %s\n", entry)
		}
	}
	if len(removed) > 0 {
		fmt.Fprintf(&b, "removed:\n")
		for _, entry := range removed {
			fmt.Fprintf(&b, "  - %s\n", entry)
		}
	}
	if len(moved) > 0 {
		fmt.Fprintf(&b, "moved:\n")
		for _, entry := range moved {
			fmt.Fprintf(&b, "  - %s\n", entry)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// UpdateSkillRepo re-discovers every skill in a skill-repo repository
// and advances all of its members atomically to one shared SHA, gated
// by a single confirmation. The persisted --root/--exclude rules from
// the latest sidecar record for the repository are re-applied.
func UpdateSkillRepo(ctx context.Context, root, name string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate) error {
	boundedCtx, cancel := context.WithTimeout(ctx, remoteGitTimeout)
	defer cancel()
	plan, err := prepareSkillRepo(boundedCtx, root, name, runner, options, confirm)
	if err != nil || plan == nil {
		return err
	}
	return commitUpdatePlans(boundedCtx, root, []updatePlan{*plan})
}

func prepareSkillRepo(ctx context.Context, root, name string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate) (*updatePlan, error) {
	entries, err := LoadCatalog(root, LibraryTypeSkill)
	if err != nil {
		return nil, err
	}
	var members []CatalogEntry
	for _, entry := range entries {
		if entry.Source == "git" && isSkillRepoRemoteSkill(root, entry) && (strings.HasPrefix(entry.Name, name+"/") || entry.Name == name) {
			members = append(members, entry)
		}
	}
	if len(members) == 0 {
		return nil, NewExitError(ExitGeneral, "error: unknown skill-repo: "+name)
	}
	repository := members[0].Repository
	for _, member := range members {
		if member.Repository != repository {
			return nil, NewExitError(ExitGeneral, "error: skill-repo "+name+" spans multiple repositories; update each repository separately")
		}
	}
	oldSHA := members[0].Ref
	for _, member := range members {
		if member.Ref != oldSHA {
			return nil, NewExitError(ExitGeneral, "error: skill-repo "+name+" members are pinned to different SHAs; re-add the repository to reconcile")
		}
	}
	if isFixedPin(members[0], options) {
		return nil, nil
	}
	parsed, err := parseGitRepository(repository)
	if err != nil {
		return nil, err
	}
	prefix, scanRoot, excludes := name, "", []string{}
	if records, err := loadSkillRepoSidecar(root); err == nil {
		if key, ok := canonicalGitRepositoryKey(repository); ok {
			if history, ok := records[key]; ok && len(history) > 0 {
				latest := history[len(history)-1]
				if latest.Prefix != "" {
					prefix = latest.Prefix
				}
				scanRoot = latest.Root
				excludes = append([]string{}, latest.Exclude...)
			}
		}
	}
	snapshot, tracking, err := openGitSnapshotWithTracking(ctx, repository, updateTargetRef(members[0], options), runner, true, resolveOptions{BranchOnly: updateBranchOnly(members[0], options)})
	if err != nil {
		return nil, err
	}
	defer snapshot.close()
	discovered, _, err := discoverSkillRepoEntries(snapshot, parsed.cloneURL, prefix, scanRoot, excludes)
	if err != nil {
		return nil, err
	}
	if len(discovered) == 0 {
		return nil, NewExitError(ExitGeneral, "error: remote repository contains no skills at "+snapshot.sha)
	}
	newSHA := snapshot.sha
	if newSHA == oldSHA && tracking == members[0].RefTracking {
		return nil, nil
	}
	diffSnapshot, _, err := openGitSnapshotWithSHAs(ctx, repository, []string{oldSHA, newSHA}, runner)
	if err != nil {
		return nil, err
	}
	defer diffSnapshot.close()
	count, err := diffSnapshot.commitCount(oldSHA, newSHA)
	if err != nil {
		return nil, err
	}
	subjects, err := diffSnapshot.commitSubjects(oldSHA, newSHA)
	if err != nil {
		return nil, err
	}
	changed, err := diffSnapshot.changedFiles(oldSHA, newSHA, "")
	if err != nil {
		return nil, err
	}
	renames, err := diffSnapshot.renamedFiles(oldSHA, newSHA)
	if err != nil {
		return nil, err
	}
	added, removed, moved, movedFrom := atomicDiff(members, discovered, renames)
	summary := atomicSummary("skill-repo", name, oldSHA, newSHA, count, subjects, changed, added, removed, moved)
	proceed, err := gateUpdate(options, confirm, summary)
	if err != nil || !proceed {
		return nil, err
	}
	return &updatePlan{typ: LibraryTypeSkill, kind: "skill-repo", name: name, members: members, entries: discovered, tracking: tracking, movedFrom: movedFrom}, nil
}

// UpdatePluginMarketplaceWithOptions re-resolves a marketplace atomically,
// gating any pin change on one confirmation. Added, removed, and moved
// plugins are enumerated in the summary; curated Category/Description
// are preserved for surviving plugins.
func UpdatePluginMarketplaceWithOptions(ctx context.Context, root, name string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate, stdout ...io.Writer) error {
	boundedCtx, cancel := context.WithTimeout(ctx, remoteGitTimeout)
	defer cancel()
	plan, err := preparePluginMarketplace(boundedCtx, root, name, runner, options, confirm, stdout...)
	if err != nil {
		return err
	}
	if plan == nil {
		return nil
	}
	if err := commitUpdatePlans(boundedCtx, root, []updatePlan{*plan}); err != nil {
		return err
	}
	if len(stdout) > 0 && stdout[0] != nil {
		for _, line := range plan.skipped {
			if err := writeLine(stdout[0], line); err != nil {
				return err
			}
		}
	}
	return nil
}

func preparePluginMarketplace(ctx context.Context, root, name string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate, stdout ...io.Writer) (*updatePlan, error) {
	plugins, err := LoadCatalog(root, LibraryTypePlugin)
	if err != nil {
		return nil, err
	}
	current := marketplaceRows(plugins, name)
	if len(current) == 0 {
		return nil, NewExitError(ExitGeneral, "error: unknown plugin marketplace: "+name)
	}
	oldSHA := current[0].Ref
	for _, row := range current {
		if row.Ref != oldSHA {
			return nil, NewExitError(ExitGeneral, "error: plugin marketplace "+name+" members are pinned to different SHAs; re-add the marketplace to reconcile")
		}
	}
	if isFixedPin(current[0], options) {
		return nil, nil
	}
	source := pluginMarketplaceSourceRef{
		repository: current[0].Repository,
		format:     current[0].MarketplaceFormat,
		ref:        updateTargetRef(current[0], options),
		branchOnly: updateBranchOnly(current[0], options),
	}
	dl, err := downloadPluginMarketplace(ctx, source, runner)
	if err != nil {
		if dl != nil && len(stdout) > 0 && stdout[0] != nil {
			for _, line := range dl.skipped {
				if writeErr := writeLine(stdout[0], line); writeErr != nil {
					return nil, writeErr
				}
			}
		}
		return nil, err
	}
	if dl.name != name {
		return nil, NewExitError(ExitGeneral, "error: plugin marketplace name changed from "+name+" to "+dl.name+"; remove it from the catalog and add it again")
	}
	unchanged := dl.sha == oldSHA && dl.tracking == current[0].RefTracking
	if !unchanged {
		if err := boundedContextError(ctx, dl.url); err != nil {
			return nil, err
		}
		count, subjects, changed, err := marketplaceDiffReview(ctx, dl.url, runner, oldSHA, dl.sha)
		if err != nil {
			return nil, err
		}
		added, removed, moved, _ := atomicDiff(current, dl.entries, nil)
		summary := atomicSummary("plugin-marketplace", name, oldSHA, dl.sha, count, subjects, changed, added, removed, moved)
		if len(dl.skipped) > 0 {
			summary += "\n" + strings.Join(dl.skipped, "\n")
		}
		proceed, err := gateUpdate(options, confirm, summary)
		if err != nil || !proceed {
			return nil, err
		}
	}
	// Unchanged pin: still report skips and reconcile membership
	// differences (e.g. legacy Codex-only rows dropped from the index).
	changedMembership := len(dl.entries) != len(current)
	if !changedMembership {
		for _, entry := range dl.entries {
			found := false
			for _, row := range current {
				if row.Name == entry.Name && row.Path == entry.Path {
					found = true
					break
				}
			}
			if !found {
				changedMembership = true
				break
			}
		}
	}
	if unchanged && !changedMembership {
		if len(stdout) > 0 && stdout[0] != nil {
			for _, line := range dl.skipped {
				if err := writeLine(stdout[0], line); err != nil {
					return nil, err
				}
			}
		}
		return nil, nil
	}
	if unchanged && changedMembership {
		// Membership-only reconciliation needs no diff review, but
		// confirmation still gates the catalog mutation.
		added, removed, moved, _ := atomicDiff(current, dl.entries, nil)
		summary := atomicSummary("plugin-marketplace", name, oldSHA, dl.sha, 0, nil, nil, added, removed, moved)
		if len(dl.skipped) > 0 {
			summary += "\n" + strings.Join(dl.skipped, "\n")
		}
		proceed, err := gateUpdate(options, confirm, summary)
		if err != nil || !proceed {
			return nil, err
		}
	}
	return &updatePlan{typ: LibraryTypePlugin, kind: "plugin-marketplace", name: name, members: current, entries: dl.entries, tracking: dl.tracking, skipped: dl.skipped}, nil
}

// commitUpdatePlans applies every plan under one library lock. All plans
// are applied to in-memory working copies and every cross-type collision
// is checked against the fully merged catalogs before any catalog file
// is written, so a collision in any plan leaves every catalog untouched.
func commitUpdatePlans(ctx context.Context, root string, plans []updatePlan) error {
	return withRootLocks(ctx, []string{root}, func(ctx context.Context, held *heldLocks) error {
		skills, err := LoadCatalog(root, LibraryTypeSkill)
		if err != nil {
			return err
		}
		plugins, err := LoadCatalog(root, LibraryTypePlugin)
		if err != nil {
			return err
		}
		var skillReplacements, pluginReplacements []CatalogEntry
		skillChanged, pluginChanged := false, false
		for i := range plans {
			plan := &plans[i]
			var replacements []CatalogEntry
			var changed bool
			skills, plugins, replacements, changed, err = plan.apply(root, skills, plugins)
			if err != nil {
				return err
			}
			if plan.typ == LibraryTypeSkill {
				skillReplacements = append(skillReplacements, replacements...)
				skillChanged = skillChanged || changed
			} else {
				pluginReplacements = append(pluginReplacements, replacements...)
				pluginChanged = pluginChanged || changed
			}
		}
		if err := requireNoCrossTypeGitCollision(skillReplacements, plugins, LibraryTypePlugin); err != nil {
			return err
		}
		if err := requireNoCrossTypeGitCollision(pluginReplacements, skills, LibraryTypeSkill); err != nil {
			return err
		}
		if skillChanged {
			if err := writeCatalogLocked(ctx, held, root, LibraryTypeSkill, skills); err != nil {
				return err
			}
		}
		if pluginChanged {
			if err := writeCatalogLocked(ctx, held, root, LibraryTypePlugin, plugins); err != nil {
				return err
			}
		}
		return nil
	})
}

// marketplaceDiffReview builds the commit/file diff between two
// marketplace pins, fetching both SHAs into one snapshot so the range
// queries have both endpoints present.
func marketplaceDiffReview(ctx context.Context, url string, runner CommandRunner, oldSHA, newSHA string) (int, []string, []string, error) {
	snapshot, _, err := openGitSnapshotWithSHAs(ctx, url, []string{oldSHA, newSHA}, runner)
	if err != nil {
		return 0, nil, nil, err
	}
	defer snapshot.close()
	count, err := snapshot.commitCount(oldSHA, newSHA)
	if err != nil {
		return 0, nil, nil, err
	}
	subjects, err := snapshot.commitSubjects(oldSHA, newSHA)
	if err != nil {
		return 0, nil, nil, err
	}
	changed, err := snapshot.changedFiles(oldSHA, newSHA, "")
	if err != nil {
		return 0, nil, nil, err
	}
	return count, subjects, changed, nil
}

// UpdateAllLibrary refreshes every eligible remote source, grouping by
// atomic source: each skill-repo and marketplace gets one confirmation
// for all of its members, and each standalone remote skill or plugin
// gets one confirmation. Local entries are untouched. A decline or
// dry-run for one source does not block the others.
func UpdateAllLibrary(ctx context.Context, root string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate, stdout ...io.Writer) error {
	skills, err := LoadCatalog(root, LibraryTypeSkill)
	if err != nil {
		return err
	}
	plugins, err := LoadCatalog(root, LibraryTypePlugin)
	if err != nil {
		return err
	}
	// Group skill-repo members by namespace prefix.
	skillRepos := map[string]bool{}
	var standaloneSkills []CatalogEntry
	for _, entry := range skills {
		if entry.Source != "git" {
			continue
		}
		if isSkillRepoRemoteSkill(root, entry) {
			if segments := strings.SplitN(entry.Name, "/", 2); len(segments) == 2 {
				skillRepos[segments[0]] = true
				continue
			}
			// Root-only skill-repo: Name == prefix, Path == ".".
			skillRepos[entry.Name] = true
			continue
		}
		standaloneSkills = append(standaloneSkills, entry)
	}
	// Group marketplace members by <marketplace>/ name prefix (immutable
	// source metadata), not by curated Category.
	marketplaces := map[string]bool{}
	var standalonePlugins []CatalogEntry
	for _, entry := range plugins {
		if entry.Source != "git" {
			continue
		}
		if entry.MarketplaceFormat != "" {
			if prefix, _, ok := strings.Cut(entry.Name, "/"); ok && validMarketplaceName(prefix) {
				marketplaces[prefix] = true
				continue
			}
		}
		standalonePlugins = append(standalonePlugins, entry)
	}
	var repoNames, marketplaceNames []string
	for name := range skillRepos {
		repoNames = append(repoNames, name)
	}
	for name := range marketplaces {
		marketplaceNames = append(marketplaceNames, name)
	}
	sort.Strings(repoNames)
	sort.Strings(marketplaceNames)
	sort.Slice(standaloneSkills, func(i, j int) bool { return standaloneSkills[i].Name < standaloneSkills[j].Name })
	sort.Slice(standalonePlugins, func(i, j int) bool { return standalonePlugins[i].Name < standalonePlugins[j].Name })

	var firstErr error
	record := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	// Prepare every source without holding the lock, continuing past
	// errors so a later cross-type collision is still detected even
	// when an earlier source failed with an unrelated error. No
	// catalog is written until every plan is ready.
	var plans []updatePlan
	collect := func(plan *updatePlan, err error) {
		record(err)
		if plan != nil {
			plans = append(plans, *plan)
		}
	}
	for _, name := range repoNames {
		collect(prepareSkillRepo(ctx, root, name, runner, options, confirm))
	}
	for _, entry := range standaloneSkills {
		collect(prepareRemoteSkill(ctx, root, entry.Name, runner, options, confirm))
	}
	for _, name := range marketplaceNames {
		plan, err := preparePluginMarketplace(ctx, root, name, runner, options, confirm, stdout...)
		if plan != nil && err == nil {
			plans = append(plans, *plan)
		} else {
			record(err)
		}
	}
	for _, entry := range standalonePlugins {
		collect(prepareRemotePlugin(ctx, root, entry.Name, runner, options, confirm))
	}
	if len(plans) > 0 {
		if err := commitUpdatePlans(ctx, root, plans); err != nil {
			record(err)
		}
	}
	if len(stdout) > 0 && stdout[0] != nil {
		for _, plan := range plans {
			for _, line := range plan.skipped {
				if err := writeLine(stdout[0], line); err != nil {
					record(err)
				}
			}
		}
	}
	return firstErr
}
