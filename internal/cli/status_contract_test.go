package cli

// Contract for instill-ahq.13 (CLI surface): grouped instill status
// output, the --portable flag, and the exit-code contract. Main-authored;
// the implementer must not edit this file.
//
// Pinned seams and rules:
//   - `instill status` accepts --portable and forwards it as
//     StatusOptions.Portable.
//   - Informational drift/warnings exit 0; missing apm.yml exits
//     non-zero; --portable violations exit non-zero.
//   - CLI contract tests must NOT use t.Parallel() (helper uses
//     t.Setenv("INSTILL_LIBRARY_PATH", ...)).

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AvogadroSG1/instill/internal/instill"
)

func ahq13StatusRunner(calls *[]string) instill.CommandRunner {
	return func(name string, args ...string) ([]byte, error) {
		command := strings.TrimSpace(name + " " + strings.Join(args, " "))
		if calls != nil {
			*calls = append(*calls, command)
		}
		if command == "apm --version" {
			return []byte("apm 1.0.2\n"), nil
		}
		if name == "apm" && len(args) > 0 && args[0] == "audit" {
			return []byte(`{"schema_version":1,"passed":true,"complete":true,"checks":[],"summary":{"total":0,"passed":0,"failed":0,"warned":0,"not_run":0},"policy":{}}`), nil
		}
		return []byte("ok\n"), nil
	}
}

func TestContractStatusCLIReportsGroupedSections(t *testing.T) {
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{
		skills: []catalogFixture{
			{typ: "skill", name: "docker", path: "docker/SKILL.md"},
			{typ: "skill", name: "golang-cli", path: "golang-cli/SKILL.md"},
		},
	})
	root := createAPMProjectRoot(t, instill.APMManifest{
		Dependencies: instill.APMDependencies{
			APM: instill.LocalDependencies(
				filepath.Join(library, "skills", "docker"),
				filepath.Join(library, "skills", "missing"),
			),
		},
	})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"status"},
		cwd:    root,
		runner: ahq13StatusRunner(nil),
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	got := stdout.String()
	for _, want := range []string{
		"## Library vs. manifest",
		"## Install & lock state",
		"## Pi/OMP overlays & runtime checks",
		"available in library: skill golang-cli",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("stdout = %q, want %q", got, want)
		}
	}
}

func TestContractStatusCLIPortableRejectsEscapingDependency(t *testing.T) {
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{})
	root := createAPMProjectRoot(t, instill.APMManifest{
		Dependencies: instill.APMDependencies{
			APM: instill.LocalDependencies("../outside-skill"),
		},
	})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"status", "--portable"},
		cwd:    root,
		runner: ahq13StatusRunner(nil),
	})

	if code == 0 {
		t.Fatalf("execute() = 0, want non-zero for --portable violation; stdout = %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "portable") {
		t.Fatalf("stderr = %q, want portable violation", stderr.String())
	}
}

func TestContractStatusCLIPortablePassesInRepoDependency(t *testing.T) {
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{})
	root := createAPMProjectRoot(t, instill.APMManifest{
		Dependencies: instill.APMDependencies{
			APM: instill.LocalDependencies("./vendor/skill"),
		},
	})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"status", "--portable"},
		cwd:    root,
		runner: ahq13StatusRunner(nil),
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0 for in-repo dependency; stderr = %q", code, stderr.String())
	}
}

func TestContractStatusCLIMissingManifestExitsNonZero(t *testing.T) {
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{})
	root := t.TempDir()
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"status"},
		cwd:    root,
		runner: ahq13StatusRunner(nil),
	})

	if code == 0 {
		t.Fatalf("execute() = 0, want non-zero when apm.yml is missing; stdout = %q", stdout.String())
	}
}
