package instill

import (
	"encoding/json"
	"os"
	"path/filepath"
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
		Path: "marketplaces/fixtures/events-plugin/.claude-plugin/plugin.json", Source: pluginMarketplaceSource,
		Repository: "https://github.com/example/plugins.git", Ref: strings.Repeat("a", 40),
	}
	for _, tt := range []struct {
		label, sourceDir string
		entry            CatalogEntry
		selection        ProjectSelection
		files            map[string]string
		rootShadows      bool
		allowInstall     bool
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
			sourceDir: "plugins/marketplaces/fixtures/events-plugin",
			selection: ProjectSelection{Plugins: []string{"fixtures/events-plugin"}},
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
			sourceDir: "plugins/marketplaces/fixtures/events-plugin",
			selection: ProjectSelection{Plugins: []string{"fixtures/events-plugin"}},
			files:     map[string]string{".claude-plugin/plugin.json": inlineMCP},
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
			const manifest = "name: example\nversion: 1.0.0\ntargets: [claude, codex]\n"
			const sentinel = "[mcp_servers.sentinel]\ncommand = \"/bin/true\"\n"
			project := overwriteTestProject(t, []byte(manifest))
			configPath := filepath.Join(project.Root, ".codex", "config.toml")
			writeOverwriteFile(t, configPath, []byte(sentinel), 0600)
			const reachedInstall = "APM install reached after SSE validation"
			allowInstall := tt.rootShadows || tt.allowInstall
			err := ApplyProjectSelection(ProjectSelectionOptions{
				Project: project, LibraryPath: library,
				Selection: tt.selection,
				Runner: func(name string, args ...string) ([]byte, error) {
					if name == "apm" && len(args) == 1 && args[0] == "--version" {
						return []byte("apm 1.0.2\n"), nil
					}
					if allowInstall && name == "apm" && len(args) > 0 && args[0] == "install" {
						return []byte(reachedInstall), os.ErrPermission
					}
					t.Errorf("APM called after version check: %s %v", name, args)
					return nil, nil
				},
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
			if err := (&projectOverwritePlan{root: root}).prepareConfigResets(); err == nil {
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
	if err := plan.prepareConfigResets(); err != nil {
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
	err := (&projectOverwritePlan{root: root}).prepareConfigResets()
	if err == nil || !strings.Contains(err.Error(), "requires Pi project MCP configuration") {
		t.Fatalf("exclusive mode error = %v", err)
	}
}
