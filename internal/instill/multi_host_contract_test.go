package instill

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// RED contracts for instill-ahq.6: multi-host Git identity, origin-reachable
// --ref pinning, default --path discovery, and mirrorless plugin marketplaces.
//
// These tests pin observable behavior only: the catalog entries produced by
// library add, the Git commands issued, and the absence of disk mirrors.
// They intentionally use the current exported seams (AddRemoteSkill,
// AddRemotePlugin, AddPluginMarketplace) so the implementer can evolve the
// internals freely as long as the observable contract holds.

const ahq6SHA = "0123456789abcdef0123456789abcdef01234567"

// ahq6GitRunner fakes git for a repository served at url. ls-remote answers
// with headSHA on refs/heads/main; ls-tree answers for the given files; show
// answers file contents. Any other command fails the test.
func ahq6GitRunner(t *testing.T, url, headSHA string, files map[string]string) CommandRunner {
	t.Helper()
	return func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "git ls-remote --symref "+url+" HEAD":
			return []byte("ref: refs/heads/main\tHEAD\n" + headSHA + "\tHEAD\n"), nil
		case command == "git ls-remote "+url:
			// Bare ref listing for origin-reachability validation: the
			// resolved HEAD SHA is reachable from refs/heads/main.
			return []byte(headSHA + "\trefs/heads/main\n"), nil
		case strings.HasPrefix(command, "git init "),
			strings.Contains(command, " remote add origin "+url),
			strings.Contains(command, " fetch --depth 1 origin "+headSHA):
			return nil, nil
		case strings.Contains(command, " ls-tree -r --name-only "+headSHA):
			// Recursive enumeration: list every file in the fake tree.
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

func ahq6Load(t *testing.T, root string, typ LibraryType) []CatalogEntry {
	t.Helper()
	entries, err := LoadCatalog(root, typ)
	if err != nil {
		t.Fatalf("LoadCatalog(%s) error = %v", typ, err)
	}
	return entries
}

// TestContractMultiHostHTTPSAndSSHShareStableIdentity verifies that HTTPS and
// SSH references to the same GitLab nested-group package resolve to one
// catalog entry (same name/path/ref), while the stored Repository preserves
// the transport the user configured.
func TestContractMultiHostHTTPSAndSSHShareStableIdentity(t *testing.T) {
	root := t.TempDir()
	httpsURL := "https://gitlab.example.com/group/sub/repo.git"
	sshURL := "git@gitlab.example.com:group/sub/repo.git"
	files := map[string]string{"skills/widget/SKILL.md": "# widget\n"}

	if err := AddRemoteSkill(context.Background(), root, httpsURL, ahq6GitRunner(t, httpsURL, ahq6SHA, files)); err != nil {
		t.Fatalf("AddRemoteSkill(https) error = %v", err)
	}
	entries := ahq6Load(t, root, LibraryTypeSkill)
	if len(entries) != 1 {
		t.Fatalf("entries after https add = %#v, want exactly 1", entries)
	}
	if entries[0].Repository != httpsURL {
		t.Fatalf("Repository = %q, want configured HTTPS URL %q", entries[0].Repository, httpsURL)
	}
	if entries[0].Ref != ahq6SHA {
		t.Fatalf("Ref = %q, want %q", entries[0].Ref, ahq6SHA)
	}

	// SSH reference to the same package must not duplicate the entry.
	if err := AddRemoteSkill(context.Background(), root, sshURL, ahq6GitRunner(t, sshURL, ahq6SHA, files)); err != nil {
		t.Fatalf("AddRemoteSkill(ssh) error = %v", err)
	}
	entries = ahq6Load(t, root, LibraryTypeSkill)
	if len(entries) != 1 {
		t.Fatalf("entries after ssh add = %#v, want still exactly 1 (stable identity dedup)", entries)
	}
}

// TestContractCrossCatalogStableIdentityCollisionRejected verifies that a
// Skill and a Plugin resolving to the same (host/repo, subpath) Stable
// identity cannot both be catalogued.
func TestContractCrossCatalogStableIdentityCollisionRejected(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/shared.git"
	files := map[string]string{
		"SKILL.md":                   "# root skill\n",
		".claude-plugin/plugin.json": `{"name":"shared"}`,
	}
	if err := AddRemoteSkill(context.Background(), root, url, ahq6GitRunner(t, url, ahq6SHA, files)); err != nil {
		t.Fatalf("AddRemoteSkill error = %v", err)
	}
	if err := AddRemotePlugin(context.Background(), root, url, ahq6GitRunner(t, url, ahq6SHA, files)); err == nil {
		t.Fatalf("AddRemotePlugin for same Stable identity succeeded; want collision rejection")
	}
}

// TestContractUnreachableSHARejected verifies that a resolved 40-char SHA
// that is not reachable from any origin refs/heads/* or refs/tags/* is
// rejected and leaves the catalog untouched.
func TestContractUnreachableSHARejected(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/dangling.git"
	// ls-remote answers HEAD with the SHA, but the ref listing contains no
	// refs/heads/* or refs/tags/* entry pointing at it. The skill itself
	// would otherwise resolve cleanly, so only a real reachability check
	// can reject this add.
	runner := func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "git ls-remote --symref "+url+" HEAD":
			return []byte("ref: refs/heads/main\tHEAD\n" + ahq6SHA + "\tHEAD\n"), nil
		case strings.Contains(command, " ls-remote ") && !strings.Contains(command, " HEAD"):
			return []byte("9999999999999999999999999999999999999999\trefs/heads/main\n"), nil
		case strings.HasPrefix(command, "git init "),
			strings.Contains(command, " remote add origin "+url),
			strings.Contains(command, " fetch --depth 1 origin "+ahq6SHA):
			return nil, nil
		case strings.Contains(command, " ls-tree "+ahq6SHA+" -- skills/dangling/SKILL.md"):
			return []byte("100644 blob abc\tskills/dangling/SKILL.md\n"), nil
		case strings.Contains(command, " show "+ahq6SHA+":skills/dangling/SKILL.md"):
			return []byte("# dangling"), nil
		case strings.Contains(command, " fetch --depth ") && strings.Contains(command, "+refs/heads/*"):
			return nil, nil
		case strings.Contains(command, " merge-base --is-ancestor "):
			return nil, errors.New("not an ancestor")
		default:
			t.Fatalf("unexpected command: %s", command)
			return nil, nil
		}
	}
	if err := AddRemoteSkill(context.Background(), root, "owner/dangling", runner); err == nil {
		t.Fatalf("AddRemoteSkill with unreachable SHA succeeded; want rejection")
	}
	if entries := ahq6Load(t, root, LibraryTypeSkill); len(entries) != 0 {
		t.Fatalf("entries = %#v, want catalog untouched", entries)
	}
}

// TestContractDefaultPathDiscoveryAutoSelectsSingleton verifies that
// library add without --path probes the repo root first and, when absent,
// auto-selects the single SKILL.md package found.
func TestContractDefaultPathDiscoveryAutoSelectsSingleton(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/multi.git"
	files := map[string]string{"packages/only-one/SKILL.md": "# only\n"}
	if err := AddRemoteSkill(context.Background(), root, url, ahq6GitRunner(t, url, ahq6SHA, files)); err != nil {
		t.Fatalf("AddRemoteSkill error = %v", err)
	}
	entries := ahq6Load(t, root, LibraryTypeSkill)
	if len(entries) != 1 || entries[0].Path != "packages/only-one" {
		t.Fatalf("entries = %#v, want single entry at packages/only-one", entries)
	}
}

// TestContractDefaultPathDiscoveryAmbiguityFailsClosed verifies that multiple
// SKILL.md packages without --path fail closed, listing candidates sorted,
// and write nothing.
func TestContractDefaultPathDiscoveryAmbiguityFailsClosed(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/ambiguous.git"
	files := map[string]string{
		"zeta/SKILL.md":  "# z\n",
		"alpha/SKILL.md": "# a\n",
	}
	err := AddRemoteSkill(context.Background(), root, url, ahq6GitRunner(t, url, ahq6SHA, files))
	if err == nil {
		t.Fatalf("AddRemoteSkill with ambiguous packages succeeded; want fail-closed error")
	}
	if !strings.Contains(err.Error(), "alpha") || !strings.Contains(err.Error(), "zeta") {
		t.Fatalf("error = %q, want sorted candidate list containing alpha and zeta", err.Error())
	}
	if idxAlpha, idxZeta := strings.Index(err.Error(), "alpha"), strings.Index(err.Error(), "zeta"); idxAlpha > idxZeta {
		t.Fatalf("error = %q, want candidates sorted (alpha before zeta)", err.Error())
	}
	if entries := ahq6Load(t, root, LibraryTypeSkill); len(entries) != 0 {
		t.Fatalf("entries = %#v, want catalog untouched", entries)
	}
}

// TestContractMarketplaceAddCreatesNoDiskMirror verifies that adding a
// Claude plugin marketplace stores direct remote catalog entries and creates
// zero files under $LIBRARY/plugins/marketplaces/.
func TestContractMarketplaceAddCreatesNoDiskMirror(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/market.git"
	files := map[string]string{
		".claude-plugin/marketplace.json":              `{"name":"acme","plugins":[{"name":"acme-tool","source":"./plugins/acme-tool","description":"d"}]}`,
		"plugins/acme-tool/.claude-plugin/plugin.json": `{"name":"acme-tool"}`,
	}
	runner := func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "git ls-remote --symref "+url+" HEAD":
			return []byte("ref: refs/heads/main\tHEAD\n" + ahq6SHA + "\tHEAD\n"), nil
		case command == "git ls-remote "+url:
			return []byte(ahq6SHA + "\trefs/heads/main\n"), nil
		case strings.Contains(command, " fetch --depth ") && strings.Contains(command, "+refs/heads/*"):
			return nil, nil
		case strings.Contains(command, " merge-base --is-ancestor "):
			return nil, nil
		case strings.HasPrefix(command, "git init "),
			strings.Contains(command, " remote add origin "+url),
			strings.Contains(command, " fetch --depth 1 origin "+ahq6SHA):
			return nil, nil
		case strings.Contains(command, " checkout --force --detach "+ahq6SHA):
			workTree := ""
			for _, arg := range args {
				if strings.HasPrefix(arg, "--work-tree=") {
					workTree = strings.TrimPrefix(arg, "--work-tree=")
				}
			}
			for rel, content := range files {
				path := filepath.Join(workTree, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatalf("MkdirAll(%s) error = %v", path, err)
				}
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatalf("WriteFile(%s) error = %v", path, err)
				}
			}
			return nil, nil
		default:
			t.Fatalf("unexpected command: %s", command)
			return nil, nil
		}
	}
	var stdout strings.Builder
	if err := AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root,
		Repository:  "owner/market",
		Runner:      runner,
		Stdout:      &stdout,
	}); err != nil {
		t.Fatalf("AddPluginMarketplace error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "plugins", "marketplaces")); !os.IsNotExist(err) {
		t.Fatalf("plugins/marketplaces exists after add (err = %v); want zero disk mirrors", err)
	}
	entries := ahq6Load(t, root, LibraryTypePlugin)
	if len(entries) != 1 {
		t.Fatalf("entries = %#v, want exactly 1 direct remote entry", entries)
	}
	if entries[0].Source != "git" || entries[0].Repository != url || entries[0].Ref != ahq6SHA {
		t.Fatalf("entry = %#v, want direct {git, path, ref} with Repository %q and Ref %q", entries[0], url, ahq6SHA)
	}
	if entries[0].Path == "" || entries[0].Path == "." {
		t.Fatalf("entry.Path = %q, want the plugin subpath inside the pinned package", entries[0].Path)
	}
}
