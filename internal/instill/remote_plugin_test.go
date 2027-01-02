package instill

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func remotePluginRunner(t *testing.T, repo, sha string, files map[string]string) CommandRunner {
	t.Helper()
	url := "https://github.com/" + repo + ".git"
	return func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "git ls-remote --symref "+url+" HEAD":
			return []byte("ref: refs/heads/main\tHEAD\n" + sha + "\tHEAD\n"), nil
		case command == "git ls-remote "+url:
			return []byte(sha + "\trefs/heads/main\n"), nil
		case strings.HasPrefix(command, "git init "):
			return nil, nil
		case strings.Contains(command, " remote add origin "+url):
			return nil, nil
		case strings.Contains(command, " fetch --depth 1 origin "+sha):
			return nil, nil
		case strings.Contains(command, " ls-tree -r --name-only "+sha):
			var names []string
			for name := range files {
				names = append(names, name)
			}
			slices.Sort(names)
			return []byte(strings.Join(names, "\n") + "\n"), nil
		case strings.Contains(command, " ls-tree "+sha+" -- "):
			rel := args[len(args)-1]
			if _, ok := files[rel]; ok {
				return []byte("100644 blob abc\t" + rel + "\n"), nil
			}
			return []byte(""), nil
		case strings.Contains(command, " cat-file -s "+sha+":"):
			rel := strings.TrimPrefix(args[len(args)-1], sha+":")
			if content, ok := files[rel]; ok {
				return []byte(strconv.Itoa(len(content)) + "\n"), nil
			}
			return nil, errors.New("not found")
		case strings.Contains(command, " show "+sha+":"):
			rel := strings.TrimPrefix(args[len(args)-1], sha+":")
			if content, ok := files[rel]; ok {
				return []byte(content), nil
			}
			return nil, errors.New("not found")
		default:
			return nil, errors.New("unexpected command: " + command)
		}
	}
}

func TestAddRemotePluginAcceptsAllFourRootManifests(t *testing.T) {
	cases := []struct {
		name        string
		files       map[string]string
		description string
	}{
		{
			name: "claude-plugin",
			files: map[string]string{
				".claude-plugin/plugin.json": `{"name":"claude-plugin","description":"  Claude plugin desc  "}`,
			},
			description: "Claude plugin desc",
		},
		{
			name: "codex-plugin",
			files: map[string]string{
				".codex-plugin/plugin.json": `{"name":"codex-plugin","description":"Codex plugin desc"}`,
			},
			description: "Codex plugin desc",
		},
		{
			name: "root-plugin",
			files: map[string]string{
				"plugin.json": `{"name":"root-plugin","description":"Root plugin desc"}`,
			},
			description: "Root plugin desc",
		},
		{
			name: "apm-plugin",
			files: map[string]string{
				"apm.yml": "name: apm-plugin\ndescription: APM plugin desc\n",
			},
			description: "APM plugin desc",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			repo := "owner/" + tc.name
			runner := remotePluginRunner(t, repo, remoteSkillSHA, tc.files)

			requireNoError(t, AddRemotePlugin(context.Background(), root, repo, runner))
			entries, err := LoadCatalog(root, LibraryTypePlugin)
			requireNoError(t, err)
			requireEqual(t, []CatalogEntry{{
				Type:        LibraryTypePlugin,
				Name:        tc.name,
				Path:        ".",
				Source:      "git",
				Repository:  "https://github.com/" + repo + ".git",
				Ref:         remoteSkillSHA,
				Description: tc.description,
			}}, entries)
		})
	}
}

func TestAddRemotePluginManifestPriorityOrder(t *testing.T) {
	root := t.TempDir()
	runner := remotePluginRunner(t, "owner/prio", remoteSkillSHA, map[string]string{
		".claude-plugin/plugin.json": `{"description":"from-claude"}`,
		".codex-plugin/plugin.json":  `{"description":"from-codex"}`,
		"plugin.json":                `{"description":"from-root"}`,
		"apm.yml":                    "description: from-apm\n",
	})

	requireNoError(t, AddRemotePlugin(context.Background(), root, "owner/prio", runner))
	entries, err := LoadCatalog(root, LibraryTypePlugin)
	requireNoError(t, err)
	requireEqual(t, "from-claude", entries[0].Description)
}

func TestAddRemotePluginRejectsMalformedAndMissingManifests(t *testing.T) {
	cases := []struct {
		name    string
		files   map[string]string
		wantErr string
	}{
		{
			name:    "malformed-json",
			files:   map[string]string{".claude-plugin/plugin.json": `{bad json`},
			wantErr: "malformed remote plugin manifest: .claude-plugin/plugin.json",
		},
		{
			name:    "malformed-yaml",
			files:   map[string]string{"apm.yml": "description: [unterminated\n"},
			wantErr: "malformed remote plugin manifest: apm.yml",
		},
		{
			name:    "missing-all-four",
			files:   map[string]string{"README.md": "# hello"},
			wantErr: "remote plugin is missing .claude-plugin/plugin.json, .codex-plugin/plugin.json, plugin.json, or apm.yml at " + remoteSkillSHA,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			err := AddRemotePlugin(context.Background(), root, "owner/example", remotePluginRunner(t, "owner/example", remoteSkillSHA, tc.files))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			requireContains(t, err.Error(), tc.wantErr)
		})
	}
}

func TestAddRemotePluginRejectsDuplicatesAndCrossCatalogCollisions(t *testing.T) {
	t.Run("duplicate-plugin-is-noop", func(t *testing.T) {
		root := t.TempDir()
		runner := remotePluginRunner(t, "owner/example", remoteSkillSHA, map[string]string{
			".claude-plugin/plugin.json": `{"description":"d"}`,
		})
		requireNoError(t, AddRemotePlugin(context.Background(), root, "owner/example", runner))
		requireNoError(t, AddRemotePlugin(context.Background(), root, "owner/example", runner))
		entries, err := LoadCatalog(root, LibraryTypePlugin)
		requireNoError(t, err)
		requireEqual(t, 1, len(entries))
	})

	t.Run("duplicate-repo-different-casing", func(t *testing.T) {
		root := t.TempDir()
		requireNoError(t, WriteCatalog(root, LibraryTypePlugin, []CatalogEntry{{
			Type:       LibraryTypePlugin,
			Name:       "example",
			Path:       ".",
			Source:     "git",
			Repository: "https://github.com/owner/example.git",
			Ref:        remoteSkillSHA,
		}}))
		runner := remotePluginRunner(t, "Owner/example", remoteSkillSHA, map[string]string{
			".claude-plugin/plugin.json": `{"description":"d"}`,
		})
		requireNoError(t, AddRemotePlugin(context.Background(), root, "Owner/example", runner))
		entries, err := LoadCatalog(root, LibraryTypePlugin)
		requireNoError(t, err)
		requireEqual(t, 1, len(entries))
		requireEqual(t, "https://github.com/owner/example.git", entries[0].Repository)
	})

	t.Run("skill-then-plugin-collision", func(t *testing.T) {
		root := t.TempDir()
		requireNoError(t, AddRemoteSkill(context.Background(), root, "owner/example", rootRemoteSkillRunner(t, remoteSkillSHA, false, true)))
		runner := remotePluginRunner(t, "owner/example", remoteSkillSHA, map[string]string{
			".claude-plugin/plugin.json": `{"description":"d"}`,
		})
		err := AddRemotePlugin(context.Background(), root, "owner/example", runner)
		if err == nil {
			t.Fatal("expected cross-catalog collision error")
		}
		requireContains(t, err.Error(), "remote package already exists in skill catalog: example")
	})

	t.Run("plugin-then-skill-collision", func(t *testing.T) {
		root := t.TempDir()
		runner := remotePluginRunner(t, "owner/example", remoteSkillSHA, map[string]string{
			".claude-plugin/plugin.json": `{"description":"d"}`,
		})
		requireNoError(t, AddRemotePlugin(context.Background(), root, "owner/example", runner))
		err := AddRemoteSkill(context.Background(), root, "owner/example", rootRemoteSkillRunner(t, remoteSkillSHA, false, true))
		if err == nil {
			t.Fatal("expected cross-catalog collision error")
		}
		requireContains(t, err.Error(), "remote package already exists in plugin catalog: example")
	})
}

func TestUpdateRemotePluginLifecycleAndErrors(t *testing.T) {
	t.Run("refreshes-sha-and-preserves-curated-metadata", func(t *testing.T) {
		root := t.TempDir()
		requireNoError(t, WriteCatalog(root, LibraryTypePlugin, []CatalogEntry{{
			Type:        LibraryTypePlugin,
			Name:        "example",
			Category:    "curated",
			Description: "curated description",
			Path:        ".",
			Source:      "git",
			Repository:  "https://github.com/owner/example.git",
			Ref:         remoteSkillSHA,
		}}))
		runner := remotePluginRunner(t, "owner/example", refreshedRemoteSkillSHA, map[string]string{
			".claude-plugin/plugin.json": `{"description":"upstream description"}`,
		})
		requireNoError(t, UpdateRemotePlugin(context.Background(), root, "example", runner))
		entries, err := LoadCatalog(root, LibraryTypePlugin)
		requireNoError(t, err)
		requireEqual(t, "curated", entries[0].Category)
		requireEqual(t, "curated description", entries[0].Description)
		requireEqual(t, refreshedRemoteSkillSHA, entries[0].Ref)
	})

	t.Run("fills-empty-description-on-update", func(t *testing.T) {
		root := t.TempDir()
		requireNoError(t, WriteCatalog(root, LibraryTypePlugin, []CatalogEntry{{
			Type:       LibraryTypePlugin,
			Name:       "example",
			Path:       ".",
			Source:     "git",
			Repository: "https://github.com/owner/example.git",
			Ref:        remoteSkillSHA,
		}}))
		runner := remotePluginRunner(t, "owner/example", refreshedRemoteSkillSHA, map[string]string{
			".claude-plugin/plugin.json": `{"description":"upstream description"}`,
		})
		requireNoError(t, UpdateRemotePlugin(context.Background(), root, "example", runner))
		entries, err := LoadCatalog(root, LibraryTypePlugin)
		requireNoError(t, err)
		requireEqual(t, "upstream description", entries[0].Description)
	})

	t.Run("unchanged-sha-is-noop", func(t *testing.T) {
		root := t.TempDir()
		requireNoError(t, WriteCatalog(root, LibraryTypePlugin, []CatalogEntry{{
			Type:        LibraryTypePlugin,
			Name:        "example",
			Description: "original",
			Path:        ".",
			Source:      "git",
			Repository:  "https://github.com/owner/example.git",
			Ref:         remoteSkillSHA,
		}}))
		catalogPath := filepath.Join(root, "plugins", "catalog.csv")
		before, err := os.ReadFile(catalogPath)
		requireNoError(t, err)
		runner := remotePluginRunner(t, "owner/example", remoteSkillSHA, map[string]string{
			".claude-plugin/plugin.json": `{"description":"upstream"}`,
		})
		requireNoError(t, UpdateRemotePlugin(context.Background(), root, "example", runner))
		after, err := os.ReadFile(catalogPath)
		requireNoError(t, err)
		requireEqual(t, string(before), string(after))
	})

	t.Run("local-and-unknown-errors", func(t *testing.T) {
		root := t.TempDir()
		requireNoError(t, WriteCatalog(root, LibraryTypePlugin, []CatalogEntry{{
			Type: LibraryTypePlugin,
			Name: "local-plug",
			Path: "local-plug",
		}}))

		err := UpdateRemotePlugin(context.Background(), root, "local-plug", nil)
		if err == nil {
			t.Fatal("expected not remotely sourced error")
		}
		requireContains(t, err.Error(), "plugin is not remotely sourced: local-plug")

		err = UpdateRemotePlugin(context.Background(), root, "missing", nil)
		if err == nil {
			t.Fatal("expected unknown plugin error")
		}
		requireContains(t, err.Error(), "unknown plugin: missing")
	})

	t.Run("concurrent-catalog-conflict", func(t *testing.T) {
		root := t.TempDir()
		entry := CatalogEntry{
			Type:       LibraryTypePlugin,
			Name:       "example",
			Path:       ".",
			Source:     "git",
			Repository: "https://github.com/owner/example.git",
			Ref:        remoteSkillSHA,
		}
		requireNoError(t, WriteCatalog(root, LibraryTypePlugin, []CatalogEntry{entry}))

		remoteStarted := make(chan struct{})
		finishRemote := make(chan struct{})
		baseRunner := remotePluginRunner(t, "owner/example", refreshedRemoteSkillSHA, map[string]string{
			".claude-plugin/plugin.json": `{"description":"d"}`,
		})
		runner := func(name string, args ...string) ([]byte, error) {
			if name == "git" && len(args) > 0 && args[0] == "ls-remote" && len(args) > 1 && args[1] == "--symref" {
				select {
				case <-remoteStarted:
				default:
					close(remoteStarted)
				}
				<-finishRemote
			}
			return baseRunner(name, args...)
		}
		errCh := make(chan error, 1)
		go func() {
			errCh <- UpdateRemotePlugin(context.Background(), root, "example", runner)
		}()
		<-remoteStarted
		concurrent := entry
		concurrent.Ref = otherRemoteSHA
		requireNoError(t, WriteCatalog(root, LibraryTypePlugin, []CatalogEntry{concurrent}))
		close(finishRemote)
		err := <-errCh
		if err == nil || !strings.Contains(err.Error(), "concurrent catalog change") {
			t.Fatalf("UpdateRemotePlugin() error = %v, want stale snapshot conflict", err)
		}
	})
}

func TestScanLibraryTypePreservesRemotePlugin(t *testing.T) {
	root := t.TempDir()
	runner := remotePluginRunner(t, "owner/example", remoteSkillSHA, map[string]string{
		".claude-plugin/plugin.json": `{"description":"Remote plugin"}`,
	})
	requireNoError(t, AddRemotePlugin(context.Background(), root, "owner/example", runner))

	var out bytes.Buffer
	requireNoError(t, ScanLibraryType(root, LibraryTypePlugin, &out))
	entries, err := LoadCatalog(root, LibraryTypePlugin)
	requireNoError(t, err)
	requireEqual(t, 1, len(entries))
	requireEqual(t, "example", entries[0].Name)
	requireEqual(t, "git", entries[0].Source)
}

func TestRemotePluginPickReconcileAndStatus(t *testing.T) {
	root := t.TempDir()
	runner := remotePluginRunner(t, "owner/example", remoteSkillSHA, map[string]string{
		".claude-plugin/plugin.json": `{"description":"Remote plugin"}`,
	})
	requireNoError(t, AddRemotePlugin(context.Background(), root, "owner/example", runner))

	project := createAPMProject(t, APMManifest{})
	requireNoError(t, Pick(PickOptions{
		Project:     project,
		LibraryPath: root,
		Type:        LibraryTypePlugin,
		Add:         []string{"example"},
		Runner:      recordingRunner(nil, nil),
	}))

	manifest, err := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, err)
	requireEqual(t, []APMDependency{{
		Git: &GitDependency{
			Repository: "https://github.com/owner/example.git",
			Path:       "",
			Ref:        remoteSkillSHA,
		},
	}}, manifest.Dependencies.APM)
	raw, err := os.ReadFile(project.ManifestPath)
	requireNoError(t, err)
	if strings.Contains(string(raw), `path: "."`) || strings.Contains(string(raw), "path: .") {
		t.Fatalf("expected apm.yml to omit path for repo-root plugin, got:\n%s", string(raw))
	}

	// Simulate a legacy manifest with path: "." and verify re-pick strips it.
	legacyManifest := "name: project\nversion: 1.0.0\ndependencies:\n  apm:\n    - git: https://github.com/owner/example.git\n      path: \".\"\n      ref: " + remoteSkillSHA + "\n"
	requireNoError(t, os.WriteFile(project.ManifestPath, []byte(legacyManifest), 0o644))
	requireNoError(t, Pick(PickOptions{
		Project:     project,
		LibraryPath: root,
		Type:        LibraryTypePlugin,
		Add:         []string{"example"},
		Runner:      recordingRunner(nil, nil),
	}))
	raw, err = os.ReadFile(project.ManifestPath)
	requireNoError(t, err)
	if strings.Contains(string(raw), "path:") {
		t.Fatalf("expected reconcileGitNode to strip legacy path: \".\", got:\n%s", string(raw))
	}

	// UpdateRemotePlugin advances catalog SHA -> ProjectStatus reports update available.
	updateRunner := remotePluginRunner(t, "owner/example", refreshedRemoteSkillSHA, map[string]string{
		".claude-plugin/plugin.json": `{"description":"Remote plugin"}`,
	})
	requireNoError(t, UpdateRemotePlugin(context.Background(), root, "example", updateRunner))

	var statusOut bytes.Buffer
	requireNoError(t, ProjectStatus(StatusOptions{
		Project:     project,
		LibraryPath: root,
		Stdout:      &statusOut,
	}))
	requireContains(t, statusOut.String(), "update available: plugin example")
}
