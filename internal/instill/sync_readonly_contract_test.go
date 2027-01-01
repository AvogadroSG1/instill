package instill

import (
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
