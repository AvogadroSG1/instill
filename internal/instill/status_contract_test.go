package instill

// Contract for instill-ahq.13: grouped instill status diagnostics, offline
// apm audit integration, and the --portable gate. Main-authored; the
// implementer must not edit this file.
//
// Pinned seams and rules:
//   - ProjectStatus(StatusOptions) gains StatusOptions.Portable bool; the
//     CLI exposes it as `instill status --portable`.
//   - Output is grouped under exactly these headers, in this order:
//     "## Library vs. manifest", "## Install & lock state",
//     "## Pi/OMP overlays & runtime checks". Existing finding line formats
//     ("removed from library: skill <name>", "available in library: ...",
//     "hash mismatch: ...") are preserved under section 1.
//   - Section 2 runs RunAPMAudit (apm audit --ci --no-policy --no-drift
//     --no-fail-fast -f json) and applies OMPOnlyAuditWaiver. Failing
//     checks render as informational lines (exit 0); a check named
//     "LockfileFormatError" is a hard error naming the check and the
//     `apm install` recovery. Audit details mentioning a local dependency
//     path map to canonical "<type>:<name>" names.
//   - Section 3 renders VerifyOMPMCP and verifyExtensionsFrozen failures
//     as warnings (exit 0), plus PiMCPDiagnostics, SiblingMCPWarnings,
//     global-vs-project double-load warnings (project-wired extension
//     basenames colliding with ~/.omp/plugins/, ~/.omp/agent/extensions/,
//     ~/.pi/agent/extensions/), the .pi/mcp-adapter.json coexistence
//     warning on Pi projects, and best-effort pi (< 1.10.0) /
//     omp (< 19.8.6) version-floor warnings probed via the StatusOptions
//     Runner as "<binary> --version" only for active targets and only
//     when the probe succeeds.
//   - Exit 0 for informational drift/warnings; non-zero only on
//     missing/malformed apm.yml, apm unavailable/outdated,
//     LockfileFormatError, or --portable violations.
//   - --portable rejects dependencies.apm local paths escaping the
//     project root (absolute, ~/..., or ../ outside the repo) and
//     dependencies.mcp absolute/home-dir executable or argument paths or
//     loopback URLs (localhost, 127.0.0.1, ::1). In-repo ./... paths and
//     private Git URLs pass.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type ahq13Runner struct {
	calls      *[]string
	auditJSON  string
	piVersion  string
	ompVersion string
	piErr      bool
	ompErr     bool
}

func (r *ahq13Runner) Run(name string, args ...string) ([]byte, error) {
	command := strings.TrimSpace(name + " " + strings.Join(args, " "))
	if r.calls != nil {
		*r.calls = append(*r.calls, command)
	}
	switch {
	case name == "apm" && len(args) == 1 && args[0] == "--version":
		return []byte("apm 1.0.2\n"), nil
	case name == "apm" && len(args) > 0 && args[0] == "audit":
		if r.auditJSON != "" {
			return []byte(r.auditJSON), nil
		}
		return []byte(ahq13AuditPassing), nil
	case name == "pi" && len(args) == 1 && args[0] == "--version":
		if r.piErr {
			return nil, errors.New("exec: \"pi\": executable file not found in $PATH")
		}
		if r.piVersion != "" {
			return []byte(r.piVersion + "\n"), nil
		}
		return nil, errors.New("exec: \"pi\": executable file not found in $PATH")
	case name == "omp" && len(args) == 1 && args[0] == "--version":
		if r.ompErr {
			return nil, errors.New("exec: \"omp\": executable file not found in $PATH")
		}
		if r.ompVersion != "" {
			return []byte(r.ompVersion + "\n"), nil
		}
		return nil, errors.New("exec: \"omp\": executable file not found in $PATH")
	}
	return []byte("ok\n"), nil
}

const ahq13AuditPassing = `{"schema_version":1,"passed":true,"complete":true,"checks":[],"summary":{"total":0,"passed":0,"failed":0,"warned":0,"not_run":0},"policy":{}}`

func ahq13Status(t *testing.T, library string, project Project, runner *ahq13Runner, portable bool) (string, error) {
	t.Helper()
	var stdout bytes.Buffer
	err := ProjectStatus(StatusOptions{
		Project:     project,
		LibraryPath: library,
		Runner:      runner.Run,
		Stdout:      &stdout,
		Portable:    portable,
	})
	return stdout.String(), err
}

func TestContractStatusGroupedSectionsAndPreservedFindings(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{
			{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"},
			{Type: LibraryTypeSkill, Name: "golang-cli", Path: "golang-cli/SKILL.md"},
		},
		instructions: []CatalogEntry{
			{Type: LibraryTypeInstruction, Name: "python-rules", Path: "python-rules/INSTRUCTION.md"},
		},
	})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(
				filepath.Join(library, "skills", "docker"),
				filepath.Join(library, "skills", "missing"),
			),
		},
	})
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".apm", "instructions"), 0o755))
	requireNoError(t, os.WriteFile(
		filepath.Join(project.Root, ".apm", "instructions", "python-rules.instructions.md"),
		[]byte("# stale instruction\n"), 0o644))

	got, err := ahq13Status(t, library, project, &ahq13Runner{}, false)
	requireNoError(t, err)

	first := strings.Index(got, "## Library vs. manifest")
	second := strings.Index(got, "## Install & lock state")
	third := strings.Index(got, "## Pi/OMP overlays & runtime checks")
	if first < 0 || second < 0 || third < 0 || first >= second || second >= third {
		t.Fatalf("stdout = %q, want three grouped section headers in order", got)
	}
	removed := strings.Index(got, "removed from library: skill missing")
	available := strings.Index(got, "available in library: skill golang-cli")
	hash := strings.Index(got, "hash mismatch: instruction python-rules")
	if removed < first || removed > second || available < first || available > second || hash < first || hash > second {
		t.Fatalf("stdout = %q, want preserved section-1 findings under the first header", got)
	}
}

func TestContractStatusAuditMapsLocalPathToCanonicalName(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{
		skills: []CatalogEntry{{Type: LibraryTypeSkill, Name: "docker", Path: "docker/SKILL.md"}},
	})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(filepath.Join(library, "skills", "docker")),
		},
	})
	runner := &ahq13Runner{auditJSON: `{"schema_version":1,"passed":false,"complete":true,"checks":[{"name":"drift","passed":false,"message":"local dependency drifted","details":["` + filepath.Join(library, "skills", "docker") + ` is stale"]}],"summary":{"total":1,"passed":0,"failed":1,"warned":0,"not_run":0},"policy":{}}`}

	got, err := ahq13Status(t, library, project, runner, false)
	requireNoError(t, err) // informational audit failure: exit 0
	requireContains(t, got, "drift")
	requireContains(t, got, "skill:docker")
}

func TestContractStatusOMPOnlyConfigConsistencyWaiver(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Targets:  []string{"agent-skills"},
		XInstill: &XInstillManifest{Targets: []string{"omp"}},
		Dependencies: APMDependencies{
			MCP: []MCPDependency{{
				Name:      "self-server",
				Transport: "stdio",
				Registry:  false,
				Command:   "self-server",
			}},
		},
	})
	runner := &ahq13Runner{auditJSON: `{"schema_version":1,"passed":false,"complete":true,"checks":[{"name":"config-consistency","passed":false,"message":"omp config inconsistent","details":[]}],"summary":{"total":1,"passed":0,"failed":1,"warned":0,"not_run":0},"policy":{}}`}

	got, err := ahq13Status(t, library, project, runner, false)
	requireNoError(t, err)
	requireContains(t, got, "waived")
	requireNotContains(t, got, "audit failed: config-consistency")
}

func TestContractStatusLockfileFormatErrorIsHardError(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	runner := &ahq13Runner{auditJSON: `{"schema_version":1,"passed":false,"complete":true,"checks":[{"name":"LockfileFormatError","passed":false,"message":"apm.lock.yaml is malformed","details":[]}],"summary":{"total":1,"passed":0,"failed":1,"warned":0,"not_run":0},"policy":{}}`}

	_, err := ahq13Status(t, library, project, runner, false)
	if err == nil {
		t.Fatal("ProjectStatus() error = nil, want LockfileFormatError hard error")
	}
	requireContains(t, ErrorMessage(err), "LockfileFormatError")
	requireContains(t, ErrorMessage(err), "apm install")
}

func TestContractStatusOMPMCPDriftIsWarningNotFailure(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Targets:  []string{"agent-skills"},
		XInstill: &XInstillManifest{Targets: []string{"omp"}},
		Dependencies: APMDependencies{
			MCP: []MCPDependency{{
				Name:      "self-server",
				Transport: "stdio",
				Registry:  false,
				Command:   "self-server",
			}},
		},
	})
	// No .omp/mcp.json or ledger: VerifyOMPMCP would hard-fail; status
	// must render it as a warning and still exit 0.
	got, err := ahq13Status(t, library, project, &ahq13Runner{}, false)
	requireNoError(t, err)
	requireContains(t, got, ".omp/mcp.json")
}

func TestContractStatusPiAdapterCoexistenceWarning(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
	requireNoError(t, os.MkdirAll(filepath.Join(project.Root, ".pi"), 0o755))
	requireNoError(t, os.WriteFile(filepath.Join(project.Root, ".pi", "mcp-adapter.json"), []byte("{}\n"), 0o644))

	got, err := ahq13Status(t, library, project, &ahq13Runner{piErr: true}, false)
	requireNoError(t, err)
	requireContains(t, got, ".pi/mcp-adapter.json")
}

func TestContractStatusVersionFloorWarningsOnlyForActiveTargets(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
	calls := []string{}
	runner := &ahq13Runner{calls: &calls, piVersion: "pi 1.9.0", ompErr: true}

	got, err := ahq13Status(t, library, project, runner, false)
	requireNoError(t, err)
	requireContains(t, got, "1.10.0")
	requireContains(t, got, "pi")
	if !strings.Contains(strings.Join(calls, "\n"), "pi --version") {
		t.Fatalf("calls = %v, want a pi --version probe", calls)
	}
	if strings.Contains(strings.Join(calls, "\n"), "omp --version") {
		t.Fatalf("calls = %v, want no omp probe for a pi-only project", calls)
	}
}

func TestContractStatusVersionFloorSilentWhenCurrentOrAbsent(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Targets:  []string{"agent-skills"},
		XInstill: &XInstillManifest{Targets: []string{"omp"}},
	})
	got, err := ahq13Status(t, library, project, &ahq13Runner{ompVersion: "omp 19.8.6"}, false)
	requireNoError(t, err)
	requireNotContains(t, got, "19.8.6")

	got, err = ahq13Status(t, library, project, &ahq13Runner{ompErr: true}, false)
	requireNoError(t, err)
	requireNotContains(t, got, "19.8.6")
}

func TestContractStatusGlobalDoubleLoadWarning(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{Targets: []string{"pi"}})
	source := filepath.Join(project.Root, ".agents", "skills", "x", "foo.ts")
	requireNoError(t, os.MkdirAll(filepath.Dir(source), 0o755))
	requireNoError(t, os.WriteFile(source, []byte("export const foo = 1;\n"), 0o644))
	dest := filepath.Join(project.Root, ".pi", "extensions", "foo.ts")
	requireNoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
	requireNoError(t, os.Symlink(filepath.FromSlash("../../.agents/skills/x/foo.ts"), dest))
	requireNoError(t, os.WriteFile(filepath.Join(project.Root, ".pi", ".instill-extensions.json"), []byte("{\"entries\": [{\"path\": \".pi/extensions/foo.ts\", \"target\": \".agents/skills/x/foo.ts\"}]}\n"), 0o644))

	global := filepath.Join(home, ".pi", "agent", "extensions", "foo.ts")
	requireNoError(t, os.MkdirAll(filepath.Dir(global), 0o755))
	requireNoError(t, os.WriteFile(global, []byte("export const foo = 1;\n"), 0o644))

	got, err := ahq13Status(t, library, project, &ahq13Runner{piErr: true}, false)
	requireNoError(t, err)
	requireContains(t, got, "double")
	requireContains(t, got, "foo.ts")
}

func TestContractStatusLocalOnlyAndMachineBoundFlags(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	external := filepath.Join(t.TempDir(), "external-skill")
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: localDependencies(external),
			MCP: []MCPDependency{{
				Name:      "local-server",
				Transport: "stdio",
				Registry:  false,
				Command:   "/usr/local/bin/local-server",
			}},
		},
	})

	got, err := ahq13Status(t, library, project, &ahq13Runner{}, false)
	requireNoError(t, err)
	requireContains(t, got, "local-only")
	requireContains(t, got, "machine-bound")
	requireContains(t, got, "local-server")
}

func TestContractStatusPortableRejectsEscapingLocalPaths(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})

	for _, dep := range []string{
		filepath.Join(t.TempDir(), "outside-skill"),
		"../outside-skill",
		"~/outside-skill",
	} {
		project := createAPMProject(t, APMManifest{
			Dependencies: APMDependencies{APM: localDependencies(dep)},
		})
		_, err := ahq13Status(t, library, project, &ahq13Runner{}, true)
		if err == nil {
			t.Fatalf("ProjectStatus(--portable) with dep %q: error = nil, want portable violation", dep)
		}
		requireContains(t, ErrorMessage(err), "portable")
		requireContains(t, ErrorMessage(err), dep)
	}
}

func TestContractStatusPortableRejectsMachineBoundMCP(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})

	cases := []MCPDependency{
		{Name: "abs-cmd", Transport: "stdio", Command: "/usr/local/bin/server"},
		{Name: "home-arg", Transport: "stdio", Command: "server", Args: []string{"~/config.json"}},
		{Name: "loopback", Transport: "http", URL: "http://127.0.0.1:8080/mcp"},
		{Name: "localhost", Transport: "http", URL: "http://localhost:8080/mcp"},
		{Name: "ipv6-loopback", Transport: "http", URL: "http://[::1]:8080/mcp"},
	}
	for _, dep := range cases {
		project := createAPMProject(t, APMManifest{
			Dependencies: APMDependencies{MCP: []MCPDependency{dep}},
		})
		_, err := ahq13Status(t, library, project, &ahq13Runner{}, true)
		if err == nil {
			t.Fatalf("ProjectStatus(--portable) with MCP %q: error = nil, want portable violation", dep.Name)
		}
		requireContains(t, ErrorMessage(err), "portable")
	}
}

func TestContractStatusPortablePassesInRepoAndPrivateGit(t *testing.T) {
	t.Parallel()

	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{
		Dependencies: APMDependencies{
			APM: []APMDependency{
				{Local: "./vendor/skill"},
				{Git: &GitDependency{Repository: "https://git.internal.example/team/skills.git", Path: "skill", Ref: "main"}},
			},
			MCP: []MCPDependency{{
				Name:      "remote-server",
				Transport: "http",
				URL:       "https://mcp.internal.example/server",
			}},
		},
	})

	_, err := ahq13Status(t, library, project, &ahq13Runner{}, true)
	requireNoError(t, err)
}

func TestContractStatusLockfileFormatErrorTopLevelErrors(t *testing.T) {
	t.Parallel()
	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	runner := &ahq13Runner{auditJSON: `{"schema_version":1,"passed":false,"complete":true,"checks":[],"errors":[{"code":"LockfileFormatError","message":"apm.lock.yaml is malformed"}],"summary":{"total":0,"passed":0,"failed":0,"warned":0,"not_run":0},"policy":{}}`}
	_, err := ahq13Status(t, library, project, runner, false)
	if err == nil {
		t.Fatal("ProjectStatus() error = nil, want top-level LockfileFormatError hard error")
	}
	requireContains(t, ErrorMessage(err), "LockfileFormatError")
	requireContains(t, ErrorMessage(err), "apm install")
}

func TestContractStatusLockfileExistsInvalidYAMLIsHardError(t *testing.T) {
	t.Parallel()
	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	runner := &ahq13Runner{auditJSON: `{"schema_version":1,"passed":false,"complete":true,"checks":[{"name":"lockfile-exists","passed":false,"message":"invalid deployment record","details":[]}],"summary":{"total":1,"passed":0,"failed":1,"warned":0,"not_run":0},"policy":{}}`}
	_, err := ahq13Status(t, library, project, runner, false)
	if err == nil {
		t.Fatal("ProjectStatus() error = nil, want lockfile-exists invalid record hard error")
	}
	requireContains(t, ErrorMessage(err), "LockfileFormatError")
}

func TestContractStatusMissingLockfileIsInformational(t *testing.T) {
	t.Parallel()
	library := createCatalogLibrary(t, catalogLibrarySeed{})
	project := createAPMProject(t, APMManifest{})
	runner := &ahq13Runner{auditJSON: `{"schema_version":1,"passed":false,"complete":true,"checks":[{"name":"lockfile-exists","passed":false,"message":"lockfile not found","details":[]}],"summary":{"total":1,"passed":0,"failed":1,"warned":0,"not_run":0},"policy":{}}`}
	_, err := ahq13Status(t, library, project, runner, false)
	requireNoError(t, err)
}
