package instill

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLockfileFormatErrorCheck(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		check APMAuditCheck
		want  bool
	}{
		{"lockfile name with token in message", APMAuditCheck{Name: "lockfile", Message: "LockfileFormatError: malformed", Passed: false}, true},
		{"lockfile name with token in detail", APMAuditCheck{Name: "lockfile", Message: "bad", Details: []string{"LockfileFormatError here"}, Passed: false}, true},
		{"lockfile name with token in remediation", APMAuditCheck{Name: "lockfile", Message: "bad", Remediation: json.RawMessage(`"LockfileFormatError"`), Passed: false}, true},
		{"lockfile-exists invalid yaml", APMAuditCheck{Name: "lockfile-exists", Message: "Invalid Lockfile YAML", Passed: false}, true},
		{"lockfile-exists invalid deployment record in detail", APMAuditCheck{Name: "lockfile-exists", Message: "bad", Details: []string{"invalid deployment record"}, Passed: false}, true},
		{"lockfile invalid yaml case-insensitive", APMAuditCheck{Name: "lockfile", Message: "INVALID LOCKFILE YAML", Passed: false}, true},
		{"missing lockfile is not format error", APMAuditCheck{Name: "lockfile-exists", Message: "lockfile not found", Passed: false}, false},
		{"passed check ignored", APMAuditCheck{Name: "lockfile", Message: "LockfileFormatError", Passed: true}, false},
		{"other failed check", APMAuditCheck{Name: "config-consistency", Message: "mismatch", Passed: false}, false},
		{"unrelated check mentioning token", APMAuditCheck{Name: "ref-consistency", Message: "owner/LockfileFormatError-demo mismatch", Passed: false}, false},
		{"error-named check", APMAuditCheck{Name: "LockfileFormatError", Message: "corrupt", Passed: false}, true},
		{"unsupported version by name", APMAuditCheck{Name: "UnsupportedLockfileVersionError", Message: "too new", Passed: false}, true},
		{"lockfile unsupported version text", APMAuditCheck{Name: "lockfile", Message: "Unsupported Lockfile Version 9", Passed: false}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := IsLockfileFormatErrorCheck(tc.check); got != tc.want {
				t.Fatalf("IsLockfileFormatErrorCheck(%+v) = %v, want %v", tc.check, got, tc.want)
			}
		})
	}
}

func TestFindLockfileFormatError(t *testing.T) {
	t.Parallel()
	detail, unsupported, ok := FindLockfileFormatError(APMAuditReport{Errors: []APMAuditError{{Code: "LockfileFormatError", Message: "corrupt"}}})
	if !ok || unsupported || !strings.Contains(detail, "corrupt") {
		t.Fatalf("top-level errors: got %q,%v,%v", detail, unsupported, ok)
	}
	detail, unsupported, ok = FindLockfileFormatError(APMAuditReport{Checks: []APMAuditCheck{{Name: "lockfile-exists", Message: "invalid lockfile yaml", Passed: false}}})
	if !ok || unsupported || !strings.Contains(detail, "invalid lockfile yaml") {
		t.Fatalf("checks: got %q,%v,%v", detail, unsupported, ok)
	}
	if _, _, ok := FindLockfileFormatError(APMAuditReport{Checks: []APMAuditCheck{{Name: "lockfile-exists", Message: "missing", Passed: false}}}); ok {
		t.Fatal("missing lockfile reported as format error")
	}
	_, unsupported, ok = FindLockfileFormatError(APMAuditReport{Errors: []APMAuditError{{Code: "UnsupportedLockfileVersionError", Message: "lockfile version 9 unsupported"}}})
	if !ok || !unsupported {
		t.Fatalf("unsupported version: got unsupported=%v ok=%v", unsupported, ok)
	}
	if _, _, ok := FindLockfileFormatError(APMAuditReport{Checks: []APMAuditCheck{{Name: "ref-consistency", Message: "owner/LockfileFormatError-demo", Passed: false}}}); ok {
		t.Fatal("unrelated check reported as format error")
	}
}

func TestReportVersionFloorProduction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	// Not parallel: mutates PATH.
	dir := t.TempDir()
	writeFakeBinary(t, dir, "pi", "#!/bin/sh\necho \"pi 1.9.0\"\n")
	writeFakeBinary(t, dir, "omp", "#!/bin/sh\necho \"omp 19.8.6\"\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var out bytes.Buffer
	reportVersionFloor(&out, nil, "pi", piMinimumVersion, true)
	if !strings.Contains(out.String(), "pi 1.9.0") || !strings.Contains(out.String(), "1.10.0") {
		t.Fatalf("below-floor pi warning missing: %q", out.String())
	}
	out.Reset()
	reportVersionFloor(&out, nil, "omp", ompMinimumVersion, true)
	if out.String() != "" {
		t.Fatalf("current omp warned: %q", out.String())
	}
	out.Reset()
	reportVersionFloor(&out, nil, "pi", piMinimumVersion, false)
	if out.String() != "" {
		t.Fatalf("inactive pi warned: %q", out.String())
	}
	// Missing binary: use a name guaranteed absent.
	out.Reset()
	reportVersionFloor(&out, nil, "instill-kxn9-absent-binary", "1.0.0", true)
	if out.String() != "" {
		t.Fatalf("missing binary warned: %q", out.String())
	}
}

func TestReportVersionFloorProductionHangingBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	for _, tc := range []struct {
		name    string
		script  string
		maxWait time.Duration
	}{
		{"wrapper waits on background sleep", "#!/bin/sh\nsleep 30 & echo \"$!\" > \"$INSTILL_TEST_PID_FILE\"\nwait\n", 5 * time.Second},
		{"wrapper exits while background sleep holds stdout", "#!/bin/sh\nsleep 30 & echo \"$!\" > \"$INSTILL_TEST_PID_FILE\"; exit 0\n", 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "sleep.pid")
			t.Setenv("INSTILL_TEST_PID_FILE", pidFile)
			writeFakeBinary(t, dir, "pi", tc.script)
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			var out bytes.Buffer
			start := time.Now()
			reportVersionFloor(&out, nil, "pi", piMinimumVersion, true)
			if elapsed := time.Since(start); elapsed > tc.maxWait {
				t.Fatalf("hanging probe took %v, want bounded ~2s", elapsed)
			}
			if out.String() != "" {
				t.Fatalf("hanging probe warned: %q", out.String())
			}
			// The sleep grandchild ($!) must be killed with the probe's
			// process group, on both the timeout and ErrWaitDelay paths.
			verifyGrandchildDead(t, pidFile)
		})
	}
}

func writeFakeBinary(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestPortabilityParity(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	library := filepath.Join(t.TempDir(), "library")
	if err := os.MkdirAll(filepath.Join(library, "skills", "docker"), 0o755); err != nil {
		t.Fatal(err)
	}
	// $LIBRARY-local: non-portable everywhere.
	if portable, _ := classifyLocalAPMPortability(root, "$LIBRARY/skills/docker"); portable {
		t.Fatal("$LIBRARY local classified portable")
	}
	if portable, _ := classifyLocalAPMPortability(root, "./vendor/skill"); !portable {
		t.Fatal("in-repo relative local classified non-portable")
	}
	if portable, _ := classifyLocalAPMPortability(root, "../outside"); portable {
		t.Fatal("escaping relative local classified portable")
	}
	// MCP parity.
	if portable, _ := classifyMCPPortability("abs", "stdio", "/usr/local/bin/server", nil, ""); portable {
		t.Fatal("absolute command classified portable")
	}
	if portable, _ := classifyMCPPortability("npx", "stdio", "npx", []string{"-y", "pkg"}, ""); !portable {
		t.Fatal("bare npx classified non-portable")
	}
	if portable, _ := classifyMCPPortability("loop", "http", "", nil, "http://127.0.0.1:8080/mcp"); portable {
		t.Fatal("loopback HTTP classified portable")
	}
	if portable, _ := classifyMCPPortability("loop", "http", "", nil, "http://localhost:8080/mcp"); portable {
		t.Fatal("localhost classified portable")
	}
	if portable, _ := classifyMCPPortability("remote", "http", "", nil, "https://mcp.example.com/server"); !portable {
		t.Fatal("remote HTTPS classified non-portable")
	}

	// checkPortable + reportPortableFlags agree.
	manifest := APMManifest{Dependencies: APMDependencies{
		APM: []APMDependency{{Local: "$LIBRARY/skills/docker"}},
		MCP: []MCPDependency{{Name: "loop", Transport: "http", URL: "http://127.0.0.1:8080/mcp"}},
	}}
	if err := checkPortable(manifest, root); err == nil {
		t.Fatal("checkPortable accepted $LIBRARY-local + loopback")
	}
	var out bytes.Buffer
	if err := reportPortableFlags(&out, root, library, manifest); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "local-only: $LIBRARY/skills/docker") || !strings.Contains(out.String(), "machine-bound:") || !strings.Contains(out.String(), "loop") {
		t.Fatalf("reportPortableFlags output = %q", out.String())
	}
	// pickBadges agrees.
	badges := pickBadges(root, library, LibraryTypeSkill, []CatalogEntry{
		{Type: LibraryTypeSkill, Name: "lib-skill", Path: "docker/SKILL.md", Source: "library"},
		{Type: LibraryTypeSkill, Name: "in-repo", Path: "docker/SKILL.md", Source: "library"},
	})
	// Library-backed skill resolves under library (outside projectRoot) -> local-only.
	if badges["lib-skill"] != "local-only" {
		t.Fatalf("badges = %v, want lib-skill local-only", badges)
	}
	mcpBadges := pickBadges(root, library, LibraryTypeMCP, []CatalogEntry{
		{Type: LibraryTypeMCP, Name: "bare", Transport: "stdio", Command: "npx", Args: []string{"-y", "pkg"}},
		{Type: LibraryTypeMCP, Name: "loop", Transport: "http", URL: "http://127.0.0.1:8080/mcp"},
		{Type: LibraryTypeMCP, Name: "remote", Transport: "http", URL: "https://mcp.example.com/server"},
	})
	if _, ok := mcpBadges["bare"]; ok {
		t.Fatalf("bare portable stdio badged: %v", mcpBadges)
	}
	if mcpBadges["loop"] != "machine-bound" {
		t.Fatalf("loopback badge = %v", mcpBadges)
	}
	if _, ok := mcpBadges["remote"]; ok {
		t.Fatalf("remote badged: %v", mcpBadges)
	}
}

func TestPortabilityTransportScopingAndRedaction(t *testing.T) {
	t.Parallel()
	// http/sse ignore leftover command/args; stdio ignores leftover URL.
	if portable, _ := classifyMCPPortability("h", "http", "/abs/cmd", nil, "https://mcp.example.com"); !portable {
		t.Fatal("http with leftover absolute command classified non-portable")
	}
	if portable, _ := classifyMCPPortability("s", "stdio", "npx", []string{"-y", "pkg"}, "http://127.0.0.1:8080/mcp"); !portable {
		t.Fatal("stdio with leftover loopback URL classified non-portable")
	}
	if portable, _ := classifyMCPPortability("s2", "stdio", "npx", []string{"/abs/arg"}, ""); portable {
		t.Fatal("stdio with absolute arg classified portable")
	}
	// Empty transport: URL-only and command-only each inspected.
	if portable, _ := classifyMCPPortability("u", "", "", nil, "http://127.0.0.1:8080/mcp"); portable {
		t.Fatal("empty-transport loopback URL classified portable")
	}
	if portable, _ := classifyMCPPortability("c", "", "/abs/cmd", nil, ""); portable {
		t.Fatal("empty-transport absolute command classified portable")
	}
	// Loopback reason must not leak credentials or query tokens.
	_, reason := classifyMCPPortability("secret", "http", "", nil, "http://user:pass@127.0.0.1:8080/mcp?token=abc123")
	if strings.Contains(reason, "pass") || strings.Contains(reason, "abc123") || strings.Contains(reason, "user") {
		t.Fatalf("loopback reason leaks credentials/query: %q", reason)
	}
	if !strings.Contains(reason, `"127.0.0.1"`) {
		t.Fatalf("loopback reason missing hostname: %q", reason)
	}
	// Whitespace/case-insensitive transport; omitted transport infers stdio
	// from a command, ignoring an unused loopback URL.
	if portable, _ := classifyMCPPortability("ws", " stdio ", "npx", []string{"-y", "pkg"}, "http://127.0.0.1:8080/mcp"); !portable {
		t.Fatal(`" stdio " with loopback URL classified non-portable`)
	}
	if portable, _ := classifyMCPPortability("inf", "", "npx", []string{"-y", "pkg"}, "http://127.0.0.1:8080/mcp"); !portable {
		t.Fatal("omitted transport with command + loopback URL classified non-portable")
	}
	if portable, _ := classifyMCPPortability("legacy", "legacy", "", nil, "http://127.0.0.1:8080/mcp"); portable {
		t.Fatal(`unrecognized transport "legacy" with loopback URL classified portable`)
	}
	if portable, _ := classifyMCPPortability("inf2", "", "", nil, "http://127.0.0.1:8080/mcp"); portable {
		t.Fatal("omitted transport with only loopback URL classified portable")
	}
	// Windows drive/UNC paths are machine-bound on every OS.
	if portable, _ := classifyLocalAPMPortability(t.TempDir(), " /opt/vendor/skill "); portable {
		t.Fatal("padded absolute local classified portable")
	}
	if portable, _ := classifyLocalAPMPortability(t.TempDir(), `C:\skills\docker`); portable {
		t.Fatal("Windows drive local classified portable")
	}
	if portable, _ := classifyLocalAPMPortability(t.TempDir(), `\\server\share\skill`); portable {
		t.Fatal("UNC local classified portable")
	}
	if portable, _ := classifyMCPPortability("w", "stdio", `C:/bin/server`, nil, ""); portable {
		t.Fatal("Windows drive command classified portable")
	}
	if portable, _ := classifyMCPPortability("w2", "stdio", "npx", []string{`\\server\share\pkg`}, ""); portable {
		t.Fatal("UNC arg classified portable")
	}
}

func TestReadAPMManifestPreservesRawLocal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "apm.yml")
	content := "name: raw-test\nversion: 0.1.0\ntargets: [claude]\ndependencies:\n  apm:\n    - {path: ./vendor/skill}\n    - $LIBRARY/skills/docker\n    - {path: \"${LIBRARY}/skills/other\"}\n  mcp: []\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest, err := ReadAPMManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Dependencies.APM) != 3 {
		t.Fatalf("APM deps = %#v, want 3 projected", manifest.Dependencies.APM)
	}
	if manifest.Dependencies.APM[0].RawLocal != "./vendor/skill" {
		t.Fatalf("RawLocal[0] = %q, want ./vendor/skill", manifest.Dependencies.APM[0].RawLocal)
	}
	if manifest.Dependencies.APM[1].RawLocal != "" || manifest.Dependencies.APM[1].Local != "$LIBRARY/skills/docker" {
		t.Fatalf("scalar $LIBRARY dep = %#v, want Local token with empty RawLocal", manifest.Dependencies.APM[1])
	}
	if localRawPath(manifest.Dependencies.APM[1]) != "$LIBRARY/skills/docker" {
		t.Fatalf("localRawPath[1] = %q", localRawPath(manifest.Dependencies.APM[1]))
	}
	if manifest.Dependencies.APM[2].RawLocal != "${LIBRARY}/skills/other" {
		t.Fatalf("RawLocal[2] = %q, want ${LIBRARY}/skills/other", manifest.Dependencies.APM[2].RawLocal)
	}
	// In-repo relative is portable; $LIBRARY tokens are local-only.
	if portable, _ := classifyLocalAPMPortability(dir, localRawPath(manifest.Dependencies.APM[0])); !portable {
		t.Fatal("./vendor/skill classified non-portable")
	}
	for _, dep := range manifest.Dependencies.APM[1:] {
		if portable, _ := classifyLocalAPMPortability(dir, localRawPath(dep)); portable {
			t.Fatalf("%q classified portable", localRawPath(dep))
		}
	}
	var out bytes.Buffer
	if err := reportPortableFlags(&out, dir, t.TempDir(), manifest); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "local-only: $LIBRARY/skills/docker") || !strings.Contains(out.String(), "local-only: ${LIBRARY}/skills/other") {
		t.Fatalf("reportPortableFlags = %q", out.String())
	}
	if strings.Contains(out.String(), "local-only: ./vendor/skill") {
		t.Fatalf("in-repo path flagged local-only: %q", out.String())
	}
}

func TestNormalizeAPMDependenciesPreservesNonPortableSpelling(t *testing.T) {
	t.Parallel()
	rel := APMDependency{Local: "/proj/vendor/skill", RawLocal: "./vendor/skill"}
	abs := APMDependency{Local: "/proj/vendor/skill", RawLocal: "/proj/vendor/skill"}
	for _, order := range [][]APMDependency{{rel, abs}, {abs, rel}} {
		got := normalizeAPMDependencies(order)
		if len(got) != 1 {
			t.Fatalf("normalize = %#v, want 1 entry", got)
		}
		if localRawPath(got[0]) != "/proj/vendor/skill" {
			t.Fatalf("kept raw = %q (order %#v), want absolute spelling preserved", localRawPath(got[0]), order)
		}
		if portable, _ := classifyLocalAPMPortability("/proj", localRawPath(got[0])); portable {
			t.Fatalf("kept spelling %q classified portable", localRawPath(got[0]))
		}
	}
}

func TestNormalizeAPMDependenciesKeepsAbsoluteOverParentRelative(t *testing.T) {
	t.Parallel()
	parent := APMDependency{Local: "/tmp/proj/vendor/skill", RawLocal: "../proj/vendor/skill"}
	abs := APMDependency{Local: "/tmp/proj/vendor/skill", RawLocal: "/tmp/proj/vendor/skill"}
	for _, order := range [][]APMDependency{{parent, abs}, {abs, parent}} {
		got := normalizeAPMDependencies(order)
		if len(got) != 1 {
			t.Fatalf("normalize = %#v, want 1 entry", got)
		}
		if localRawPath(got[0]) != "/tmp/proj/vendor/skill" {
			t.Fatalf("kept raw = %q (order %#v), want absolute spelling", localRawPath(got[0]), order)
		}
	}
}

func TestReadAPMManifestProjectsUNCPaths(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "apm.yml")
	content := "name: unc-test\nversion: 0.1.0\ntargets: [claude]\ndependencies:\n  apm:\n    - '\\\\server\\share\\skill'\n    - {path: '\\\\server\\share\\other'}\n    - {path: '//server/share/third'}\n    - {path: ' //server/share/padded '}\n    - {path: /opt/vendor/skill}\n  mcp: []\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest, err := ReadAPMManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Dependencies.APM) != 5 {
		t.Fatalf("APM deps = %#v, want 5 projected UNC entries", manifest.Dependencies.APM)
	}
	for _, dep := range manifest.Dependencies.APM {
		if portable, _ := classifyLocalAPMPortability(dir, localRawPath(dep)); portable {
			t.Fatalf("UNC dep %q classified portable", localRawPath(dep))
		}
	}
	var out bytes.Buffer
	if err := reportPortableFlags(&out, dir, t.TempDir(), manifest); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "local-only:") != 5 {
		t.Fatalf("reportPortableFlags = %q, want 5 local-only flags", out.String())
	}
}
