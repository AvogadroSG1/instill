package instill

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// RED contracts for instill-ahq.7: first-class skill-repo source discovery
// via `instill library add skill-repo`.
//
// These tests pin observable behavior only: the catalog entries produced by
// the add, the shared origin-reachable SHA, the namespacing/category/
// description derivation, exclusion rules, and the direct {git, path, ref}
// emission when a discovered entry is picked. The exported seam
// AddSkillRepo is new; the Git fake answers exactly the commands the
// existing snapshot machinery issues (ls-remote, init, remote add, fetch,
// ls-tree -r --name-only, ls-tree --, show), so the implementer can evolve
// internals freely as long as the observable contract holds.

const ahq7SHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// ahq7GitRunner fakes git for a repository served at url. ls-remote answers
// with headSHA on refs/heads/main; ls-tree -r enumerates every file in the
// fake tree; ls-tree -- and show answer for the given files. Any other
// command fails the test.
func ahq7GitRunner(t *testing.T, url, headSHA string, files map[string]string) CommandRunner {
	t.Helper()
	return func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "git ls-remote --symref "+url+" HEAD":
			return []byte("ref: refs/heads/main\tHEAD\n" + headSHA + "\tHEAD\n"), nil
		case command == "git ls-remote "+url:
			// Bare ref listing for origin-reachability validation.
			return []byte(headSHA + "\trefs/heads/main\n"), nil
		case strings.HasPrefix(command, "git init "),
			strings.Contains(command, " remote add origin "+url),
			strings.Contains(command, " fetch --depth 1 origin "+headSHA):
			return nil, nil
		case strings.Contains(command, " ls-tree -r --name-only "+headSHA):
			var names []string
			for name := range files {
				names = append(names, name)
			}
			sort.Strings(names)
			return []byte(strings.Join(names, "\n") + "\n"), nil
		case strings.Contains(command, " ls-tree "+headSHA+" -- "):
			parts := strings.Split(command, " -- ")
			if len(parts) == 2 {
				if _, ok := files[parts[1]]; ok {
					return []byte("100644 blob abc\t" + parts[1] + "\n"), nil
				}
			}
			return nil, nil
		case strings.Contains(command, " show "+headSHA+":"):
			parts := strings.Split(command, " show "+headSHA+":")
			if len(parts) == 2 {
				if content, ok := files[parts[1]]; ok {
					return []byte(content), nil
				}
			}
			return nil, nil
		default:
			t.Fatalf("unexpected command: %s", command)
			return nil, nil
		}
	}
}

func ahq7Load(t *testing.T, root string, typ LibraryType) []CatalogEntry {
	t.Helper()
	entries, err := LoadCatalog(root, typ)
	if err != nil {
		t.Fatalf("LoadCatalog(%s) error = %v", typ, err)
	}
	return entries
}

func ahq7EntryByName(t *testing.T, entries []CatalogEntry, name string) CatalogEntry {
	t.Helper()
	for _, entry := range entries {
		if entry.Name == name {
			return entry
		}
	}
	t.Fatalf("no entry named %q in %#v", name, entries)
	return CatalogEntry{}
}

func ahq7SkillMD(description string) string {
	return "---\nname: placeholder\ndescription: " + description + "\n---\n# skill\n"
}

// TestContractSkillRepoDiscoversUnderDefaultSkillsRoot verifies that a
// repository with a skills/ tree is scanned under skills/, entries are
// namespaced <repo>/<rel-path> with the leading skills/ stripped, default
// categories come from nested parent folders beneath the root, descriptions
// come from SKILL.md frontmatter, and every entry shares one SHA.
func TestContractSkillRepoDiscoversUnderDefaultSkillsRoot(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/ai_support.git"
	files := map[string]string{
		"skills/devops/docker/SKILL.md":       ahq7SkillMD("Docker operations helper"),
		"skills/devops/docker/scripts/run.sh": "#!/bin/sh\n",
		"skills/devops/k8s/SKILL.md":          ahq7SkillMD("Kubernetes operations helper"),
		"skills/standalone/SKILL.md":          ahq7SkillMD("Standalone helper"),
		"README.md":                           "# ai_support\n",
	}

	if err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, files), SkillRepoOptions{}); err != nil {
		t.Fatalf("AddSkillRepo error = %v", err)
	}
	entries := ahq7Load(t, root, LibraryTypeSkill)
	if len(entries) != 3 {
		t.Fatalf("entries = %#v, want exactly 3", entries)
	}
	docker := ahq7EntryByName(t, entries, "ai_support/devops/docker")
	if docker.Path != "skills/devops/docker" {
		t.Fatalf("docker.Path = %q, want %q", docker.Path, "skills/devops/docker")
	}
	if docker.Category != "devops" {
		t.Fatalf("docker.Category = %q, want %q", docker.Category, "devops")
	}
	if docker.Description != "Docker operations helper" {
		t.Fatalf("docker.Description = %q, want frontmatter description", docker.Description)
	}
	if docker.Source != "git" || docker.Repository != url || docker.Ref != ahq7SHA {
		t.Fatalf("docker pin = %#v, want Source=git Repository=%q Ref=%q", docker, url, ahq7SHA)
	}
	k8s := ahq7EntryByName(t, entries, "ai_support/devops/k8s")
	if k8s.Category != "devops" || k8s.Path != "skills/devops/k8s" || k8s.Ref != ahq7SHA {
		t.Fatalf("k8s entry = %#v, want category devops, path skills/devops/k8s, shared SHA", k8s)
	}
	standalone := ahq7EntryByName(t, entries, "ai_support/standalone")
	if standalone.Category != "ai_support" {
		t.Fatalf("standalone.Category = %q, want fallback %q", standalone.Category, "ai_support")
	}
	if standalone.Description != "Standalone helper" {
		t.Fatalf("standalone.Description = %q, want frontmatter description", standalone.Description)
	}
}

// TestContractSkillRepoStopsDescendingAtSkillMD verifies that a SKILL.md
// nested inside another skill's directory is treated as part of that skill,
// not discovered as a separate entry.
func TestContractSkillRepoStopsDescendingAtSkillMD(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/nested.git"
	files := map[string]string{
		"skills/outer/SKILL.md":            ahq7SkillMD("Outer skill"),
		"skills/outer/inner/SKILL.md":      ahq7SkillMD("Inner skill"),
		"skills/outer/inner/deep/SKILL.md": ahq7SkillMD("Deep skill"),
		"skills/outer/references/guide.md": "# guide\n",
		"skills/other/SKILL.md":            ahq7SkillMD("Other skill"),
	}

	if err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, files), SkillRepoOptions{}); err != nil {
		t.Fatalf("AddSkillRepo error = %v", err)
	}
	entries := ahq7Load(t, root, LibraryTypeSkill)
	if len(entries) != 2 {
		t.Fatalf("entries = %#v, want exactly 2 (outer and other; nested SKILL.md files are part of outer)", entries)
	}
	ahq7EntryByName(t, entries, "nested/outer")
	ahq7EntryByName(t, entries, "nested/other")
}

// TestContractSkillRepoAutoExcludesNoiseAndCustomGlobs verifies that the
// standard noise/vendor/test/hidden directories are excluded at any depth
// and that user --exclude globs are honored, while genuine skills survive.
func TestContractSkillRepoAutoExcludesNoiseAndCustomGlobs(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/noisy.git"
	files := map[string]string{
		"skills/good/SKILL.md":              ahq7SkillMD("Good skill"),
		"skills/node_modules/pkg/SKILL.md":  ahq7SkillMD("Vendored skill"),
		"skills/tests/fixtures/SKILL.md":    ahq7SkillMD("Fixture skill"),
		"skills/.hidden/SKILL.md":           ahq7SkillMD("Hidden skill"),
		"skills/.github/workflows/SKILL.md": ahq7SkillMD("CI skill"),
		"skills/apm_modules/dep/SKILL.md":   ahq7SkillMD("Dependency skill"),
		"skills/drafts/wip/SKILL.md":        ahq7SkillMD("Draft skill"),
		"skills/drafts/keep/SKILL.md":       ahq7SkillMD("Kept draft skill"),
		"skills/.venv/lib/SKILL.md":         ahq7SkillMD("Venv skill"),
		"skills/testdata/case/SKILL.md":     ahq7SkillMD("Testdata skill"),
	}

	if err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, files), SkillRepoOptions{
		Exclude: []string{"skills/drafts/*"},
	}); err != nil {
		t.Fatalf("AddSkillRepo error = %v", err)
	}
	entries := ahq7Load(t, root, LibraryTypeSkill)
	if len(entries) != 1 {
		t.Fatalf("entries = %#v, want exactly 1 (noisy/good)", entries)
	}
	if entries[0].Name != "noisy/good" {
		t.Fatalf("entry name = %q, want %q", entries[0].Name, "noisy/good")
	}
}

// TestContractSkillRepoDefaultsToRepoRootWhenSkillsAbsent verifies that
// when the repository has no skills/ tree, discovery falls back to the
// repository root and namespacing uses the full relative path.
func TestContractSkillRepoDefaultsToRepoRootWhenSkillsAbsent(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/flat.git"
	files := map[string]string{
		"alpha/SKILL.md":      ahq7SkillMD("Alpha skill"),
		"beta/gamma/SKILL.md": ahq7SkillMD("Gamma skill"),
		"docs/guide.md":       "# guide\n",
	}

	if err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, files), SkillRepoOptions{}); err != nil {
		t.Fatalf("AddSkillRepo error = %v", err)
	}
	entries := ahq7Load(t, root, LibraryTypeSkill)
	if len(entries) != 2 {
		t.Fatalf("entries = %#v, want exactly 2", entries)
	}
	alpha := ahq7EntryByName(t, entries, "flat/alpha")
	if alpha.Path != "alpha" || alpha.Category != "flat" {
		t.Fatalf("alpha entry = %#v, want Path=alpha and fallback category flat", alpha)
	}
	gamma := ahq7EntryByName(t, entries, "flat/beta/gamma")
	if gamma.Path != "beta/gamma" || gamma.Category != "beta" {
		t.Fatalf("gamma entry = %#v, want Path=beta/gamma and category beta", gamma)
	}
}

// TestContractSkillRepoAliasAndCustomRoot verifies that --name replaces the
// repository prefix in namespaced names and --root scopes discovery to the
// given subtree (with categories derived beneath that root).
func TestContractSkillRepoAliasAndCustomRoot(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/monorepo.git"
	files := map[string]string{
		"packages/tools/hammer/SKILL.md": ahq7SkillMD("Hammer skill"),
		"packages/tools/saw/SKILL.md":    ahq7SkillMD("Saw skill"),
		"packages/other/SKILL.md":        ahq7SkillMD("Other skill"),
		"skills/ignored/SKILL.md":        ahq7SkillMD("Ignored skill"),
	}

	if err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, files), SkillRepoOptions{
		Name: "team-tools",
		Root: "packages",
	}); err != nil {
		t.Fatalf("AddSkillRepo error = %v", err)
	}
	entries := ahq7Load(t, root, LibraryTypeSkill)
	if len(entries) != 3 {
		t.Fatalf("entries = %#v, want exactly 3 under packages/", entries)
	}
	hammer := ahq7EntryByName(t, entries, "team-tools/tools/hammer")
	if hammer.Path != "packages/tools/hammer" || hammer.Category != "tools" {
		t.Fatalf("hammer entry = %#v, want Path=packages/tools/hammer and category tools", hammer)
	}
	other := ahq7EntryByName(t, entries, "team-tools/other")
	if other.Category != "team-tools" {
		t.Fatalf("other.Category = %q, want alias fallback %q", other.Category, "team-tools")
	}
}

// TestContractSkillRepoUnreachableSHARejected verifies that a resolved
// 40-character SHA not reachable from any origin branch or tag is rejected
// and leaves the catalog untouched.
func TestContractSkillRepoUnreachableSHARejected(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/dangling.git"
	runner := func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "git ls-remote --symref "+url+" HEAD":
			return []byte("ref: refs/heads/main\tHEAD\n" + ahq7SHA + "\tHEAD\n"), nil
		case command == "git ls-remote "+url:
			// HEAD SHA is not reachable from any branch or tag.
			return []byte("9999999999999999999999999999999999999999\trefs/heads/main\n"), nil
		case strings.HasPrefix(command, "git init "),
			strings.Contains(command, " remote add origin "+url),
			strings.Contains(command, " fetch --depth 1 origin "+ahq7SHA):
			return nil, nil
		case strings.Contains(command, " fetch --depth ") && strings.Contains(command, "+refs/heads/*"):
			return nil, nil
		case strings.Contains(command, " merge-base --is-ancestor "):
			return nil, errors.New("not an ancestor")
		default:
			t.Fatalf("unexpected command: %s", command)
			return nil, nil
		}
	}
	if err := AddSkillRepo(context.Background(), root, url, runner, SkillRepoOptions{}); err == nil {
		t.Fatal("AddSkillRepo error = nil, want unreachable-SHA rejection")
	}
	if _, err := os.Stat(filepath.Join(root, "skills", "catalog.csv")); !os.IsNotExist(err) {
		t.Fatalf("catalog.csv stat error = %v, want catalog untouched", err)
	}
}

// TestContractSkillRepoCrossCatalogCollisionRejected verifies that a
// skill-repo entry whose (host/repo, subpath) Stable identity is already
// claimed by a plugin is rejected instead of duplicating the package.
func TestContractSkillRepoCrossCatalogCollisionRejected(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/shared.git"
	pluginFiles := map[string]string{".claude-plugin/plugin.json": `{"name":"shared"}`}

	if err := AddRemotePlugin(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, pluginFiles)); err != nil {
		t.Fatalf("AddRemotePlugin error = %v", err)
	}
	pluginEntries := ahq7Load(t, root, LibraryTypePlugin)
	if len(pluginEntries) != 1 {
		t.Fatalf("plugin entries = %#v, want exactly 1", pluginEntries)
	}
	// A skill-repo scan of the same repository claims the root package
	// (SKILL.md at the root), which the plugin already owns by Stable
	// identity. The add must fail and leave the skill catalog empty.
	rootFiles := map[string]string{
		"SKILL.md":                   ahq7SkillMD("Root skill"),
		".claude-plugin/plugin.json": `{"name":"shared"}`,
	}
	if err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, rootFiles), SkillRepoOptions{}); err == nil {
		t.Fatal("AddSkillRepo error = nil, want cross-catalog Stable identity collision rejection")
	}
	skills := ahq7Load(t, root, LibraryTypeSkill)
	if len(skills) != 0 {
		t.Fatalf("skill entries = %#v, want none after rejected add", skills)
	}
}

// TestContractSkillRepoReAddIsIdempotent verifies that re-adding the same
// repository with the same scan options is a no-op: no duplicate entries,
// no error, and the shared SHA is preserved.
func TestContractSkillRepoReAddIsIdempotent(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/ai_support.git"
	files := map[string]string{
		"skills/one/SKILL.md": ahq7SkillMD("One skill"),
		"skills/two/SKILL.md": ahq7SkillMD("Two skill"),
	}
	options := SkillRepoOptions{}
	if err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, files), options); err != nil {
		t.Fatalf("first AddSkillRepo error = %v", err)
	}
	if err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, files), options); err != nil {
		t.Fatalf("second AddSkillRepo error = %v, want idempotent no-op", err)
	}
	entries := ahq7Load(t, root, LibraryTypeSkill)
	if len(entries) != 2 {
		t.Fatalf("entries = %#v, want exactly 2 after re-add", entries)
	}
	for _, entry := range entries {
		if entry.Ref != ahq7SHA {
			t.Fatalf("entry %q Ref = %q, want shared %q", entry.Name, entry.Ref, ahq7SHA)
		}
	}
}

func TestLoadSkillRepoSidecarNormalizesLegacyAzureKeys(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := map[string][]skillRepoScanRecord{
		"dev.azure.com/Org/Project/_git/Repo":                      {{Repository: "dev.azure.com/Org/Project/_git/Repo", Prefix: "skills", SHA: ahq7SHA}},
		"ssh.dev.azure.com/v3/Org/Project/Repo":                    {{Repository: "ssh.dev.azure.com/v3/Org/Project/Repo", Prefix: "skills", SHA: ahq7SHA}},
		"Org.visualstudio.com/DefaultCollection/Project/_git/Repo": {{Repository: "Org.visualstudio.com/DefaultCollection/Project/_git/Repo", Prefix: "skills", SHA: ahq7SHA}},
		"Org.visualstudio.com/Project/_git/Repo":                   {{Repository: "Org.visualstudio.com/Project/_git/Repo", Prefix: "skills", SHA: ahq7SHA}},
		"github.com/owner/repo":                                    {{Repository: "github.com/owner/repo", Prefix: "skills", SHA: ahq7SHA}},
	}
	data, err := json.Marshal(skillRepoSidecar{Repositories: legacy})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillRepoSidecarPath(root), data, 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadSkillRepoSidecar(root)
	if err != nil {
		t.Fatalf("loadSkillRepoSidecar error = %v", err)
	}
	if len(loaded) != 2 {
		t.Fatalf("loaded keys = %v, want canonical Azure key merged plus GitHub key", loaded)
	}
	if got := len(loaded["dev.azure.com/org/project/repo"]); got != 4 {
		t.Fatalf("canonical Azure records = %d, want all 4 legacy forms merged", got)
	}
	if got := len(loaded["github.com/owner/repo"]); got != 1 {
		t.Fatalf("GitHub records = %d, want 1 untouched", got)
	}
}
