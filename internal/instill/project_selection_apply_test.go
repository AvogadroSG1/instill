package instill

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestApplyProjectSelectionReplacesManifestAndProjectOutputs(t *testing.T) {
	home := t.TempDir()
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "chosen-skill", Path: "chosen-skill/SKILL.md", Description: "selected"},
		{Type: LibraryTypeSkill, Name: "stale-skill", Path: "stale-skill/SKILL.md", Description: "not selected"},
		{Type: LibraryTypePlugin, Name: "chosen-plugin", Path: "chosen-plugin/.claude-plugin/plugin.json", Description: "selected"},
		{Type: LibraryTypePlugin, Name: "stale-plugin", Path: "stale-plugin/.claude-plugin/plugin.json", Description: "not selected"},
		{Type: LibraryTypeMCP, Name: "chosen-server", Transport: "stdio", Command: "/usr/bin/true", Args: []string{"chosen"}},
		{Type: LibraryTypeMCP, Name: "stale-server", Transport: "stdio", Command: "/usr/bin/true", Args: []string{"stale"}},
		{Type: LibraryTypeInstruction, Name: "chosen-rule", Path: "chosen-rule/INSTRUCTION.md", ApplyTo: "**", Description: "selected"},
		{Type: LibraryTypeInstruction, Name: "stale-rule", Path: "stale-rule/INSTRUCTION.md", ApplyTo: "**", Description: "not selected"},
		{Type: LibraryTypePrompt, Name: "chosen-prompt", Path: "chosen-prompt/PROMPT.md", Description: "selected"},
		{Type: LibraryTypePrompt, Name: "stale-prompt", Path: "stale-prompt/PROMPT.md", Description: "not selected"},
	})
	project := overwriteTestProject(t, []byte(`name: overwrite-test
version: 0.1.0
targets: [claude, codex, opencode]
dependencies:
  apm:
    - ../foreign-skill
    - git: https://example.invalid/foreign.git
      path: package
      ref: main
  mcp:
    - name: foreign-server
      transport: stdio
      command: /old/foreign
`))
	writeOverwriteJSON(t, filepath.Join(project.Root, ".mcp.json"), map[string]any{
		"mcpServers": map[string]any{"foreign-server": map[string]any{"command": "/old/foreign"}, "manual": map[string]any{"command": "/manual"}},
		"unrelated":  "preserve-claude-setting",
	})
	writeOverwriteFile(t, filepath.Join(project.Root, ".codex", "config.toml"), []byte("[mcp_servers.\"chosen-server\"]\ncommand = \"/old\"\nenabled = false\n\n[mcp_servers.manual]\ncommand = \"/manual\"\nenabled = true\n"), 0600)
	writeOverwriteJSON(t, filepath.Join(project.Root, "opencode.json"), map[string]any{
		"mcp": map[string]any{
			"foreign-server": map[string]any{"command": []string{"old"}},
			"chosen-server":  map[string]any{"command": []string{"old"}, "enabled": true},
			"manual":         map[string]any{"command": []string{"manual"}},
		},
		"plugins":   []string{"manual-plugin.ts"},
		"unrelated": map[string]any{"preserve": true},
	})
	writeOverwriteJSON(t, filepath.Join(project.Root, "opencode.jsonc"), map[string]any{
		"mcp": map[string]any{"chosen-server": map[string]any{"enabled": false}},
	})
	for path, content := range map[string]string{
		".agents/skills/stale-skill/SKILL.md":     "old skill",
		".agents/skills/manual/SKILL.md":          "manual skill",
		".claude/skills/manual/SKILL.md":          "manual Claude skill",
		".cursor/commands/manual.md":              "deselected target output",
		".apm/instructions/stale.instructions.md": "old instruction",
		".apm/prompts/stale.prompt.md":            "old prompt",
		"apm_modules/_local/foreign/old-file":     "pruned package",
	} {
		writeOverwriteFile(t, filepath.Join(project.Root, path), []byte(content), 0644)
	}
	globalSentinels := map[string][]byte{
		filepath.Join(home, ".claude.json"):                            []byte(`{"global":"claude-sentinel"}`),
		filepath.Join(home, ".codeium", "windsurf", "mcp_config.json"): []byte(`{"global":"windsurf-sentinel"}`),
	}
	for path, content := range globalSentinels {
		writeOverwriteFile(t, path, content, 0600)
	}

	var output bytes.Buffer
	runner := newOverwriteStatefulRunner(t, project.Root, library)
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project: project, LibraryPath: library,
		Selection: ProjectSelection{
			Skills: []string{"chosen-skill"}, Plugins: []string{"chosen-plugin"}, MCPs: []string{"chosen-server"},
			Instructions: []string{"chosen-rule"}, Prompts: []string{"chosen-prompt"},
		},
		Runner: runner.Run, Stdout: &output,
	})
	if err == nil || !strings.Contains(err.Error(), "prompt has been retired") {
		t.Fatalf("ApplyProjectSelection(prompt) error = %v, want retirement error", err)
	}
	if output.String() != "" {
		t.Fatalf("prompt rejection output = %q, want empty", output.String())
	}
}

func TestApplyProjectSelectionFailureAfterPublicationKeepsDesiredManifest(t *testing.T) {
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "new-server", Transport: "stdio", Command: "/usr/bin/true", Args: []string{"new"}},
	})
	project := overwriteTestProject(t, []byte(`name: retry-test
version: 0.1.0
targets: [claude]
dependencies:
  apm: [../foreign]
  mcp:
    - name: old-server
      transport: stdio
      command: /old
`))
	var output bytes.Buffer
	runner := newOverwriteStatefulRunner(t, project.Root, library)
	runner.failAt = "prune"
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project: project, LibraryPath: library,
		Selection: ProjectSelection{MCPs: []string{"new-server"}},
		Runner:    runner.Run, Stdout: &output,
	})
	if err == nil || !strings.Contains(err.Error(), "injected prune failure") {
		t.Fatalf("ApplyProjectSelection() error = %v; want injected post-publication prune failure", err)
	}
	if output.Len() != 0 || strings.Contains(output.String(), "ok: replaced project selection") {
		t.Fatalf("failure printed success output %q", output.String())
	}
	manifest, readErr := ReadAPMManifest(ProjectAPMPath(project.Root))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(manifest.Dependencies.APM) != 0 || len(manifest.Dependencies.MCP) != 1 || manifest.Dependencies.MCP[0].Name != "new-server" {
		t.Fatalf("published manifest = %#v; want only new-server and no package dependencies", manifest.Dependencies)
	}
}

type overwriteStatefulRunner struct {
	t       *testing.T
	root    string
	library string
	failAt  string
}

func newOverwriteStatefulRunner(t *testing.T, root, library string) *overwriteStatefulRunner {
	t.Helper()
	return &overwriteStatefulRunner{t: t, root: root, library: library}
}

func (r *overwriteStatefulRunner) Run(name string, args ...string) ([]byte, error) {
	if name != "apm" {
		return nil, fmt.Errorf("unexpected executable %q", name)
	}
	if len(args) == 1 && args[0] == "--version" {
		return []byte("apm 1.0.2\n"), nil
	}
	if len(args) == 0 {
		return nil, errors.New("missing APM command")
	}
	if r.failAt == args[0] {
		return nil, fmt.Errorf("injected %s failure", args[0])
	}
	switch args[0] {
	case "install":
		return nil, r.installFromManifest()
	case "prune":
		return nil, r.pruneUnselectedPackages()
	case "compile":
		return nil, r.compileProject()
	case "audit":
		return []byte(`{"schema_version":1,"passed":true,"complete":true,"checks":[],"summary":{"total":0,"passed":0,"failed":0,"warned":0,"not_run":0},"policy":{}}`), nil
	default:
		return nil, fmt.Errorf("unexpected APM command %q", args[0])
	}
}
func (r *overwriteStatefulRunner) pruneUnselectedPackages() error {
	manifest, err := ReadAPMManifest(ProjectAPMPath(r.root))
	if err != nil {
		return err
	}
	wanted := make(map[string]struct{}, len(manifest.Dependencies.APM))
	for _, dependency := range manifest.Dependencies.APM {
		if dependency.Local != "" {
			wanted[filepath.Base(filepath.Clean(dependency.Local))] = struct{}{}
		}
	}
	root := filepath.Join(r.root, "apm_modules", "_local")
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if _, keep := wanted[entry.Name()]; keep {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (r *overwriteStatefulRunner) compileProject() error {
	content := []byte("<!-- Generated by APM CLI from .apm/ primitives -->\n\n# Compiled project context\n")
	return os.WriteFile(filepath.Join(r.root, "AGENTS.md"), content, 0644)
}

func (r *overwriteStatefulRunner) installFromManifest() error {
	manifest, err := ReadAPMManifest(ProjectAPMPath(r.root))
	if err != nil {
		return err
	}
	installedRoots := make(map[string]string, len(manifest.Dependencies.APM))
	for _, dependency := range manifest.Dependencies.APM {
		if dependency.Local == "" {
			return fmt.Errorf("test runner only materializes local packages, got %#v", dependency)
		}
		source := dependency.Local
		if !filepath.IsAbs(source) {
			source = filepath.Join(r.root, source)
		}
		base := filepath.Base(filepath.Clean(source))
		destination := filepath.Join(r.root, "apm_modules", "_local", base)
		if dependency.LocalOptions != nil && dependency.LocalOptions.Alias != "" {
			destination = filepath.Join(r.root, "apm_modules", dependency.LocalOptions.Alias)
		}
		if err := copyOverwriteTree(source, destination); err != nil {
			return err
		}
		installedRoots[dependency.identity()] = destination
	}

	servers := make(map[string]MCPDependency, len(manifest.Dependencies.MCP))
	for _, dependency := range manifest.Dependencies.MCP {
		servers[dependency.Name] = dependency
	}
	for _, dependency := range manifest.Dependencies.APM {
		root := installedRoots[dependency.identity()]
		manifestPath := ProjectAPMPath(root)
		if _, err := os.Stat(manifestPath); os.IsNotExist(err) {
			continue // Plain Skills need not be APM packages.
		} else if err != nil {
			return err
		}
		packageManifest, err := ReadAPMManifest(manifestPath)
		if err != nil {
			return err
		}
		for _, server := range packageManifest.Dependencies.MCP {
			if _, exists := servers[server.Name]; !exists {
				servers[server.Name] = server
			}
		}
	}
	if err := r.writeSelectedSkillOutputs(manifest); err != nil {
		return err
	}
	return r.writeNativeMCPOutputs(manifest, servers)
}

func (r *overwriteStatefulRunner) writeSelectedSkillOutputs(manifest APMManifest) error {
	for _, dependency := range manifest.Dependencies.APM {
		source := dependency.Local
		if !filepath.IsAbs(source) {
			source = filepath.Join(r.root, source)
		}
		if _, err := os.Stat(filepath.Join(source, "SKILL.md")); err != nil {
			continue
		}
		name := filepath.Base(filepath.Clean(source))
		for _, rel := range []string{filepath.Join(".agents", "skills", name, "SKILL.md"), filepath.Join(".claude", "skills", name, "SKILL.md")} {
			path := filepath.Join(r.root, rel)
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte("# "+name), 0644); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *overwriteStatefulRunner) writeNativeMCPOutputs(manifest APMManifest, servers map[string]MCPDependency) error {
	for _, target := range manifest.Targets {
		switch target {
		case "claude":
			entries := make(map[string]any, len(servers))
			for name, dependency := range servers {
				entries[name] = map[string]any{"command": dependency.Command, "args": dependency.Args}
			}
			if err := r.patchJSON(filepath.Join(r.root, ".mcp.json"), "mcpServers", entries); err != nil {
				return err
			}
		case "codex":
			var config strings.Builder
			for name, dependency := range servers {
				fmt.Fprintf(&config, "[mcp_servers.%q]\ncommand = %q\n", name, dependency.Command)
				if dependency.Args != nil {
					args, err := json.Marshal(dependency.Args)
					if err != nil {
						return err
					}
					fmt.Fprintf(&config, "args = %s\n", args)
				}
				config.WriteString("enabled = true\n\n")
			}
			path := filepath.Join(r.root, ".codex", "config.toml")
			if err := os.WriteFile(path, []byte(config.String()), 0600); err != nil {
				return err
			}
		case "opencode":
			entries := make(map[string]any, len(servers))
			for name, dependency := range servers {
				command := append([]string{dependency.Command}, dependency.Args...)
				entries[name] = map[string]any{"type": "local", "command": command, "enabled": true}
			}
			if err := r.patchJSON(filepath.Join(r.root, "opencode.json"), "mcp", entries); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *overwriteStatefulRunner) patchJSON(path, key string, value any) error {
	object := map[string]any{}
	data, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(data, &object); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	object[key] = value
	encoded, err := json.MarshalIndent(object, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0644)
}

func overwriteTestLibrary(t *testing.T, entries []CatalogEntry) string {
	t.Helper()
	root := t.TempDir()
	byType := make(map[LibraryType][]CatalogEntry)
	for _, entry := range entries {
		byType[entry.Type] = append(byType[entry.Type], entry)
	}
	for _, typ := range []LibraryType{LibraryTypeSkill, LibraryTypePlugin, LibraryTypeMCP, LibraryTypeInstruction, LibraryTypePrompt} {
		if err := WriteCatalog(root, typ, byType[typ]); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range entries {
		if entry.Source == "git" {
			// Git-pinned packages are never materialized under the Library.
			continue
		}
		var rel string
		var body string
		switch entry.Type {
		case LibraryTypeSkill:
			rel, body = filepath.Join("skills", filepath.FromSlash(entry.Path)), "# "+entry.Name
		case LibraryTypePlugin:
			rel = filepath.Join("plugins", filepath.FromSlash(entry.Path))
			body = `{"name":"` + entry.Name + `"}`
		case LibraryTypeInstruction:
			rel, body = filepath.Join("instructions", filepath.FromSlash(entry.Path)), "---\napplyTo: \"**\"\n---\n# "+entry.Name
		case LibraryTypePrompt:
			rel, body = filepath.Join("prompts", filepath.FromSlash(entry.Path)), "---\ndescription: selected prompt\n---\n# "+entry.Name
		case LibraryTypeMCP:
			continue
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, rel)), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, rel), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		if entry.Type == LibraryTypePlugin {
			pluginRoot := filepath.Dir(filepath.Dir(filepath.Join(root, rel)))
			manifest := []byte("name: " + entry.Name + "\nversion: 1.0.0\ndependencies:\n  mcp: []\n")
			if err := os.WriteFile(filepath.Join(pluginRoot, "apm.yml"), manifest, 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return root
}

func overwriteTestProject(t *testing.T, manifest []byte) Project {
	t.Helper()
	project := createAPMProject(t, APMManifest{Name: "placeholder", Version: "0.1.0"})
	if err := os.WriteFile(ProjectAPMPath(project.Root), manifest, 0644); err != nil {
		t.Fatal(err)
	}
	return project
}

func writeOverwriteFile(t *testing.T, path string, data []byte, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

func writeOverwriteJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeOverwriteFile(t, path, data, 0644)
}

func copyOverwriteTree(source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

func TestApplyProjectSelectionRetainsScopedLocalPlugin(t *testing.T) {
	t.Run("v4 lock retains scoped local object options and skips excluded OpenCode plugin", func(t *testing.T) {
		library := overwriteTestLibrary(t, []CatalogEntry{
			{Type: LibraryTypePlugin, Name: "scoped-plugin", Path: "scoped-plugin/.claude-plugin/plugin.json", Description: "selected scoped"},
			{Type: LibraryTypePlugin, Name: "drop-plugin", Path: "drop-plugin/.claude-plugin/plugin.json", Description: "unselected"},
		})
		selectedPluginDir := filepath.Join(library, "plugins", "scoped-plugin")
		writeOverwriteFile(t, filepath.Join(selectedPluginDir, "apm.yml"), []byte("name: scoped-plugin\nversion: 1.0.0\n"), 0o644)
		writeOverwriteFile(t, filepath.Join(selectedPluginDir, "skills", "scoped-probe", "SKILL.md"), []byte("# scoped-probe\n"), 0o644)
		writeOverwriteFile(t, filepath.Join(selectedPluginDir, "opencode", "plugins", "probe.ts"), []byte("export default {}\n"), 0o644)

		dropPluginDir := filepath.Join(library, "plugins", "drop-plugin")
		manifestContent := fmt.Sprintf(`name: scoped-overwrite
version: 0.1.0
targets: [codex, opencode]
dependencies:
  apm:
    - path: %q # keep scoped comment
      targets: [agent-skills]
      skills: ["*"]
      x-user: keep
    - path: %q
      targets: [codex]
    - ../manual-entry
  mcp: []
`, selectedPluginDir, dropPluginDir)
		project := overwriteTestProject(t, []byte(manifestContent))

		// Seed existing v4 lock with a project-relative deployment and corresponding file, plus stale OpenCode copy.
		writeOverwriteFile(t, filepath.Join(project.Root, ".agents", "skills", "scoped-probe", "SKILL.md"), []byte("old\n"), 0o644)
		writeOverwriteFile(t, filepath.Join(project.Root, ".opencode", "plugins", "instill-scoped-plugin-probe.ts"), []byte("stale\n"), 0o644)
		existingLock := fmt.Sprintf(`lockfile_version: "4"
dependencies:
  - name: scoped-plugin
    package_type: plugin
    source: local
    local_path: %q
    deployed_files:
      - .agents/skills/scoped-probe/SKILL.md
deployments:
  - target: agent-skills
    scope: project
    value: .agents/skills/scoped-probe/SKILL.md
mcp_servers: []
mcp_target_servers: {}
mcp_configs: {}
`, selectedPluginDir)
		writeOverwriteFile(t, filepath.Join(project.Root, "apm.lock.yaml"), []byte(existingLock), 0o644)

		runner := newOverwriteStatefulRunner(t, project.Root, library)
		var output bytes.Buffer
		err := ApplyProjectSelection(ProjectSelectionOptions{
			Project:     project,
			LibraryPath: library,
			Selection:   ProjectSelection{Plugins: []string{"scoped-plugin"}},
			Runner:      runner.Run,
			Stdout:      &output,
		})
		if err != nil {
			t.Fatalf("ApplyProjectSelection() error = %v", err)
		}

		doc, err := loadManifestDocument(ProjectAPMPath(project.Root))
		if err != nil {
			t.Fatal(err)
		}
		rootNode, _ := apmManifestMapping(doc.document)
		apmSeq := mappingValue(mappingValue(rootNode, "dependencies"), "apm")
		if len(apmSeq.Content) != 1 {
			t.Fatalf("retained apm entries = %d, want 1", len(apmSeq.Content))
		}
		entryNode := apmSeq.Content[0]
		pathNode := mappingValue(entryNode, "path")
		if pathNode == nil || pathNode.Value != selectedPluginDir || !strings.Contains(pathNode.LineComment, "keep scoped comment") {
			t.Fatalf("retained path node = %#v, want %q with comment", pathNode, selectedPluginDir)
		}
		if got := mappingValue(entryNode, "x-user"); got == nil || got.Value != "keep" {
			t.Fatalf("x-user = %#v, want keep", got)
		}
		if targetsNode := mappingValue(entryNode, "targets"); targetsNode == nil || len(targetsNode.Content) != 1 || targetsNode.Content[0].Value != "agent-skills" {
			t.Fatalf("targets = %#v, want [agent-skills]", targetsNode)
		}
		if skillsNode := mappingValue(entryNode, "skills"); skillsNode == nil || len(skillsNode.Content) != 1 || skillsNode.Content[0].Value != "*" {
			t.Fatalf("skills = %#v, want [*]", skillsNode)
		}
		if _, err := os.Lstat(filepath.Join(project.Root, ".opencode", "plugins", "instill-scoped-plugin-probe.ts")); !os.IsNotExist(err) {
			t.Fatalf("excluded OpenCode plugin copy exists (Lstat err = %v)", err)
		}
		lockData, err := os.ReadFile(filepath.Join(project.Root, "apm.lock.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(lockData), `lockfile_version: "4"`) {
			t.Fatalf("fresh lock = %s, want lockfile_version 4", lockData)
		}
	})

	t.Run("aliased local object with relative path resolves apm_modules/<alias>", func(t *testing.T) {
		library := overwriteTestLibrary(t, []CatalogEntry{
			{Type: LibraryTypePlugin, Name: "aliased-plugin", Path: "aliased-plugin/.claude-plugin/plugin.json", Description: "aliased"},
		})
		pluginDir := filepath.Join(library, "plugins", "aliased-plugin")
		writeOverwriteFile(t, filepath.Join(pluginDir, "apm.yml"), []byte(`name: aliased-plugin
version: 1.0.0
dependencies:
  mcp:
    - name: alias-server
      transport: stdio
      command: /usr/bin/true
      args: [alias]
`), 0o644)

		project := overwriteTestProject(t, []byte("name: placeholder\nversion: 0.1.0\n"))
		relPath, err := filepath.Rel(project.Root, pluginDir)
		if err != nil {
			t.Fatal(err)
		}
		relPath = filepath.ToSlash(relPath)
		if !strings.HasPrefix(relPath, "../") && !strings.HasPrefix(relPath, "./") {
			relPath = "./" + relPath
		}
		manifestContent := fmt.Sprintf(`name: alias-overwrite
version: 0.1.0
targets: [claude]
dependencies:
  apm:
    - path: %s
      alias: custom-alias-slot
      targets: [agent-skills]
  mcp: []
`, relPath)
		writeOverwriteFile(t, ProjectAPMPath(project.Root), []byte(manifestContent), 0o644)

		runner := newOverwriteStatefulRunner(t, project.Root, library)
		var output bytes.Buffer
		err = ApplyProjectSelection(ProjectSelectionOptions{
			Project:     project,
			LibraryPath: library,
			Selection:   ProjectSelection{Plugins: []string{"aliased-plugin"}},
			Runner:      runner.Run,
			Stdout:      &output,
		})
		if err != nil {
			t.Fatalf("ApplyProjectSelection() error = %v", err)
		}
		if _, err := os.Stat(filepath.Join(project.Root, "apm_modules", "custom-alias-slot", "apm.yml")); err != nil {
			t.Fatalf("expected aliased slot apm_modules/custom-alias-slot: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(project.Root, "apm_modules", "_local", "aliased-plugin")); !os.IsNotExist(err) {
			t.Fatalf("unexpected unaliased _local slot (Lstat err = %v)", err)
		}
	})
}

func TestApplyProjectSelectionCreatesManifestWhenMissing(t *testing.T) {
	t.Parallel()

	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "chosen-skill", Path: "chosen-skill/SKILL.md", Description: "selected"},
	})
	root := t.TempDir()
	project := Project{Root: root, ManifestPath: ProjectAPMPath(root)}
	var output bytes.Buffer
	runner := newOverwriteStatefulRunner(t, root, library)
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Selection:   ProjectSelection{Skills: []string{"chosen-skill"}},
		Targets:     []string{"claude"},
		TargetsSet:  true,
		Runner:      runner.Run,
		Stdout:      &output,
	})
	if err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v, want implicit manifest creation", err)
	}
	manifest, readErr := ReadAPMManifest(project.ManifestPath)
	if readErr != nil {
		t.Fatalf("ReadAPMManifest() error = %v, want created manifest", readErr)
	}
	if !slices.Contains(manifest.Targets, "claude") {
		t.Fatalf("manifest targets = %#v, want claude", manifest.Targets)
	}
	if !strings.Contains(output.String(), "ok: replaced project selection") {
		t.Fatalf("output = %q, want success line", output.String())
	}
}

func TestApplyProjectSelectionCreatingInstallFailureRollsBack(t *testing.T) {
	t.Parallel()

	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "chosen-skill", Path: "chosen-skill/SKILL.md", Description: "selected"},
	})
	root := t.TempDir()
	project := Project{Root: root, ManifestPath: ProjectAPMPath(root)}
	var output bytes.Buffer
	runner := newOverwriteStatefulRunner(t, root, library)
	runner.failAt = "install"
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project:     project,
		LibraryPath: library,
		Selection:   ProjectSelection{Skills: []string{"chosen-skill"}},
		Targets:     []string{"claude"},
		TargetsSet:  true,
		Runner:      runner.Run,
		Stdout:      &output,
	})
	if err == nil || !strings.Contains(err.Error(), "injected install failure") {
		t.Fatalf("ApplyProjectSelection() error = %v, want injected install failure", err)
	}
	if _, statErr := os.Stat(project.ManifestPath); !os.IsNotExist(statErr) {
		t.Fatalf("apm.yml stat error = %v, want manifest removed by first-pick rollback", statErr)
	}
	if output.Len() != 0 {
		t.Fatalf("failure printed output %q, want empty", output.String())
	}
}

func TestApplyProjectSelectionPreservesNativePiAndOMP(t *testing.T) {
	t.Parallel()
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "chosen-server", Transport: "stdio", Command: "/usr/bin/true", Args: []string{"chosen"}},
	})
	project := overwriteTestProject(t, []byte(`name: pi-omp-overwrite
version: 0.1.0
targets: [pi]
x-instill:
  targets: [omp]
dependencies:
  apm: []
  mcp:
    - name: old-server
      transport: stdio
      command: /old
`))
	runner := newOverwriteStatefulRunner(t, project.Root, library)
	var output bytes.Buffer
	if err := ApplyProjectSelection(ProjectSelectionOptions{
		Project: project, LibraryPath: library,
		Selection: ProjectSelection{MCPs: []string{"chosen-server"}},
		Runner:    runner.Run, Stdout: &output,
	}); err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v", err)
	}
	raw, err := os.ReadFile(project.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "pi") {
		t.Fatalf("apm.yml lost native pi target:\n%s", raw)
	}
	if !strings.Contains(string(raw), "omp") {
		t.Fatalf("apm.yml lost omp x-instill target:\n%s", raw)
	}
	manifest, err := ReadAPMManifest(project.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(manifest.Targets, "pi") {
		t.Fatalf("manifest targets = %v, want pi", manifest.Targets)
	}
	if manifest.XInstill == nil || !slices.Contains(manifest.XInstill.Targets, "omp") {
		t.Fatalf("x-instill targets = %+v, want omp", manifest.XInstill)
	}
}

func TestSeedImplicitManifestTargetsProjectsOMP(t *testing.T) {
	for _, tc := range []struct {
		name        string
		targets     []string
		wantAPM     []string
		wantInstill []string
	}{
		{name: "omp only", targets: []string{"omp"}, wantAPM: []string{"agent-skills"}, wantInstill: []string{"omp"}},
		{name: "omp and pi", targets: []string{"omp", "pi"}, wantAPM: []string{"pi"}, wantInstill: []string{"omp"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			manifestPath := filepath.Join(root, "apm.yml")
			document, err := loadManifestDocument(manifestPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := seedImplicitManifestTargets(document, root, tc.targets); err != nil {
				t.Fatal(err)
			}
			if err := document.write(); err != nil {
				t.Fatal(err)
			}
			manifest, err := ReadAPMManifest(manifestPath)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(manifest.Targets, tc.wantAPM) {
				t.Fatalf("targets = %v, want %v", manifest.Targets, tc.wantAPM)
			}
			var gotInstill []string
			if manifest.XInstill != nil {
				gotInstill = manifest.XInstill.Targets
			}
			if !slices.Equal(gotInstill, tc.wantInstill) {
				t.Fatalf("x-instill targets = %v, want %v", gotInstill, tc.wantInstill)
			}
		})
	}
}

func TestApplyProjectSelectionPreservesInactivePiLedger(t *testing.T) {
	t.Parallel()
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "chosen-server", Transport: "stdio", Command: "/usr/bin/true", Args: []string{"chosen"}},
	})
	project := overwriteTestProject(t, []byte(`name: claude-only
version: 0.1.0
targets: [claude]
dependencies: {apm: [], mcp: []}
`))
	// Stale inactive Pi ledger tracking a managed-looking file.
	writeOverwriteJSON(t, filepath.Join(project.Root, ".pi", ".instill-extensions.json"), map[string]any{
		"entries": []map[string]any{{"path": ".pi/extensions/instill-sync.ts", "target": ".agents/skills/x/instill-sync.ts"}},
	})
	writeOverwriteFile(t, filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts"), []byte("// stale pi\n"), 0644)
	runner := newOverwriteStatefulRunner(t, project.Root, library)
	var output bytes.Buffer
	if err := ApplyProjectSelection(ProjectSelectionOptions{
		Project: project, LibraryPath: library,
		Selection: ProjectSelection{MCPs: []string{"chosen-server"}},
		Runner:    runner.Run, Stdout: &output,
	}); err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(project.Root, ".pi", ".instill-extensions.json")); err != nil {
		t.Fatalf("inactive Pi ledger deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(project.Root, ".pi", "extensions", "instill-sync.ts")); err != nil {
		t.Fatalf("inactive Pi file deleted: %v", err)
	}
}

func TestApplyProjectSelectionRejectsUnledgeredHookIndexBeforeWrites(t *testing.T) {
	t.Parallel()
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "hook-skill", Path: "hook-skill/SKILL.md", Description: "hooky"},
	})
	// Give the materialized skill declarative hooks.
	requireNoError(t, os.MkdirAll(filepath.Join(library, "skills", "hook-skill", "hooks"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(library, "skills", "hook-skill", "hooks", "hooks.json"), []byte(`{"hooks":{"Stop":[{"type":"command","command":"echo stop"}]}}`), 0o644))
	project := overwriteTestProject(t, []byte(`name: hook-conflict
version: 0.1.0
targets: [pi]
dependencies: {apm: [], mcp: []}
`))
	before, err := os.ReadFile(project.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	writeOverwriteJSON(t, filepath.Join(project.Root, ".pi", ".instill-hooks.json"), map[string]any{"hand": "authored"})
	runner := newOverwriteStatefulRunner(t, project.Root, library)
	var output bytes.Buffer
	err = ApplyProjectSelection(ProjectSelectionOptions{
		Project: project, LibraryPath: library,
		Selection: ProjectSelection{Skills: []string{"hook-skill"}},
		Runner:    runner.Run, Stdout: &output,
	})
	if err == nil || !strings.Contains(err.Error(), ".pi/.instill-hooks.json") {
		t.Fatalf("ApplyProjectSelection() error = %v, want unledgered hook index rejection", err)
	}
	after, err := os.ReadFile(project.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("manifest mutated before rejection:\nbefore=%s\nafter=%s", before, after)
	}
	if _, err := os.Stat(filepath.Join(project.Root, ".agents", "skills")); !os.IsNotExist(err) {
		t.Fatalf("reset applied before rejection: stat err = %v", err)
	}
}

func TestApplyProjectSelectionPostflightAuditUsesDrift(t *testing.T) {
	t.Parallel()
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "chosen-skill", Path: "chosen-skill/SKILL.md", Description: "selected"},
	})
	project := overwriteTestProject(t, []byte(`name: drift-postflight
version: 0.1.0
targets: [claude]
dependencies: {apm: [], mcp: []}
`))
	runner := newOverwriteStatefulRunner(t, project.Root, library)
	var output bytes.Buffer
	if err := ApplyProjectSelection(ProjectSelectionOptions{
		Project: project, LibraryPath: library,
		Selection: ProjectSelection{Skills: []string{"chosen-skill"}},
		Runner:    runner.Run, Stdout: &output,
	}); err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v", err)
	}
	// newOverwriteStatefulRunner does not record calls; assert via a
	// recording wrapper instead by re-running the audit helper contract:
	// RunAPMAuditWithDrift must omit --no-drift while RunAPMAudit keeps it.
	var calls [][]string
	recording := func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		return []byte(`{"passed":true,"complete":true,"checks":[],"summary":{"total":0,"passed":0,"failed":0,"warned":0,"not_run":0}}`), nil
	}
	if _, err := RunAPMAudit(recording, project.Root); err != nil {
		t.Fatal(err)
	}
	if _, err := RunAPMAuditWithDrift(recording, project.Root); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("audit calls = %v", calls)
	}
	if !slices.Contains(calls[0], "--no-drift") {
		t.Fatalf("preflight audit = %v, want --no-drift", calls[0])
	}
	if slices.Contains(calls[1], "--no-drift") {
		t.Fatalf("postflight audit = %v, want no --no-drift", calls[1])
	}
	if !slices.Contains(calls[1], "--ci") || !slices.Contains(calls[1], "--no-policy") {
		t.Fatalf("postflight audit = %v, want --ci --no-policy", calls[1])
	}
}

func TestApplyProjectSelectionFirstUseOMP(t *testing.T) {
	t.Parallel()
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "chosen-skill", Path: "chosen-skill/SKILL.md", Description: "selected"},
	})
	root := t.TempDir()
	project := Project{Root: root, ManifestPath: ProjectAPMPath(root)}
	var output bytes.Buffer
	runner := newOverwriteStatefulRunner(t, root, library)
	err := ApplyProjectSelection(ProjectSelectionOptions{
		Project: project, LibraryPath: library,
		Selection: ProjectSelection{Skills: []string{"chosen-skill"}},
		Targets:   []string{"omp"}, TargetsSet: true,
		Runner: runner.Run, Stdout: &output,
	})
	if err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v", err)
	}
	manifest, err := ReadAPMManifest(project.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(manifest.Targets, []string{"agent-skills"}) {
		t.Fatalf("targets = %v, want [agent-skills]", manifest.Targets)
	}
	if manifest.XInstill == nil || !slices.Equal(manifest.XInstill.Targets, []string{"omp"}) {
		t.Fatalf("x-instill targets = %+v, want [omp]", manifest.XInstill)
	}
}

func TestApplyProjectSelectionRejectsInactiveInvalidLedger(t *testing.T) {
	t.Parallel()
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "chosen-server", Transport: "stdio", Command: "/usr/bin/true", Args: []string{"chosen"}},
	})
	project := overwriteTestProject(t, []byte("name: claude-only\nversion: 0.1.0\ntargets: [claude]\ndependencies: {apm: [], mcp: []}\n"))
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".pi"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(project.Root, ".pi", ".instill-extensions.json"), []byte("{not json"), 0o644))
	runner := newOverwriteStatefulRunner(t, project.Root, library)
	var output bytes.Buffer
	if err := ApplyProjectSelection(ProjectSelectionOptions{
		Project: project, LibraryPath: library,
		Selection: ProjectSelection{MCPs: []string{"chosen-server"}},
		Runner:    runner.Run, Stdout: &output,
	}); err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v, want inactive invalid ledger ignored", err)
	}
}

func TestVerifyExtensionsFrozenAcceptsGeneratedOnlyInactiveLedger(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeOverwriteJSON(t, filepath.Join(root, ".pi", ".instill-extensions.json"), map[string]any{
		"entries": []map[string]any{{"path": ".pi/extensions/instill-sync.ts", "target": ""}},
	})
	manifest := APMManifest{Targets: []string{"claude"}}
	var stdout bytes.Buffer
	if err := verifyExtensionsFrozen(root, manifest, &stdout); err != nil {
		t.Fatalf("verifyExtensionsFrozen() error = %v, want generated-only inactive ledger accepted", err)
	}
	writeOverwriteJSON(t, filepath.Join(root, ".pi", ".instill-extensions.json"), map[string]any{
		"entries": []map[string]any{{"path": ".pi/extensions/stale.ts", "target": ".agents/skills/x/stale.ts"}},
	})
	if err := verifyExtensionsFrozen(root, manifest, &stdout); err == nil {
		t.Fatal("verifyExtensionsFrozen accepted stale non-generated inactive ledger")
	}
}

func TestApplyProjectSelectionTargetlessManifestPersistsDetected(t *testing.T) {
	t.Parallel()
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "chosen-skill", Path: "chosen-skill/SKILL.md", Description: "selected"},
	})
	project := overwriteTestProject(t, []byte("name: targetless\nversion: 0.1.0\ndependencies: {apm: [], mcp: []}\n"))
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".github"), 0o755))
	runner := newOverwriteStatefulRunner(t, project.Root, library)
	var output bytes.Buffer
	if err := ApplyProjectSelection(ProjectSelectionOptions{
		Project: project, LibraryPath: library,
		Selection: ProjectSelection{Skills: []string{"chosen-skill"}},
		Runner:    runner.Run, Stdout: &output,
	}); err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v", err)
	}
	manifest, err := ReadAPMManifest(project.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(manifest.Targets, []string{"copilot"}) {
		t.Fatalf("targets = %v, want [copilot]", manifest.Targets)
	}
}

func TestOverwritePreviewLinesSeedsOMPFirstUse(t *testing.T) {
	t.Parallel()
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "chosen-skill", Path: "chosen-skill/SKILL.md", Description: "selected"},
	})
	root := t.TempDir()
	lines, err := overwritePreviewLines(PickTUIOptions{
		Project:     Project{Root: root, ManifestPath: ProjectAPMPath(root)},
		LibraryPath: library, Overwrite: true,
		Targets: []string{"omp"}, TargetsSet: true,
	}, []pickTypeState{
		{typ: LibraryTypeSkill, available: []string{"chosen-skill"}, selected: []string{"chosen-skill"}},
		{typ: LibraryTypeMCP, available: []string{}, selected: []string{}},
	})
	if err != nil {
		t.Fatalf("overwritePreviewLines() error = %v, want seeded first-use preview", err)
	}
	if len(lines) == 0 {
		t.Fatal("preview returned no lines")
	}
}

func TestVerifyExtensionsFrozenPreservesUnledgeredHookIndex(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeOverwriteJSON(t, filepath.Join(root, ".pi", ".instill-hooks.json"), map[string]any{"hand": "authored"})
	manifest := APMManifest{Targets: []string{"pi"}}
	var stdout bytes.Buffer
	if err := verifyExtensionsFrozen(root, manifest, &stdout); err != nil {
		t.Fatalf("verifyExtensionsFrozen() error = %v, want unledgered hook index preserved", err)
	}
}

func TestApplyProjectSelectionTargetlessManifestWithOMP(t *testing.T) {
	t.Parallel()
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "chosen-skill", Path: "chosen-skill/SKILL.md", Description: "selected"},
	})
	project := overwriteTestProject(t, []byte("name: targetless-omp\nversion: 0.1.0\ndependencies: {apm: [], mcp: []}\n"))
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".omp"), 0o755))
	runner := newOverwriteStatefulRunner(t, project.Root, library)
	var output bytes.Buffer
	if err := ApplyProjectSelection(ProjectSelectionOptions{
		Project: project, LibraryPath: library,
		Selection: ProjectSelection{Skills: []string{"chosen-skill"}},
		Runner:    runner.Run, Stdout: &output,
	}); err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v", err)
	}
	manifest, err := ReadAPMManifest(project.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(manifest.Targets, []string{"agent-skills"}) {
		t.Fatalf("targets = %v, want [agent-skills]", manifest.Targets)
	}
	if manifest.XInstill == nil || !slices.Equal(manifest.XInstill.Targets, []string{"omp"}) {
		t.Fatalf("x-instill targets = %+v, want [omp]", manifest.XInstill)
	}
}

func TestApplyProjectSelectionTargetlessManifestWithPi(t *testing.T) {
	t.Parallel()
	library := overwriteTestLibrary(t, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "chosen-skill", Path: "chosen-skill/SKILL.md", Description: "selected"},
	})
	project := overwriteTestProject(t, []byte("name: targetless-pi\nversion: 0.1.0\ndependencies: {apm: [], mcp: []}\n"))
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".pi"), 0o755))
	runner := newOverwriteStatefulRunner(t, project.Root, library)
	var output bytes.Buffer
	if err := ApplyProjectSelection(ProjectSelectionOptions{
		Project: project, LibraryPath: library,
		Selection: ProjectSelection{Skills: []string{"chosen-skill"}},
		Runner:    runner.Run, Stdout: &output,
	}); err != nil {
		t.Fatalf("ApplyProjectSelection() error = %v", err)
	}
	manifest, err := ReadAPMManifest(project.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(manifest.Targets, []string{"pi"}) {
		t.Fatalf("targets = %v, want [pi]", manifest.Targets)
	}
}
