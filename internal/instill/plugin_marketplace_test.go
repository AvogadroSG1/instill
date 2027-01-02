package instill

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mattpocockMarketplaceFiles() map[string]string {
	return map[string]string{
		".claude-plugin/marketplace.json": `{"name":"mattpocock","plugins":[{"name":"mattpocock-skills","source":"./","description":"d"}]}`,
		".claude-plugin/plugin.json":      `{"name":"mattpocock-skills"}`,
		"skills/tdd/SKILL.md":             "# tdd\n",
	}
}

func marketplaceRunner(t *testing.T, sha string, files map[string]string) CommandRunner {
	t.Helper()
	return func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "git ls-remote --symref https://github.com/owner/repo.git HEAD":
			return []byte(sha + "\tHEAD\n"), nil
		case command == "git ls-remote https://github.com/owner/repo.git":
			return []byte(sha + "\trefs/heads/main\n"), nil
		case strings.Contains(command, " fetch --depth ") && strings.Contains(command, "+refs/heads/*"):
			return nil, nil
		case strings.Contains(command, " merge-base --is-ancestor "):
			return nil, nil
		case strings.Contains(command, " init "),
			strings.Contains(command, " remote add origin "),
			strings.HasSuffix(command, " fetch --depth 1 origin "+sha):
			return nil, nil
		case strings.Contains(command, " checkout --force --detach "+sha):
			workTree := ""
			for _, arg := range args {
				if strings.HasPrefix(arg, "--work-tree=") {
					workTree = strings.TrimPrefix(arg, "--work-tree=")
				}
			}
			for rel, content := range files {
				path := filepath.Join(workTree, filepath.FromSlash(rel))
				requireNoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				requireNoError(t, os.WriteFile(path, []byte(content), 0o644))
			}
			return nil, nil
		default:
			t.Fatalf("unexpected command: %s", command)
			return nil, nil
		}
	}
}

func TestDownloadPluginMarketplaceRejectsUnreachableSHARef(t *testing.T) {
	const unreachableSHA = "0123456789abcdef0123456789abcdef01234567"
	const tipSHA = "9999999999999999999999999999999999999999"
	runner := func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "git ls-remote --symref https://github.com/owner/repo.git HEAD":
			return []byte("ref: refs/heads/main\tHEAD\n" + tipSHA + "\tHEAD\n"), nil
		case command == "git ls-remote https://github.com/owner/repo.git":
			// The pin is not advertised as any branch/tag tip.
			return []byte(tipSHA + "\trefs/heads/main\n"), nil
		case strings.HasPrefix(command, "git init "),
			strings.Contains(command, " remote add origin https://github.com/owner/repo.git"),
			strings.Contains(command, " fetch --depth ") && strings.Contains(command, "+refs/heads/*"):
			return nil, nil
		case strings.Contains(command, " merge-base --is-ancestor "):
			return nil, errors.New("not an ancestor")
		default:
			t.Fatalf("unexpected command: %s", command)
			return nil, nil
		}
	}
	_, err := downloadPluginMarketplace(context.Background(), pluginMarketplaceSourceRef{
		repository: "https://github.com/owner/repo.git",
		ref:        unreachableSHA,
	}, runner)
	if err == nil {
		t.Fatal("downloadPluginMarketplace error = nil, want unreachable SHA rejection")
	}
	if !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("downloadPluginMarketplace error = %v, want not reachable", err)
	}
}

func marketplaceCatalogBytes(t *testing.T, root string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "plugins", "catalog.csv"))
	if os.IsNotExist(err) {
		return nil
	}
	requireNoError(t, err)
	return data
}

func requireNoMarketplaceStaging(t *testing.T, root string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, "plugins", "marketplaces")); err == nil {
		t.Fatalf("marketplace mirror directory must not be created")
	} else if !os.IsNotExist(err) {
		requireNoError(t, err)
	}
}

func requireMarketplaceError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want containing %q", err, want)
	}
}

func TestAddPluginMarketplaceDownloadsTreeAndCatalogsPlugins(t *testing.T) {
	root := t.TempDir()
	var stdout bytes.Buffer
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root,
		Repository:  "owner/repo",
		Runner:      marketplaceRunner(t, otherRemoteSHA, mattpocockMarketplaceFiles()),
		Stdout:      &stdout,
	}))

	rows, err := LoadCatalog(root, LibraryTypePlugin)
	requireNoError(t, err)
	requireEqual(t, []CatalogEntry{{
		Type:              LibraryTypePlugin,
		Name:              "mattpocock/mattpocock-skills",
		Category:          "mattpocock",
		Path:              ".",
		Source:            "git",
		Repository:        "https://github.com/owner/repo.git",
		Ref:               otherRemoteSHA,
		Description:       "d",
		MarketplaceFormat: PluginMarketplaceFormatClaude,
	}}, rows)
	requireNoMarketplaceStaging(t, root)

	requireEqual(t, "added plugin marketplace mattpocock from owner/repo at 111111111111: 1 plugins\n", stdout.String())
}

func TestAddCodexPluginMarketplaceSupportsManifestLayouts(t *testing.T) {
	tests := []struct {
		name         string
		pluginFiles  map[string]string
		wantManifest string
		wantDesc     string
	}{
		{
			name: "portable root manifest",
			pluginFiles: map[string]string{
				"plugins/plugin/plugin.json": `{"name":"plugin","description":"portable"}`,
			},
			wantManifest: "plugin.json",
			wantDesc:     "portable",
		},
		{
			name: "compatibility manifest with SKILL.md",
			pluginFiles: map[string]string{
				"plugins/plugin/.codex-plugin/plugin.json": `{"name":"plugin","description":"compat"}`,
				"plugins/plugin/SKILL.md":                  "---\nname: plugin\n---\n",
			},
			wantManifest: ".codex-plugin/plugin.json",
			wantDesc:     "compat",
		},
		{
			name: "matching manifests prefer portable",
			pluginFiles: map[string]string{
				"plugins/plugin/plugin.json":               `{"name":"plugin","description":"portable"}`,
				"plugins/plugin/.codex-plugin/plugin.json": `{"name":"plugin","description":"compat"}`,
			},
			wantManifest: "plugin.json",
			wantDesc:     "portable",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{
				".agents/plugins/marketplace.json": `{"name":"codex-mkt","plugins":[{"name":"plugin","source":{"source":"local","path":"./plugins/plugin"}}]}`,
			}
			for path, contents := range test.pluginFiles {
				files[path] = contents
			}
			requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
				LibraryPath: root,
				Repository:  "owner/repo",
				Runner:      marketplaceRunner(t, otherRemoteSHA, files),
				Stdout:      io.Discard,
			}))

			entries, err := LoadCatalog(root, LibraryTypePlugin)
			requireNoError(t, err)
			requireEqual(t, 1, len(entries))
			requireEqual(t, "codex-mkt/plugin", entries[0].Name)
			requireEqual(t, PluginMarketplaceFormatCodex, entries[0].MarketplaceFormat)
			requireEqual(t, "plugins/plugin", entries[0].Path)
			requireEqual(t, test.wantDesc, entries[0].Description)
		})
	}
}

func TestAddCodexPluginMarketplaceSkipsExternalSources(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".agents/plugins/marketplace.json": `{"name":"codex-mkt","plugins":[` +
			`{"name":"external","source":{"source":"github","repo":"owner/external"}},` +
			`{"name":"local","source":{"source":"local","path":"./plugins/local"}}]}`,
		"plugins/local/.codex-plugin/plugin.json": `{"name":"local"}`,
		"plugins/local/SKILL.md":                  "---\nname: local\n---\n",
	}
	var stdout bytes.Buffer
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root,
		Repository:  "owner/repo",
		Runner:      marketplaceRunner(t, otherRemoteSHA, files),
		Stdout:      &stdout,
	}))

	entries, err := LoadCatalog(root, LibraryTypePlugin)
	requireNoError(t, err)
	requireEqual(t, 1, len(entries))
	requireEqual(t, "codex-mkt/local", entries[0].Name)
	requireContains(t, stdout.String(), "skipped: external (external source)")
}
func TestAddCodexPluginMarketplaceSkipsConflictingManifests(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".agents/plugins/marketplace.json": `{"name":"codex-mkt","plugins":[` +
			`{"name":"conflict","source":{"source":"local","path":"./plugins/conflict"}},` +
			`{"name":"valid","source":{"source":"local","path":"./plugins/valid"}}]}`,
		"plugins/conflict/plugin.json":               `{"name":"conflict"}`,
		"plugins/conflict/.codex-plugin/plugin.json": `{"name":"different"}`,
		"plugins/valid/.codex-plugin/plugin.json":    `{"name":"valid"}`,
		"plugins/valid/SKILL.md":                     "---\nname: valid\n---\n",
	}
	var stdout bytes.Buffer
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root,
		Repository:  "owner/repo",
		Runner:      marketplaceRunner(t, otherRemoteSHA, files),
		Stdout:      &stdout,
	}))

	entries, err := LoadCatalog(root, LibraryTypePlugin)
	requireNoError(t, err)
	requireEqual(t, 1, len(entries))
	requireEqual(t, "codex-mkt/valid", entries[0].Name)
	requireContains(t, stdout.String(), "skipped: conflict (conflicting plugin manifests)")
}

func TestAddPluginMarketplaceSkipsUninstallablePlugins(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".claude-plugin/marketplace.json": `{"name":"mkt","plugins":[` +
			`{"name":"a","source":"./plugins/a"},` +
			`{"name":"b","source":{"source":"github","repo":"x/y"}},` +
			`{"name":"c","source":"./plugins/missing"},` +
			`{"name":"d","source":"./plugins/d"},` +
			`{"name":"e","source":"../escape"}]}`,
		"plugins/a/.claude-plugin/plugin.json": `{"name":"a"}`,
		"plugins/d/README.md":                  "readme\n",
	}
	var stdout bytes.Buffer
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root,
		Repository:  "owner/repo",
		Runner:      marketplaceRunner(t, otherRemoteSHA, files),
		Stdout:      &stdout,
	}))

	rows, err := LoadCatalog(root, LibraryTypePlugin)
	requireNoError(t, err)
	requireEqual(t, 1, len(rows))
	requireEqual(t, "mkt/a", rows[0].Name)
	requireEqual(t, "plugins/a", rows[0].Path)
	requireEqual(t, "git", rows[0].Source)

	for _, want := range []string{
		"skipped: b (external source)",
		"skipped: c (source not found)",
		"skipped: d (no plugin manifest)",
		"skipped: e (invalid source path)",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("stdout = %q, want containing %q", stdout.String(), want)
		}
	}
}

func TestAddPluginMarketplaceRejectsWithoutMutation(t *testing.T) {
	valid := func(marketplace string, plugins string) map[string]string {
		return map[string]string{
			".claude-plugin/marketplace.json":      `{"name":"` + marketplace + `","plugins":[` + plugins + `]}`,
			"plugins/a/.claude-plugin/plugin.json": `{"name":"a"}`,
		}
	}
	const onePlugin = `{"name":"a","source":"./plugins/a"}`
	tests := []struct {
		name    string
		files   map[string]string
		setup   func(t *testing.T, root string)
		wantErr string
	}{
		{
			name:    "missing marketplace json",
			files:   map[string]string{"skills/tdd/SKILL.md": "x"},
			wantErr: "remote marketplace metadata is missing",
		},
		{
			name:    "malformed json",
			files:   map[string]string{".claude-plugin/marketplace.json": "{"},
			wantErr: "malformed remote marketplace metadata",
		},
		{
			name:    "invalid name",
			files:   valid("", onePlugin),
			wantErr: "remote marketplace name is missing or invalid",
		},
		{
			name:    "duplicate plugin names",
			files:   valid("mkt", onePlugin+`,`+onePlugin),
			wantErr: "duplicate remote marketplace plugin name",
		},
		{
			name:    "plugin name containing slash",
			files:   valid("mkt", `{"name":"a/b","source":"./plugins/a"}`),
			wantErr: "remote marketplace plugin name is invalid",
		},
		{
			name:    "zero installable plugins",
			files:   valid("mkt", `{"name":"a","source":"./plugins/missing"}`),
			wantErr: "remote marketplace has no installable plugins",
		},
		{
			name:  "marketplace already added",
			files: valid("mkt", onePlugin),
			setup: func(t *testing.T, root string) {
				requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
					LibraryPath: root,
					Repository:  "owner/repo",
					Runner:      marketplaceRunner(t, otherRemoteSHA, valid("mkt", onePlugin)),
					Stdout:      io.Discard,
				}))
			},
			wantErr: "library update plugin-marketplace",
		},
		{
			name:  "existing local row with same name",
			files: valid("mattpocock", `{"name":"mattpocock-skills","source":"./plugins/a"}`),
			setup: func(t *testing.T, root string) {
				requireNoError(t, WriteCatalog(root, LibraryTypePlugin, []CatalogEntry{{
					Type: LibraryTypePlugin, Name: "mattpocock/mattpocock-skills", Path: "mattpocock-skills/.claude-plugin/plugin.json",
				}}))
			},
			wantErr: "error: plugin already exists: mattpocock/mattpocock-skills",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if test.setup != nil {
				test.setup(t, root)
			}
			before := marketplaceCatalogBytes(t, root)
			err := AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
				LibraryPath: root,
				Repository:  "owner/repo",
				Runner:      marketplaceRunner(t, otherRemoteSHA, test.files),
				Stdout:      io.Discard,
			})
			requireMarketplaceError(t, err, test.wantErr)
			if string(marketplaceCatalogBytes(t, root)) != string(before) {
				t.Fatalf("catalog changed after rejected add")
			}
			requireNoMarketplaceStaging(t, root)
		})
	}
}

func TestUpdatePluginMarketplaceReplacesTreeAndRows(t *testing.T) {
	root := t.TempDir()
	addFiles := map[string]string{
		".claude-plugin/marketplace.json":      `{"name":"mkt","plugins":[{"name":"a","source":"./plugins/a"},{"name":"b","source":"./plugins/b"}]}`,
		"plugins/a/.claude-plugin/plugin.json": `{"name":"a"}`,
		"plugins/a/skills/x/SKILL.md":          "old\n",
		"plugins/b/.claude-plugin/plugin.json": `{"name":"b"}`,
	}
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root,
		Repository:  "owner/repo",
		Runner:      marketplaceRunner(t, otherRemoteSHA, addFiles),
		Stdout:      io.Discard,
	}))

	updateFiles := map[string]string{
		".claude-plugin/marketplace.json":      `{"name":"mkt","plugins":[{"name":"a","source":"./plugins/a"},{"name":"c","source":"./plugins/c"}]}`,
		"plugins/a/.claude-plugin/plugin.json": `{"name":"a"}`,
		"plugins/a/skills/x/SKILL.md":          "new\n",
		"plugins/c/.claude-plugin/plugin.json": `{"name":"c"}`,
	}
	var stdout bytes.Buffer
	requireNoError(t, UpdatePluginMarketplace(context.Background(), root, "mkt", marketplaceRunner(t, otherRefreshedRemoteSHA, updateFiles), &stdout))

	rows, err := LoadCatalog(root, LibraryTypePlugin)
	requireNoError(t, err)
	requireEqual(t, 2, len(rows))
	requireEqual(t, "mkt/a", rows[0].Name)
	requireEqual(t, "mkt/c", rows[1].Name)
	for _, row := range rows {
		requireEqual(t, otherRefreshedRemoteSHA, row.Ref)
	}

	requireNoMarketplaceStaging(t, root)
	requireEqual(t, "updated plugin marketplace mkt to 222222222222: 2 plugins\n", stdout.String())

	failing := func(string, ...string) ([]byte, error) { return nil, errors.New("offline") }
	beforeCatalog := marketplaceCatalogBytes(t, root)
	requireMarketplaceError(t, UpdatePluginMarketplace(context.Background(), root, "mkt", failing, io.Discard), "offline")
	if string(marketplaceCatalogBytes(t, root)) != string(beforeCatalog) {
		t.Fatalf("catalog changed after failed refresh")
	}
	requireNoMarketplaceStaging(t, root)

	requireMarketplaceError(t, UpdatePluginMarketplace(context.Background(), root, "nope", marketplaceRunner(t, otherRefreshedRemoteSHA, updateFiles), io.Discard), "unknown plugin marketplace: nope")
}

func TestUpdateCodexPluginMarketplaceUsesStoredFormat(t *testing.T) {
	root := t.TempDir()
	initialFiles := map[string]string{
		".agents/plugins/marketplace.json":        `{"name":"codex-mkt","plugins":[{"name":"stack","source":{"source":"local","path":"./plugins/stack"}}]}`,
		"plugins/stack/.codex-plugin/plugin.json": `{"name":"stack","description":"old"}`,
		"plugins/stack/SKILL.md":                  "---\nname: stack\n---\n",
	}
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root,
		Repository:  "owner/repo",
		Format:      PluginMarketplaceFormatCodex,
		Runner:      marketplaceRunner(t, otherRemoteSHA, initialFiles),
		Stdout:      io.Discard,
	}))

	updatedFiles := map[string]string{
		".agents/plugins/marketplace.json":          `{"name":"codex-mkt","plugins":[{"name":"stack","source":{"source":"local","path":"./plugins/stack"}}]}`,
		".claude-plugin/marketplace.json":           `{"name":"claude-mkt","plugins":[{"name":"claude","source":"./plugins/claude"}]}`,
		"plugins/stack/plugin.json":                 `{"name":"stack","description":"updated"}`,
		"plugins/claude/.claude-plugin/plugin.json": `{"name":"claude"}`,
	}
	requireNoError(t, UpdatePluginMarketplace(
		context.Background(),
		root,
		"codex-mkt",
		marketplaceRunner(t, otherRefreshedRemoteSHA, updatedFiles),
		io.Discard,
	))

	entries, err := LoadCatalog(root, LibraryTypePlugin)
	requireNoError(t, err)
	requireEqual(t, 1, len(entries))
	requireEqual(t, "codex-mkt/stack", entries[0].Name)
	requireEqual(t, PluginMarketplaceFormatCodex, entries[0].MarketplaceFormat)
	requireEqual(t, "plugins/stack", entries[0].Path)
	requireEqual(t, otherRefreshedRemoteSHA, entries[0].Ref)
	requireEqual(t, "updated", entries[0].Description)
}

func TestPickInstallsMarketplacePluginFromLibraryCopy(t *testing.T) {
	library := t.TempDir()
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: library,
		Repository:  "owner/repo",
		Runner:      marketplaceRunner(t, otherRemoteSHA, mattpocockMarketplaceFiles()),
		Stdout:      io.Discard,
	}))

	project := createAPMProject(t, APMManifest{})
	requireNoError(t, Pick(PickOptions{Project: project, LibraryPath: library, Type: LibraryTypePlugin, Add: []string{"mattpocock/mattpocock-skills"}, Runner: recordingRunner(nil, nil)}))
	manifest, err := ReadAPMManifest(project.ManifestPath)
	requireNoError(t, err)
	requireEqual(t, []APMDependency{{Git: &GitDependency{Repository: "https://github.com/owner/repo.git", Ref: otherRemoteSHA}}}, manifest.Dependencies.APM)
}

func TestScanPreservesMarketplacePlugins(t *testing.T) {
	root := t.TempDir()
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: root,
		Repository:  "owner/repo",
		Runner:      marketplaceRunner(t, otherRemoteSHA, mattpocockMarketplaceFiles()),
		Stdout:      io.Discard,
	}))
	before, err := LoadCatalog(root, LibraryTypePlugin)
	requireNoError(t, err)

	var out bytes.Buffer
	requireNoError(t, ScanLibraryType(root, LibraryTypePlugin, &out))
	after, err := LoadCatalog(root, LibraryTypePlugin)
	requireNoError(t, err)
	requireEqual(t, before, after)
	requireEqual(t, "", out.String())
}

func TestPluginCatalogRejectsGitPinnedRows(t *testing.T) {
	root := t.TempDir()
	requireNoError(t, os.MkdirAll(filepath.Join(root, "plugins"), 0o755))
	csv := "name,category,path,source,repository,ref,description\n" +
		"plugin,,plugin,git,https://github.com/owner/repo.git," + otherRemoteSHA + ",d\n"
	requireNoError(t, os.WriteFile(filepath.Join(root, "plugins", "catalog.csv"), []byte(csv), 0o644))

	_, err := LoadCatalog(root, LibraryTypePlugin)
	requireMarketplaceError(t, err, "remote plugin requires git repository, normalized path, and full commit SHA")
}

func TestPickTypeStatesShowMarketplaceAsPluginCategory(t *testing.T) {
	library := t.TempDir()
	requireNoError(t, AddPluginMarketplace(context.Background(), PluginMarketplaceOptions{
		LibraryPath: library,
		Repository:  "owner/repo",
		Runner:      marketplaceRunner(t, otherRemoteSHA, mattpocockMarketplaceFiles()),
		Stdout:      io.Discard,
	}))
	requireNoError(t, os.MkdirAll(filepath.Join(library, "plugins", "local", ".claude-plugin"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(library, "plugins", "local", ".claude-plugin", "plugin.json"), []byte(`{"name":"local"}`), 0o644))
	var out bytes.Buffer
	requireNoError(t, ScanLibraryType(library, LibraryTypePlugin, &out))

	project := createAPMProject(t, APMManifest{})
	states, err := loadPickTypeStates(project, library)
	requireNoError(t, err)
	model := newPickPickerModel(states, LibraryTypePlugin, false, "").itemModel()
	requireEqual(t, []string{"All", "mattpocock"}, model.categories)
	requireEqual(t, []string{"mattpocock/mattpocock-skills"}, model.tree.immediateSkills([]string{"mattpocock"}))
}
