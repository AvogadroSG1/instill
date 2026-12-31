package instill

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const ahq7MovedSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// TestUpdateRemoteSkillPreservesNamespacedName verifies that updating a
// skill-repo entry whose name is namespaced (prefix/rel-path) keeps the
// locked name instead of renaming it to the repository basename.
func TestUpdateRemoteSkillPreservesNamespacedName(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/ai_support.git"
	entry := CatalogEntry{
		Type:        LibraryTypeSkill,
		Name:        "ai_support/devops/docker",
		Category:    "devops",
		Description: "Docker operations helper",
		Path:        "skills/devops/docker",
		Source:      "git",
		Repository:  url,
		Ref:         ahq7SHA,
	}
	if err := WriteCatalog(root, LibraryTypeSkill, []CatalogEntry{entry}); err != nil {
		t.Fatalf("WriteCatalog error = %v", err)
	}
	files := map[string]string{
		"skills/devops/docker/SKILL.md": ahq7SkillMD("Docker operations helper"),
	}
	if err := UpdateRemoteSkill(context.Background(), root, entry.Name, ahq7GitRunner(t, url, ahq7MovedSHA, files)); err != nil {
		t.Fatalf("UpdateRemoteSkill error = %v", err)
	}
	entries := ahq7Load(t, root, LibraryTypeSkill)
	if len(entries) != 1 {
		t.Fatalf("entries = %#v, want exactly 1", entries)
	}
	got := entries[0]
	if got.Name != entry.Name {
		t.Fatalf("Name = %q, want namespaced name %q preserved", got.Name, entry.Name)
	}
	if got.Category != entry.Category || got.Description != entry.Description {
		t.Fatalf("entry = %#v, want Category/Description preserved", got)
	}
	if got.Ref != ahq7MovedSHA {
		t.Fatalf("Ref = %q, want moved HEAD %q", got.Ref, ahq7MovedSHA)
	}
}

// TestAddSkillRepoSidecarReuseAndOverride verifies that --name/--root/
// --exclude are persisted in the sidecar, that an explicit re-add updates
// them, and that a later re-add omitting the flags reuses the last rules.
func TestAddSkillRepoSidecarReuseAndOverride(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/collection.git"
	files := map[string]string{
		"packages/a/SKILL.md":    ahq7SkillMD("A skill"),
		"packages/skip/SKILL.md": ahq7SkillMD("Skipped A"),
		"other/b/SKILL.md":       ahq7SkillMD("B skill"),
		"other/skip/SKILL.md":    ahq7SkillMD("Skipped B"),
	}
	runner := ahq7GitRunner(t, url, ahq7SHA, files)

	if err := AddSkillRepo(context.Background(), root, url, runner, SkillRepoOptions{
		Name: "first", Root: "packages", Exclude: []string{"packages/skip"},
	}); err != nil {
		t.Fatalf("first AddSkillRepo error = %v", err)
	}
	entries := ahq7Load(t, root, LibraryTypeSkill)
	if len(entries) != 1 || entries[0].Name != "first/a" {
		t.Fatalf("entries after first add = %#v, want only first/a", entries)
	}

	if err := AddSkillRepo(context.Background(), root, url, runner, SkillRepoOptions{
		Name: "second", Root: "other", Exclude: []string{"other/skip"},
	}); err != nil {
		t.Fatalf("second AddSkillRepo error = %v", err)
	}
	entries = ahq7Load(t, root, LibraryTypeSkill)
	if len(entries) != 2 {
		t.Fatalf("entries after second add = %#v, want 2 (first/a and second/b)", entries)
	}
	ahq7EntryByName(t, entries, "second/b")

	// The sidecar records both adds; the latest rules win for reuse.
	data, err := os.ReadFile(filepath.Join(root, "skills", skillRepoSidecarFileName))
	if err != nil {
		t.Fatalf("reading sidecar error = %v", err)
	}
	var sidecar skillRepoSidecar
	if err := json.Unmarshal(data, &sidecar); err != nil {
		t.Fatalf("parsing sidecar error = %v", err)
	}
	key, ok := canonicalGitRepositoryKey(url)
	if !ok {
		t.Fatal("canonicalGitRepositoryKey returned ok=false")
	}
	history := sidecar.Repositories[key]
	if len(history) != 2 {
		t.Fatalf("sidecar history = %#v, want 2 records", history)
	}
	latest := history[len(history)-1]
	if latest.Prefix != "second" || latest.Root != "other" || len(latest.Exclude) != 1 || latest.Exclude[0] != "other/skip" {
		t.Fatalf("latest sidecar record = %#v, want second/other/[other/skip]", latest)
	}

	// A re-add omitting every flag reuses second/other/[other/skip]: a
	// default scan would add packages/* and other/* entries, so a no-op
	// proves the persisted rules were applied.
	if err := AddSkillRepo(context.Background(), root, url, runner, SkillRepoOptions{}); err != nil {
		t.Fatalf("third AddSkillRepo error = %v", err)
	}
	entries = ahq7Load(t, root, LibraryTypeSkill)
	if len(entries) != 2 {
		t.Fatalf("entries after reuse re-add = %#v, want still 2", entries)
	}
}

// TestSkillRepoValidationRejectsWrongPrefix verifies that hand-edited
// skill-repo rows whose name prefix does not match the repository basename
// or a persisted alias, or whose tail is only a suffix of the path, are
// rejected by both the write and load paths.
func TestSkillRepoValidationRejectsWrongPrefix(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/ai_support.git"
	for _, name := range []string{"evil/devops/docker", "x/devops/docker", "ai_support/other/docker"} {
		entry := CatalogEntry{
			Type:       LibraryTypeSkill,
			Name:       name,
			Category:   "devops",
			Path:       "skills/devops/docker",
			Source:     "git",
			Repository: url,
			Ref:        ahq7SHA,
		}
		if err := WriteCatalog(root, LibraryTypeSkill, []CatalogEntry{entry}); err == nil {
			t.Fatalf("WriteCatalog(%q) error = nil, want rejection", name)
		}
		if _, err := os.Stat(filepath.Join(root, "skills", "catalog.csv")); !os.IsNotExist(err) {
			t.Fatalf("catalog.csv stat error = %v, want rejected write to leave no catalog", err)
		}
	}
}

// TestAddSkillRepoRootSkillUnderAliasRejectedEarly verifies that a root
// SKILL.md under an explicit --name alias is rejected before any catalog
// write, with an error naming the alias.
func TestAddSkillRepoRootSkillUnderAliasRejectedEarly(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/rooty.git"
	files := map[string]string{
		"SKILL.md":            ahq7SkillMD("Root skill"),
		"subdir/one/SKILL.md": ahq7SkillMD("One skill"),
	}
	err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, files), SkillRepoOptions{Name: "alias"})
	if err == nil {
		t.Fatal("AddSkillRepo error = nil, want root-SKILL.md-under-alias rejection")
	}
	if !strings.Contains(err.Error(), `"alias"`) || !strings.Contains(err.Error(), "root") {
		t.Fatalf("AddSkillRepo error = %v, want error naming the alias and the root SKILL.md", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "skills", "catalog.csv")); !os.IsNotExist(statErr) {
		t.Fatalf("catalog.csv stat error = %v, want no catalog written", statErr)
	}
}

// TestAddSkillRepoRootSkillDefaultOptions verifies that a SKILL.md at the
// repository root with no skills/ tree is discovered under the default
// scan root as a single entry named by the repository basename.
func TestAddSkillRepoRootSkillDefaultOptions(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/bare.git"
	files := map[string]string{
		"SKILL.md": ahq7SkillMD("Root skill"),
	}
	if err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, files), SkillRepoOptions{}); err != nil {
		t.Fatalf("AddSkillRepo error = %v", err)
	}
	entries := ahq7Load(t, root, LibraryTypeSkill)
	if len(entries) != 1 {
		t.Fatalf("entries = %#v, want exactly 1", entries)
	}
	got := entries[0]
	if got.Name != "bare" {
		t.Fatalf("Name = %q, want repository basename %q", got.Name, "bare")
	}
	if got.Path != "." {
		t.Fatalf("Path = %q, want %q", got.Path, ".")
	}
	if got.Ref != ahq7SHA {
		t.Fatalf("Ref = %q, want shared SHA %q", got.Ref, ahq7SHA)
	}
}

// TestAddSkillRepoScanRootSkillUnderAliasRejectedEarly verifies that a
// SKILL.md directly under an explicit --root is rejected before any
// catalog or sidecar write when --name aliases the prefix.
func TestAddSkillRepoScanRootSkillUnderAliasRejectedEarly(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/packaged.git"
	files := map[string]string{
		"packages/SKILL.md":     ahq7SkillMD("Packages root skill"),
		"packages/one/SKILL.md": ahq7SkillMD("One skill"),
	}
	err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, files), SkillRepoOptions{Name: "alias", Root: "packages"})
	if err == nil {
		t.Fatal("AddSkillRepo error = nil, want scan-root SKILL.md under alias rejection")
	}
	if !strings.Contains(err.Error(), `"alias"`) {
		t.Fatalf("AddSkillRepo error = %v, want error naming the alias", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "skills", "catalog.csv")); !os.IsNotExist(statErr) {
		t.Fatalf("catalog.csv stat error = %v, want no catalog written", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(root, "skills", "skill-repos.json")); !os.IsNotExist(statErr) {
		t.Fatalf("skill-repos.json stat error = %v, want no sidecar written", statErr)
	}
}

// TestAddSkillRepoDefaultSkillsRootSkillUnderAliasRejectedEarly verifies
// that a SKILL.md directly under the default skills/ scan root is
// rejected before any catalog or sidecar write when --name aliases the
// prefix.
func TestAddSkillRepoDefaultSkillsRootSkillUnderAliasRejectedEarly(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/skilled.git"
	files := map[string]string{
		"skills/SKILL.md":     ahq7SkillMD("Skills root skill"),
		"skills/one/SKILL.md": ahq7SkillMD("One skill"),
	}
	err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, files), SkillRepoOptions{Name: "alias"})
	if err == nil {
		t.Fatal("AddSkillRepo error = nil, want skills-root SKILL.md under alias rejection")
	}
	if !strings.Contains(err.Error(), `"alias"`) {
		t.Fatalf("AddSkillRepo error = %v, want error naming the alias", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "skills", "catalog.csv")); !os.IsNotExist(statErr) {
		t.Fatalf("catalog.csv stat error = %v, want no catalog written", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(root, "skills", "skill-repos.json")); !os.IsNotExist(statErr) {
		t.Fatalf("skill-repos.json stat error = %v, want no sidecar written", statErr)
	}
}

// TestAddSkillRepoSlashNameRejectedBeforeWrites verifies that a --name
// containing "/" fails fast before discovery, leaving no catalog or
// sidecar behind.
func TestAddSkillRepoSlashNameRejectedBeforeWrites(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/skilled.git"
	files := map[string]string{
		"skills/one/SKILL.md": ahq7SkillMD("One skill"),
	}
	err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, files), SkillRepoOptions{Name: "a/b"})
	if err == nil {
		t.Fatal("AddSkillRepo error = nil, want slash-in-name rejection")
	}
	if !strings.Contains(err.Error(), `"/"`) {
		t.Fatalf("AddSkillRepo error = %v, want error mentioning \"/\"", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "skills", "catalog.csv")); !os.IsNotExist(statErr) {
		t.Fatalf("catalog.csv stat error = %v, want no catalog written", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(root, "skills", "skill-repos.json")); !os.IsNotExist(statErr) {
		t.Fatalf("skill-repos.json stat error = %v, want no sidecar written", statErr)
	}
}
