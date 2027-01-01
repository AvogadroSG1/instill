package instill

import (
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Status section headers, printed in this order.
const (
	statusSectionLibrary  = "## Library vs. manifest"
	statusSectionInstall  = "## Install & lock state"
	statusSectionOverlays = "## Pi/OMP overlays & runtime checks"
)

// Minimum runtime versions warned about in section 3.
const (
	piMinimumVersion  = "1.10.0"
	ompMinimumVersion = "19.8.6"
)

// reportStatusAudit renders section 2 from an apm audit report. Failing
// checks are informational; a LockfileFormatError check is a hard error.
func reportStatusAudit(stdout io.Writer, runner CommandRunner, root string, manifest APMManifest, libraryPath string) error {
	report, err := RunAPMAudit(runner, root)
	if err != nil {
		return err
	}
	report = OMPOnlyAuditWaiver(report, manifest)
	for _, check := range report.Checks {
		if check.Name == "LockfileFormatError" && !check.Passed {
			return NewExitError(ExitGeneral, fmt.Sprintf("error: apm audit found LockfileFormatError: %s; run `apm install` to regenerate the lockfile", check.Message))
		}
	}
	for _, check := range report.Checks {
		if check.Passed {
			if strings.Contains(check.Message, "waived") {
				if err := writeLine(stdout, fmt.Sprintf("audit waived: %s: %s", check.Name, check.Message)); err != nil {
					return err
				}
			}
			continue
		}
		if err := writeLine(stdout, fmt.Sprintf("audit failed: %s: %s", check.Name, check.Message)); err != nil {
			return err
		}
		for _, detail := range check.Details {
			if err := writeLine(stdout, "  "+canonicalAuditDetail(detail, libraryPath)); err != nil {
				return err
			}
		}
	}
	return nil
}

// canonicalAuditDetail maps a local dependency path appearing in an audit
// detail to its canonical "<type>:<name>" form when the path is under the
// library's skills or plugins roots; other details pass through unchanged.
func canonicalAuditDetail(detail, libraryPath string) string {
	for _, typ := range []struct {
		dir  string
		kind LibraryType
	}{
		{"skills", LibraryTypeSkill},
		{"plugins", LibraryTypePlugin},
	} {
		typeRoot := filepath.Join(libraryPath, typ.dir)
		if rel, err := filepath.Rel(typeRoot, filepath.Clean(detail)); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return fmt.Sprintf("%s:%s", typ.kind, filepath.ToSlash(rel))
		}
	}
	return detail
}

// reportStatusOverlays renders section 3. Every underlying failure becomes
// a warning; this never returns an error for drift.
func reportStatusOverlays(stdout io.Writer, runner CommandRunner, root string, manifest APMManifest) error {
	if err := VerifyOMPMCP(root, manifest); err != nil {
		if err := writeLine(stdout, "warning: "+ompMCPFileName+": "+ErrorMessage(err)); err != nil {
			return err
		}
	}
	if err := verifyExtensionsFrozen(root, manifest, stdout); err != nil {
		if err := writeLine(stdout, "warning: "+ErrorMessage(err)); err != nil {
			return err
		}
	}
	if err := PiMCPDiagnostics(root, manifest, stdout); err != nil {
		return err
	}
	if err := SiblingMCPWarnings(root, manifest, stdout); err != nil {
		return err
	}
	if piTargetActive(manifest) {
		if _, err := os.Stat(filepath.Join(root, piMCPAdapterName)); err == nil {
			if err := writeLine(stdout, fmt.Sprintf("warning: pi: legacy %s found alongside apm.yml MCP declarations; the adapter config is not reconciled by instill and may shadow declared servers", piMCPAdapterName)); err != nil {
				return err
			}
		}
	}
	if err := reportGlobalDoubleLoadWarnings(stdout, root, manifest); err != nil {
		return err
	}
	reportVersionFloor(stdout, runner, "pi", piMinimumVersion, piTargetActive(manifest))
	reportVersionFloor(stdout, runner, "omp", ompMinimumVersion, ompActive(manifest))
	return nil
}

// reportGlobalDoubleLoadWarnings warns when a project-wired extension
// basename also exists under a global harness directory, so the runtime
// would load the same extension twice.
func reportGlobalDoubleLoadWarnings(stdout io.Writer, root string, manifest APMManifest) error {
	projectNames := projectExtensionBasenames(root, manifest)
	if len(projectNames) == 0 {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.Getenv("HOME")
	}
	if home == "" {
		return nil
	}
	globalDirs := []string{
		filepath.Join(home, ".omp", "plugins"),
		filepath.Join(home, ".omp", "agent", "extensions"),
		filepath.Join(home, ".pi", "agent", "extensions"),
	}
	for _, dir := range globalDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !isExtensionFile(entry.Name()) {
				continue
			}
			if _, ok := projectNames[entry.Name()]; ok {
				if err := writeLine(stdout, fmt.Sprintf("warning: extension %s is wired in this project and also present in %s; it may load double", entry.Name(), dir)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// projectExtensionBasenames collects the basenames of extension files the
// project wires up: discovered plan destinations plus anything already
// materialized under the project extension trees.
func projectExtensionBasenames(root string, manifest APMManifest) map[string]struct{} {
	names := make(map[string]struct{})
	if plan, err := discoverExtensions(root, io.Discard, manifest); err == nil {
		for _, entry := range plan.entries {
			names[filepath.Base(entry.destRel)] = struct{}{}
		}
	}
	for _, dir := range []string{
		filepath.Join(root, ".pi", "extensions"),
		filepath.Join(root, ".omp", "extensions"),
		filepath.Join(root, ".omp", "hooks"),
	} {
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !isExtensionFile(d.Name()) {
				return nil
			}
			names[d.Name()] = struct{}{}
			return nil
		})
	}
	return names
}

// reportVersionFloor warns when an active target's binary reports a version
// below the minimum. The probe is best-effort: any error stays silent.
func reportVersionFloor(stdout io.Writer, runner CommandRunner, binary, minimum string, active bool) {
	if !active || runner == nil {
		return
	}
	out, err := runner(binary, "--version")
	if err != nil {
		return
	}
	version := firstVersionToken(string(out))
	if version == "" || versionAtLeast(version, minimum) {
		return
	}
	_ = writeLine(stdout, fmt.Sprintf("warning: %s %s is below the minimum supported version %s", binary, version, minimum))
}

// firstVersionToken extracts the first dotted numeric version from a
// "<binary> <version>" probe line. Pre-release and build suffixes are
// stripped, and a leading 0 major is accepted when the rest parses.
func firstVersionToken(output string) string {
	for _, field := range strings.Fields(output) {
		start := strings.IndexFunc(field, func(r rune) bool { return r >= '0' && r <= '9' })
		if start < 0 {
			continue
		}
		candidate := field[start:]
		if idx := strings.IndexAny(candidate, "-+"); idx >= 0 {
			candidate = candidate[:idx]
		}
		if !strings.Contains(candidate, ".") {
			continue
		}
		if parts := parseVersion(candidate); len(parts) > 1 {
			return candidate
		}
	}
	return ""
}

// checkPortable rejects manifest dependencies that would not travel with
// the project: local paths escaping the project root and machine-bound
// MCP definitions.
func checkPortable(manifest APMManifest, root string) error {
	for _, dep := range manifest.Dependencies.APM {
		if dep.Git != nil || dep.Local == "" {
			continue
		}
		if err := checkPortableLocalPath(dep.Local, root); err != nil {
			return err
		}
	}
	for _, dep := range manifest.Dependencies.MCP {
		if err := checkPortableMCPDependency(dep); err != nil {
			return err
		}
	}
	return nil
}

func checkPortableLocalPath(local, root string) error {
	if filepath.IsAbs(local) {
		return portableError(fmt.Sprintf("local dependency %q escapes the project root", local))
	}
	if local == "~" || strings.HasPrefix(local, "~/") || strings.HasPrefix(local, "~\\") {
		return portableError(fmt.Sprintf("local dependency %q escapes the project root", local))
	}
	resolved := filepath.Join(root, filepath.FromSlash(local))
	if !isInOrUnderDir(root, resolved) {
		return portableError(fmt.Sprintf("local dependency %q escapes the project root", local))
	}
	// A symlink inside the project can point outside the root even when
	// the lexical path stays inside; resolve both ends when possible and
	// fall back to the lexical check above when resolution fails.
	if realRoot, err := filepath.EvalSymlinks(root); err == nil {
		if realResolved, err := filepath.EvalSymlinks(resolved); err == nil && !isInOrUnderDir(realRoot, realResolved) {
			return portableError(fmt.Sprintf("local dependency %q escapes the project root", local))
		}
	}
	return nil
}

func checkPortableMCPDependency(dep MCPDependency) error {
	if isMachineBoundPath(dep.Command) {
		return portableError(fmt.Sprintf("MCP server %q uses machine-bound command %q", dep.Name, dep.Command))
	}
	for _, arg := range dep.Args {
		if isMachineBoundPath(arg) {
			return portableError(fmt.Sprintf("MCP server %q uses machine-bound argument %q", dep.Name, arg))
		}
	}
	if dep.URL != "" {
		if parsed, err := url.Parse(dep.URL); err == nil && isLoopbackHost(parsed.Hostname()) {
			return portableError(fmt.Sprintf("MCP server %q uses loopback URL %q", dep.Name, dep.URL))
		}
	}
	return nil
}

func isMachineBoundPath(value string) bool {
	if value == "" {
		return false
	}
	if filepath.IsAbs(value) {
		return true
	}
	return value == "~" || strings.HasPrefix(value, "~/") || strings.HasPrefix(value, "~\\") ||
		strings.HasPrefix(value, "$HOME") || strings.HasPrefix(value, "${HOME}")
}

func isLoopbackHost(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return strings.TrimSuffix(strings.ToLower(host), ".") == "localhost"
}

func portableError(message string) error {
	return NewExitError(ExitGeneral, "error: portable check failed: "+message)
}

// reportPortableFlags annotates section 1 with local-only and
// machine-bound markers for dependencies that do not come from the library.
func reportPortableFlags(stdout io.Writer, projectRoot, libraryPath string, manifest APMManifest) error {
	for _, dep := range manifest.Dependencies.APM {
		if dep.Git != nil || dep.Local == "" {
			continue
		}
		resolved := expandPathLeadingHome(dep.Local)
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(projectRoot, filepath.FromSlash(resolved))
		}
		if !isInOrUnderDir(libraryPath, resolved) {
			if err := writeLine(stdout, fmt.Sprintf("local-only: %s", dep.Local)); err != nil {
				return err
			}
		}
	}
	for _, dep := range manifest.Dependencies.MCP {
		if isMachineBoundPath(dep.Command) {
			if err := writeLine(stdout, fmt.Sprintf("machine-bound: mcp %s command %s", dep.Name, dep.Command)); err != nil {
				return err
			}
			continue
		}
		for _, arg := range dep.Args {
			if isMachineBoundPath(arg) {
				if err := writeLine(stdout, fmt.Sprintf("machine-bound: mcp %s argument %s", dep.Name, arg)); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}
