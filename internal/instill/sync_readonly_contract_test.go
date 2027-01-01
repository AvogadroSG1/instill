package instill

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Contract for instill-ahq.2: read-only sync pipeline, clean-slate
// pre-flight, and the offline APM audit wrapper. Main-authored; the
// implementer must not edit this file.

func TestContractSyncDefaultRunsNoFrozenInstallPruneCompile(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"}},
	})
	skillDir := filepath.Join(library, "skills", "docker")
	requireNoError(t, os.MkdirAll(skillDir, 0o755))
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{APM: localDependencies(skillDir)},
	})
	instructionsDir := filepath.Join(project.Root, ".apm", "instructions")
	requireNoError(t, os.MkdirAll(instructionsDir, 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(instructionsDir, "python.instructions.md"), []byte("sentinel"), 0o644))
	before, err := os.ReadFile(project.ManifestPath)
	requireNoError(t, err)

	var calls []string
	requireNoError(t, SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      ioDiscard(),
	}))
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --no-frozen --root " + project.Root,
		"apm prune",
		"apm compile --root " + project.Root,
	})
	after, err := os.ReadFile(project.ManifestPath)
	requireNoError(t, err)
	requireEqual(t, string(before), string(after))
	requireEqual(t, "sentinel", readFile(t, filepath.Join(instructionsDir, "python.instructions.md")))
}

func TestContractSyncFrozenRunsFrozenInstall(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	before, err := os.ReadFile(project.ManifestPath)
	requireNoError(t, err)

	var calls []string
	requireNoError(t, SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      ioDiscard(),
		Frozen:      true,
	}))
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --frozen --root " + project.Root,
	})
	after, err := os.ReadFile(project.ManifestPath)
	requireNoError(t, err)
	requireEqual(t, string(before), string(after))
}

func TestContractSyncPreflightRejectsRetiredMarketplaceDependency(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{APM: localDependencies(filepath.Join(library, "plugins", "marketplaces", "legacy"))},
	})

	var calls []string
	err := SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      ioDiscard(),
	})
	if err == nil {
		t.Fatal("SyncProject succeeded, want clean-slate pre-flight error")
	}
	requireContains(t, err.Error(), "marketplaces")
	assertCommands(t, calls, []string{"apm --version"})
}

func TestContractSyncPreflightRejectsRetiredMarketplaceCatalogRow(t *testing.T) {
	t.Parallel()

	library := t.TempDir()
	requireNoError(t, os.MkdirAll(filepath.Join(library, "plugins"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(library, "plugins", "catalog.csv"), []byte(
		"name,category,path,source,repository,ref,description,marketplace_format\n"+
			"legacy,cat,plugins/marketplaces/legacy,local,,,,\n"), 0o644))
	project := createAPMProject(t, APMManifest{})

	var calls []string
	err := SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      ioDiscard(),
	})
	if err == nil {
		t.Fatal("SyncProject succeeded, want clean-slate pre-flight error")
	}
	requireContains(t, err.Error(), "marketplaces")
	assertCommands(t, calls, []string{"apm --version"})
}

func TestContractSyncPreflightRejectsMissingLocalDependency(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{APM: localDependencies("./missing-skill")},
	})

	var calls []string
	err := SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      ioDiscard(),
	})
	if err == nil {
		t.Fatal("SyncProject succeeded, want pre-flight error for missing local dependency")
	}
	requireContains(t, err.Error(), "missing-skill")
	assertCommands(t, calls, []string{"apm --version"})
}

func TestContractSyncPreflightRejectsLegacyPiOnlyTargets(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	requireNoError(t, os.WriteFile(project.ManifestPath, []byte(`name: project
version: 1.0.0
targets: [agent-skills]
dependencies:
  apm: []
  mcp: []
x-instill:
  targets: [pi]
`), 0o644))
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".pi"), 0o755))

	var calls []string
	err := SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      ioDiscard(),
	})
	if err == nil {
		t.Fatal("SyncProject succeeded, want clean-slate pre-flight error for legacy Pi-only targets")
	}
	requireContains(t, err.Error(), "omp")
	assertCommands(t, calls, []string{"apm --version"})

	// With omp recorded in x-instill.targets the same project syncs.
	requireNoError(t, os.WriteFile(project.ManifestPath, []byte(`name: project
version: 1.0.0
targets: [agent-skills]
dependencies:
  apm: []
  mcp: []
x-instill:
  targets: [pi, omp]
`), 0o644))
	calls = nil
	requireNoError(t, SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      ioDiscard(),
	}))
	requireContains(t, strings.Join(calls, "\n"), "apm install --no-frozen --root "+project.Root)
}

func TestContractSyncLeavesPreexistingOverlaysUntouched(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	sentinels := map[string]string{
		".opencode/plugins/instill-foo.ts": `export const Foo = 1`,
		"opencode.json":                    `{"mcp":{"probe":{"enabled":false}}}`,
		".pi/mcp-adapter.json":             `{"sentinel":true}`,
		".claude/settings.local.json":      `{"permissions":{"allow":["Skill(foo)"]}}`,
	}
	for rel, content := range sentinels {
		path := filepath.Join(project.Root, rel)
		requireNoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		requireNoError(t, os.WriteFile(path, []byte(content), 0o644))
	}

	requireNoError(t, SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      ioDiscard(),
	}))
	for rel, content := range sentinels {
		requireEqual(t, content, readFile(t, filepath.Join(project.Root, rel)))
	}
	requireEqual(t, []string{"instill-foo.ts"}, dirNames(t, filepath.Join(project.Root, ".opencode", "plugins")))

	// A project without .pi/mcp-adapter.json must not gain one.
	project2 := createAPMProject(t, APMManifest{})
	requireNoError(t, SyncProject(SyncOptions{
		Project:     project2,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      ioDiscard(),
	}))
	if _, err := os.Stat(filepath.Join(project2.Root, ".pi", "mcp-adapter.json")); !os.IsNotExist(err) {
		t.Fatalf(".pi/mcp-adapter.json exists after sync (stat err = %v)", err)
	}
}

func TestContractRunAPMAuditParsesJSON(t *testing.T) {
	t.Parallel()

	var calls []string
	runner := func(name string, args ...string) ([]byte, error) {
		calls = append(calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
		return []byte(`{
  "schema_version": 1, "passed": false, "complete": false,
  "checks": [
    {"name": "lockfile-exists", "passed": false,
     "message": "Lockfile missing -- run 'apm install --no-frozen' to generate apm.lock.yaml",
     "details": ["apm.yml declares dependencies but apm.lock.yaml is absent"],
     "remediation": {"id": "lockfile-missing", "command": "apm install --no-frozen", "fixes": "generate apm.lock.yaml"}}
  ],
  "summary": {"total": 1, "passed": 0, "failed": 1, "warned": 0, "not_run": 1},
  "policy": {"enforced": false, "source": null, "enforcement": null}
}`), nil
	}
	report, err := RunAPMAudit(runner, "/tmp/project")
	requireNoError(t, err)
	assertCommands(t, calls, []string{"apm audit --ci --no-policy --no-drift --no-fail-fast -f json"})
	requireEqual(t, false, report.Passed)
	requireEqual(t, false, report.Complete)
	requireEqual(t, 1, len(report.Checks))
	requireEqual(t, "lockfile-exists", report.Checks[0].Name)
	requireEqual(t, false, report.Checks[0].Passed)
	requireEqual(t, 1, report.Summary.Failed)
	requireEqual(t, 1, report.Summary.NotRun)
}

func TestContractRunAPMAuditRejectsNonJSONOutput(t *testing.T) {
	t.Parallel()

	runner := func(name string, args ...string) ([]byte, error) {
		return []byte("not json"), nil
	}
	if _, err := RunAPMAudit(runner, "/tmp/project"); err == nil {
		t.Fatal("RunAPMAudit succeeded on non-JSON output, want error")
	}
}

func TestKXN3_SyncFrozenSkipsPruneAndCompileWithZeroWrites(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
	agentsPath := filepath.Join(project.Root, "AGENTS.md")
	requireNoError(t, os.WriteFile(agentsPath, []byte("# sentinel AGENTS\n"), 0o644))

	var calls []string
	runner := func(name string, args ...string) ([]byte, error) {
		command := strings.TrimSpace(name + " " + strings.Join(args, " "))
		calls = append(calls, command)
		if command == "apm --version" {
			return []byte("apm 1.0.2\n"), nil
		}
		if strings.HasPrefix(command, "apm compile") {
			_ = os.WriteFile(agentsPath, []byte("# MUTATED BY COMPILE\n"), 0o644)
		}
		return []byte("ok\n"), nil
	}
	requireNoError(t, SyncProject(SyncOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      runner,
		Stdout:      ioDiscard(),
		Frozen:      true,
	}))
	assertCommands(t, calls, []string{
		"apm --version",
		"apm install --frozen --root " + project.Root,
	})
	requireEqual(t, "# sentinel AGENTS\n", readFile(t, agentsPath))
}

func TestKXN3_RetiredLibraryMarketplacesGuardSharedWithPickWhileProjectLocalMarketplacesAllowed(t *testing.T) {
	t.Parallel()

	t.Run("project-local ./marketplaces/... package is allowed in both sync and pick", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{
			skills:  []CatalogEntry{{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"}},
			plugins: []CatalogEntry{{Type: LibraryTypePlugin, Name: "repo/remote-mkt", Category: "repo", Path: "marketplaces/remote-mkt", Source: "git", Repository: "https://github.com/acme/repo.git", Ref: "0123456789abcdef0123456789abcdef01234567", MarketplaceFormat: PluginMarketplaceFormatClaude}},
		})
		requireNoError(t, os.MkdirAll(filepath.Join(library, "skills", "docker"), 0o755))
		project := createAPMProject(t, APMManifest{
			Targets:      []string{"claude"},
			Dependencies: APMDependencies{APM: localDependencies("./marketplaces/my-local-draft")},
		})
		localDraft := filepath.Join(project.Root, "marketplaces", "my-local-draft")
		requireNoError(t, os.MkdirAll(localDraft, 0o755))
		requireNoError(t, os.WriteFile(filepath.Join(localDraft, "SKILL.md"), []byte("---\nname: my-local-draft\ndescription: d\n---\n"), 0o644))

		requireNoError(t, SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
		requireNoError(t, Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Entries:     []PickEntry{{Type: LibraryTypeSkill, Name: "docker"}},
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
	})

	t.Run("retired $LIBRARY/plugins/marketplaces dependency or catalog row is rejected in both sync and pick", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{
			skills: []CatalogEntry{{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"}},
		})
		requireNoError(t, os.MkdirAll(filepath.Join(library, "skills", "docker"), 0o755))
		retiredMirror := filepath.Join(library, "plugins", "marketplaces", "acme")
		requireNoError(t, os.MkdirAll(retiredMirror, 0o755))

		project := createAPMProject(t, APMManifest{Targets: []string{"claude"}})
		relMirror, err := filepath.Rel(project.Root, retiredMirror)
		requireNoError(t, err)
		writeAPMManifestForTest(t, project.ManifestPath, APMManifest{
			Targets:      []string{"claude"},
			Dependencies: APMDependencies{APM: localDependencies(relMirror)},
		})

		var syncCalls []string
		syncErr := SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(&syncCalls, nil),
			Stdout:      ioDiscard(),
		})
		requireErrorContains(t, syncErr, "marketplaces")
		assertCommands(t, syncCalls, []string{"apm --version"})

		var pickCalls []string
		pickErr := Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Entries:     []PickEntry{{Type: LibraryTypeSkill, Name: "docker"}},
			Runner:      recordingRunner(&pickCalls, nil),
			Stdout:      ioDiscard(),
		})
		requireErrorContains(t, pickErr, "marketplaces")
		if len(pickCalls) > 1 {
			t.Fatalf("expected Pick to fail before apm install, calls=%v", pickCalls)
		}

		// Also reject retired catalog row in Pick even on a clean manifest.
		cleanProject := createAPMProject(t, APMManifest{Targets: []string{"claude"}})
		requireNoError(t, os.MkdirAll(filepath.Join(library, "plugins"), 0o755))
		requireNoError(t, os.WriteFile(filepath.Join(library, "plugins", "catalog.csv"), []byte(
			"name,category,path,source,repository,ref,description,marketplace_format\n"+
				"legacy,cat,marketplaces/legacy/plugin.json,local,,,,\n"), 0o644))
		catPickErr := Pick(PickOptions{
			Project:     cleanProject,
			LibraryPath: library,
			Entries:     []PickEntry{{Type: LibraryTypeSkill, Name: "docker"}},
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		})
		requireErrorContains(t, catPickErr, "marketplaces")
	})
}

func TestKXN3_LegacyPiOnlyAgentSkillsDetectedWithRecoveryToTargetsPi(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})

	// 1. Legacy Pi-only: targets: [agent-skills] + .pi/ in cwd + no omp in x-instill.targets -> fail fast directing to targets: [pi].
	legacy := createAPMProject(t, APMManifest{Targets: []string{"agent-skills"}})
	requireNoError(t, os.MkdirAll(filepath.Join(legacy.Root, ".pi"), 0o755))
	var calls []string
	err := SyncProject(SyncOptions{
		Project:     legacy,
		LibraryPath: library,
		Runner:      recordingRunner(&calls, nil),
		Stdout:      ioDiscard(),
	})
	requireErrorContains(t, err, "targets: [pi]")
	assertCommands(t, calls, []string{"apm --version"})

	// 2. Without .pi/, pure targets: [agent-skills] syncs cleanly.
	pureAgentSkills := createAPMProject(t, APMManifest{Targets: []string{"agent-skills"}})
	requireNoError(t, SyncProject(SyncOptions{
		Project:     pureAgentSkills,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      ioDiscard(),
	}))

	// 3. With omp in x-instill.targets, targets: [agent-skills] + .pi/ syncs cleanly.
	ompProject := createAPMProject(t, APMManifest{
		Targets:  []string{"agent-skills"},
		XInstill: &XInstillManifest{Targets: []string{"omp"}},
	})
	requireNoError(t, os.MkdirAll(filepath.Join(ompProject.Root, ".pi"), 0o755))
	requireNoError(t, SyncProject(SyncOptions{
		Project:     ompProject,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      ioDiscard(),
	}))

	// 4. Non-agent-skills target (targets: [claude]) with an unmanaged .pi/ dir syncs cleanly.
	claudeWithPiDir := createAPMProject(t, APMManifest{Targets: []string{"claude"}})
	requireNoError(t, os.MkdirAll(filepath.Join(claudeWithPiDir.Root, ".pi"), 0o755))
	requireNoError(t, SyncProject(SyncOptions{
		Project:     claudeWithPiDir,
		LibraryPath: library,
		Runner:      recordingRunner(nil, nil),
		Stdout:      ioDiscard(),
	}))
}

func TestKXN3_ReviewHardeningProbes(t *testing.T) {
	t.Parallel()

	t.Run("skill category named marketplaces under skills/ is allowed", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{
			skills: []CatalogEntry{
				{
					Type:     LibraryTypeSkill,
					Name:     "marketplaces/example",
					Category: "marketplaces",
					Path:     "marketplaces/example/SKILL.md",
				},
				{
					Type:     LibraryTypeSkill,
					Name:     "plugins/marketplaces/nested",
					Category: "plugins/marketplaces",
					Path:     "plugins/marketplaces/nested/SKILL.md",
				},
			},
		})
		for _, rel := range []string{"marketplaces/example", "plugins/marketplaces/nested"} {
			skillDir := filepath.Join(library, "skills", filepath.FromSlash(rel))
			requireNoError(t, os.MkdirAll(skillDir, 0o755))
			requireNoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: example\ndescription: example\n---\n"), 0o644))
		}
		project := createAPMProject(t, APMManifest{Targets: []string{"claude"}})
		requireNoError(t, Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Entries:     []PickEntry{{Type: LibraryTypeSkill, Name: "marketplaces/example"}},
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
		requireNoError(t, SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
	})

	t.Run("named Pick rejects legacy Pi-only targets: [agent-skills] with .pi/ before mutating apm.yml", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{
			skills: []CatalogEntry{{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"}},
		})
		requireNoError(t, os.MkdirAll(filepath.Join(library, "skills", "docker"), 0o755))
		project := createAPMProject(t, APMManifest{Targets: []string{"agent-skills"}})
		requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".pi"), 0o755))
		before := readFile(t, project.ManifestPath)

		var calls []string
		err := Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Entries:     []PickEntry{{Type: LibraryTypeSkill, Name: "docker"}},
			Runner:      recordingRunner(&calls, nil),
			Stdout:      ioDiscard(),
		})
		requireErrorContains(t, err, "targets: [pi]")
		requireEqual(t, before, readFile(t, project.ManifestPath))
		if len(calls) > 1 {
			t.Fatalf("expected Pick to stop before apm install, calls=%v", calls)
		}

		// Non-agent-skills project (targets: [claude]) with x-instill.targets: [pi] and .pi/ is NOT rejected as targets: [agent-skills].
		mixed := createAPMProject(t, APMManifest{
			Targets:  []string{"claude"},
			XInstill: &XInstillManifest{Targets: []string{"pi"}},
		})
		requireNoError(t, os.MkdirAll(filepath.Join(mixed.Root, ".pi"), 0o755))
		requireNoError(t, Pick(PickOptions{
			Project:     mixed,
			LibraryPath: library,
			Entries:     []PickEntry{{Type: LibraryTypeSkill, Name: "docker"}},
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
		requireNoError(t, SyncProject(SyncOptions{
			Project:     mixed,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
	})

	t.Run("YAML-aliased x-instill.targets resolves omp in single-load manifest projection", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{})
		requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".pi"), 0o755))
		requireNoError(t, os.WriteFile(project.ManifestPath, []byte(`name: project
version: 0.1.0
targets: [agent-skills]
x-omp-targets: &omp-targets [omp]
x-instill:
  targets: *omp-targets
dependencies:
  apm: []
  mcp: []
`), 0o644))
		requireNoError(t, SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
	})

	t.Run("YAML merge key on x-instill resolves omp targets in single-load projection", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{})
		requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".pi"), 0o755))
		requireNoError(t, os.WriteFile(project.ManifestPath, []byte(`name: project
version: 0.1.0
targets: [agent-skills]
x-omp-ext: &omp-ext
  targets: [omp]
x-instill:
  <<: *omp-ext
dependencies:
  apm: []
  mcp: []
`), 0o644))
		requireNoError(t, SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
	})

	t.Run("aliased dependencies.mcp entry remains opaque when picking an unrelated MCP server", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{
			mcp: []CatalogEntry{
				{
					Type:      LibraryTypeMCP,
					Name:      "kept",
					Transport: "stdio",
					Command:   "node",
					Args:      []string{"server.js"},
				},
				{
					Type:      LibraryTypeMCP,
					Name:      "other",
					Transport: "stdio",
					Command:   "npx",
					Args:      []string{"-y", "@example/other"},
				},
			},
		})
		project := createAPMProject(t, APMManifest{})
		requireNoError(t, os.WriteFile(project.ManifestPath, []byte(`name: project
version: 0.1.0
targets: [claude]
x-existing-mcp: &existing
  name: kept
  transport: stdio
  command: node
  args: [server.js]
dependencies:
  apm: []
  mcp:
    - *existing
`), 0o644))
		requireNoError(t, Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Entries:     []PickEntry{{Type: LibraryTypeMCP, Name: "other"}},
			NoSync:      true,
			Stdout:      ioDiscard(),
		}))
		updated := readFile(t, project.ManifestPath)
		if !strings.Contains(updated, "- *existing") {
			t.Fatalf("expected aliased MCP entry to remain preserved verbatim, got:\n%s", updated)
		}
		if strings.Count(updated, "name: kept") != 1 {
			t.Fatalf("expected aliased MCP entry not to be duplicated as a concrete entry, got:\n%s", updated)
		}
		if !strings.Contains(updated, "name: other") {
			t.Fatalf("expected unrelated picked MCP server to be added, got:\n%s", updated)
		}
	})

	t.Run("aliased dependencies.mcp entry stays visible to sync --frozen (--only=apm and VerifyOMPMCP)", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{})
		requireNoError(t, os.WriteFile(project.ManifestPath, []byte(`name: project
version: 0.1.0
targets: [agent-skills]
x-instill:
  targets: [omp]
x-existing-mcp: &existing
  name: aliased-srv
  registry: false
  transport: stdio
  command: node
  args: [server.js]
dependencies:
  apm: []
  mcp:
    - *existing
`), 0o644))
		var calls []string
		err := SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Frozen:      true,
			Runner:      recordingRunner(&calls, nil),
			Stdout:      ioDiscard(),
		})
		if err == nil {
			t.Fatalf("expected VerifyOMPMCP to fail when .omp/mcp.json is missing aliased-srv, calls=%v", calls)
		}
		sawOnlyAPM := false
		for _, c := range calls {
			if strings.Contains(c, "install") && strings.Contains(c, "--frozen") && strings.Contains(c, "--only=apm") {
				sawOnlyAPM = true
			}
		}
		if !sawOnlyAPM {
			t.Fatalf("expected apm install --frozen --only=apm for OMP-only aliased MCP, calls=%v", calls)
		}
	})

	t.Run("unrelated cyclic YAML metadata in x-instill does not suppress targets", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{})
		requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".pi"), 0o755))
		requireNoError(t, os.WriteFile(project.ManifestPath, []byte(`name: project
version: 0.1.0
targets: [agent-skills]
x-instill: &ext
  targets: [omp]
  custom: *ext
dependencies:
  apm: []
  mcp: []
`), 0o644))
		requireNoError(t, SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
	})

	t.Run("sync preflight rejects source=local skill row pointing to retired $LIBRARY/plugins/marketplaces/", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		retiredSkill := filepath.Join(library, "plugins", "marketplaces", "acme", "SKILL.md")
		requireNoError(t, os.MkdirAll(filepath.Dir(retiredSkill), 0o755))
		requireNoError(t, os.WriteFile(retiredSkill, []byte("---\nname: acme\ndescription: acme\n---\n"), 0o644))
		csvContent := "name,category,path,source,repository,ref,description\nacme,general," + retiredSkill + ",local,,,acme\n"
		requireNoError(t, os.WriteFile(filepath.Join(library, "skills", "catalog.csv"), []byte(csvContent), 0o644))
		project := createAPMProject(t, APMManifest{Targets: []string{"claude"}})
		var calls []string
		err := SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(&calls, nil),
			Stdout:      ioDiscard(),
		})
		requireErrorContains(t, err, "retired marketplaces")
		for _, c := range calls {
			if strings.Contains(c, "install") {
				t.Fatalf("expected sync preflight to stop before apm install, calls=%v", calls)
			}
		}
	})

	t.Run("interactive picker preflight rejects legacy Pi-only and retired mirror before opening TUI", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		legacyPi := createAPMProject(t, APMManifest{Targets: []string{"agent-skills"}})
		requireNoError(t, os.MkdirAll(filepath.Join(legacyPi.Root, ".pi"), 0o755))
		_, err := loadPickTypeStates(legacyPi, library)
		requireErrorContains(t, err, "targets: [pi]")

		retiredDep := filepath.Join(library, "plugins", "marketplaces", "acme", "pkg")
		retiredProj := createAPMProject(t, APMManifest{
			Targets: []string{"claude"},
			Dependencies: APMDependencies{
				APM: []APMDependency{{Local: retiredDep}},
			},
		})
		_, err = loadPickTypeStates(retiredProj, library)
		requireErrorContains(t, err, "retired marketplaces")
	})

	t.Run("source-empty plugin row under plugins/plugins/marketplaces/ is allowed", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{
			plugins: []CatalogEntry{
				{
					Type:     LibraryTypePlugin,
					Name:     "nested-plugin",
					Category: "plugins/marketplaces",
					Path:     "plugins/marketplaces/example/plugin.json",
				},
			},
		})
		pluginFile := filepath.Join(library, "plugins", "plugins", "marketplaces", "example", "plugin.json")
		requireNoError(t, os.MkdirAll(filepath.Dir(pluginFile), 0o755))
		requireNoError(t, os.WriteFile(pluginFile, []byte(`{"name":"nested-plugin"}`), 0o644))
		project := createAPMProject(t, APMManifest{Targets: []string{"claude"}})
		requireNoError(t, SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
	})

	t.Run("quoted literal << key in x-instill is not treated as YAML merge", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{})
		requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".pi"), 0o755))
		requireNoError(t, os.WriteFile(project.ManifestPath, []byte(`name: project
version: 0.1.0
targets: [agent-skills]
x-instill:
  "<<":
    targets: [omp]
dependencies:
  apm: []
  mcp: []
`), 0o644))
		err := SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		})
		requireErrorContains(t, err, "targets: [pi]")
	})

	t.Run("deep valid x-instill merge sequence (>256 maps) does not silently discard targets", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{})
		requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".pi"), 0o755))
		var b strings.Builder
		b.WriteString("name: project\nversion: 0.1.0\ntargets: [agent-skills]\n")
		b.WriteString("x-instill:\n  <<:\n")
		for i := range 260 {
			fmt.Fprintf(&b, "    - {k%d: v%d}\n", i, i)
		}
		b.WriteString("    - {targets: [omp]}\n")
		b.WriteString("dependencies:\n  apm: []\n  mcp: []\n")
		requireNoError(t, os.WriteFile(project.ManifestPath, []byte(b.String()), 0o644))
		requireNoError(t, SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
	})

	t.Run("blank target entry targets: [\"\"] with .pi/ does not trigger legacy agent-skills error", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		project := createAPMProject(t, APMManifest{})
		requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".pi"), 0o755))
		requireNoError(t, os.WriteFile(project.ManifestPath, []byte(`name: project
version: 0.1.0
targets: [""]
dependencies:
  apm: []
  mcp: []
`), 0o644))
		requireNoError(t, SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
	})

	t.Run("requesting update or removal of aliased dependencies.mcp entry fails per ADR 0005", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{
			mcp: []CatalogEntry{
				{
					Type:      LibraryTypeMCP,
					Name:      "kept",
					Transport: "stdio",
					Command:   "deno",
					Args:      []string{"run", "server.ts"},
				},
			},
		})
		project := createAPMProject(t, APMManifest{})
		rawManifest := `name: project
version: 0.1.0
targets: [claude]
x-existing-mcp: &existing
  name: kept
  registry: false
  transport: stdio
  command: node
  args: [server.js]
dependencies:
  apm: []
  mcp:
    - *existing
`
		requireNoError(t, os.WriteFile(project.ManifestPath, []byte(rawManifest), 0o644))

		err := Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Entries:     []PickEntry{{Type: LibraryTypeMCP, Name: "kept"}},
			NoSync:      true,
			Stdout:      ioDiscard(),
		})
		requireErrorContains(t, err, "alias")
		requireEqual(t, rawManifest, readFile(t, project.ManifestPath))

		err = Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Entries:     []PickEntry{{Type: LibraryTypeMCP, Name: "kept", Remove: true}},
			NoSync:      true,
			Stdout:      ioDiscard(),
		})
		requireErrorContains(t, err, "alias")
		requireEqual(t, rawManifest, readFile(t, project.ManifestPath))
	})

	t.Run("replacing targets rejects merge-inherited x-instill omp targets rather than silently leaving omp active", func(t *testing.T) {
		t.Parallel()
		project := createAPMProject(t, APMManifest{})
		rawManifest := `name: project
version: 0.1.0
targets: [agent-skills]
defaults: &d
  targets: [omp]
x-instill:
  <<: *d
dependencies:
  apm: []
  mcp: []
`
		requireNoError(t, os.WriteFile(project.ManifestPath, []byte(rawManifest), 0o644))
		err := SetProjectTargets(SetTargetsOptions{
			Project: project,
			Targets: []string{"claude"},
			Stdout:  ioDiscard(),
		})
		requireErrorContains(t, err, "merge")
		requireEqual(t, rawManifest, readFile(t, project.ManifestPath))
	})

	t.Run("sync preflight rejects absolute retired mirror path on source=git plugin row while allowing repo-relative marketplaces/ path", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{})
		retiredAbs := filepath.Join(library, "plugins", "marketplaces", "acme")
		csvContent := "name,category,path,source,repository,ref,description\n" +
			"bad-git,general," + retiredAbs + ",git,https://github.com/acme/repo.git,0123456789abcdef0123456789abcdef01234567,bad\n"
		requireNoError(t, os.WriteFile(filepath.Join(library, "plugins", "catalog.csv"), []byte(csvContent), 0o644))
		project := createAPMProject(t, APMManifest{Targets: []string{"claude"}})
		var calls []string
		err := SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(&calls, nil),
			Stdout:      ioDiscard(),
		})
		requireErrorContains(t, err, "retired marketplaces")
		for _, c := range calls {
			if strings.Contains(c, "install") {
				t.Fatalf("expected sync preflight to stop before apm install, calls=%v", calls)
			}
		}

		// Repo-relative marketplaces/acme path on source=git MUST remain allowed.
		okCSV := "name,category,path,source,repository,ref,description\n" +
			"ok-git,general,marketplaces/acme,git,https://github.com/acme/repo.git,0123456789abcdef0123456789abcdef01234567,ok\n"
		requireNoError(t, os.WriteFile(filepath.Join(library, "plugins", "catalog.csv"), []byte(okCSV), 0o644))
		requireNoError(t, SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
	})
}

// Named Pick must reject a source=git skill row whose path is the absolute
// retired $LIBRARY/plugins/marketplaces/... mirror before mutating apm.yml,
// while a repository-relative marketplaces/... git skill row is allowed.
func TestKXN13_NamedPickRejectsAbsoluteRetiredGitSkillRowBeforeMutation(t *testing.T) {
	t.Parallel()

	const sha = "0123456789abcdef0123456789abcdef01234567"

	writeSkillCatalog := func(t *testing.T, library, csv string) {
		t.Helper()
		requireNoError(t, os.WriteFile(filepath.Join(library, "skills", "catalog.csv"), []byte(csv), 0o644))
	}

	t.Run("absolute retired $LIBRARY/plugins/marketplaces git skill row is rejected before mutation", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{
			mcp: []CatalogEntry{{
				Type:      LibraryTypeMCP,
				Name:      "other",
				Transport: "stdio",
				Command:   "npx",
				Args:      []string{"-y", "@example/other"},
			}},
		})
		retiredAbs := filepath.Join(library, "plugins", "marketplaces", "acme", "SKILL.md")
		writeSkillCatalog(t, library,
			"name,category,path,source,repository,ref,description\n"+
				"bad-git,general,"+retiredAbs+",git,https://github.com/acme/repo.git,"+sha+",bad\n")
		project := createAPMProject(t, APMManifest{Targets: []string{"claude"}})
		before := readFile(t, project.ManifestPath)

		var calls []string
		err := Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Entries:     []PickEntry{{Type: LibraryTypeMCP, Name: "other"}},
			NoSync:      true,
			Runner:      recordingRunner(&calls, nil),
			Stdout:      ioDiscard(),
		})
		requireErrorContains(t, err, "retired marketplaces")
		requireEqual(t, before, readFile(t, project.ManifestPath))
		if len(calls) != 0 {
			t.Fatalf("expected Pick to fail before any runner call, calls=%v", calls)
		}

		// Sync parity: the same row is rejected before apm install.
		var syncCalls []string
		syncErr := SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(&syncCalls, nil),
			Stdout:      ioDiscard(),
		})
		requireErrorContains(t, syncErr, "retired marketplaces")
		assertCommands(t, syncCalls, []string{"apm --version"})
	})

	t.Run("repository-relative marketplaces git skill row is allowed", func(t *testing.T) {
		t.Parallel()
		library := createCatalogLibrary(t, catalogLibrarySeed{
			mcp: []CatalogEntry{{
				Type:      LibraryTypeMCP,
				Name:      "other",
				Transport: "stdio",
				Command:   "npx",
				Args:      []string{"-y", "@example/other"},
			}},
		})
		writeSkillCatalog(t, library,
			"name,category,path,source,repository,ref,description\n"+
				"repo/marketplaces/ok,general,marketplaces/ok,git,https://github.com/acme/repo.git,"+sha+",ok\n")
		project := createAPMProject(t, APMManifest{Targets: []string{"claude"}})
		requireNoError(t, Pick(PickOptions{
			Project:     project,
			LibraryPath: library,
			Entries:     []PickEntry{{Type: LibraryTypeMCP, Name: "other"}},
			NoSync:      true,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
		requireNoError(t, SyncProject(SyncOptions{
			Project:     project,
			LibraryPath: library,
			Runner:      recordingRunner(nil, nil),
			Stdout:      ioDiscard(),
		}))
	})
}
