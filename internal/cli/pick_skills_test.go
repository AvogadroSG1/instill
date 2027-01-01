package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/AvogadroSG1/instill/internal/instill"
	"gopkg.in/yaml.v3"
)

func TestPickCLIAddsSkillDependency(t *testing.T) {
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{
		skills: []catalogFixture{{
			typ:  "skill",
			name: "docker",
			path: "docker/SKILL.md",
		}},
	})
	root := createAPMProjectRoot(t, instill.APMManifest{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "--type", "skill", "docker"},
		cwd:    root,
		runner: recordingRunner(nil),
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	data, err := os.ReadFile(filepath.Join(root, "apm.yml"))
	if err != nil {
		t.Fatalf("ReadFile(apm.yml) error = %v", err)
	}
	if !strings.Contains(string(data), filepath.Join(library, "skills", "docker")) {
		t.Fatalf("manifest = %q, want docker dependency", string(data))
	}
}

func TestPickCLIInteractivePassesRunnerToTUI(t *testing.T) {
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{
		skills: []catalogFixture{{
			typ:  "skill",
			name: "docker",
			path: "docker/SKILL.md",
		}},
	})
	root := createAPMProjectRoot(t, instill.APMManifest{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	calls := []string{}
	var captured instill.PickTUIOptions
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick"},
		cwd:    root,
		runner: recordingRunner(&calls),
		pickTUI: func(opts instill.PickTUIOptions) error {
			captured = opts
			return nil
		},
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	if captured.Runner == nil {
		t.Fatal("captured.Runner = nil, want injected runner")
	}
	if captured.InitialType != instill.LibraryTypeSkill {
		t.Fatalf("InitialType = %q, want %q", captured.InitialType, instill.LibraryTypeSkill)
	}
	if captured.Overwrite {
		t.Fatal("PickTUIOptions.Overwrite = true, want false for ordinary pick")
	}
	if len(calls) != 0 {
		t.Fatalf("runner calls = %#v, want no direct calls before interactive selection", calls)
	}
}

func TestPickCLIInteractiveStartsAtMCPType(t *testing.T) {
	library := createPickCatalogLibrary(t, []instill.CatalogEntry{{
		Type:      instill.LibraryTypeMCP,
		Name:      "github",
		Transport: "stdio",
		Command:   "github-mcp",
	}})
	root := createAPMProjectRoot(t, instill.APMManifest{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var captured instill.PickTUIOptions
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "--type", "mcp"},
		cwd:    root,
		runner: recordingRunner(nil),
		pickTUI: func(opts instill.PickTUIOptions) error {
			captured = opts
			return nil
		},
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	if captured.InitialType != instill.LibraryTypeMCP {
		t.Fatalf("InitialType = %q, want %q", captured.InitialType, instill.LibraryTypeMCP)
	}
	if captured.Runner == nil {
		t.Fatal("captured.Runner = nil, want injected runner")
	}
}

func TestPickCLIOverwriteRoutesToCompleteInteractivePicker(t *testing.T) {
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{})
	root := createAPMProjectRoot(t, instill.APMManifest{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var captured instill.PickTUIOptions
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	calls := []string{}
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "--type", "plugin", "--overwrite"},
		cwd:    root,
		runner: recordingRunner(&calls),
		isTTY:  func(*os.File) bool { return true },
		pickTUI: func(opts instill.PickTUIOptions) error {
			captured = opts
			return nil
		},
	})
	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	if !captured.Overwrite {
		t.Fatal("PickTUIOptions.Overwrite = false, want true")
	}
	if captured.InitialType != instill.LibraryTypePlugin {
		t.Fatalf("InitialType = %q, want %q", captured.InitialType, instill.LibraryTypePlugin)
	}
	if len(calls) != 0 {
		t.Fatalf("runner calls = %#v, want no pre-picker APM command", calls)
	}
	flag := newPickSkillsCommand(commandConfig{}).Flags().Lookup("overwrite")
	if flag == nil {
		t.Fatal("overwrite flag is not registered")
	}
	if flag.DefValue != "false" {
		t.Fatalf("overwrite default = %q, want false", flag.DefValue)
	}
	const help = "Replace the complete project selection and reset project targets, including manual entries"
	if flag.Usage != help {
		t.Fatalf("overwrite help = %q, want %q", flag.Usage, help)
	}
}

func TestPickCLIOverwriteRejectsNamesAndRemoveCombination(t *testing.T) {
	t.Run("positional names", func(t *testing.T) {
		var stderr bytes.Buffer
		code := execute(commandConfig{
			stderr: &stderr,
			args:   []string{"pick", "--overwrite", "docker"},
		})
		const want = "error: --overwrite requires the complete interactive picker; omit entry names\n"
		if code == 0 || stderr.String() != want {
			t.Fatalf("execute() = %d, stderr = %q, want nonzero and %q", code, stderr.String(), want)
		}
	})

	t.Run("remove flag", func(t *testing.T) {
		var stderr bytes.Buffer
		called := false
		code := execute(commandConfig{
			stderr: &stderr,
			args:   []string{"pick", "--overwrite", "--remove"},
			pickTUI: func(instill.PickTUIOptions) error {
				called = true
				return nil
			},
		})
		if code == 0 || called {
			t.Fatalf("execute() = %d, picker called = %v, want mutually-exclusive flag failure", code, called)
		}
	})
}

func TestPickCLIAddsMCPDependency(t *testing.T) {
	library := createPickCatalogLibrary(t, []instill.CatalogEntry{{
		Type:      instill.LibraryTypeMCP,
		Name:      "github",
		Transport: "stdio",
		Command:   "github-mcp",
		Args:      []string{"serve"},
	}})
	root := createAPMProjectRoot(t, instill.APMManifest{})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "--type", "mcp", "github"},
		cwd:    root,
		runner: recordingRunner(nil),
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	manifest, err := instill.ReadAPMManifest(filepath.Join(root, "apm.yml"))
	if err != nil {
		t.Fatalf("ReadAPMManifest() error = %v", err)
	}
	if len(manifest.Dependencies.MCP) != 1 || manifest.Dependencies.MCP[0].Name != "github" {
		t.Fatalf("MCP dependencies = %#v, want github", manifest.Dependencies.MCP)
	}
}

func TestPickCLIRemovesMCPDependency(t *testing.T) {
	library := createPickCatalogLibrary(t, []instill.CatalogEntry{{
		Type:      instill.LibraryTypeMCP,
		Name:      "github",
		Transport: "stdio",
		Command:   "github-mcp",
	}})
	root := createAPMProjectRoot(t, instill.APMManifest{
		Dependencies: instill.APMDependencies{
			MCP: []instill.MCPDependency{{
				Name:    "github",
				Command: "github-mcp",
			}},
		},
	})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "--type", "mcp", "--remove", "github"},
		cwd:    root,
		runner: recordingRunner(nil),
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	manifest, err := instill.ReadAPMManifest(filepath.Join(root, "apm.yml"))
	if err != nil {
		t.Fatalf("ReadAPMManifest() error = %v", err)
	}
	if len(manifest.Dependencies.MCP) != 0 {
		t.Fatalf("MCP dependencies = %#v, want none", manifest.Dependencies.MCP)
	}
}

func TestPickCLIRemoveModeUsesAllNamesAsRemovals(t *testing.T) {
	library := createPickCatalogLibrary(t, []instill.CatalogEntry{{
		Type:      instill.LibraryTypeMCP,
		Name:      "github",
		Transport: "stdio",
		Command:   "github-mcp",
	}, {
		Type:      instill.LibraryTypeMCP,
		Name:      "sentry",
		Transport: "stdio",
		Command:   "sentry-mcp",
	}})
	root := createAPMProjectRoot(t, instill.APMManifest{
		Dependencies: instill.APMDependencies{
			MCP: []instill.MCPDependency{{
				Name:    "github",
				Command: "github-mcp",
			}, {
				Name:    "sentry",
				Command: "sentry-mcp",
			}},
		},
	})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "--type", "mcp", "--remove", "github", "sentry"},
		cwd:    root,
		runner: recordingRunner(nil),
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	manifest, err := instill.ReadAPMManifest(filepath.Join(root, "apm.yml"))
	if err != nil {
		t.Fatalf("ReadAPMManifest() error = %v", err)
	}
	if len(manifest.Dependencies.MCP) != 0 {
		t.Fatalf("MCP dependencies = %#v, want none", manifest.Dependencies.MCP)
	}
}

func TestPickCLIAddsPluginDependency(t *testing.T) {
	root := t.TempDir()
	library := t.TempDir()
	requireNoError := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	requireNoError(instill.WriteCatalog(library, instill.LibraryTypePlugin, []instill.CatalogEntry{
		{
			Type:        instill.LibraryTypePlugin,
			Name:        "shortcuts-playground/claude",
			Path:        "shortcuts-playground/claude/.claude-plugin/plugin.json",
			Description: "Shortcuts playground",
		},
	}))
	requireNoError(os.WriteFile(filepath.Join(root, "apm.yml"), []byte("dependencies: {apm: [], mcp: []}\n"), 0o644))
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "--type", "plugin", "shortcuts-playground/claude"},
		cwd:    root,
		runner: recordingRunner(nil),
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	data, err := os.ReadFile(filepath.Join(root, "apm.yml"))
	if err != nil {
		t.Fatalf("ReadFile(apm.yml) error = %v", err)
	}
	if !strings.Contains(string(data), filepath.Join(library, "plugins", "shortcuts-playground", "claude")) {
		t.Fatalf("manifest = %q, want shortcuts-playground/claude dependency", string(data))
	}
}

func createPickCatalogLibrary(t *testing.T, mcpEntries []instill.CatalogEntry) string {
	t.Helper()

	root := t.TempDir()
	if err := instill.WriteCatalog(root, instill.LibraryTypeMCP, mcpEntries); err != nil {
		t.Fatalf("WriteCatalog(mcp) error = %v", err)
	}
	return root
}

func TestPickCLIDependencyTargets(t *testing.T) {
	library := t.TempDir()
	localPluginPath := filepath.Join(library, "plugins", "local-scoped")
	if err := os.MkdirAll(filepath.Join(localPluginPath, ".claude-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localPluginPath, ".claude-plugin", "plugin.json"), []byte(`{"name":"local-scoped"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	otherLocalPluginPath := filepath.Join(library, "plugins", "plain-plugin")
	if err := os.MkdirAll(filepath.Join(otherLocalPluginPath, ".claude-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherLocalPluginPath, ".claude-plugin", "plugin.json"), []byte(`{"name":"plain-plugin"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := instill.WriteCatalog(library, instill.LibraryTypePlugin, []instill.CatalogEntry{
		{
			Type:        instill.LibraryTypePlugin,
			Name:        "local-scoped",
			Path:        "local-scoped/.claude-plugin/plugin.json",
			Description: "Local scoped plugin",
		},
		{
			Type:        instill.LibraryTypePlugin,
			Name:        "plain-plugin",
			Path:        "plain-plugin/.claude-plugin/plugin.json",
			Description: "Plain local plugin",
		},
		{
			Type:        instill.LibraryTypePlugin,
			Name:        "remote-scoped",
			Source:      "git",
			Repository:  "https://github.com/example/remote-scoped.git",
			Path:        ".",
			Ref:         "1111111111111111111111111111111111111111",
			Description: "Remote standalone Git plugin",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := instill.WriteCatalog(library, instill.LibraryTypeSkill, []instill.CatalogEntry{
		{Type: instill.LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := instill.WriteCatalog(library, instill.LibraryTypeMCP, []instill.CatalogEntry{
		{Type: instill.LibraryTypeMCP, Name: "github", Transport: "stdio", Command: "github-mcp"},
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	versionRunner := func(version string, calls *[]string) instill.CommandRunner {
		return func(name string, args ...string) ([]byte, error) {
			cmd := strings.TrimSpace(name + " " + strings.Join(args, " "))
			if calls != nil {
				*calls = append(*calls, cmd)
			}
			if cmd == "apm --version" {
				return []byte("apm " + version + "\n"), nil
			}
			return []byte("ok\n"), nil
		}
	}

	t.Run("writes sorted deduplicated targets to local and git plugins without disturbing siblings", func(t *testing.T) {
		root := t.TempDir()
		manifestPath := filepath.Join(root, "apm.yml")
		initial := "name: cli-targets\nversion: 0.1.0\ntargets: [codex, claude]\ndependencies:\n  apm:\n    - /unrelated/manual\n  mcp: []\n"
		if err := os.WriteFile(manifestPath, []byte(initial), 0o644); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		var calls []string
		code := execute(commandConfig{
			stdout: &stdout,
			stderr: &stderr,
			args:   []string{"pick", "--type", "plugin", "--dep-targets", "codex,agent-skills", "--dep-targets", "agent-skills", "local-scoped", "remote-scoped"},
			cwd:    root,
			runner: versionRunner("1.0.2", &calls),
		})
		if code != 0 {
			t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
		}
		manifest, err := instill.ReadAPMManifest(manifestPath)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(manifest.Targets, []string{"codex", "claude"}) {
			t.Fatalf("project targets = %v, want unchanged [codex claude]", manifest.Targets)
		}
		var gotLocal, gotGit, gotUnrelated *instill.APMDependency
		for i := range manifest.Dependencies.APM {
			dep := &manifest.Dependencies.APM[i]
			switch {
			case dep.Git != nil && dep.Git.Repository == "https://github.com/example/remote-scoped.git":
				gotGit = dep
			case dep.Local == localPluginPath:
				gotLocal = dep
			case dep.Local == "/unrelated/manual":
				gotUnrelated = dep
			}
		}
		if gotLocal == nil || gotLocal.LocalOptions == nil || !slices.Equal(gotLocal.LocalOptions.Targets, []string{"agent-skills", "codex"}) {
			t.Fatalf("local plugin = %#v, want targets [agent-skills codex]", gotLocal)
		}
		if gotGit == nil || gotGit.Git == nil || gotGit.Git.Ref != "1111111111111111111111111111111111111111" || !slices.Equal(gotGit.Git.Targets, []string{"agent-skills", "codex"}) {
			t.Fatalf("git plugin = %#v, want pinned ref and targets [agent-skills codex]", gotGit)
		}
		if gotUnrelated == nil || gotUnrelated.LocalOptions != nil {
			t.Fatalf("unrelated dependency = %#v, want untouched scalar", gotUnrelated)
		}

		// Add plain-plugin without --dep-targets: stays scalar and does not modify local-scoped targets.
		stdout.Reset()
		stderr.Reset()
		code = execute(commandConfig{
			stdout: &stdout,
			stderr: &stderr,
			args:   []string{"pick", "--type", "plugin", "plain-plugin"},
			cwd:    root,
			runner: versionRunner("1.0.2", nil),
		})
		if code != 0 {
			t.Fatalf("plain pick execute() = %d, want 0; stderr = %q", code, stderr.String())
		}
		manifest2, err := instill.ReadAPMManifest(manifestPath)
		if err != nil {
			t.Fatal(err)
		}
		for _, dep := range manifest2.Dependencies.APM {
			if dep.Local == otherLocalPluginPath && dep.LocalOptions != nil {
				t.Fatalf("plain-plugin became object %#v, want scalar", dep)
			}
			if dep.Local == localPluginPath && (dep.LocalOptions == nil || !slices.Equal(dep.LocalOptions.Targets, []string{"agent-skills", "codex"})) {
				t.Fatalf("local-scoped targets changed unexpectedly: %#v", dep)
			}
		}
	})

	t.Run("promotes scalar to object and updates existing targets preserving sibling options", func(t *testing.T) {
		root := t.TempDir()
		manifestPath := filepath.Join(root, "apm.yml")
		initial := "name: promote\nversion: 0.1.0\ntargets: [codex]\ndependencies:\n  apm:\n    - \"" + localPluginPath + "\" # scalar comment\n    - path: " + otherLocalPluginPath + "\n      targets: [codex]\n      skills: [alpha]\n      x-user: keep\n  mcp: []\n"
		if err := os.WriteFile(manifestPath, []byte(initial), 0o644); err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		code := execute(commandConfig{
			stdout: &bytes.Buffer{},
			stderr: &stderr,
			args:   []string{"pick", "--type", "plugin", "--dep-targets", "agent-skills", "local-scoped", "plain-plugin"},
			cwd:    root,
			runner: versionRunner("1.0.2", nil),
		})
		if code != 0 {
			t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
		}
		raw, err := os.ReadFile(manifestPath)
		if err != nil {
			t.Fatal(err)
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "# scalar comment") || !strings.Contains(string(raw), "x-user: keep") {
			t.Fatalf("manifest lost comment or sibling option:\n%s", raw)
		}
		manifest, err := instill.ReadAPMManifest(manifestPath)
		if err != nil {
			t.Fatal(err)
		}
		for _, dep := range manifest.Dependencies.APM {
			if dep.Local == localPluginPath {
				if dep.LocalOptions == nil || !slices.Equal(dep.LocalOptions.Targets, []string{"agent-skills"}) {
					t.Fatalf("promoted local-scoped = %#v", dep)
				}
			}
			if dep.Local == otherLocalPluginPath {
				if dep.LocalOptions == nil || !slices.Equal(dep.LocalOptions.Targets, []string{"agent-skills"}) || !slices.Equal(dep.LocalOptions.Skills, []string{"alpha"}) || dep.LocalOptions.Extra["x-user"] != "keep" {
					t.Fatalf("updated plain-plugin = %#v", dep)
				}
			}
		}
	})

	t.Run("rejects invalid flag combinations without touching manifest or calling APM", func(t *testing.T) {
		cases := []struct {
			name    string
			args    []string
			wantErr string
		}{
			{name: "skill type", args: []string{"pick", "--type", "skill", "--dep-targets", "agent-skills", "docker"}, wantErr: "--dep-targets requires a named plugin add"},
			{name: "mcp type", args: []string{"pick", "--type", "mcp", "--dep-targets", "agent-skills", "github"}, wantErr: "--dep-targets requires a named plugin add"},
			{name: "remove mode", args: []string{"pick", "--type", "plugin", "--remove", "--dep-targets", "agent-skills", "local-scoped"}, wantErr: "--dep-targets requires a named plugin add"},
			{name: "overwrite mode", args: []string{"pick", "--type", "plugin", "--overwrite", "--dep-targets", "agent-skills"}, wantErr: "--dep-targets requires a named plugin add"},
			{name: "no names", args: []string{"pick", "--type", "plugin", "--dep-targets", "agent-skills"}, wantErr: "--dep-targets requires a named plugin add"},
			{name: "empty flag", args: []string{"pick", "--type", "plugin", "--dep-targets", "", "local-scoped"}, wantErr: "--dep-targets requires at least one non-empty target name"},
			{name: "empty element", args: []string{"pick", "--type", "plugin", "--dep-targets", "codex,,agent-skills", "local-scoped"}, wantErr: "--dep-targets requires at least one non-empty target name"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				root := t.TempDir()
				manifestPath := filepath.Join(root, "apm.yml")
				before := "name: guard\nversion: 0.1.0\ndependencies: {apm: [], mcp: []}\n"
				if err := os.WriteFile(manifestPath, []byte(before), 0o644); err != nil {
					t.Fatal(err)
				}
				var calls []string
				var stderr bytes.Buffer
				code := execute(commandConfig{
					stdout: &bytes.Buffer{},
					stderr: &stderr,
					args:   tc.args,
					cwd:    root,
					runner: versionRunner("1.0.2", &calls),
				})
				if code != instill.ExitGeneral {
					t.Fatalf("execute() = %d, want %d; stderr = %q", code, instill.ExitGeneral, stderr.String())
				}
				if !strings.Contains(stderr.String(), tc.wantErr) {
					t.Fatalf("stderr = %q, want %q", stderr.String(), tc.wantErr)
				}
				if len(calls) != 0 {
					t.Fatalf("APM calls = %#v, want none", calls)
				}
				after, err := os.ReadFile(manifestPath)
				if err != nil || string(after) != before {
					t.Fatalf("manifest changed: got %q, err %v", after, err)
				}
			})
		}
	})

	t.Run("rejects --dep-targets below the APM floor", func(t *testing.T) {
		root := t.TempDir()
		manifestPath := filepath.Join(root, "apm.yml")
		before := "name: gate\nversion: 0.1.0\ntargets: [codex]\ndependencies: {apm: [], mcp: []}\n"
		if err := os.WriteFile(manifestPath, []byte(before), 0o644); err != nil {
			t.Fatal(err)
		}
		var calls []string
		var stderr bytes.Buffer
		code := execute(commandConfig{
			stdout: &bytes.Buffer{},
			stderr: &stderr,
			args:   []string{"pick", "--type", "plugin", "--dep-targets", "agent-skills", "local-scoped"},
			cwd:    root,
			runner: versionRunner("1.0.1", &calls),
		})
		if code != instill.ExitEnvironment {
			t.Fatalf("1.0.1 execute() = %d, want %d; stderr = %q", code, instill.ExitEnvironment, stderr.String())
		}
		if !strings.Contains(stderr.String(), "apm 1.0.1") || !strings.Contains(stderr.String(), "1.0.2") {
			t.Fatalf("stderr = %q, want detected 1.0.1 and required 1.0.2", stderr.String())
		}
		if !slices.Equal(calls, []string{"apm --version"}) {
			t.Fatalf("calls = %#v, want exactly one version probe", calls)
		}
		after, err := os.ReadFile(manifestPath)
		if err != nil || string(after) != before {
			t.Fatalf("manifest changed on below-floor failure: %q", after)
		}

		var callsFloor []string
		stderr.Reset()
		code = execute(commandConfig{
			stdout: &bytes.Buffer{},
			stderr: &stderr,
			args:   []string{"pick", "--type", "plugin", "--dep-targets", "agent-skills", "local-scoped"},
			cwd:    root,
			runner: versionRunner("1.0.2", &callsFloor),
		})
		if code != 0 {
			t.Fatalf("1.0.2 execute() = %d, want 0; stderr = %q", code, stderr.String())
		}
		if len(callsFloor) != 4 || callsFloor[0] != "apm --version" || !strings.HasPrefix(callsFloor[1], "apm install ") || callsFloor[2] != "apm prune" || !strings.HasPrefix(callsFloor[3], "apm compile ") {
			t.Fatalf("1.0.2 calls = %#v, want version probe, install, prune, compile", callsFloor)
		}
	})
}

func TestPickCLIInteractivePassesTargetsToTUI(t *testing.T) {
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{})
	root := t.TempDir()
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var captured instill.PickTUIOptions
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"pick", "--targets", "claude,codex"},
		cwd:    root,
		runner: recordingRunner(nil),
		pickTUI: func(opts instill.PickTUIOptions) error {
			captured = opts
			return nil
		},
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	if !captured.TargetsSet {
		t.Fatal("captured.TargetsSet = false, want true when --targets is given")
	}
	if !slices.Equal(captured.Targets, []string{"claude", "codex"}) {
		t.Fatalf("captured.Targets = %#v, want [claude codex]", captured.Targets)
	}
}
