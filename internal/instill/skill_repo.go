package instill

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// SkillRepoOptions controls a skill-repo add. Name is the namespace prefix
// for discovered skills (default: repository basename); Ref pins a branch,
// tag, or 40-character commit SHA (default: repository HEAD); Root scopes
// discovery to a subtree (default: skills/ when present, else the repo
// root); Exclude lists repo-relative globs matched against skill paths.
type SkillRepoOptions struct {
	Name    string
	Ref     string
	Root    string
	Exclude []string
}

// skillRepoAutoExcludeSegments are directory names excluded from skill-repo
// discovery at any depth, alongside any hidden (dot-prefixed) segment.
var skillRepoAutoExcludeSegments = map[string]bool{
	"apm_modules":  true,
	"node_modules": true,
	"tests":        true,
	"testdata":     true,
	"fixtures":     true,
	"vendor":       true,
}

// AddSkillRepo discovers every SKILL.md under the scan root of a remote
// repository and adds one catalog entry per skill, all pinned to the single
// resolved commit. Re-adding the same repository with the same options is a
// no-op: the first add wins by stable git identity.
//
// The effective scan rules (namespace prefix, --root, --exclude) are
// persisted in a sidecar file beside the skill catalog, keyed by canonical
// repository. A re-add that omits --name, --root, or --exclude reuses the
// persisted value for that flag; an explicit flag overrides it and updates
// the sidecar. UpdateRemoteSkill does not re-scan skill-repos, so persisted
// rules currently only steer re-adds; they are recorded so a future
// update-time re-scan can re-apply them.
func AddSkillRepo(ctx context.Context, root, repository string, runner CommandRunner, options SkillRepoOptions) error {
	boundedCtx, cancel := context.WithTimeout(ctx, remoteGitTimeout)
	defer cancel()

	parsed, err := parseGitRepository(repository)
	if err != nil {
		return err
	}
	for _, pattern := range options.Exclude {
		if _, err := path.Match(pattern, ""); err != nil {
			return NewExitError(ExitGeneral, "error: invalid --exclude pattern: "+pattern)
		}
	}
	var scanRoot string
	if options.Root != "" {
		scanRoot = normalizedGitPath(options.Root)
		if scanRoot == "" || scanRoot == ".." || strings.HasPrefix(scanRoot, "../") {
			return NewExitError(ExitGeneral, "error: invalid --root "+options.Root)
		}
	}

	explicitName := strings.TrimSpace(options.Name) != ""
	explicitRoot := options.Root != ""
	explicitExclude := len(options.Exclude) > 0
	prefix := strings.TrimSpace(options.Name)
	excludes := append([]string{}, options.Exclude...)
	if !explicitName || !explicitRoot || !explicitExclude {
		records, err := loadSkillRepoSidecar(root)
		if err != nil {
			return err
		}
		if key, ok := canonicalGitRepositoryKey(repository); ok {
			if history, ok := records[key]; ok && len(history) > 0 {
				latest := history[len(history)-1]
				if !explicitName {
					prefix = latest.Prefix
				}
				if !explicitRoot {
					scanRoot = latest.Root
				}
				if !explicitExclude {
					excludes = append([]string{}, latest.Exclude...)
				}
			}
		}
	}
	if prefix == "" {
		prefix = lastPathSegment(parsed.repoPath)
	}
	if prefix == "" || prefix == "." || prefix == ".." || strings.ContainsAny(prefix, "\\/") {
		return NewExitError(ExitGeneral, "error: skill-repo --name must be a single path segment without \"/\"")
	}

	snapshot, tracking, err := openGitSnapshotWithTracking(boundedCtx, repository, options.Ref, runner, true, resolveOptions{})
	if err != nil {
		return err
	}
	defer snapshot.close()

	entries, effectiveScanRoot, err := discoverSkillRepoEntries(snapshot, parsed.cloneURL, prefix, scanRoot, excludes)
	if err != nil {
		return err
	}
	for i := range entries {
		entries[i].RefTracking = tracking
	}
	// A SKILL.md at the scan root has no path below it, so a non-basename
	// prefix would produce a single-segment name that no catalog validator
	// accepts. Reject it here, before any catalog or sidecar write, instead
	// of failing the whole add at write time.
	if prefix != lastPathSegment(parsed.repoPath) {
		for _, entry := range entries {
			if !strings.Contains(entry.Name, "/") {
				return NewExitError(ExitGeneral, fmt.Sprintf("error: skill-repo --name %q cannot namespace a SKILL.md at the scan root; remove --name or move the SKILL.md under a subdirectory", prefix))
			}
		}
	}
	if len(entries) == 0 {
		return NewExitError(ExitGeneral, "error: remote repository contains no skills at "+snapshot.sha)
	}
	if err := boundedContextError(boundedCtx, parsed.cloneURL); err != nil {
		return err
	}

	return withRootLocks(boundedCtx, []string{root}, func(ctx context.Context, held *heldLocks) error {
		if err := boundedContextError(ctx, parsed.cloneURL); err != nil {
			return err
		}
		existing, err := LoadCatalog(root, LibraryTypeSkill)
		if err != nil {
			return err
		}
		pluginEntries, err := LoadCatalog(root, LibraryTypePlugin)
		if err != nil {
			return err
		}
		merged := append([]CatalogEntry{}, existing...)
		changed := false
		for _, entry := range entries {
			duplicate := false
			for _, current := range existing {
				if current.Source == "git" && stableCatalogGitIdentity(current) == stableCatalogGitIdentity(entry) {
					duplicate = true
					break
				}
				if current.Name == entry.Name {
					return NewExitError(ExitGeneral, "error: skill already exists: "+entry.Name)
				}
			}
			if duplicate {
				continue
			}
			for _, current := range pluginEntries {
				if current.Source == "git" && stableCatalogGitIdentity(current) == stableCatalogGitIdentity(entry) {
					return NewExitError(ExitGeneral, "error: remote package already exists in plugin catalog: "+current.Name)
				}
			}
			merged = append(merged, entry)
			changed = true
		}
		records, err := loadSkillRepoSidecar(root)
		if err != nil {
			return err
		}
		key, _ := canonicalGitRepositoryKey(repository)
		record := skillRepoScanRecord{
			Repository: parsed.cloneURL,
			Prefix:     prefix,
			Root:       effectiveScanRoot,
			Exclude:    excludes,
			SHA:        snapshot.sha,
		}
		history := records[key]
		if len(history) > 0 && !changed && skillRepoScanRecordEqual(history[len(history)-1], record) {
			return nil
		}
		// Persist the scan record before writing the catalog so the new
		// entries validate against the prefix/scan root they were
		// discovered with. If the catalog write then fails, the record
		// still describes the intended scan rules and a re-add retries.
		records[key] = append(history, record)
		if err := saveSkillRepoSidecarLocked(ctx, held, root, records); err != nil {
			return err
		}
		if !changed {
			return nil
		}
		return writeCatalogLocked(ctx, held, root, LibraryTypeSkill, merged)
	})
}

const skillRepoSidecarFileName = "skill-repos.json"

// skillRepoScanRecord persists the scan rules of one skill-repo add so a
// later re-add can re-apply them. Root and Exclude are omitted when the
// add used the discovery defaults.
type skillRepoScanRecord struct {
	Repository string   `json:"repository"`
	Prefix     string   `json:"prefix"`
	Root       string   `json:"root,omitempty"`
	Exclude    []string `json:"exclude,omitempty"`
	SHA        string   `json:"sha"`
}

type skillRepoSidecar struct {
	Repositories map[string][]skillRepoScanRecord `json:"repositories"`
}

func skillRepoSidecarPath(root string) string {
	return filepath.Join(root, "skills", skillRepoSidecarFileName)
}

func loadSkillRepoSidecar(root string) (map[string][]skillRepoScanRecord, error) {
	data, err := os.ReadFile(skillRepoSidecarPath(root)) //nolint:gosec // The path is derived from the library root the caller selected.
	if err != nil {
		if os.IsNotExist(err) {
			return map[string][]skillRepoScanRecord{}, nil
		}
		return nil, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot read skill-repo metadata: %v", err))
	}
	var sidecar skillRepoSidecar
	if err := json.Unmarshal(data, &sidecar); err != nil {
		return nil, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot parse skill-repo metadata: %v", err))
	}
	if sidecar.Repositories == nil {
		sidecar.Repositories = map[string][]skillRepoScanRecord{}
	}
	// Normalize legacy Azure DevOps keys to the canonical
	// dev.azure.com/<org>/<project>/<repo> so existing scan rules keep
	// matching. Legacy forms: dev.azure.com/<org>/<project>/_git/<repo>,
	// ssh.dev.azure.com/v3/<org>/<project>/<repo>, and
	// <org>.visualstudio.com/[DefaultCollection/]<project>/_git/<repo>.
	keys := make([]string, 0, len(sidecar.Repositories))
	for key := range sidecar.Repositories {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if canonical, ok := legacyAzureSidecarKey(key); ok && canonical != key {
			if _, exists := sidecar.Repositories[canonical]; !exists {
				sidecar.Repositories[canonical] = sidecar.Repositories[key]
			} else {
				sidecar.Repositories[canonical] = append(sidecar.Repositories[canonical], sidecar.Repositories[key]...)
			}
			delete(sidecar.Repositories, key)
		}
	}
	return sidecar.Repositories, nil
}

func legacyAzureSidecarKey(key string) (string, bool) {
	if canonical, ok := canonicalGitRepositoryKey("https://" + key); ok && canonical != key {
		return canonical, true
	}
	parts := strings.Split(key, "/")
	if len(parts) == 5 && strings.EqualFold(parts[0], "dev.azure.com") && strings.EqualFold(parts[3], "_git") && parts[1] != "" && parts[2] != "" && parts[4] != "" {
		return strings.ToLower(parts[0]) + "/" + strings.ToLower(parts[1]) + "/" + strings.ToLower(parts[2]) + "/" + strings.ToLower(parts[4]), true
	}
	if len(parts) == 4 && strings.EqualFold(parts[0], "dev.azure.com") && strings.EqualFold(parts[2], "_git") && parts[1] != "" && parts[3] != "" {
		return strings.ToLower(parts[0]) + "/" + strings.ToLower(parts[1]) + "/" + strings.ToLower(parts[3]), true
	}
	return "", false
}

func saveSkillRepoSidecarLocked(ctx context.Context, held *heldLocks, root string, records map[string][]skillRepoScanRecord) error {
	if err := held.requireContext(ctx, root); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(skillRepoSidecarPath(root)), 0o750); err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot write skill-repo metadata: %v", err))
	}
	data, err := json.MarshalIndent(skillRepoSidecar{Repositories: records}, "", "  ")
	if err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot write skill-repo metadata: %v", err))
	}
	data = append(data, '\n')
	if err := writeFileAtomic(skillRepoSidecarPath(root), data, 0o644); err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot write skill-repo metadata: %v", err))
	}
	return nil
}

func skillRepoScanRecordEqual(left, right skillRepoScanRecord) bool {
	return left.Repository == right.Repository &&
		left.Prefix == right.Prefix &&
		left.Root == right.Root &&
		left.SHA == right.SHA &&
		stringSlicesEqual(left.Exclude, right.Exclude)
}

func stringSlicesEqual(left, right []string) bool {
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

// skillRepoScanRecordsForRepository returns every persisted scan record for
// repository, oldest first. Validation uses the whole history so entries
// added under an earlier prefix or scan root keep validating after a later
// re-add changes the rules.
func skillRepoScanRecordsForRepository(root, repository string) []skillRepoScanRecord {
	key, ok := canonicalGitRepositoryKey(repository)
	if !ok {
		return nil
	}
	records, err := loadSkillRepoSidecar(root)
	if err != nil {
		return nil
	}
	return records[key]
}

// skillRepoHasPrefix reports whether prefix was persisted for repository in
// any scan record, so entries added under an earlier alias keep validating
// after a later re-add changes the prefix.
func skillRepoHasPrefix(root, repository, prefix string) bool {
	for _, record := range skillRepoScanRecordsForRepository(root, repository) {
		if record.Prefix == prefix {
			return true
		}
	}
	return false
}

// discoverSkillRepoEntries enumerates SKILL.md files in the snapshot via
// listFiles, keeps the shallowest skill per directory tree (a SKILL.md
// nested inside another skill belongs to that skill), and derives each
// entry's name, category, and description. An empty scanRoot selects
// skills/ when the repository has one, else the repository root.
func discoverSkillRepoEntries(snapshot *gitSnapshot, cloneURL, prefix, scanRoot string, excludes []string) ([]CatalogEntry, string, error) {
	files, err := snapshot.listFiles()
	if err != nil {
		return nil, "", err
	}
	if scanRoot == "" {
		scanRoot = "."
		for _, file := range files {
			if strings.HasPrefix(file, "skills/") {
				scanRoot = "skills"
				break
			}
		}
	}

	var dirs []string
	for _, file := range files {
		var dir string
		switch {
		case file == "SKILL.md":
			dir = "."
		case strings.HasSuffix(file, "/SKILL.md"):
			dir = strings.TrimSuffix(file, "/SKILL.md")
		default:
			continue
		}
		if scanRoot != "." && dir != scanRoot && !strings.HasPrefix(dir, scanRoot+"/") {
			continue
		}
		if skillRepoDirExcluded(dir, excludes) {
			continue
		}
		dirs = append(dirs, dir)
	}
	sort.SliceStable(dirs, func(i, j int) bool {
		if dirs[i] == "." {
			return dirs[j] != "."
		}
		if dirs[j] == "." {
			return false
		}
		return strings.Count(dirs[i], "/") < strings.Count(dirs[j], "/")
	})

	var entries []CatalogEntry
	var accepted []string
	for _, dir := range dirs {
		nested := false
		for _, ancestor := range accepted {
			if ancestor == "." || strings.HasPrefix(dir, ancestor+"/") {
				nested = true
				break
			}
		}
		if nested {
			continue
		}
		accepted = append(accepted, dir)

		rel := dir
		if dir == "." {
			rel = ""
		} else if scanRoot != "." {
			rel = strings.TrimPrefix(dir, scanRoot+"/")
			if rel == dir {
				rel = "" // dir == scanRoot
			}
		}
		name := prefix
		if rel != "" {
			name = prefix + "/" + rel
		}
		category := prefix
		if segments := strings.Split(rel, "/"); len(segments) > 1 {
			category = segments[0]
		}
		skillFile := "SKILL.md"
		if dir != "." {
			skillFile = dir + "/SKILL.md"
		}
		content, err := snapshot.regularFile(skillFile)
		if err != nil {
			return nil, "", err
		}
		entries = append(entries, CatalogEntry{
			Type:        LibraryTypeSkill,
			Name:        name,
			Category:    category,
			Path:        dir,
			Source:      "git",
			Repository:  cloneURL,
			Ref:         snapshot.sha,
			Description: skillRepoFrontmatterDescription(content),
		})
	}
	return entries, scanRoot, nil
}

func skillRepoDirExcluded(dir string, excludes []string) bool {
	for _, segment := range strings.Split(dir, "/") {
		if segment == "" || segment == "." {
			continue
		}
		if skillRepoAutoExcludeSegments[segment] || strings.HasPrefix(segment, ".") {
			return true
		}
	}
	for _, pattern := range excludes {
		if skillRepoGlobMatches(pattern, dir) || skillRepoGlobMatches(pattern, path.Join(dir, "SKILL.md")) {
			return true
		}
	}
	return false
}

// skillRepoGlobMatches reports whether pattern matches dir or any ancestor
// of dir, so excluding a directory excludes everything beneath it.
func skillRepoGlobMatches(pattern, dir string) bool {
	for current := dir; ; {
		if matched, _ := path.Match(pattern, current); matched {
			return true
		}
		parent := path.Dir(current)
		if parent == current {
			return false
		}
		current = parent
	}
}

// skillRepoFrontmatterDescription extracts the description scalar from a
// leading YAML frontmatter block, stripping surrounding quotes if present.
func skillRepoFrontmatterDescription(content []byte) string {
	lines := strings.Split(string(content), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return ""
	}
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" || trimmed == "..." {
			break
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(key) != "description" {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && ((value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'')) {
			value = value[1 : len(value)-1]
		}
		return value
	}
	return ""
}

// isSkillRepoRemoteSkill reports whether entry has the namespaced shape
// produced by skill-repo discovery. The name's first segment must be the
// repository basename or a prefix persisted in the sidecar for the
// repository, and the name's tail must be exactly the entry's path relative
// to the scan root that produced it: the path itself, the path with the
// default skills/ scan root stripped, or the path with a persisted scan
// root stripped. Arbitrary suffix matches (e.g. Path skills/devops/docker
// for name x/devops/docker) are rejected.
func isSkillRepoRemoteSkill(root string, entry CatalogEntry) bool {
	if !isCanonicalRemoteRepository(entry.Repository) {
		return false
	}
	parsed, err := parseGitRepository(entry.Repository)
	if err != nil || parsed.repoPath == "" {
		return false
	}
	if entry.Path == "" || entry.Path != normalizedGitPath(entry.Path) {
		return false
	}
	// Root-only skill-repo: a single SKILL.md at the repository root
	// produces Name == prefix and Path == "."; recognize it only via a
	// persisted sidecar scan record for this repository and prefix that
	// actually scanned the repository root (Root == "."), so a
	// standalone root skill is not hijacked by a --root skills scan or
	// by an auto-scoped skills/ scan (which now persists Root "skills").
	if entry.Path == "." {
		if len(strings.Split(entry.Name, "/")) != 1 {
			return false
		}
		for _, record := range skillRepoScanRecordsForRepository(root, entry.Repository) {
			if record.Prefix == entry.Name && record.Root == "." {
				return true
			}
		}
		return false
	}
	segments := strings.Split(entry.Name, "/")
	if len(segments) < 2 {
		return false
	}
	prefix := segments[0]
	if prefix != lastPathSegment(parsed.repoPath) && !skillRepoHasPrefix(root, entry.Repository, prefix) {
		return false
	}
	tail := strings.Join(segments[1:], "/")
	if entry.Path == tail || entry.Path == "skills/"+tail {
		return true
	}
	for _, record := range skillRepoScanRecordsForRepository(root, entry.Repository) {
		if record.Root != "" && record.Root != "." && entry.Path == record.Root+"/"+tail {
			return true
		}
	}
	return false
}
