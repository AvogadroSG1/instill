package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AvogadroSG1/instill/internal/instill"
)

func TestSyncCLIReportsSummary(t *testing.T) {
	library := createCatalogLibrary(t, cliCatalogLibrarySeed{skills: []catalogFixture{{typ: "skill", name: "docker", path: "docker/SKILL.md"}}})
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	root := createAPMProjectRoot(t, instill.APMManifest{
		Dependencies: instill.APMDependencies{
			APM: instill.LocalDependencies(filepath.Join(library, "skills", "docker")),
			MCP: []instill.MCPDependency{{Name: "local-db", Command: "sqlite-mcp"}},
		},
	})
	if err := os.MkdirAll(filepath.Join(root, ".apm", "instructions"), 0o755); err != nil {
		t.Fatalf("MkdirAll(instructions) error = %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".apm", "prompts"), 0o755); err != nil {
		t.Fatalf("MkdirAll(prompts) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".apm", "instructions", "python.instructions.md"), []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile(instruction) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".apm", "prompts", "debug.prompt.md"), []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile(prompt) error = %v", err)
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"sync"},
		cwd:    root,
		runner: recordingRunner(nil),
	})

	if code != 0 {
		t.Fatalf("execute() = %d, want 0; stderr = %q", code, stderr.String())
	}
	if stdout.String() != "ok: synced\n" {
		t.Fatalf("stdout = %q, want %q", stdout.String(), "ok: synced\n")
	}
}

func TestSyncCLIDoesNotRepairMCPFromConfiguredLibrary(t *testing.T) {
	library := createLibrary(t)
	if err := os.MkdirAll(filepath.Join(library, "mcp"), 0o755); err != nil {
		t.Fatalf("MkdirAll(mcp) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(library, "mcp", "catalog.csv"), []byte("name,transport,command,args,url,env,description\nlocal-http,http,,,https://example.test/mcp,,HTTP fixture\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(mcp/catalog.csv) error = %v", err)
	}
	t.Setenv("INSTILL_LIBRARY_PATH", library)

	root := createAPMProjectRoot(t, instill.APMManifest{
		Dependencies: instill.APMDependencies{
			MCP: []instill.MCPDependency{{Name: "local-http"}},
		},
	})

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := execute(commandConfig{
		stdout: &stdout,
		stderr: &stderr,
		args:   []string{"sync"},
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
	want := instill.MCPDependency{Name: "local-http"}
	if len(manifest.Dependencies.MCP) != 1 || manifest.Dependencies.MCP[0].Name != want.Name || manifest.Dependencies.MCP[0].Transport != want.Transport || manifest.Dependencies.MCP[0].URL != want.URL {
		t.Fatalf("manifest MCP = %#v, want manifest left unchanged %#v", manifest.Dependencies.MCP, []instill.MCPDependency{want})
	}
}

func TestKXN4_CLIStreamInjectionCollisionPromptsUseCommandConfigStreams(t *testing.T) {
	t.Run("sync prompts via injected stdin and writers on extension and hook-index collisions", func(t *testing.T) {
		library := createCatalogLibrary(t, cliCatalogLibrarySeed{skills: []catalogFixture{{typ: "skill", name: "docker", path: "docker/SKILL.md"}}})
		t.Setenv("INSTILL_LIBRARY_PATH", library)

		root := createAPMProjectRoot(t, instill.APMManifest{
			Targets: []string{"pi"},
			Dependencies: instill.APMDependencies{
				APM: instill.LocalDependencies(filepath.Join(library, "skills", "docker")),
			},
		})
		// Seed a bundle in .agents/skills and colliding unmanaged destinations.
		if err := os.MkdirAll(filepath.Join(root, ".agents", "skills", "ext-bundle", "extensions"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".agents", "skills", "ext-bundle", "extensions", "collide.ts"), []byte("export const c = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, ".agents", "skills", "hook-bundle", "hooks"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".agents", "skills", "hook-bundle", "hooks", "hooks.json"), []byte(`{"hooks":{"Stop":[{"type":"command","command":"echo stop"}]}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, ".pi", "extensions"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".pi", "extensions", "collide.ts"), []byte("// unmanaged\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".pi", ".instill-hooks.json"), []byte(`{"unmanaged":true}`), 0o644); err != nil {
			t.Fatal(err)
		}

		pipeR, pipeW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pipeR.Close() })
		_, _ = pipeW.WriteString("y\n")
		_ = pipeW.Close()

		var stdout, stderr bytes.Buffer
		code := execute(commandConfig{
			stdin:  pipeR,
			stdout: &stdout,
			stderr: &stderr,
			isTTY:  func(*os.File) bool { return true },
			args:   []string{"sync"},
			cwd:    root,
			runner: recordingRunner(nil),
		})
		if code != 0 {
			t.Fatalf("execute(sync) = %d, want 0; stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		combined := stdout.String() + stderr.String()
		if !strings.Contains(combined, ".pi/extensions/collide.ts") || !strings.Contains(combined, ".pi/.instill-hooks.json") {
			t.Fatalf("expected collision prompt naming both paths on injected writers, got %q", combined)
		}
	})

	t.Run("pick and add-hooks prompt via injected stdin and writers on unmanaged collisions", func(t *testing.T) {
		library := createCatalogLibrary(t, cliCatalogLibrarySeed{skills: []catalogFixture{{typ: "skill", name: "docker", path: "docker/SKILL.md"}}})
		if err := os.MkdirAll(filepath.Join(library, "skills", "docker", "extensions"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(library, "skills", "docker", "extensions", "docker.ts"), []byte("export const d = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("INSTILL_LIBRARY_PATH", library)

		root := createAPMProjectRoot(t, instill.APMManifest{Targets: []string{"pi"}})
		if err := os.MkdirAll(filepath.Join(root, ".agents", "skills", "docker", "extensions"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".agents", "skills", "docker", "extensions", "docker.ts"), []byte("export const d = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, ".pi", "extensions"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".pi", "extensions", "docker.ts"), []byte("// hand-authored\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".pi", "extensions", "instill-sync.ts"), []byte("// hand-authored sync\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		// 1. Named CLI pick uses cfg.stdin + cfg.isTTY to accept collision.
		pickR, pickW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pickR.Close() })
		_, _ = pickW.WriteString("y\n")
		_ = pickW.Close()

		var pickOut, pickErr bytes.Buffer
		code := execute(commandConfig{
			stdin:  pickR,
			stdout: &pickOut,
			stderr: &pickErr,
			isTTY:  func(*os.File) bool { return true },
			args:   []string{"pick", "skill:docker"},
			cwd:    root,
			runner: recordingRunner(nil),
		})
		if code != 0 {
			t.Fatalf("execute(pick) = %d, want 0; stdout=%q stderr=%q", code, pickOut.String(), pickErr.String())
		}

		// 2. add-hooks declines collision ("n\n") via cfg.stdin and preserves unmanaged instill-sync.ts.
		hookNoR, hookNoW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hookNoR.Close() })
		_, _ = hookNoW.WriteString("n\n")
		_ = hookNoW.Close()

		var hookNoOut, hookNoErr bytes.Buffer
		code = execute(commandConfig{
			stdin:  hookNoR,
			stdout: &hookNoOut,
			stderr: &hookNoErr,
			isTTY:  func(*os.File) bool { return true },
			args:   []string{"add-hooks"},
			cwd:    root,
		})
		if code == 0 {
			t.Fatalf("execute(add-hooks decline) = 0, want non-zero")
		}
		gotSync, err := os.ReadFile(filepath.Join(root, ".pi", "extensions", "instill-sync.ts"))
		if err != nil || string(gotSync) != "// hand-authored sync\n" {
			t.Fatalf("instill-sync.ts overwritten on decline: %q (%v)", gotSync, err)
		}

		// 3. add-hooks accepts collision ("y\n") via cfg.stdin and writes managed instill-sync.ts.
		hookYesR, hookYesW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hookYesR.Close() })
		_, _ = hookYesW.WriteString("y\n")
		_ = hookYesW.Close()

		var hookYesOut, hookYesErr bytes.Buffer
		code = execute(commandConfig{
			stdin:  hookYesR,
			stdout: &hookYesOut,
			stderr: &hookYesErr,
			isTTY:  func(*os.File) bool { return true },
			args:   []string{"add-hooks"},
			cwd:    root,
		})
		if code != 0 {
			t.Fatalf("execute(add-hooks accept) = %d, want 0; stderr=%q", code, hookYesErr.String())
		}
	})
}
