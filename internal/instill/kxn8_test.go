package instill

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// kxn8MarketplaceRunner serves a marketplace at oldSHA/newSHA. The
// checkout handler writes files for whichever SHA is checked out.
func kxn8MarketplaceRunner(t *testing.T, url, oldSHA, newSHA string, newFiles, oldFiles map[string]string) CommandRunner {
	t.Helper()
	return func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "git ls-remote --symref "+url+" HEAD":
			return []byte("ref: refs/heads/main\tHEAD\n" + newSHA + "\tHEAD\n"), nil
		case command == "git ls-remote "+url:
			return []byte(newSHA + "\trefs/heads/main\n" + oldSHA + "\trefs/heads/old\n"), nil
		case strings.Contains(command, " init "),
			strings.Contains(command, " remote add origin "),
			strings.HasSuffix(command, " fetch --depth 1 origin "+newSHA),
			strings.HasSuffix(command, " fetch --depth 1 origin "+oldSHA):
			return nil, nil
		case strings.Contains(command, " merge-base --is-ancestor "),
			strings.Contains(command, " fetch --deepen "):
			return nil, nil
		case strings.Contains(command, " rev-list --count "):
			return []byte("1\n"), nil
		case strings.Contains(command, " log --format="):
			return []byte("bump\n"), nil
		case strings.Contains(command, " diff --name-status -M "):
			return []byte(""), nil
		case strings.Contains(command, " diff --name-only "):
			return []byte("plugins/docker/.claude-plugin/plugin.json\n"), nil
		case strings.Contains(command, " checkout --force --detach "+newSHA):
			return kxn8WriteCheckout(t, args, newFiles)
		case strings.Contains(command, " checkout --force --detach "+oldSHA):
			return kxn8WriteCheckout(t, args, oldFiles)
		default:
			t.Fatalf("unexpected command: %s", command)
			return nil, nil
		}
	}
}

func kxn8WriteCheckout(t *testing.T, args []string, files map[string]string) ([]byte, error) {
	t.Helper()
	workTree := ""
	for _, arg := range args {
		if strings.HasPrefix(arg, "--work-tree=") {
			workTree = strings.TrimPrefix(arg, "--work-tree=")
		}
	}
	for rel, content := range files {
		path := filepath.Join(workTree, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return nil, nil
}

func kxn8MarketplaceFiles(desc string) map[string]string {
	return map[string]string{
		".claude-plugin/marketplace.json":           `{"name":"acme","plugins":[{"name":"docker","source":"plugins/docker"}]}`,
		"plugins/docker/.claude-plugin/plugin.json": `{"name":"docker","description":"` + desc + `"}`,
	}
}

func TestKxn8RecategorizedMarketplaceUpdatePreservesCategory(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/repo.git"
	oldFiles := kxn8MarketplaceFiles("Docker plugin")
	newFiles := kxn8MarketplaceFiles("Docker plugin v2")
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, oldFiles), Stdout: io.Discard,
	}))
	// Recategorize: Category no longer equals the marketplace name.
	entries := ahq8Load(t, root, LibraryTypePlugin)
	entries[0].Category = "containers"
	entries[0].Description = "curated docker"
	requireNoError(t, WriteCatalog(root, LibraryTypePlugin, entries))
	// Loading must succeed despite recategorization.
	requireNoError(t, func() error { _, err := LoadCatalog(root, LibraryTypePlugin); return err }())

	confirm := &ahq8Confirm{answers: []bool{true}}
	err := UpdatePluginMarketplaceWithOptions(context.Background(), root, "acme",
		kxn8MarketplaceRunner(t, url, otherRemoteSHA, otherRefreshedRemoteSHA, newFiles, oldFiles),
		UpdateOptions{}, confirm.confirm)
	requireNoError(t, err)
	updated := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypePlugin), "acme/docker")
	requireEqual(t, otherRefreshedRemoteSHA, updated.Ref)
	requireEqual(t, "containers", updated.Category)
	requireEqual(t, "curated docker", updated.Description)
}

func TestKxn8RecategorizedMarketplaceUpdateAllPreservesCategory(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/repo.git"
	oldFiles := kxn8MarketplaceFiles("Docker plugin")
	newFiles := kxn8MarketplaceFiles("Docker plugin v2")
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, oldFiles), Stdout: io.Discard,
	}))
	entries := ahq8Load(t, root, LibraryTypePlugin)
	entries[0].Category = "containers"
	entries[0].Description = "curated docker"
	requireNoError(t, WriteCatalog(root, LibraryTypePlugin, entries))

	confirm := &ahq8Confirm{answers: []bool{true}}
	err := UpdateAllLibrary(context.Background(), root,
		kxn8MarketplaceRunner(t, url, otherRemoteSHA, otherRefreshedRemoteSHA, newFiles, oldFiles),
		UpdateOptions{}, confirm.confirm)
	requireNoError(t, err)
	updated := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypePlugin), "acme/docker")
	requireEqual(t, otherRefreshedRemoteSHA, updated.Ref)
	requireEqual(t, "containers", updated.Category)
	requireEqual(t, "curated docker", updated.Description)
}

func TestKxn8CodexOnlyBundleSkippedAndInstallableAccepted(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".agents/plugins/marketplace.json": `{"name":"codex-pack","plugins":[` +
			`{"name":"installable","source":{"source":"local","path":"./plugins/installable"}},` +
			`{"name":"codex-only","source":{"source":"local","path":"./plugins/codex-only"}}]}`,
		"plugins/installable/.codex-plugin/plugin.json": `{"name":"installable","description":"Has SKILL.md"}`,
		"plugins/installable/SKILL.md":                  "---\nname: installable\n---\n",
		"plugins/codex-only/.codex-plugin/plugin.json":  `{"name":"codex-only","description":"Codex only"}`,
	}
	var stdout bytes.Buffer
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, files), Stdout: &stdout,
	}))
	entries := ahq8Load(t, root, LibraryTypePlugin)
	requireEqual(t, 1, len(entries))
	requireEqual(t, "codex-pack/installable", entries[0].Name)
	if !strings.Contains(stdout.String(), "codex-only") || !strings.Contains(strings.ToLower(stdout.String()), "skip") {
		t.Fatalf("stdout missing codex-only skip report: %q", stdout.String())
	}
}

func TestKxn8AllCodexOnlyMarketplaceRejected(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".agents/plugins/marketplace.json":       `{"name":"codex-pack","plugins":[{"name":"only","source":{"source":"local","path":"./plugins/only"}}]}`,
		"plugins/only/.codex-plugin/plugin.json": `{"name":"only"}`,
	}
	err := AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, files), Stdout: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "no installable plugins") {
		t.Fatalf("err = %v, want no installable plugins", err)
	}
}

func TestKxn8SkillRepoRootSKILLStopsDescentAndVendorExcluded(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/root-skill.git"
	files := map[string]string{
		"SKILL.md":              ahq7SkillMD("Root skill"),
		"nested/child/SKILL.md": ahq7SkillMD("Must not descend"),
		"good/SKILL.md":         ahq7SkillMD("Also under root"),
	}
	requireNoError(t, AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, files), SkillRepoOptions{}))
	entries := ahq8Load(t, root, LibraryTypeSkill)
	if len(entries) != 1 || entries[0].Name != "root-skill" {
		t.Fatalf("entries = %#v, want only root-skill (descent stops at root SKILL.md)", entries)
	}
	// vendor/ excluded by default in a repo without a root SKILL.md.
	url2 := "https://github.com/owner/vendor-repo.git"
	requireNoError(t, AddSkillRepo(context.Background(), root, url2, ahq7GitRunner(t, url2, ahq7SHA, map[string]string{
		"good/SKILL.md":            ahq7SkillMD("Good skill"),
		"vendor/vendored/SKILL.md": ahq7SkillMD("Excluded vendor"),
	}), SkillRepoOptions{}))
	entries = ahq8Load(t, root, LibraryTypeSkill)
	foundGood := false
	for _, e := range entries {
		if strings.Contains(e.Name, "vendored") {
			t.Fatalf("vendor skill cataloged: %#v", entries)
		}
		if strings.HasSuffix(e.Name, "/good") {
			foundGood = true
		}
	}
	if !foundGood {
		t.Fatalf("entries = %#v, want good skill", entries)
	}
}

func TestKxn8CrossTypeCollisionMarketplaceAddRejected(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/repo.git"
	skillFiles := map[string]string{"pkg/both/SKILL.md": ahq7SkillMD("Dual")}
	requireNoError(t, AddRemoteSkillWithOptions(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, skillFiles), RemoteSkillOptions{Path: "pkg/both"}))
	before := ahq8CatalogBytes(t, root, LibraryTypeSkill)
	mktFiles := map[string]string{
		".claude-plugin/marketplace.json":     `{"name":"shared-mkt","plugins":[{"name":"both","source":"pkg/both"}]}`,
		"pkg/both/SKILL.md":                   ahq7SkillMD("Dual"),
		"pkg/both/.claude-plugin/plugin.json": `{"name":"both"}`,
	}
	err := AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, mktFiles), Stdout: io.Discard,
	})
	if err == nil {
		t.Fatal("AddPluginMarketplace err = nil, want cross-type collision")
	}
	if string(ahq8CatalogBytes(t, root, LibraryTypeSkill)) != string(before) {
		t.Fatal("skill catalog changed after rejected marketplace add")
	}
}

func TestKxn8CrossTypeCollisionSkillRepoAddRejected(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/shared.git"
	pluginFiles := map[string]string{".claude-plugin/plugin.json": `{"name":"shared"}`}
	requireNoError(t, AddRemotePlugin(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, pluginFiles)))
	err := AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{
		"SKILL.md":                   ahq7SkillMD("Root skill"),
		".claude-plugin/plugin.json": `{"name":"shared"}`,
	}), SkillRepoOptions{})
	if err == nil {
		t.Fatal("AddSkillRepo err = nil, want cross-type collision")
	}
	if entries := ahq8Load(t, root, LibraryTypeSkill); len(entries) != 0 {
		t.Fatalf("skill entries = %#v, want none", entries)
	}
}

func TestKxn8CrossTypeCollisionRemotePluginAddRejectedViaSSHVariant(t *testing.T) {
	root := t.TempDir()
	// Skill via HTTPS shorthand, plugin via SSH form of same repo/path.
	skillFiles := map[string]string{"pkg/x/SKILL.md": ahq7SkillMD("X")}
	requireNoError(t, AddRemoteSkillWithOptions(context.Background(), root, "owner/shared", ahq7GitRunner(t, "https://github.com/owner/shared.git", ahq7SHA, skillFiles), RemoteSkillOptions{Path: "pkg/x"}))
	// Plugin add through SSH URL: canonical key must match.
	pluginFiles := map[string]string{"pkg/x/.claude-plugin/plugin.json": `{"name":"x"}`}
	err := AddRemotePluginWithOptions(context.Background(), root, "git@github.com:owner/shared.git", ahq7GitRunner(t, "git@github.com:owner/shared.git", ahq7SHA, pluginFiles), RemotePluginOptions{Path: "pkg/x"})
	if err == nil {
		t.Fatal("AddRemotePluginWithOptions err = nil, want cross-type collision for SSH variant")
	}
}

func TestKxn8CrossTypeCollisionRemoteSkillUpdateRejected(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/shared.git"
	// Seed a plugin at pkg/x and a skill at pkg/y (different subpaths).
	requireNoError(t, AddRemotePluginWithOptions(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{"pkg/x/.claude-plugin/plugin.json": `{"name":"x"}`}), RemotePluginOptions{Path: "pkg/x"}))
	requireNoError(t, AddRemoteSkillWithOptions(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{"pkg/y/SKILL.md": ahq7SkillMD("Y")}), RemoteSkillOptions{Path: "pkg/y"}))
	// Update the skill: resolution now finds it at pkg/x (moved), colliding
	// with the plugin. Use ahq8 runner serving new files at pkg/x.
	newFiles := map[string]string{"pkg/x/SKILL.md": ahq7SkillMD("Y moved")}
	oldFiles := map[string]string{"pkg/y/SKILL.md": ahq7SkillMD("Y")}
	confirm := &ahq8Confirm{answers: []bool{true}}
	err := UpdateRemoteSkillWithOptions(context.Background(), root, "y",
		ahq8GitRunner(t, url, ahq7SHA, ahq8NewSHA, newFiles, oldFiles, []string{"move"}, []string{"pkg/x/SKILL.md"}),
		UpdateOptions{AcceptMove: true}, confirm.confirm)
	if err == nil {
		t.Fatal("UpdateRemoteSkillWithOptions err = nil, want cross-type collision on move")
	}
	entry := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypeSkill), "y")
	if entry.Ref != ahq7SHA || entry.Path != "pkg/y" {
		t.Fatalf("skill entry mutated after rejected update: %#v", entry)
	}
}

func TestKxn8CrossTypeCollisionRemotePluginUpdateRejected(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/shared.git"
	// Seed a skill at pkg/x via AddRemoteSkill (name derives from the
	// subpath leaf) and a plugin at pkg/y via direct catalog write with
	// the repo-basename name the validator requires.
	requireNoError(t, AddRemoteSkillWithOptions(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{"pkg/x/SKILL.md": ahq7SkillMD("X")}), RemoteSkillOptions{Path: "pkg/x"}))
	requireNoError(t, WriteCatalog(root, LibraryTypePlugin, []CatalogEntry{{
		Name: "shared", Path: "pkg/y", Source: "git", Repository: url, Ref: ahq7SHA,
	}}))
	newFiles := map[string]string{"pkg/x/plugin.json": `{"name":"shared"}`}
	oldFiles := map[string]string{"pkg/y/plugin.json": `{"name":"shared"}`}
	confirm := &ahq8Confirm{answers: []bool{true}}
	err := UpdateRemotePluginWithOptions(context.Background(), root, "shared",
		ahq8GitRunner(t, url, ahq7SHA, ahq8NewSHA, newFiles, oldFiles, []string{"move"}, []string{"pkg/x/plugin.json"}),
		UpdateOptions{AcceptMove: true}, confirm.confirm)
	if err == nil || !strings.Contains(err.Error(), "remote package already exists in") || !strings.Contains(err.Error(), "skill catalog") {
		t.Fatalf("UpdateRemotePluginWithOptions err = %v, want cross-type collision on move", err)
	}
	entry := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypePlugin), "shared")
	if entry.Ref != ahq7SHA || entry.Path != "pkg/y" {
		t.Fatalf("plugin entry mutated after rejected update: %#v", entry)
	}
}

func TestKxn8CrossTypeCollisionSkillRepoUpdateRejected(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/repo.git"
	// Skill-repo with one skill at skills/one.
	requireNoError(t, AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{
		"skills/one/SKILL.md": ahq7SkillMD("One"),
	}), SkillRepoOptions{}))
	// Add a plugin at skills/two (not yet a skill).
	requireNoError(t, AddRemotePluginWithOptions(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{
		"skills/two/.claude-plugin/plugin.json": `{"name":"two"}`,
	}), RemotePluginOptions{Path: "skills/two"}))
	// New commit adds skills/two as a skill too -> collision on update.
	newFiles := map[string]string{
		"skills/one/SKILL.md": ahq7SkillMD("One v2"),
		"skills/two/SKILL.md": ahq7SkillMD("Two"),
	}
	oldFiles := map[string]string{"skills/one/SKILL.md": ahq7SkillMD("One")}
	confirm := &ahq8Confirm{answers: []bool{true}}
	err := UpdateSkillRepo(context.Background(), root, "repo",
		ahq8GitRunner(t, url, ahq7SHA, ahq8NewSHA, newFiles, oldFiles, []string{"add two"}, []string{"skills/two/SKILL.md"}),
		UpdateOptions{}, confirm.confirm)
	if err == nil {
		t.Fatal("UpdateSkillRepo err = nil, want cross-type collision")
	}
	entries := ahq8Load(t, root, LibraryTypeSkill)
	if len(entries) != 1 || entries[0].Ref != ahq7SHA {
		t.Fatalf("skill catalog mutated after rejected update: %#v", entries)
	}
}

func TestKxn8CrossTypeCollisionMarketplaceUpdateRejected(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/repo.git"
	oldFiles := kxn8MarketplaceFiles("Docker plugin")
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, oldFiles), Stdout: io.Discard,
	}))
	// Seed a skill colliding with plugins/docker directly (AddRemoteSkill
	// would already reject against the existing plugin).
	requireNoError(t, WriteCatalog(root, LibraryTypeSkill, []CatalogEntry{{
		Name: "dockerskill", Path: "plugins/docker", Source: "git", Repository: url, Ref: ahq7SHA,
	}}))
	before := ahq8CatalogBytes(t, root, LibraryTypePlugin)
	confirm := &ahq8Confirm{answers: []bool{true}}
	err := UpdatePluginMarketplaceWithOptions(context.Background(), root, "acme",
		kxn8MarketplaceRunner(t, url, otherRemoteSHA, otherRefreshedRemoteSHA, kxn8MarketplaceFiles("Docker plugin v2"), oldFiles),
		UpdateOptions{}, confirm.confirm)
	if err == nil {
		t.Fatal("UpdatePluginMarketplaceWithOptions err = nil, want cross-type collision")
	}
	if string(ahq8CatalogBytes(t, root, LibraryTypePlugin)) != string(before) {
		t.Fatal("plugin catalog changed after rejected marketplace update")
	}
}

func TestKxn8RootOnlySkillRepoUpdateSucceeds(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/root-only.git"
	requireNoError(t, AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{
		"SKILL.md": ahq7SkillMD("Root v1"),
	}), SkillRepoOptions{}))
	entries := ahq8Load(t, root, LibraryTypeSkill)
	if len(entries) != 1 || entries[0].Name != "root-only" || entries[0].Path != "." {
		t.Fatalf("entries = %#v, want root-only at path .", entries)
	}
	confirm := &ahq8Confirm{answers: []bool{true}}
	err := UpdateSkillRepo(context.Background(), root, "root-only",
		ahq8GitRunner(t, url, ahq7SHA, ahq8NewSHA,
			map[string]string{"SKILL.md": ahq7SkillMD("Root v2")},
			map[string]string{"SKILL.md": ahq7SkillMD("Root v1")},
			[]string{"bump root"}, []string{"SKILL.md"}),
		UpdateOptions{}, confirm.confirm)
	requireNoError(t, err)
	updated := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypeSkill), "root-only")
	requireEqual(t, ahq8NewSHA, updated.Ref)
}

func TestKxn8RootOnlySkillRepoUpdateAllExpandsToNested(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/root-only.git"
	requireNoError(t, AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{
		"SKILL.md": ahq7SkillMD("Root v1"),
	}), SkillRepoOptions{}))
	confirm := &ahq8Confirm{answers: []bool{true}}
	err := UpdateAllLibrary(context.Background(), root,
		ahq8GitRunner(t, url, ahq7SHA, ahq8NewSHA,
			map[string]string{"skills/alpha/SKILL.md": ahq7SkillMD("Alpha"), "skills/beta/SKILL.md": ahq7SkillMD("Beta")},
			map[string]string{"SKILL.md": ahq7SkillMD("Root v1")},
			[]string{"expand"}, []string{"SKILL.md", "skills/alpha/SKILL.md", "skills/beta/SKILL.md"}),
		UpdateOptions{}, confirm.confirm)
	requireNoError(t, err)
	entries := ahq8Load(t, root, LibraryTypeSkill)
	if len(entries) != 2 {
		t.Fatalf("entries = %#v, want two nested skills", entries)
	}
	for _, entry := range entries {
		requireEqual(t, ahq8NewSHA, entry.Ref)
	}
}

func TestKxn8SkillRepoUpdateIgnoresUnrelatedCollision(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/clean.git"
	requireNoError(t, AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{
		"skills/one/SKILL.md": ahq7SkillMD("One"),
	}), SkillRepoOptions{}))
	// Pre-existing unrelated Skill/Plugin collision elsewhere in the
	// catalog: a standalone skill and a plugin at the same git identity.
	requireNoError(t, WriteCatalog(root, LibraryTypeSkill, append(ahq8Load(t, root, LibraryTypeSkill),
		CatalogEntry{Name: "other", Path: "pkg/x", Source: "git", Repository: url, Ref: ahq7SHA})))
	requireNoError(t, WriteCatalog(root, LibraryTypePlugin, []CatalogEntry{{
		Name: "clean", Path: "pkg/x", Source: "git", Repository: url, Ref: ahq7SHA,
	}}))
	confirm := &ahq8Confirm{answers: []bool{true}}
	err := UpdateSkillRepo(context.Background(), root, "clean",
		ahq8GitRunner(t, url, ahq7SHA, ahq8NewSHA,
			map[string]string{"skills/one/SKILL.md": ahq7SkillMD("One v2")},
			map[string]string{"skills/one/SKILL.md": ahq7SkillMD("One")},
			[]string{"bump"}, []string{"skills/one/SKILL.md"}),
		UpdateOptions{}, confirm.confirm)
	requireNoError(t, err)
	updated := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypeSkill), "clean/one")
	requireEqual(t, ahq8NewSHA, updated.Ref)
}

func TestKxn8MarketplaceRefreshReportsSkippedCodexBundles(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/repo.git"
	oldFiles := map[string]string{
		".agents/plugins/marketplace.json":       `{"name":"pack","plugins":[{"name":"good","source":{"source":"local","path":"./plugins/good"}}]}`,
		"plugins/good/.codex-plugin/plugin.json": `{"name":"good","description":"Good"}`,
		"plugins/good/SKILL.md":                  "---\nname: good\n---\n",
	}
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, oldFiles), Stdout: io.Discard,
	}))
	newFiles := map[string]string{
		".agents/plugins/marketplace.json": `{"name":"pack","plugins":[` +
			`{"name":"good","source":{"source":"local","path":"./plugins/good"}},` +
			`{"name":"codex-only","source":{"source":"local","path":"./plugins/codex-only"}}]}`,
		"plugins/good/.codex-plugin/plugin.json":       `{"name":"good","description":"Good v2"}`,
		"plugins/good/SKILL.md":                        "---\nname: good\n---\n",
		"plugins/codex-only/.codex-plugin/plugin.json": `{"name":"codex-only"}`,
	}
	var stdout bytes.Buffer
	err := UpdatePluginMarketplaceWithOptions(context.Background(), root, "pack",
		kxn8MarketplaceRunner(t, url, otherRemoteSHA, otherRefreshedRemoteSHA, newFiles, oldFiles),
		UpdateOptions{Yes: true}, nil, &stdout)
	requireNoError(t, err)
	if !strings.Contains(stdout.String(), "skipped: codex-only") || !strings.Contains(stdout.String(), "codex-only bundle") {
		t.Fatalf("stdout missing skipped report: %q", stdout.String())
	}
	updated := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypePlugin), "pack/good")
	requireEqual(t, otherRefreshedRemoteSHA, updated.Ref)
}

func TestKxn8ClaudePrimaryManifestWinsOverAlternateRoot(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".claude-plugin/marketplace.json":         `{"name":"pack","plugins":[{"name":"tool","source":"plugins/tool"}]}`,
		"plugins/tool/.claude-plugin/plugin.json": `{"name":"tool","description":"Claude tool"}`,
		"plugins/tool/plugin.json":                `{"name":"different","description":"Root alternate"}`,
	}
	var stdout bytes.Buffer
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, files), Stdout: &stdout,
	}))
	entries := ahq8Load(t, root, LibraryTypePlugin)
	requireEqual(t, 1, len(entries))
	requireEqual(t, "pack/tool", entries[0].Name)
	requireEqual(t, "Claude tool", entries[0].Description)
}

func TestKxn8MalformedCodexManifestRejected(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".agents/plugins/marketplace.json":      `{"name":"pack","plugins":[{"name":"bad","source":{"source":"local","path":"./plugins/bad"}}]}`,
		"plugins/bad/plugin.json":               `{`,
		"plugins/bad/.codex-plugin/plugin.json": `{"name":"bad"}`,
	}
	err := AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, files), Stdout: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "invalid plugin manifest") {
		t.Fatalf("err = %v, want invalid plugin manifest", err)
	}
	if entries := ahq8Load(t, root, LibraryTypePlugin); len(entries) != 0 {
		t.Fatalf("entries = %#v, want none cataloged", entries)
	}
}

func TestKxn8UpdateAllCollisionRollsBack(t *testing.T) {
	root := t.TempDir()
	skillURL := "https://github.com/owner/repo.git"
	// Marketplace seeded first (no skill yet, so no collision on add).
	mktFiles := map[string]string{
		".claude-plugin/marketplace.json":          `{"name":"acme","plugins":[{"name":"docker","source":"skills/docker"}]}`,
		"skills/docker/.claude-plugin/plugin.json": `{"name":"docker","description":"Docker plugin"}`,
	}
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, mktFiles), Stdout: io.Discard,
	}))
	// Standalone skill at the same git identity, seeded directly:
	// AddRemoteSkill would reject against the existing plugin.
	requireNoError(t, WriteCatalog(root, LibraryTypeSkill, []CatalogEntry{{
		Name: "docker", Path: "skills/docker", Source: "git", Repository: skillURL, Ref: ahq7SHA,
	}}))
	beforeSkills := ahq8CatalogBytes(t, root, LibraryTypeSkill)
	beforePlugins := ahq8CatalogBytes(t, root, LibraryTypePlugin)
	// Both advance to the same new SHA; the marketplace update must
	// collide with the already-updated skill, and --all must roll back.
	newFiles := map[string]string{
		".claude-plugin/marketplace.json":          `{"name":"acme","plugins":[{"name":"docker","source":"skills/docker"}]}`,
		"skills/docker/.claude-plugin/plugin.json": `{"name":"docker","description":"Docker plugin v2"}`,
		"skills/docker/SKILL.md":                   ahq7SkillMD("Docker v2"),
	}
	confirm := &ahq8Confirm{answers: []bool{true, true}}
	err := UpdateAllLibrary(context.Background(), root,
		kxn8AllRunner(t, skillURL, ahq7SHA, ahq8NewSHA, newFiles, mktFiles),
		UpdateOptions{}, confirm.confirm)
	if err == nil || !strings.Contains(err.Error(), "remote package already exists in") {
		t.Fatalf("UpdateAllLibrary err = %v, want cross-type collision", err)
	}
	if !bytes.Equal(ahq8CatalogBytes(t, root, LibraryTypeSkill), beforeSkills) {
		t.Fatal("skill catalog mutated after --all collision")
	}
	if !bytes.Equal(ahq8CatalogBytes(t, root, LibraryTypePlugin), beforePlugins) {
		t.Fatal("plugin catalog mutated after --all collision")
	}
}

// kxn8AllRunner serves one repository whose HEAD moved from oldSHA to
// newSHA, answering both the skill-repo/standalone and marketplace
// snapshot flows (ls-tree, show, checkout, diff).
func kxn8AllRunner(t *testing.T, url, oldSHA, newSHA string, newFiles, oldFiles map[string]string) CommandRunner {
	t.Helper()
	return func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "git ls-remote --symref "+url+" HEAD":
			return []byte("ref: refs/heads/main\tHEAD\n" + newSHA + "\tHEAD\n"), nil
		case command == "git ls-remote "+url:
			return []byte(newSHA + "\trefs/heads/main\n" + oldSHA + "\trefs/heads/old\n"), nil
		case strings.Contains(command, " init "),
			strings.Contains(command, " remote add origin "),
			strings.HasSuffix(command, " fetch --depth 1 origin "+newSHA),
			strings.HasSuffix(command, " fetch --depth 1 origin "+oldSHA),
			strings.Contains(command, " merge-base --is-ancestor "),
			strings.Contains(command, " fetch --deepen "),
			strings.Contains(command, " fetch --depth "):
			return nil, nil
		case strings.Contains(command, " rev-list --count "):
			return []byte("1\n"), nil
		case strings.Contains(command, " log --format="):
			return []byte("bump\n"), nil
		case strings.Contains(command, " diff --name-status -M "):
			return []byte(""), nil
		case strings.Contains(command, " diff --name-only "):
			return []byte("skills/docker/SKILL.md\n"), nil
		case strings.Contains(command, " rev-parse HEAD"):
			return []byte(newSHA + "\n"), nil
		case strings.HasPrefix(command, "git -C ") && strings.Contains(command, " ls-tree -r --name-only "):
			sha := ahq8CommandSHA(command)
			source := newFiles
			if sha == oldSHA {
				source = oldFiles
			}
			var names []string
			for n := range source {
				names = append(names, n)
			}
			sortStrings(names)
			return []byte(strings.Join(names, "\n") + "\n"), nil
		case strings.Contains(command, " ls-tree ") && strings.Contains(command, " -- "):
			parts := strings.Fields(command)
			sha, file := parts[len(parts)-2], parts[len(parts)-1]
			source := newFiles
			if sha == oldSHA {
				source = oldFiles
			}
			if _, ok := source[file]; ok {
				return []byte("100644 blob abc\t" + file + "\n"), nil
			}
			return nil, nil
		case strings.Contains(command, " cat-file -s "):
			parts := strings.Fields(command)
			loc := parts[len(parts)-1]
			sha, file, _ := strings.Cut(loc, ":")
			source := newFiles
			if sha == oldSHA {
				source = oldFiles
			}
			if content, ok := source[file]; ok {
				return []byte(strconv.Itoa(len(content)) + "\n"), nil
			}
			return nil, nil
		case strings.Contains(command, " show "):
			parts := strings.Fields(command)
			loc := parts[len(parts)-1]
			sha, file, _ := strings.Cut(loc, ":")
			source := newFiles
			if sha == oldSHA {
				source = oldFiles
			}
			if content, ok := source[file]; ok {
				return []byte(content), nil
			}
			return nil, nil
		case strings.Contains(command, " checkout --force --detach "+newSHA):
			return kxn8WriteCheckout(t, args, newFiles)
		case strings.Contains(command, " checkout --force --detach "+oldSHA):
			return kxn8WriteCheckout(t, args, oldFiles)
		default:
			t.Fatalf("unexpected command: %s", command)
			return nil, nil
		}
	}
}

func TestKxn8RootSkillSortsBeforeZeroChild(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/root-zero.git"
	requireNoError(t, AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{
		"SKILL.md":        ahq7SkillMD("Root skill"),
		"0child/SKILL.md": ahq7SkillMD("Zero child"),
		"aaa/SKILL.md":    ahq7SkillMD("AAA child"),
	}), SkillRepoOptions{}))
	entries := ahq8Load(t, root, LibraryTypeSkill)
	if len(entries) != 1 || entries[0].Name != "root-zero" || entries[0].Path != "." {
		t.Fatalf("entries = %#v, want only the root skill", entries)
	}
}

func TestKxn8StandaloneRootSkillNotEnrolledInSkillsRootScan(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/shared.git"
	// Standalone root skill via --path . (name is the repo basename).
	requireNoError(t, AddRemoteSkillWithOptions(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{
		"SKILL.md": ahq7SkillMD("Standalone root"),
	}), RemoteSkillOptions{Path: "."}))
	// A --root skills skill-repo scan for the same repository.
	requireNoError(t, AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{
		"SKILL.md":            ahq7SkillMD("Standalone root"),
		"skills/one/SKILL.md": ahq7SkillMD("One"),
	}), SkillRepoOptions{Root: "skills"}))
	entries := ahq8Load(t, root, LibraryTypeSkill)
	if len(entries) != 2 {
		t.Fatalf("entries = %#v, want standalone root + shared/one", entries)
	}
	standalone := ahq8EntryByName(t, entries, "shared")
	if standalone.Path != "." {
		t.Fatalf("standalone root entry = %#v", standalone)
	}
	if isSkillRepoRemoteSkill(root, standalone) {
		t.Fatalf("standalone root skill enrolled in --root skills scan: %#v", standalone)
	}
	// UpdateAllLibrary must update the standalone skill independently
	// (not as a skill-repo member) and the skills scan separately.
	confirm := &ahq8Confirm{answers: []bool{true, true}}
	requireNoError(t, UpdateAllLibrary(context.Background(), root,
		ahq8GitRunner(t, url, ahq7SHA, ahq8NewSHA,
			map[string]string{"SKILL.md": ahq7SkillMD("Standalone root v2"), "skills/one/SKILL.md": ahq7SkillMD("One v2")},
			map[string]string{"SKILL.md": ahq7SkillMD("Standalone root"), "skills/one/SKILL.md": ahq7SkillMD("One")},
			[]string{"bump"}, []string{"SKILL.md", "skills/one/SKILL.md"}),
		UpdateOptions{}, confirm.confirm))
	entries = ahq8Load(t, root, LibraryTypeSkill)
	if len(entries) != 2 {
		t.Fatalf("entries after update = %#v, want 2", entries)
	}
	for _, e := range entries {
		requireEqual(t, ahq8NewSHA, e.Ref)
	}
}

func TestKxn8GitHubPluginManifestPrimaryOverClaude(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".github/plugin/marketplace.json":         `{"name":"copilot","plugins":[{"name":"tool","source":"plugins/tool"}]}`,
		"plugins/tool/.github/plugin/plugin.json": `{"name":"tool","description":"Copilot tool"}`,
		"plugins/tool/.claude-plugin/plugin.json": `{`,
	}
	var stdout bytes.Buffer
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, files), Stdout: &stdout,
	}))
	entries := ahq8Load(t, root, LibraryTypePlugin)
	requireEqual(t, 1, len(entries))
	requireEqual(t, "copilot/tool", entries[0].Name)
	requireEqual(t, "Copilot tool", entries[0].Description)
	requireEqual(t, PluginMarketplaceFormatClaude, entries[0].MarketplaceFormat)
}

func TestKxn8NullAndEmptyCodexPluginManifestsRejected(t *testing.T) {
	for _, manifest := range []string{"null", "{}", "[]", `"x"`, `{"name":"  "}`} {
		t.Run(manifest, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{
				".agents/plugins/marketplace.json":      `{"name":"pack","plugins":[{"name":"bad","source":{"source":"local","path":"./plugins/bad"}}]}`,
				"plugins/bad/plugin.json":               manifest,
				"plugins/bad/.codex-plugin/plugin.json": `{"name":"bad"}`,
			}
			err := AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
				LibraryPath: root, Repository: "owner/repo",
				Runner: marketplaceRunner(t, otherRemoteSHA, files), Stdout: io.Discard,
			})
			if err == nil || !strings.Contains(err.Error(), "invalid plugin manifest") {
				t.Fatalf("manifest %s: err = %v, want invalid plugin manifest", manifest, err)
			}
			if entries := ahq8Load(t, root, LibraryTypePlugin); len(entries) != 0 {
				t.Fatalf("manifest %s: entries = %#v, want none", manifest, entries)
			}
		})
	}
}

func TestKxn8UnchangedSHARefreshReportsSkipsAndReconciles(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/repo.git"
	oldFiles := map[string]string{
		".agents/plugins/marketplace.json":         `{"name":"pack","plugins":[{"name":"good","source":{"source":"local","path":"./plugins/good"}},{"name":"legacy","source":{"source":"local","path":"./plugins/legacy"}}]}`,
		"plugins/good/.codex-plugin/plugin.json":   `{"name":"good","description":"Good"}`,
		"plugins/good/SKILL.md":                    "---\nname: good\n---\n",
		"plugins/legacy/.codex-plugin/plugin.json": `{"name":"legacy"}`,
		"plugins/legacy/SKILL.md":                  "---\nname: legacy\n---\n",
	}
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, oldFiles), Stdout: io.Discard,
	}))
	// Same SHA, but the index now drops legacy and adds a codex-only bundle.
	newFiles := map[string]string{
		".agents/plugins/marketplace.json": `{"name":"pack","plugins":[` +
			`{"name":"good","source":{"source":"local","path":"./plugins/good"}},` +
			`{"name":"codex-only","source":{"source":"local","path":"./plugins/codex-only"}}]}`,
		"plugins/good/.codex-plugin/plugin.json":       `{"name":"good","description":"Good"}`,
		"plugins/good/SKILL.md":                        "---\nname: good\n---\n",
		"plugins/codex-only/.codex-plugin/plugin.json": `{"name":"codex-only"}`,
	}
	var stdout bytes.Buffer
	confirm := &ahq8Confirm{answers: []bool{true}}
	err := UpdatePluginMarketplaceWithOptions(context.Background(), root, "pack",
		kxn8MarketplaceRunner(t, url, otherRemoteSHA, otherRemoteSHA, newFiles, oldFiles),
		UpdateOptions{}, confirm.confirm, &stdout)
	requireNoError(t, err)
	if !strings.Contains(stdout.String(), "skipped: codex-only") {
		t.Fatalf("stdout missing skip report on unchanged SHA: %q", stdout.String())
	}
	entries := ahq8Load(t, root, LibraryTypePlugin)
	requireEqual(t, 1, len(entries))
	requireEqual(t, "pack/good", entries[0].Name)
	requireEqual(t, otherRemoteSHA, entries[0].Ref)
}

func TestKxn8UpdateAllEarlierGitErrorPlusCollisionModifiesNothing(t *testing.T) {
	root := t.TempDir()
	// Failing standalone skill (first alphabetically) whose runner errors.
	failingURL := "https://github.com/owner/failing.git"
	requireNoError(t, WriteCatalog(root, LibraryTypeSkill, []CatalogEntry{{
		Name: "aaa-failing", Path: "pkg/aaa", Source: "git", Repository: failingURL, Ref: ahq7SHA,
	}}))
	// Succeeding standalone skill.
	goodURL := "https://github.com/owner/good.git"
	requireNoError(t, WriteCatalog(root, LibraryTypeSkill, append(ahq8Load(t, root, LibraryTypeSkill), CatalogEntry{
		Name: "zzz-good", Path: "pkg/good", Source: "git", Repository: goodURL, Ref: ahq7SHA,
	})))
	// Marketplace seeded first (no skill yet, so no collision on add).
	mktURL := "https://github.com/owner/repo.git"
	mktFiles := map[string]string{
		".claude-plugin/marketplace.json":          `{"name":"acme","plugins":[{"name":"docker","source":"skills/docker"}]}`,
		"skills/docker/.claude-plugin/plugin.json": `{"name":"docker","description":"Docker plugin"}`,
	}
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, mktFiles), Stdout: io.Discard,
	}))
	// Skill colliding with the marketplace plugin's new SHA.
	requireNoError(t, WriteCatalog(root, LibraryTypeSkill, append(ahq8Load(t, root, LibraryTypeSkill), CatalogEntry{
		Name: "docker", Path: "skills/docker", Source: "git", Repository: mktURL, Ref: ahq7SHA,
	})))
	beforeSkills := ahq8CatalogBytes(t, root, LibraryTypeSkill)
	beforePlugins := ahq8CatalogBytes(t, root, LibraryTypePlugin)
	beforeSingularSkills := readFileBytes(t, filepath.Join(root, "skill", "catalog.csv"))
	beforeSingularPlugins := readFileBytes(t, filepath.Join(root, "plugin", "catalog.csv"))
	newFiles := map[string]string{
		".claude-plugin/marketplace.json":          `{"name":"acme","plugins":[{"name":"docker","source":"skills/docker"}]}`,
		"skills/docker/.claude-plugin/plugin.json": `{"name":"docker","description":"Docker plugin v2"}`,
		"skills/docker/SKILL.md":                   ahq7SkillMD("Docker v2"),
		"pkg/good/SKILL.md":                        ahq7SkillMD("Good v2"),
	}
	goodRunner := ahq8GitRunner(t, goodURL, ahq7SHA, ahq8NewSHA,
		map[string]string{"pkg/good/SKILL.md": ahq7SkillMD("Good v2")},
		map[string]string{"pkg/good/SKILL.md": ahq7SkillMD("Good")},
		[]string{"bump good"}, []string{"pkg/good/SKILL.md"})
	runner := func(name string, args ...string) ([]byte, error) {
		joined := name + " " + strings.Join(args, " ")
		if strings.Contains(joined, failingURL) {
			return nil, errors.New("simulated git failure")
		}
		if strings.Contains(joined, goodURL) {
			return goodRunner(name, args...)
		}
		return kxn8AllRunner(t, mktURL, ahq7SHA, ahq8NewSHA, newFiles, mktFiles)(name, args...)
	}
	confirm := &ahq8Confirm{answers: []bool{true, true, true}}
	err := UpdateAllLibrary(context.Background(), root, runner, UpdateOptions{}, confirm.confirm)
	if err == nil {
		t.Fatal("UpdateAllLibrary err = nil, want error")
	}
	if !bytes.Equal(ahq8CatalogBytes(t, root, LibraryTypeSkill), beforeSkills) {
		t.Fatal("skill catalog mutated despite earlier error + later collision")
	}
	if !bytes.Equal(ahq8CatalogBytes(t, root, LibraryTypePlugin), beforePlugins) {
		t.Fatal("plugin catalog mutated despite earlier error + later collision")
	}
	if !bytes.Equal(readFileBytes(t, filepath.Join(root, "skill", "catalog.csv")), beforeSingularSkills) {
		t.Fatal("singular skill catalog mutated")
	}
	if !bytes.Equal(readFileBytes(t, filepath.Join(root, "plugin", "catalog.csv")), beforeSingularPlugins) {
		t.Fatal("singular plugin catalog mutated")
	}
}

func TestKxn8UpdateAllSingularOnlyCatalogCollisionUntouched(t *testing.T) {
	root := t.TempDir()
	// Write only singular catalogs by hand, then let WriteCatalog create
	// plural mirrors and remove the plural files afterwards.
	skillURL := "https://github.com/owner/repo.git"
	mktFiles := map[string]string{
		".claude-plugin/marketplace.json":          `{"name":"acme","plugins":[{"name":"docker","source":"skills/docker"}]}`,
		"skills/docker/.claude-plugin/plugin.json": `{"name":"docker","description":"Docker plugin"}`,
	}
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, mktFiles), Stdout: io.Discard,
	}))
	requireNoError(t, WriteCatalog(root, LibraryTypeSkill, []CatalogEntry{{
		Name: "docker", Path: "skills/docker", Source: "git", Repository: skillURL, Ref: ahq7SHA,
	}}))
	// Remove plural catalogs so only singular ones exist.
	requireNoError(t, os.Remove(filepath.Join(root, "skills", "catalog.csv")))
	requireNoError(t, os.Remove(filepath.Join(root, "plugins", "catalog.csv")))
	beforeSkill := readFileBytes(t, filepath.Join(root, "skill", "catalog.csv"))
	beforePlugin := readFileBytes(t, filepath.Join(root, "plugin", "catalog.csv"))
	newFiles := map[string]string{
		".claude-plugin/marketplace.json":          `{"name":"acme","plugins":[{"name":"docker","source":"skills/docker"}]}`,
		"skills/docker/.claude-plugin/plugin.json": `{"name":"docker","description":"Docker plugin v2"}`,
		"skills/docker/SKILL.md":                   ahq7SkillMD("Docker v2"),
	}
	confirm := &ahq8Confirm{answers: []bool{true, true}}
	err := UpdateAllLibrary(context.Background(), root,
		kxn8AllRunner(t, skillURL, ahq7SHA, ahq8NewSHA, newFiles, mktFiles),
		UpdateOptions{}, confirm.confirm)
	if err == nil || !strings.Contains(err.Error(), "remote package already exists in") {
		t.Fatalf("UpdateAllLibrary err = %v, want cross-type collision", err)
	}
	if !bytes.Equal(readFileBytes(t, filepath.Join(root, "skill", "catalog.csv")), beforeSkill) {
		t.Fatal("singular skill catalog mutated after collision")
	}
	if !bytes.Equal(readFileBytes(t, filepath.Join(root, "plugin", "catalog.csv")), beforePlugin) {
		t.Fatal("singular plugin catalog mutated after collision")
	}
}

func readFileBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func TestKxn8AutoScopedSkillsScanDoesNotHijackStandaloneRoot(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/shared.git"
	// Standalone root skill via --path . (name is the repo basename).
	requireNoError(t, AddRemoteSkillWithOptions(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{
		"SKILL.md": ahq7SkillMD("Standalone root"),
	}), RemoteSkillOptions{Path: "."}))
	// skill-repo add WITHOUT --root on a repo with both SKILL.md and
	// skills/one/SKILL.md: discovery auto-scopes to skills/.
	requireNoError(t, AddSkillRepo(context.Background(), root, url, ahq7GitRunner(t, url, ahq7SHA, map[string]string{
		"SKILL.md":            ahq7SkillMD("Standalone root"),
		"skills/one/SKILL.md": ahq7SkillMD("One"),
	}), SkillRepoOptions{}))
	entries := ahq8Load(t, root, LibraryTypeSkill)
	if len(entries) != 2 {
		t.Fatalf("entries = %#v, want standalone root + shared/one", entries)
	}
	standalone := ahq8EntryByName(t, entries, "shared")
	if isSkillRepoRemoteSkill(root, standalone) {
		t.Fatalf("standalone root skill hijacked by auto-scoped skills/ scan: %#v", standalone)
	}
	// --all must leave the standalone root skill untouched (no plan for
	// it) while advancing the skills/ scan.
	confirm := &ahq8Confirm{answers: []bool{true}}
	requireNoError(t, UpdateAllLibrary(context.Background(), root,
		ahq8GitRunner(t, url, ahq7SHA, ahq8NewSHA,
			map[string]string{"SKILL.md": ahq7SkillMD("Standalone root v2"), "skills/one/SKILL.md": ahq7SkillMD("One v2")},
			map[string]string{"SKILL.md": ahq7SkillMD("Standalone root"), "skills/one/SKILL.md": ahq7SkillMD("One")},
			[]string{"bump"}, []string{"SKILL.md", "skills/one/SKILL.md"}),
		UpdateOptions{}, confirm.confirm))
	entries = ahq8Load(t, root, LibraryTypeSkill)
	requireEqual(t, ahq7SHA, ahq8EntryByName(t, entries, "shared").Ref)
	requireEqual(t, ahq8NewSHA, ahq8EntryByName(t, entries, "shared/one").Ref)
}

func TestKxn8GitHubPluginManifestBlankNameRejected(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".github/plugin/marketplace.json":         `{"name":"copilot","plugins":[{"name":"tool","source":"plugins/tool"}]}`,
		"plugins/tool/.github/plugin/plugin.json": `{"name":"  "}`,
	}
	err := AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, files), Stdout: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "invalid plugin manifest") {
		t.Fatalf("err = %v, want invalid plugin manifest", err)
	}
	if entries := ahq8Load(t, root, LibraryTypePlugin); len(entries) != 0 {
		t.Fatalf("entries = %#v, want none cataloged", entries)
	}
}

func TestKxn8UpdateAllEmitsSkippedAfterEarlierError(t *testing.T) {
	root := t.TempDir()
	// Failing standalone skill, processed before marketplaces.
	failingURL := "https://github.com/owner/failing.git"
	requireNoError(t, WriteCatalog(root, LibraryTypeSkill, []CatalogEntry{{
		Name: "aaa-failing", Path: "pkg/aaa", Source: "git", Repository: failingURL, Ref: ahq7SHA,
	}}))
	// Marketplace whose new index is all-skipped (codex-only bundle).
	mktURL := "https://github.com/owner/repo.git"
	oldFiles := map[string]string{
		".agents/plugins/marketplace.json":       `{"name":"pack","plugins":[{"name":"good","source":{"source":"local","path":"./plugins/good"}}]}`,
		"plugins/good/.codex-plugin/plugin.json": `{"name":"good","description":"Good"}`,
		"plugins/good/SKILL.md":                  "---\nname: good\n---\n",
	}
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root, Repository: "owner/repo",
		Runner: marketplaceRunner(t, otherRemoteSHA, oldFiles), Stdout: io.Discard,
	}))
	newFiles := map[string]string{
		".agents/plugins/marketplace.json": `{"name":"pack","plugins":[` +
			`{"name":"codex-only","source":{"source":"local","path":"./plugins/codex-only"}}]}`,
		"plugins/codex-only/.codex-plugin/plugin.json": `{"name":"codex-only"}`,
	}
	runner := func(name string, args ...string) ([]byte, error) {
		if strings.Contains(name+" "+strings.Join(args, " "), failingURL) {
			return nil, errors.New("simulated offline failure")
		}
		return kxn8MarketplaceRunner(t, mktURL, otherRemoteSHA, otherRefreshedRemoteSHA, newFiles, oldFiles)(name, args...)
	}
	var stdout bytes.Buffer
	err := UpdateAllLibrary(context.Background(), root, runner, UpdateOptions{Yes: true}, nil, &stdout)
	if err == nil {
		t.Fatal("UpdateAllLibrary err = nil, want earlier source error")
	}
	if !strings.Contains(stdout.String(), "skipped: codex-only") {
		t.Fatalf("stdout missing skipped bundle report after earlier error: %q", stdout.String())
	}
}
