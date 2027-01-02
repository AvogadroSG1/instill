package instill

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestResolveOverwriteTargets(t *testing.T) {
	tests := []struct {
		name     string
		declared []string
		dirs     []string
		want     string
		wantErr  string
	}{
		{name: "aliases and sorting", declared: []string{"agents", "agy", "claude"}, want: "antigravity,claude,copilot"},
		{name: "audited directory detection", dirs: []string{".github", ".grok"}, want: "copilot,grok-build"},
		{name: "audited detection wins over Pi fallback", dirs: []string{".pi", ".github"}, want: "copilot"},
		{name: "Pi fallback", dirs: []string{".pi"}, want: "agent-skills"},
		{name: "no project targets", wantErr: "run 'instill targets' first"},
		{name: "unsupported target", declared: []string{"intellij"}, wantErr: "unsupported project target"},
		{name: "all expansion", declared: []string{"all"}, want: "claude,codex,copilot,cursor,gemini,grok-build,kiro,opencode,windsurf"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range test.dirs {
				if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			got, err := resolveOverwriteTargets(root, test.declared)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error=%v, want substring %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(got, ",") != test.want {
				t.Fatalf("targets=%v, want %s", got, test.want)
			}
		})
	}
}

func TestPrepareProjectOverwriteMigratesLegacyPiTarget(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PI_MCP_CONFIG_MODE", "")
	if err := os.Mkdir(filepath.Join(root, ".pi"), 0700); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(root, "apm.yml")
	if err := os.WriteFile(manifestPath, []byte("name: p\nversion: 1.0.0\ntargets: [pi]\ndependencies: {apm: [], mcp: []}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	project := Project{Root: root, ManifestPath: manifestPath}
	document, err := loadManifestDocument(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest := document.projection
	manifest.Targets = []string{"pi"}

	plan, err := prepareProjectOverwrite(ProjectSelectionOptions{Project: project}, manifest, nil, document)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(plan.resolvedTargets, ",") != "agent-skills" {
		t.Fatalf("resolved targets = %v, want [agent-skills]", plan.resolvedTargets)
	}
}

func TestPrepareProjectOverwriteDetectsAuditedTargetBeforePiFallback(t *testing.T) {
	root := t.TempDir()
	for _, directory := range []string{".pi", ".github"} {
		if err := os.MkdirAll(filepath.Join(root, directory), 0700); err != nil {
			t.Fatal(err)
		}
	}
	manifestPath := filepath.Join(root, "apm.yml")
	contents := []byte("name: p\nversion: 1.0.0\ndependencies: {apm: [], mcp: []}\n")
	if err := os.WriteFile(manifestPath, contents, 0600); err != nil {
		t.Fatal(err)
	}
	project := Project{Root: root, ManifestPath: manifestPath}
	document, err := loadManifestDocument(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	library := t.TempDir()
	plan, err := prepareProjectOverwrite(ProjectSelectionOptions{Project: project, LibraryPath: library}, document.projection, nil, document)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(plan.resolvedTargets, ",") != "copilot" {
		t.Fatalf("resolved targets = %v, want [copilot]", plan.resolvedTargets)
	}
}

func TestApplyProjectSelectionRejectsUnsupportedSSEBeforeReset(t *testing.T) {
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "sse-probe", Transport: "sse", URL: "https://example.invalid/events"},
	})
	for _, tt := range []struct {
		target string
		path   string
		config string
	}{
		{target: "codex", path: ".codex/config.toml", config: "[mcp_servers.sentinel]\ncommand = \"/bin/true\"\n"},
		{target: "antigravity", path: ".agents/mcp_config.json", config: `{"mcpServers":{"sentinel":{"command":"/bin/true"}}}` + "\n"},
	} {
		t.Run(tt.target, func(t *testing.T) {
			manifest := "name: example\nversion: 1.0.0\ntargets: [claude, " + tt.target + "]\n"
			project := overwriteTestProject(t, []byte(manifest))
			configPath := filepath.Join(project.Root, tt.path)
			writeOverwriteFile(t, configPath, []byte(tt.config), 0600)
			err := ApplyProjectSelection(ProjectSelectionOptions{
				Project: project, LibraryPath: library,
				Selection: ProjectSelection{MCPs: []string{"sse-probe"}},
				Runner: func(name string, args ...string) ([]byte, error) {
					if name == "apm" && len(args) == 1 && args[0] == "--version" {
						return []byte("apm 1.0.2\n"), nil
					}
					if name == "apm" && len(args) > 0 && args[0] == "audit" {
						return []byte(`{"schema_version":1,"passed":true,"complete":true,"checks":[],"summary":{"total":0,"passed":0,"failed":0,"warned":0,"not_run":0},"policy":{}}`), nil
					}
					t.Errorf("APM called after version check: %s %v", name, args)
					return nil, nil
				},
			})
			if ExitCode(err) != ExitGeneral || !strings.Contains(ErrorMessage(err), "target "+tt.target) ||
				!strings.Contains(ErrorMessage(err), "sse-probe") || !strings.Contains(ErrorMessage(err), "sse transport") {
				t.Errorf("overwrite error = %v, want an SSE compatibility error naming %s and sse-probe", err, tt.target)
			}
			for path, want := range map[string]string{project.ManifestPath: manifest, configPath: tt.config} {
				if got, readErr := os.ReadFile(path); readErr != nil || string(got) != want {
					t.Errorf("%s changed: got %q (%v), want %q", path, got, readErr, want)
				}
			}
		})
	}
}

func TestApplyProjectSelectionRejectsPackageSSEBeforeReset(t *testing.T) {
	const packageManifest = `name: events-package
version: 1.0.0
dependencies:
  mcp:
    - name: package-events
      transport: sse
      registry: false
      url: https://example.invalid/events
`
	const server = `{"type":"sse","url":"https://example.invalid/events"}`
	const wrappedMCP = `{"mcpServers":{"package-events":` + server + `}}`
	const inlineMCP = `{"name":"events-plugin","mcpServers":{"package-events":` + server + `}}`
	plugin := CatalogEntry{Type: LibraryTypePlugin, Name: "events-plugin", Path: "events-plugin/.claude-plugin/plugin.json"}
	marketplace := CatalogEntry{
		Type: LibraryTypePlugin, Name: "fixtures/events-plugin", Category: "fixtures",
		Path: "events-plugin", Source: "git",
		Repository: "https://github.com/example/plugins.git", Ref: strings.Repeat("a", 40),
		MarketplaceFormat: PluginMarketplaceFormatClaude,
	}
	for _, tt := range []struct {
		label, sourceDir string
		entry            CatalogEntry
		selection        ProjectSelection
		files            map[string]string
		rootShadows      bool
		allowInstall     bool
		gitFiles         map[string]string
	}{
		{
			label:     "local plugin",
			entry:     plugin,
			sourceDir: "plugins/events-plugin",
			selection: ProjectSelection{Plugins: []string{"events-plugin"}},
		},
		{
			label:     "marketplace plugin",
			entry:     marketplace,
			sourceDir: "plugins/events-plugin",
			selection: ProjectSelection{Plugins: []string{"fixtures/events-plugin"}},
			gitFiles:  map[string]string{"events-plugin/apm.yml": packageManifest},
		},
		{
			label:     "local skill",
			entry:     CatalogEntry{Type: LibraryTypeSkill, Name: "events-skill", Path: "events-skill/SKILL.md"},
			sourceDir: "skills/events-skill",
			selection: ProjectSelection{Skills: []string{"events-skill"}},
		},
		{
			label:     "legacy manifest type",
			entry:     plugin,
			sourceDir: "plugins/events-plugin",
			selection: ProjectSelection{Plugins: []string{"events-plugin"}},
			files:     map[string]string{"apm.yml": strings.Replace(packageManifest, "transport: sse", "type: sse", 1)},
		},
		{
			label:       "root HTTP shadows manifest SSE",
			entry:       plugin,
			sourceDir:   "plugins/events-plugin",
			selection:   ProjectSelection{Plugins: []string{"events-plugin"}},
			rootShadows: true,
		},
		{
			label:     "native MCP file without apm.yml",
			entry:     plugin,
			sourceDir: "plugins/events-plugin",
			selection: ProjectSelection{Plugins: []string{"events-plugin"}},
			files:     map[string]string{".mcp.json": wrappedMCP},
		},
		{
			label:     "native MCP file with flat transport declaration treated as HTTP by APM",
			entry:     plugin,
			sourceDir: "plugins/events-plugin",
			selection: ProjectSelection{Plugins: []string{"events-plugin"}},
			files: map[string]string{
				".mcp.json": `{"package-events":{"transport":"sse","url":"https://example.invalid/events"}}`,
			},
			allowInstall: true,
		},
		{
			label:     "native .github/.mcp.json SSE rejected",
			entry:     plugin,
			sourceDir: "plugins/events-plugin",
			selection: ProjectSelection{Plugins: []string{"events-plugin"}},
			files: map[string]string{
				".github/.mcp.json": wrappedMCP,
			},
		},
		{
			label:     "malformed mcp.json falls back to valid HTTP .mcp.json",
			entry:     plugin,
			sourceDir: "plugins/events-plugin",
			selection: ProjectSelection{Plugins: []string{"events-plugin"}},
			files: map[string]string{
				"mcp.json":  "{not valid json",
				".mcp.json": `{"package-events":{"type":"http","url":"https://example.invalid/http"}}`,
			},
			allowInstall: true,
		},
		{
			label:     "authored apm.yml HTTP takes precedence over sidecar plugin JSON SSE",
			entry:     plugin,
			sourceDir: "plugins/events-plugin",
			selection: ProjectSelection{Plugins: []string{"events-plugin"}},
			files: map[string]string{
				"apm.yml":                    "name: events-plugin\nversion: 1.0.0\ndependencies:\n  mcp:\n    - name: package-events\n      registry: false\n      transport: http\n      url: https://example.invalid/http\n",
				".claude-plugin/plugin.json": inlineMCP,
			},
			allowInstall: true,
		},
		{
			label:     "native marketplace plugin inline MCP",
			entry:     marketplace,
			sourceDir: "plugins/events-plugin",
			selection: ProjectSelection{Plugins: []string{"fixtures/events-plugin"}},
			gitFiles:  map[string]string{"events-plugin/.claude-plugin/plugin.json": inlineMCP},
		},
		{
			label:     "native root plugin manifest inline MCP",
			entry:     CatalogEntry{Type: LibraryTypePlugin, Name: "events-plugin", Path: "events-plugin/plugin.json"},
			sourceDir: "plugins/events-plugin",
			selection: ProjectSelection{Plugins: []string{"events-plugin"}},
			files:     map[string]string{"plugin.json": inlineMCP},
		},
		{
			label:       "root HTTP shadows native inline SSE",
			entry:       plugin,
			sourceDir:   "plugins/events-plugin",
			selection:   ProjectSelection{Plugins: []string{"events-plugin"}},
			files:       map[string]string{".claude-plugin/plugin.json": inlineMCP},
			rootShadows: true,
		},
		{
			label:     "native mcp.json takes precedence over .mcp.json",
			entry:     plugin,
			sourceDir: "plugins/events-plugin",
			selection: ProjectSelection{Plugins: []string{"events-plugin"}},
			files: map[string]string{
				"mcp.json":  wrappedMCP,
				".mcp.json": `{"package-events":{"type":"http","url":"https://example.invalid/http"}}`,
			},
		},
		{
			label:     "inline map bypasses native default",
			entry:     plugin,
			sourceDir: "plugins/events-plugin",
			selection: ProjectSelection{Plugins: []string{"events-plugin"}},
			files: map[string]string{
				".mcp.json":                  wrappedMCP,
				".claude-plugin/plugin.json": `{"name":"events-plugin","mcpServers":{}}`,
			},
			allowInstall: true,
		},
		{
			label:        "skill without a plugin marker does not load native MCP",
			entry:        CatalogEntry{Type: LibraryTypeSkill, Name: "events-skill", Path: "events-skill/SKILL.md"},
			sourceDir:    "skills/events-skill",
			selection:    ProjectSelection{Skills: []string{"events-skill"}},
			files:        map[string]string{".mcp.json": wrappedMCP},
			allowInstall: true,
		},
	} {
		t.Run(tt.label, func(t *testing.T) {
			entries := []CatalogEntry{tt.entry}
			if tt.rootShadows {
				entries = append(entries, CatalogEntry{Type: LibraryTypeMCP, Name: "package-events", Transport: "http", URL: "https://example.invalid/http"})
				tt.selection.MCPs = []string{"package-events"}
			}
			library := overwriteTestLibrary(t, entries)
			if tt.gitFiles == nil {
				source := filepath.Join(library, tt.sourceDir)
				if tt.files == nil {
					writeOverwriteFile(t, filepath.Join(source, "apm.yml"), []byte(packageManifest), 0644)
				} else {
					if err := os.Remove(filepath.Join(source, "apm.yml")); err != nil && !os.IsNotExist(err) {
						t.Fatal(err)
					}
					for name, contents := range tt.files {
						writeOverwriteFile(t, filepath.Join(source, name), []byte(contents), 0644)
					}
				}
			}
			const manifest = "name: example\nversion: 1.0.0\ntargets: [claude, codex]\n"
			const sentinel = "[mcp_servers.sentinel]\ncommand = \"/bin/true\"\n"
			project := overwriteTestProject(t, []byte(manifest))
			configPath := filepath.Join(project.Root, ".codex", "config.toml")
			writeOverwriteFile(t, configPath, []byte(sentinel), 0600)
			const reachedInstall = "APM install reached after SSE validation"
			allowInstall := tt.rootShadows || tt.allowInstall
			runner := func(name string, args ...string) ([]byte, error) {
				if tt.gitFiles != nil {
					if out, ok, err := overwriteGitRunner(t, tt.gitFiles, name, args...); ok {
						return out, err
					}
				}
				if name == "apm" && len(args) == 1 && args[0] == "--version" {
					return []byte("apm 1.0.2\n"), nil
				}
				if name == "apm" && len(args) > 0 && args[0] == "audit" {
					return []byte(`{"schema_version":1,"passed":true,"complete":true,"checks":[],"summary":{"total":0,"passed":0,"failed":0,"warned":0,"not_run":0},"policy":{}}`), nil
				}
				if allowInstall && name == "apm" && len(args) > 0 && args[0] == "install" {
					return []byte(reachedInstall), os.ErrPermission
				}
				t.Errorf("APM called after version check: %s %v", name, args)
				return nil, nil
			}
			err := ApplyProjectSelection(ProjectSelectionOptions{
				Project: project, LibraryPath: library,
				Selection: tt.selection,
				Runner:    runner,
			})
			message := ErrorMessage(err)
			if allowInstall {
				if !strings.Contains(message, reachedInstall) {
					t.Errorf("overwrite error = %v, want APM install to run after SSE preflight", err)
				}
				return
			}
			if ExitCode(err) != ExitGeneral || !strings.Contains(message, "target codex") ||
				!strings.Contains(message, "package-events") || !strings.Contains(message, "sse transport") {
				t.Errorf("overwrite error = %v, want an SSE compatibility error naming codex and package-events", err)
			}
			for path, want := range map[string]string{project.ManifestPath: manifest, configPath: sentinel} {
				if got, readErr := os.ReadFile(path); readErr != nil || string(got) != want {
					t.Errorf("%s changed: got %q (%v), want %q", path, got, readErr, want)
				}
			}
		})
	}
}

// overwriteGitRunner answers the git invocations openGitSnapshotWithOptions
// and gitSnapshot.checkoutTo issue, serving files from an in-memory tree
// keyed by repository-relative path. ok is false for non-git calls.
func overwriteGitRunner(t *testing.T, files map[string]string, name string, args ...string) ([]byte, bool, error) {
	t.Helper()
	if name != "git" || len(args) < 1 {
		return nil, false, nil
	}
	// Commands may carry a leading "-C <dir>" or "--git-dir=... --work-tree=..."
	// prefix; locate the subcommand token instead of assuming a fixed index.
	sub := -1
	for i, a := range args {
		switch a {
		case "ls-remote", "init", "remote", "fetch", "checkout", "rev-parse", "ls-tree", "show", "cat-file":
			sub = i
		}
	}
	if sub < 0 {
		t.Errorf("unexpected git call: %v", args)
		return nil, true, errors.New("unexpected git call")
	}
	switch args[sub] {
	case "ls-remote":
		return []byte(strings.Repeat("a", 40) + "\tHEAD\n"), true, nil
	case "init", "remote", "fetch":
		return nil, true, nil
	case "checkout":
		// checkoutTo passes --git-dir=... --work-tree=<dest> before -c.
		for _, a := range args {
			if strings.HasPrefix(a, "--work-tree=") {
				dest := strings.TrimPrefix(a, "--work-tree=")
				for rel, body := range files {
					p := filepath.Join(dest, filepath.FromSlash(rel))
					if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		return nil, true, nil
	case "rev-parse":
		return []byte(strings.Repeat("a", 40) + "\n"), true, nil
	case "ls-tree":
		var out strings.Builder
		for rel := range files {
			fmt.Fprintf(&out, "100644 blob %s\t%s\n", strings.Repeat("b", 40), rel)
		}
		return []byte(out.String()), true, nil
	case "show":
		if sub+1 < len(args) {
			if idx := strings.Index(args[sub+1], ":"); idx >= 0 {
				if body, ok := files[args[sub+1][idx+1:]]; ok {
					return []byte(body), true, nil
				}
			}
		}
		return nil, true, errors.New("unknown file")
	case "cat-file":
		return []byte("1\n"), true, nil
	}
	t.Errorf("unexpected git call: %v", args)
	return nil, true, errors.New("unexpected git call")
}

func TestClearOverwriteDirectoryUnlinksSymlinkWithoutFollowing(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "keep")
	if err := os.WriteFile(outside, []byte("sentinel"), 0600); err != nil {
		t.Fatal(err)
	}
	ns := filepath.Join(root, "namespace")
	if err := os.Mkdir(ns, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(ns, "external")
	if err := os.Symlink(filepath.Dir(outside), link); err != nil {
		t.Fatal(err)
	}
	if err := clearOverwriteDirectory(ns); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("link remains: %v", err)
	}
	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "sentinel" {
		t.Fatalf("outside sentinel changed: %q, %v", data, err)
	}
}
func TestClearManagedContextSectionPreservesOutsideBytes(t *testing.T) {
	before := []byte("authored prefix\n<!-- apm:start -->\nold generated\n<!-- apm:end -->\nauthored suffix\n")
	got, err := clearManagedContextSection(before, "<!-- apm:start -->", "<!-- apm:end -->")
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("authored prefix\n<!-- apm:start -->\n<!-- apm:end -->\nauthored suffix\n")
	if string(got) != string(want) {
		t.Fatalf("managed section result = %q, want %q", got, want)
	}
	for _, malformed := range [][]byte{
		[]byte("<!-- apm:start -->\nmissing end"),
		[]byte("<!-- apm:start -->\na\n<!-- apm:end -->\n<!-- apm:end -->"),
		[]byte("<!-- apm:end -->\n<!-- apm:start -->"),
	} {
		if _, err := clearManagedContextSection(malformed, "<!-- apm:start -->", "<!-- apm:end -->"); err == nil {
			t.Fatalf("clearManagedContextSection(%q) succeeded, want malformed marker error", malformed)
		}
	}
}
func TestPrepareConfigResetsRejectsMalformedNamespaces(t *testing.T) {
	t.Setenv("PI_MCP_CONFIG_MODE", "")
	tests := []struct{ name, path, contents string }{
		{name: "MCP namespace must be object", path: ".mcp.json", contents: `{"mcpServers":[]}`},
		{name: "Copilot enabled plugins must contain booleans", path: ".github/copilot/settings.json", contents: `{"enabledPlugins":{"plugin@apm":"false"}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, test.path)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(test.contents), 0600); err != nil {
				t.Fatal(err)
			}
			if err := (&projectOverwritePlan{root: root}).prepareConfigResets(ProjectSelectionOptions{}, APMManifest{}); err == nil {
				t.Fatal("prepareConfigResets succeeded for malformed namespace")
			}
		})
	}
}

func TestPrepareConfigResetsCopilotEnabledPluginsAsObject(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".github", "copilot", "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	before := `{"enabledPlugins":{"plugin@apm":true},"other":7}`
	if err := os.WriteFile(path, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	plan := &projectOverwritePlan{root: root}
	if err := plan.prepareConfigResets(ProjectSelectionOptions{}, APMManifest{}); err != nil {
		t.Fatal(err)
	}
	if len(plan.files) != 1 {
		t.Fatalf("reset files = %d, want one Copilot settings file", len(plan.files))
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(plan.files[0].after, &result); err != nil {
		t.Fatal(err)
	}
	var plugins map[string]bool
	if err := json.Unmarshal(result["enabledPlugins"], &plugins); err != nil {
		t.Fatalf("enabledPlugins = %s, want an object", result["enabledPlugins"])
	}
	if len(plugins) != 0 || string(result["other"]) != "7" {
		t.Fatalf("reset settings = %s, want empty enabledPlugins and preserved other value", plan.files[0].after)
	}
}

func TestCheckOverwritePathCanonicalLibraryAndSelectedSource(t *testing.T) {
	root := t.TempDir()
	namespace := filepath.Join(root, ".agents", "skills")
	if err := os.MkdirAll(namespace, 0700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(namespace, "selected", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(source), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("selected"), 0600); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(root, "library-link")
	if err := os.Symlink(filepath.Join(root, ".agents"), link); err != nil {
		t.Fatal(err)
	}
	if err := checkOverwritePath(root, namespace, link, ProjectSelection{}, nil); err == nil {
		t.Fatal("canonical Library overlap was accepted")
	}
	if err := checkOverwritePath(root, namespace, filepath.Join(root, "other-library"), ProjectSelection{}, []APMDependency{{Local: source}}); err == nil {
		t.Fatal("selected source outside Library was accepted")
	}
}

func TestOverwriteDirectorySnapshotDetectsConcurrentChanges(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "namespace")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	before, err := snapshotOverwriteDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manual.md"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	after, err := snapshotOverwriteDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	if before.existed != after.existed || string(before.before) == string(after.before) {
		t.Fatal("directory snapshot did not detect concurrent addition")
	}
}
func TestPrepareConfigResetsUsesPiExclusiveModeSemantics(t *testing.T) {
	t.Setenv("PI_MCP_CONFIG_MODE", " EXCLUSIVE ")
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".pi"), 0700); err != nil {
		t.Fatal(err)
	}
	err := (&projectOverwritePlan{root: root}).prepareConfigResets(ProjectSelectionOptions{}, APMManifest{})
	if err == nil || !strings.Contains(err.Error(), "requires Pi project MCP configuration") {
		t.Fatalf("exclusive mode error = %v", err)
	}
}

// TestApplyProjectSelectionRemovesSymlinkedManagedExtension covers the
// default install form: ledger-tracked extensions are symlinks, and the
// reset must remove them instead of refusing the symlink as a writable MCP
// configuration.
func TestApplyProjectSelectionRemovesSymlinkedManagedExtension(t *testing.T) {
	t.Parallel()

	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "chosen-server", Transport: "stdio", Command: "/usr/bin/true", Args: []string{"chosen"}},
	})
	project := overwriteTestProject(t, []byte(`name: pi-overwrite-symlink
version: 0.1.0
targets: [pi]
dependencies:
  apm: []
  mcp:
    - name: old-server
      transport: stdio
      command: /old
`))
	piMCP := filepath.Join(project.Root, ".pi", "mcp.json")
	writeOverwriteJSON(t, piMCP, map[string]any{"mcpServers": map[string]any{"stale-server": map[string]any{"command": "/stale"}}})
	manualExt := filepath.Join(project.Root, ".pi", "extensions", "manual.ts")
	writeOverwriteFile(t, manualExt, []byte("// hand-authored extension"), 0644)
	target := filepath.Join(project.Root, ".agents", "skills", "x", "managed.ts")
	writeOverwriteFile(t, target, []byte("// managed extension"), 0644)
	managedExt := filepath.Join(project.Root, ".pi", "extensions", "managed.ts")
	if err := os.Symlink(target, managedExt); err != nil {
		t.Fatal(err)
	}
	writeOverwriteJSON(t, filepath.Join(project.Root, ".pi", ".instill-extensions.json"), map[string]any{
		"entries": []map[string]any{{"path": ".pi/extensions/managed.ts", "target": ".agents/skills/x/managed.ts"}},
	})
	manualBefore, err := os.ReadFile(manualExt)
	if err != nil {
		t.Fatal(err)
	}

	runner := ahq12NewRunner(t, project.Root, library)
	var output strings.Builder
	err = ApplyProjectSelection(ProjectSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Selection:   ProjectSelection{MCPs: []string{"chosen-server"}},
		Runner:      runner.Run,
		Stdout:      &output,
	})
	if err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v, want symlinked managed extension reset to succeed", err)
	}
	data, readErr := os.ReadFile(piMCP)
	if readErr == nil && strings.Contains(string(data), "stale-server") {
		t.Fatalf(".pi/mcp.json = %q, want stale-server reset", data)
	}
	manualAfter, err := os.ReadFile(manualExt)
	if err != nil || string(manualAfter) != string(manualBefore) {
		t.Fatalf("unmanaged extension changed: got %q (%v), want %q", manualAfter, err, manualBefore)
	}
	if _, err := os.Lstat(managedExt); !os.IsNotExist(err) {
		t.Fatalf("managed extension symlink %s still present (stat err = %v), want ledger-tracked symlink wiped", managedExt, err)
	}
}

func TestApplyProjectSelectionRootGitPluginSSEPreflight(t *testing.T) {
	// A root-level git plugin has catalog Path "." and therefore dependency
	// Path "" (remotePackageGitPath maps "." to ""). The SSE preflight must
	// scan the ephemeral checkout root instead of rejecting the empty path.
	const sseManifest = `name: root-events
version: 1.0.0
dependencies:
  mcp:
    - name: root-events-server
      transport: sse
      registry: false
      url: https://example.invalid/events
`
	const httpManifest = `name: root-events
version: 1.0.0
dependencies:
  mcp:
    - name: root-events-server
      transport: http
      registry: false
      url: https://example.invalid/http
`
	entry := CatalogEntry{
		Type: LibraryTypePlugin, Name: "fixtures/root-events", Category: "fixtures",
		Path: ".", Source: "git",
		Repository: "https://github.com/example/root-plugins.git", Ref: strings.Repeat("a", 40),
		MarketplaceFormat: PluginMarketplaceFormatClaude,
	}
	for _, tt := range []struct {
		label    string
		gitFiles map[string]string
		wantSSE  bool
	}{
		{
			label:    "root package with SSE declaration is rejected",
			gitFiles: map[string]string{"apm.yml": sseManifest},
			wantSSE:  true,
		},
		{
			label:    "root package without SSE passes preflight",
			gitFiles: map[string]string{"apm.yml": httpManifest},
		},
	} {
		t.Run(tt.label, func(t *testing.T) {
			library := overwriteTestLibrary(t, []CatalogEntry{entry})
			const manifest = "name: example\nversion: 1.0.0\ntargets: [claude, codex]\n"
			const sentinel = "[mcp_servers.sentinel]\ncommand = \"/bin/true\"\n"
			project := overwriteTestProject(t, []byte(manifest))
			configPath := filepath.Join(project.Root, ".codex", "config.toml")
			writeOverwriteFile(t, configPath, []byte(sentinel), 0600)
			const reachedInstall = "APM install reached after SSE validation"
			runner := func(name string, args ...string) ([]byte, error) {
				if out, ok, err := overwriteGitRunner(t, tt.gitFiles, name, args...); ok {
					return out, err
				}
				if name == "apm" && len(args) == 1 && args[0] == "--version" {
					return []byte("apm 1.0.2\n"), nil
				}
				if name == "apm" && len(args) > 0 && args[0] == "audit" {
					return []byte(`{"schema_version":1,"passed":true,"complete":true,"checks":[],"summary":{"total":0,"passed":0,"failed":0,"warned":0,"not_run":0},"policy":{}}`), nil
				}
				if !tt.wantSSE && name == "apm" && len(args) > 0 && args[0] == "install" {
					return []byte(reachedInstall), os.ErrPermission
				}
				t.Errorf("APM called after version check: %s %v", name, args)
				return nil, nil
			}
			err := ApplyProjectSelection(ProjectSelectionOptions{
				Project: project, LibraryPath: library,
				Selection: ProjectSelection{Plugins: []string{"fixtures/root-events"}},
				Runner:    runner,
			})
			message := ErrorMessage(err)
			if tt.wantSSE {
				if ExitCode(err) != ExitGeneral || !strings.Contains(message, "target codex") ||
					!strings.Contains(message, "root-events-server") || !strings.Contains(message, "sse transport") {
					t.Errorf("overwrite error = %v, want an SSE compatibility error naming codex and root-events-server", err)
				}
				if got, readErr := os.ReadFile(configPath); readErr != nil || string(got) != sentinel {
					t.Errorf("%s changed: got %q (%v), want %q", configPath, got, readErr, sentinel)
				}
				return
			}
			if !strings.Contains(message, reachedInstall) {
				t.Errorf("overwrite error = %v, want APM install to run after SSE preflight", err)
			}
		})
	}
}

func TestOverwriteAPMTargetsKeepsResetMappingSeparate(t *testing.T) {
	if got := strings.Join(overwriteAPMTargets([]string{"pi", "claude"}), ","); got != "agent-skills,claude" {
		t.Fatalf("overwriteAPMTargets = %v", got)
	}
	if got := strings.Join(overwriteAPMTargets([]string{"omp", "pi"}), ","); got != "agent-skills" {
		t.Fatalf("overwriteAPMTargets omp/pi = %v", got)
	}
}

func TestPrepareProjectOverwritePreservesPiAndOMPActiveFlags(t *testing.T) {
	for _, tc := range []struct {
		name     string
		manifest string
		pi, omp  bool
	}{
		{name: "pi only", manifest: "name: p\nversion: 1.0.0\ntargets: [pi]\ndependencies: {apm: [], mcp: []}\n", pi: true},
		{name: "omp and pi", manifest: "name: p\nversion: 1.0.0\ntargets: [pi]\nx-instill:\n  targets: [omp]\ndependencies: {apm: [], mcp: []}\n", pi: true, omp: true},
		{name: "claude only", manifest: "name: p\nversion: 1.0.0\ntargets: [claude]\ndependencies: {apm: [], mcp: []}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			manifestPath := filepath.Join(root, "apm.yml")
			if err := os.WriteFile(manifestPath, []byte(tc.manifest), 0600); err != nil {
				t.Fatal(err)
			}
			document, err := loadManifestDocument(manifestPath)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := prepareProjectOverwrite(ProjectSelectionOptions{Project: Project{Root: root, ManifestPath: manifestPath}}, document.projection, nil, document)
			if err != nil {
				t.Fatal(err)
			}
			if plan.piActive != tc.pi || plan.ompActive != tc.omp {
				t.Fatalf("piActive=%v ompActive=%v, want %v/%v", plan.piActive, plan.ompActive, tc.pi, tc.omp)
			}
			if !slices.Contains(plan.resolvedTargets, "agent-skills") && (tc.pi || tc.omp) {
				t.Fatalf("resolvedTargets = %v, want agent-skills reset namespace", plan.resolvedTargets)
			}
		})
	}
}

func TestPreparePiOMPResetsClaudeOnlyIsolation(t *testing.T) {
	root := t.TempDir()
	writeOverwriteJSON(t, filepath.Join(root, ".pi", "mcp.json"), map[string]any{"mcpServers": map[string]any{"hand-pi": map[string]any{"command": "echo"}}})
	writeOverwriteJSON(t, filepath.Join(root, ".omp", "mcp.json"), map[string]any{"mcpServers": map[string]any{"hand": map[string]any{"command": "echo"}}})
	writeOverwriteJSON(t, filepath.Join(root, ".pi", "mcp-adapter.json"), map[string]any{"legacy": true})
	writeOverwriteJSON(t, filepath.Join(root, ".omp", ".instill-hooks.json"), map[string]any{"unledgered": true})
	plan := &projectOverwritePlan{root: root}
	if err := plan.preparePiOMPResets(ProjectSelectionOptions{}, APMManifest{}); err != nil {
		t.Fatal(err)
	}
	if len(plan.files) != 0 {
		t.Fatalf("Claude-only plan touched %d files, want 0: %+v", len(plan.files), plan.files)
	}
}

func TestPrepareOMPMCPResetPreservesHandManaged(t *testing.T) {
	root := t.TempDir()
	writeOverwriteJSON(t, filepath.Join(root, ".omp", "mcp.json"), map[string]any{
		"$schema":         "https://example.invalid/omp-mcp.schema.json",
		"disabledServers": []string{"keep-disabled"},
		"mcpServers": map[string]any{
			"hand-server": map[string]any{"command": "echo", "args": []string{"hi"}},
			"managed":     map[string]any{"command": "/old"},
		},
	})
	writeOverwriteJSON(t, filepath.Join(root, ".omp", ".instill-mcp.json"), map[string]any{"servers": []string{"managed"}})
	plan := &projectOverwritePlan{root: root, ompActive: true}
	if err := plan.preparePiOMPResets(ProjectSelectionOptions{}, APMManifest{}); err != nil {
		t.Fatal(err)
	}
	var mcpFile, ledgerFile *overwriteFile
	for i := range plan.files {
		if strings.HasSuffix(plan.files[i].path, ".omp/mcp.json") || strings.HasSuffix(plan.files[i].path, ".omp"+string(filepath.Separator)+"mcp.json") {
			mcpFile = &plan.files[i]
		}
		if strings.HasSuffix(plan.files[i].path, ".instill-mcp.json") {
			ledgerFile = &plan.files[i]
		}
	}
	if mcpFile == nil || mcpFile.remove {
		t.Fatalf("mcp file = %+v, want rewritten preserving hand-managed", mcpFile)
	}
	var doc map[string]any
	if err := json.Unmarshal(mcpFile.after, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["disabledServers"] == nil || doc["$schema"] == nil {
		t.Fatalf("top-level keys lost: %s", mcpFile.after)
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	if _, ok := servers["hand-server"]; !ok {
		t.Fatalf("hand-server lost: %s", mcpFile.after)
	}
	if _, ok := servers["managed"]; ok {
		t.Fatalf("managed server not reset: %s", mcpFile.after)
	}
	if ledgerFile == nil || !ledgerFile.remove {
		t.Fatalf("ledger file = %+v, want removal", ledgerFile)
	}
}

func TestPrepareOMPMCPResetRemovesFileWhenEmpty(t *testing.T) {
	root := t.TempDir()
	writeOverwriteJSON(t, filepath.Join(root, ".omp", "mcp.json"), map[string]any{"mcpServers": map[string]any{"managed": map[string]any{"command": "/old"}}})
	writeOverwriteJSON(t, filepath.Join(root, ".omp", ".instill-mcp.json"), map[string]any{"servers": []string{"managed"}})
	plan := &projectOverwritePlan{root: root, ompActive: true}
	if err := plan.preparePiOMPResets(ProjectSelectionOptions{}, APMManifest{}); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range plan.files {
		if strings.HasSuffix(f.path, "mcp.json") && !strings.HasSuffix(f.path, ".instill-mcp.json") && f.remove {
			found = true
		}
	}
	if !found {
		t.Fatalf("plan = %+v, want .omp/mcp.json removal when empty", plan.files)
	}
}

func TestPrepareOMPMCPResetValidatesBeforeReset(t *testing.T) {
	for _, tc := range []struct{ name, data string }{
		{"malformed", "{"},
		{"non-object servers", `{"mcpServers": []}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			requireNoError(t, os.MkdirAll(filepath.Join(root, ".omp"), 0o755))
			requireNoError(t, os.WriteFile(filepath.Join(root, ".omp", "mcp.json"), []byte(tc.data), 0o644))
			plan := &projectOverwritePlan{root: root, ompActive: true}
			if err := plan.preparePiOMPResets(ProjectSelectionOptions{}, APMManifest{}); err == nil {
				t.Fatalf("preparePiOMPResets() = nil, want validation error for %s", tc.data)
			}
		})
	}
}

func TestPrepareOMPMCPResetKeepsSchemaWhenOnlyKeyRemains(t *testing.T) {
	root := t.TempDir()
	writeOverwriteJSON(t, filepath.Join(root, ".omp", "mcp.json"), map[string]any{
		"$schema":    ompMCPSchema,
		"mcpServers": map[string]any{"managed": map[string]any{"command": "/old"}},
	})
	writeOverwriteJSON(t, filepath.Join(root, ".omp", ".instill-mcp.json"), map[string]any{"servers": []string{"managed"}})
	plan := &projectOverwritePlan{root: root, ompActive: true}
	if err := plan.preparePiOMPResets(ProjectSelectionOptions{}, APMManifest{}); err != nil {
		t.Fatal(err)
	}
	for _, f := range plan.files {
		if strings.HasSuffix(f.path, ".omp"+string(filepath.Separator)+"mcp.json") {
			// Only the generated $schema remains: removal matches
			// ReconcileOMPMCP, which deletes the file in this case.
			if !f.remove {
				t.Fatalf("mcp file kept, want removal when only generated $schema remains: %+v", f)
			}
			return
		}
	}
	t.Fatalf("no .omp/mcp.json reset planned: %+v", plan.files)
}

func TestPrepareOMPMCPResetKeepsCustomSchemaWhenOnlyKeyRemains(t *testing.T) {
	root := t.TempDir()
	writeOverwriteJSON(t, filepath.Join(root, ".omp", "mcp.json"), map[string]any{
		"$schema":    "https://example.invalid/custom.schema.json",
		"mcpServers": map[string]any{"managed": map[string]any{"command": "/old"}},
	})
	writeOverwriteJSON(t, filepath.Join(root, ".omp", ".instill-mcp.json"), map[string]any{"servers": []string{"managed"}})
	plan := &projectOverwritePlan{root: root, ompActive: true}
	if err := plan.preparePiOMPResets(ProjectSelectionOptions{}, APMManifest{}); err != nil {
		t.Fatal(err)
	}
	for _, f := range plan.files {
		if strings.HasSuffix(f.path, ".omp"+string(filepath.Separator)+"mcp.json") {
			if f.remove {
				t.Fatalf("mcp file removal planned, want custom $schema preserved: %+v", f)
			}
			var doc map[string]any
			if err := json.Unmarshal(f.after, &doc); err != nil {
				t.Fatal(err)
			}
			if doc["$schema"] != "https://example.invalid/custom.schema.json" {
				t.Fatalf("custom $schema lost: %s", f.after)
			}
			return
		}
	}
	t.Fatalf("no .omp/mcp.json reset planned: %+v", plan.files)
}

func TestPrepareExtensionLedgerResetsPreservesGeneratedAndUnledgered(t *testing.T) {
	root := t.TempDir()
	writeOverwriteFile(t, filepath.Join(root, ".pi", "extensions", "instill-sync.ts"), []byte("generated"), 0644)
	writeOverwriteJSON(t, filepath.Join(root, ".pi", ".instill-hooks.json"), map[string]any{"unledgered": true})
	writeOverwriteJSON(t, filepath.Join(root, ".pi", ".instill-extensions.json"), map[string]any{
		"entries": []map[string]any{{"path": ".pi/extensions/instill-sync.ts", "target": ""}},
	})
	plan := &projectOverwritePlan{root: root, piActive: true}
	if err := plan.preparePiOMPResets(ProjectSelectionOptions{}, APMManifest{}); err != nil {
		t.Fatal(err)
	}
	for _, f := range plan.files {
		if strings.Contains(f.path, "instill-sync") || strings.Contains(f.path, ".instill-hooks") {
			t.Fatalf("preserved file scheduled for reset: %s", f.path)
		}
	}
}

func TestComputeOverwritePreviewPlanIncludesDroppedDepsAndCodex(t *testing.T) {
	root := t.TempDir()
	// Files execution would actually reset; nonexistent paths must not
	// appear in the 1:1 preview.
	requireNoError(t, os.MkdirAll(filepath.Join(root, ".codex"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(root, ".codex", "config.toml"), []byte("[mcp_servers]\n"), 0o644))
	requireNoError(t, os.MkdirAll(filepath.Join(root, ".pi"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(root, ".pi", "mcp.json"), []byte("{}\n"), 0o644))
	requireNoError(t, os.MkdirAll(filepath.Join(root, ".omp"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(root, ".omp", "mcp.json"), []byte("{\"mcpServers\":{\"managed\":{\"command\":\"/old\"}}}\n"), 0o644))
	requireNoError(t, os.WriteFile(filepath.Join(root, ".omp", ".instill-mcp.json"), []byte("{\"servers\":[\"managed\"]}\n"), 0o644))
	manifestPath := filepath.Join(root, "apm.yml")
	writeAPMManifestForTest(t, manifestPath, APMManifest{
		Targets:      []string{"pi"},
		Dependencies: APMDependencies{APM: []APMDependency{{Local: "./local-unmanaged"}, {Local: "$LIBRARY/skills/docker"}}},
		XInstill:     &XInstillManifest{Targets: []string{"omp"}},
	})
	document, err := loadManifestDocument(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	// Final selection keeps only the Library-backed dep; the unmanaged
	// local is dropped, the retained dep is not.
	desired := []APMDependency{{Local: "$LIBRARY/skills/docker"}}
	plan, err := computeOverwritePreviewPlan(ProjectSelectionOptions{Project: Project{Root: root, ManifestPath: manifestPath}, LibraryPath: filepath.Join(root, "library")}, document, desired, nil, nil, nil, ProjectSelection{Skills: []string{"docker"}})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Join(plan.lines(), "\n")
	for _, want := range []string{"./local-unmanaged", ".codex/config.toml", "pi -> agent-skills", "omp -> agent-skills", ".omp/mcp.json", ".pi/mcp.json"} {
		if !strings.Contains(lines, want) {
			t.Fatalf("preview missing %q:\n%s", want, lines)
		}
	}
	if strings.Contains(lines, "$LIBRARY") {
		t.Fatalf("preview wrongly drops retained dep:\n%s", lines)
	}
}

func TestComputeOverwritePreviewPlanDroppedDepsMirrorReplaceAPM(t *testing.T) {
	root := t.TempDir()
	manifestPath := filepath.Join(root, "apm.yml")
	requireNoError(t, os.WriteFile(manifestPath, []byte(`name: preview
targets: [claude]
dependencies:
  apm:
    - git: https://github.com/example/kept.git
      path: plugins/kept
    - git: https://github.com/example/dropped.git
      path: plugins/dropped
    - id: example
`), 0o644))
	document, err := loadManifestDocument(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	desired := []APMDependency{{Git: &GitDependency{Repository: "https://github.com/example/kept.git", Path: "plugins/kept"}}}
	plan, err := computeOverwritePreviewPlan(ProjectSelectionOptions{Project: Project{Root: root, ManifestPath: manifestPath}}, document, desired, nil, nil, nil, ProjectSelection{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"https://github.com/example/dropped.git", "example"} {
		if !strings.Contains(strings.Join(plan.lines(), "\n"), want) {
			t.Fatalf("preview missing dropped %q:\n%s", want, plan.lines())
		}
	}
	if strings.Contains(strings.Join(plan.lines(), "\n"), "https://github.com/example/kept.git") {
		t.Fatalf("preview wrongly drops retained Git dep:\n%s", plan.lines())
	}
}

func TestComputeOverwritePreviewPlanIncludesInstructionRemovals(t *testing.T) {
	root := t.TempDir()
	manifestPath := filepath.Join(root, "apm.yml")
	writeAPMManifestForTest(t, manifestPath, APMManifest{Targets: []string{"claude"}, Dependencies: APMDependencies{APM: []APMDependency{}}})
	document, err := loadManifestDocument(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	writeOverwriteFile(t, filepath.Join(root, ".apm", "instructions", "stale.instructions.md"), []byte("stale"), 0644)
	writeOverwriteFile(t, filepath.Join(root, ".apm", "instructions", "kept.instructions.md"), []byte("kept"), 0644)
	plan, err := computeOverwritePreviewPlan(ProjectSelectionOptions{Project: Project{Root: root, ManifestPath: manifestPath}}, document, nil, nil, nil, nil, ProjectSelection{Instructions: []string{"kept"}})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Join(plan.lines(), "\n")
	if !strings.Contains(lines, ".apm/instructions/stale.instructions.md") {
		t.Fatalf("preview missing deselected instruction removal:\n%s", lines)
	}
	if strings.Contains(lines, ".apm/instructions/kept.instructions.md") {
		t.Fatalf("preview wrongly lists retained instruction:\n%s", lines)
	}
}

func TestComputeOverwritePreviewPlanDuplicateScalarDropped(t *testing.T) {
	root := t.TempDir()
	manifestPath := filepath.Join(root, "apm.yml")
	requireNoError(t, os.WriteFile(manifestPath, []byte("name: dup\ntargets: [claude]\ndependencies:\n  apm:\n    - $LIBRARY/skills/docker\n    - $LIBRARY/skills/docker\n"), 0o644))
	document, err := loadManifestDocument(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := computeOverwritePreviewPlan(ProjectSelectionOptions{Project: Project{Root: root, ManifestPath: manifestPath}}, document, []APMDependency{{Local: "$LIBRARY/skills/docker"}}, nil, nil, nil, ProjectSelection{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.DroppedDeps) != 1 || plan.DroppedDeps[0] != "$LIBRARY/skills/docker" {
		t.Fatalf("DroppedDeps = %v, want exactly one duplicate scalar", plan.DroppedDeps)
	}
}

func TestComputeOverwritePreviewPlanSurfacesError(t *testing.T) {
	root := t.TempDir()
	manifestPath := filepath.Join(root, "apm.yml")
	requireNoError(t, os.WriteFile(manifestPath, []byte("name: bad\ntargets: [intellij]\ndependencies: {apm: []}\n"), 0o644))
	document, err := loadManifestDocument(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := computeOverwritePreviewPlan(ProjectSelectionOptions{Project: Project{Root: root, ManifestPath: manifestPath}}, document, nil, nil, nil, nil, ProjectSelection{}); err == nil {
		t.Fatal("preview succeeded for unsupported target, want error surfaced")
	}
}

func TestPreparePiOMPResetsIncludesStaleLedgerRemoval(t *testing.T) {
	root := t.TempDir()
	writeOverwriteFile(t, filepath.Join(root, ".omp", "extensions", "stale.ts"), []byte("stale"), 0644)
	writeOverwriteJSON(t, filepath.Join(root, ".omp", ".instill-extensions.json"), map[string]any{
		"entries": []map[string]any{{"path": ".omp/extensions/stale.ts", "target": ".agents/skills/x/stale.ts"}},
	})
	plan := &projectOverwritePlan{root: root, ompActive: true}
	if err := plan.preparePiOMPResets(ProjectSelectionOptions{}, APMManifest{}); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range plan.files {
		if strings.HasSuffix(f.path, ".instill-extensions.json") && f.remove {
			found = true
		}
	}
	if !found {
		t.Fatalf("plan missing stale ledger removal: %+v", plan.files)
	}
}

func TestPreparePiOMPResetsRejectsRetainedOMPCollision(t *testing.T) {
	root := t.TempDir()
	writeOverwriteJSON(t, filepath.Join(root, ".omp", "mcp.json"), map[string]any{
		"mcpServers": map[string]any{"chosen-server": false},
	})
	plan := &projectOverwritePlan{root: root, ompActive: true}
	manifest := APMManifest{
		Targets:  []string{"agent-skills"},
		XInstill: &XInstillManifest{Targets: []string{"omp"}},
		Dependencies: APMDependencies{MCP: []MCPDependency{{
			Name: "chosen-server", Transport: "stdio", Command: "/usr/bin/true",
			Registry: false,
		}}},
	}
	if err := plan.preparePiOMPResets(ProjectSelectionOptions{}, manifest); err == nil {
		t.Fatal("preparePiOMPResets succeeded for non-object retained collision")
	}
}

func TestHookConflictCheckEmptyHooksNotConflict(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "pkg")
	requireNoError(t, os.MkdirAll(filepath.Join(pkg, "hooks"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(pkg, "hooks", "hooks.json"), []byte(`{"hooks":{}}`), 0o644))
	if packageProducesDeclarativeHooks(pkg) {
		t.Fatal("empty hooks object reported as declarative hooks")
	}
}

func TestHookConflictCheckNativeExtensionSuppresses(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "pkg")
	requireNoError(t, os.MkdirAll(filepath.Join(pkg, "extensions"), 0o755))
	requireNoError(t, os.MkdirAll(filepath.Join(pkg, "hooks"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(pkg, "hooks", "hooks.json"), []byte(`{"hooks":{"Stop":[{"type":"command","command":"echo stop"}]}}`), 0o644))
	requireNoError(t, os.WriteFile(filepath.Join(pkg, "extensions", "native.ts"), []byte("// native"), 0o644))
	if packageProducesDeclarativeHooks(pkg) {
		t.Fatal("native extension should suppress declarative hooks")
	}
}

func TestHookConflictCheckGitInstalledBundle(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "apm_modules", "owner", "repo", "pkg")
	requireNoError(t, os.MkdirAll(filepath.Join(pkg, "hooks"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(pkg, "hooks", "hooks.json"), []byte(`{"hooks":{"Stop":[{"type":"command","command":"echo stop"}]}}`), 0o644))
	requireNoError(t, os.MkdirAll(filepath.Join(root, ".pi"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(root, ".pi", ".instill-hooks.json"), []byte(`{"hand":true}`), 0o644))
	manifest := APMManifest{Targets: []string{"pi"}, Dependencies: APMDependencies{APM: []APMDependency{{Git: &GitDependency{Repository: "https://github.com/owner/repo.git", Path: "pkg"}}}}}
	if err := checkUnledgeredHookIndexConflicts(ProjectSelectionOptions{Project: Project{Root: root}, LibraryPath: t.TempDir()}, manifest, true, false, nil); err == nil {
		t.Fatal("installed Git bundle hook conflict not detected")
	}
}

func TestPrepareOMPMCPResetSkipsCollisionWhenFileRemoved(t *testing.T) {
	root := t.TempDir()
	writeOverwriteJSON(t, filepath.Join(root, ".omp", "mcp.json"), map[string]any{
		"mcpServers": map[string]any{"chosen-server": false},
	})
	writeOverwriteJSON(t, filepath.Join(root, ".omp", ".instill-mcp.json"), map[string]any{"servers": []string{"chosen-server"}})
	plan := &projectOverwritePlan{root: root, ompActive: true}
	manifest := APMManifest{
		Targets:  []string{"agent-skills"},
		XInstill: &XInstillManifest{Targets: []string{"omp"}},
		Dependencies: APMDependencies{MCP: []MCPDependency{{
			Name: "chosen-server", Transport: "stdio", Command: "/usr/bin/true",
		}}},
	}
	if err := plan.preparePiOMPResets(ProjectSelectionOptions{}, manifest); err != nil {
		t.Fatalf("preparePiOMPResets() error = %v, want removal to skip collision check", err)
	}
	found := false
	for _, f := range plan.files {
		if strings.HasSuffix(f.path, ".omp"+string(filepath.Separator)+"mcp.json") && f.remove {
			found = true
		}
	}
	if !found {
		t.Fatalf("plan missing .omp/mcp.json removal: %+v", plan.files)
	}
}

func TestPrepareOMPMCPResetRejectsBOMBeforeWrites(t *testing.T) {
	root := t.TempDir()
	requireNoError(t, os.MkdirAll(filepath.Join(root, ".omp"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(root, ".omp", "mcp.json"), []byte("\xef\xbb\xbf"+`{"mcpServers":{"hand":{"command":"echo"}}}`), 0o644))
	plan := &projectOverwritePlan{root: root, ompActive: true}
	if err := plan.preparePiOMPResets(ProjectSelectionOptions{}, APMManifest{}); err == nil {
		t.Fatal("preparePiOMPResets accepted BOM-prefixed .omp/mcp.json, want hujson rejection before writes")
	}
}

func TestGitPackageCandidateDirsOnlySelected(t *testing.T) {
	root := t.TempDir()
	selected := filepath.Join(root, "apm_modules", "owner", "repo", "pkg")
	requireNoError(t, os.MkdirAll(filepath.Join(selected, "hooks"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(selected, "hooks", "hooks.json"), []byte(`{"hooks":{"Stop":[{"type":"command","command":"echo stop"}]}}`), 0o644))
	unrelated := filepath.Join(root, "apm_modules", "other", "repo", "pkg")
	requireNoError(t, os.MkdirAll(filepath.Join(unrelated, "hooks"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(unrelated, "hooks", "hooks.json"), []byte(`{"hooks":{"Stop":[{"type":"command","command":"echo stop"}]}}`), 0o644))
	git := &GitDependency{Repository: "https://github.com/owner/repo.git", Path: "pkg", Ref: "v1"}
	dirs := gitPackageCandidateDirs(root, "", git)
	if len(dirs) != 1 || dirs[0] != selected {
		t.Fatalf("gitPackageCandidateDirs = %v, want only [%s]", dirs, selected)
	}
	other := &GitDependency{Repository: "https://github.com/other/repo.git", Path: "pkg", Ref: "v1"}
	if dirs := gitPackageCandidateDirs(root, "", other); len(dirs) != 1 || dirs[0] != unrelated {
		t.Fatalf("gitPackageCandidateDirs(other) = %v, want only [%s]", dirs, unrelated)
	}
}

func TestComputeOverwritePreviewPlanUsesReplacementAPM(t *testing.T) {
	root := t.TempDir()
	// A real on-disk package declaring an SSE MCP server: SSE preflight
	// only fires when the selected package actually exists.
	pkg := filepath.Join(root, "plugins", "sse-plugin")
	requireNoError(t, os.MkdirAll(pkg, 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(pkg, "apm.yml"), []byte("name: sse-plugin\nversion: 0.1.0\ndependencies:\n  mcp:\n    - name: sse-server\n      transport: sse\n      url: https://example.invalid/mcp\n"), 0o644))
	manifestPath := filepath.Join(root, "apm.yml")
	requireNoError(t, os.WriteFile(manifestPath, []byte("name: sse-preview\ntargets: [codex]\ndependencies:\n  apm:\n    - ./plugins/sse-plugin\n  mcp: []\n"), 0o644))
	document, err := loadManifestDocument(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	opts := ProjectSelectionOptions{Project: Project{Root: root, ManifestPath: manifestPath}}
	// Deselecting the SSE plugin must clear the SSE preflight error.
	if _, err := computeOverwritePreviewPlan(opts, document, nil, nil, nil, nil, ProjectSelection{}); err != nil {
		t.Fatalf("preview with SSE plugin deselected error = %v, want success", err)
	}
	// Selecting it must surface the SSE preflight error.
	if _, err := computeOverwritePreviewPlan(opts, document, []APMDependency{{Local: "./plugins/sse-plugin"}}, nil, nil, nil, ProjectSelection{}); err == nil {
		t.Fatal("preview with SSE plugin selected succeeded, want SSE preflight error")
	}
}

func TestPrepareOMPMCPResetAcceptsWhitespaceOnly(t *testing.T) {
	root := t.TempDir()
	requireNoError(t, os.MkdirAll(filepath.Join(root, ".omp"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(root, ".omp", "mcp.json"), []byte("  \n\t "), 0o644))
	plan := &projectOverwritePlan{root: root, ompActive: true}
	if err := plan.preparePiOMPResets(ProjectSelectionOptions{}, APMManifest{}); err != nil {
		t.Fatalf("preparePiOMPResets() error = %v, want whitespace-only file treated as {}", err)
	}
}

func TestPrepareOMPMCPResetAcceptsBOMWhenSoleOwnedServerRemoved(t *testing.T) {
	root := t.TempDir()
	requireNoError(t, os.MkdirAll(filepath.Join(root, ".omp"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(root, ".omp", "mcp.json"), []byte("\xef\xbb\xbf"+`{"mcpServers":{"managed":{"command":"/old"}}}`), 0o644))
	writeOverwriteJSON(t, filepath.Join(root, ".omp", ".instill-mcp.json"), map[string]any{"servers": []string{"managed"}})
	plan := &projectOverwritePlan{root: root, ompActive: true}
	if err := plan.preparePiOMPResets(ProjectSelectionOptions{}, APMManifest{}); err != nil {
		t.Fatalf("preparePiOMPResets() error = %v, want BOM file scheduled for removal without raw parity rejection", err)
	}
	found := false
	for _, f := range plan.files {
		if strings.HasSuffix(f.path, ".omp"+string(filepath.Separator)+"mcp.json") && f.remove {
			found = true
		}
	}
	if !found {
		t.Fatalf("plan missing .omp/mcp.json removal: %+v", plan.files)
	}
}

func TestGitPackageCandidateDirsRootLevelIgnoresLibraryRoot(t *testing.T) {
	root := t.TempDir()
	library := t.TempDir()
	// Hook-bearing hooks/hooks.json at the Library root itself.
	requireNoError(t, os.MkdirAll(filepath.Join(library, "hooks"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(library, "hooks", "hooks.json"), []byte(`{"hooks":{"Stop":[{"type":"command","command":"echo stop"}]}}`), 0o644))
	// A hook-free installed copy of the selected root-level Git plugin.
	installed := filepath.Join(root, "apm_modules", "owner", "repo")
	requireNoError(t, os.MkdirAll(installed, 0o755))
	git := &GitDependency{Repository: "https://github.com/owner/repo.git", Path: ".", Ref: "v1"}
	dirs := gitPackageCandidateDirs(root, library, git)
	if len(dirs) != 1 || dirs[0] != installed {
		t.Fatalf("gitPackageCandidateDirs = %v, want only [%s] (Library root must not be a candidate)", dirs, installed)
	}
	for _, dir := range dirs {
		if packageProducesDeclarativeHooks(dir) {
			t.Fatalf("candidate %s falsely reports declarative hooks", dir)
		}
	}
}
