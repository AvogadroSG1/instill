package instill

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// openCodeManagedPrefix marks files instill owns in .opencode/plugins/. Following
// ADR 0001, ownership is by naming convention: instill writes only
// instill-<package>-<file> and reconciles only files carrying this prefix.
const openCodeManagedPrefix = "instill-"

// openCodePluginSource is an APM package whose opencode/plugins/ directory may
// hold OpenCode plugin files.
type openCodePluginSource struct {
	name string // package name used in the destination file name
	dir  string // package root on disk
}

var validAPMAliasPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func resolveAPMAliasSlot(projectRoot, alias string) (string, error) {
	if alias == "." || alias == ".." || !validAPMAliasPattern.MatchString(alias) {
		return "", fmt.Errorf("invalid APM dependency alias %q", alias)
	}
	rel := filepath.ToSlash(filepath.Join("apm_modules", alias))
	if !projectLockPathInside(projectRoot, rel) {
		return "", fmt.Errorf("APM dependency alias %q escapes project", alias)
	}
	modulesRoot := filepath.Join(projectRoot, "apm_modules")
	canonicalModules, err := canonicalOverwritePath(modulesRoot)
	if err != nil {
		return "", fmt.Errorf("cannot resolve apm_modules for alias %q: %w", alias, err)
	}
	slot := filepath.Join(modulesRoot, alias)
	canonicalSlot, err := canonicalOverwritePath(slot)
	if err != nil {
		return "", fmt.Errorf("cannot resolve alias slot %q: %w", alias, err)
	}
	if canonicalSlot == canonicalModules || !strings.HasPrefix(canonicalSlot, canonicalModules+string(filepath.Separator)) {
		return "", fmt.Errorf("APM dependency alias %q escapes apm_modules", alias)
	}
	return slot, nil
}

func dependencyTargetsInclude(targets []string, target string) bool {
	if target == "" || len(targets) == 0 {
		return true
	}
	want := strings.ToLower(strings.TrimSpace(target))
	for _, candidate := range targets {
		if strings.ToLower(strings.TrimSpace(candidate)) == want {
			return true
		}
	}
	return false
}

// apmPackageDirs resolves each dependency to its on-disk package root:
//   - Local: "~/" expands to $HOME, a relative path joins projectRoot, and the
//     name is the directory base name.
//   - Git: aliased slots at projectRoot/apm_modules/<alias>, or canonical
//     GitHub repositories materialized by APM at
//     projectRoot/apm_modules/<owner>/<repo>/<path>; the name is the directory
//     base name.
//
// When target is non-empty, dependencies declaring a non-empty target list that
// excludes target are skipped. Identical resolved directories are deduplicated.
func apmPackageDirs(projectRoot string, deps []APMDependency, target string) []openCodePluginSource {
	sources := make([]openCodePluginSource, 0, len(deps))
	seenDirs := make(map[string]struct{}, len(deps))
	for _, dep := range deps {
		var dir string
		switch {
		case dep.Git != nil:
			if !dependencyTargetsInclude(dep.Git.Targets, target) {
				continue
			}
			if dep.Git.Alias != "" {
				slot, err := resolveAPMAliasSlot(projectRoot, dep.Git.Alias)
				if err != nil {
					continue
				}
				dir = filepath.Clean(slot)
			} else {
				if !canonicalGitHubRepository(dep.Git.Repository) {
					continue
				}
				ownerRepo := strings.TrimSuffix(strings.TrimPrefix(dep.Git.Repository, "https://github.com/"), ".git")
				dir = filepath.Clean(filepath.Join(projectRoot, "apm_modules", filepath.FromSlash(ownerRepo), filepath.FromSlash(normalizedGitPath(dep.Git.Path))))
			}
		case dep.Local != "":
			var depTargets []string
			if dep.LocalOptions != nil {
				depTargets = dep.LocalOptions.Targets
			}
			if !dependencyTargetsInclude(depTargets, target) {
				continue
			}
			dir = resolveLocalSourcePath(projectRoot, dep.Local)
			if dir == "" {
				continue
			}
		default:
			continue
		}
		if _, seen := seenDirs[dir]; seen {
			continue
		}
		seenDirs[dir] = struct{}{}
		sources = append(sources, openCodePluginSource{name: filepath.Base(dir), dir: dir})
	}
	return sources
}

// openCodeTargetEnabled reports whether opencode is an APM target: the manifest
// targets when non-empty, else the harnesses detected under projectRoot.
func openCodeTargetEnabled(projectRoot string, targets []string) bool {
	if len(targets) == 0 {
		targets = DetectHarnessTargets(projectRoot)
	}
	return slices.Contains(targets, "opencode")
}

// reconcileOpenCodePlugins makes <projectRoot>/.opencode/plugins/instill-* exactly
// match the direct .ts/.js regular files under each source's opencode/plugins/
// directory, and returns the number of desired files. Files without the
// instill- prefix are never touched, and .opencode/plugins/ is created only when
// there is a file to write.
func reconcileOpenCodePlugins(projectRoot string, sources []openCodePluginSource) (int, error) {
	pluginsDir := filepath.Join(projectRoot, ".opencode", "plugins")
	desired := make(map[string]string) // destination -> source file
	for _, src := range sources {
		entries, err := os.ReadDir(filepath.Join(src.dir, "opencode", "plugins"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, NewExitError(ExitFilesystem, "error: cannot read opencode plugins: "+err.Error())
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !isOpenCodePluginFile(entry.Name()) {
				continue
			}
			dst := filepath.Join(pluginsDir, openCodeManagedPrefix+sanitizeContentName(src.name)+"-"+entry.Name())
			if _, exists := desired[dst]; exists {
				return 0, NewExitError(ExitGeneral, "error: opencode plugin name collision: "+dst)
			}
			desired[dst] = filepath.Join(src.dir, "opencode", "plugins", entry.Name())
		}
	}

	for dst, srcFile := range desired {
		same, err := sameFileContent(srcFile, dst)
		if err != nil {
			return 0, err
		}
		if same {
			continue
		}
		if err := copyFile(srcFile, dst); err != nil {
			return 0, err
		}
	}

	existing, err := os.ReadDir(pluginsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return len(desired), nil
	}
	if err != nil {
		return 0, NewExitError(ExitFilesystem, "error: cannot read opencode plugins: "+err.Error())
	}
	for _, entry := range existing {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, openCodeManagedPrefix) || !isOpenCodePluginFile(name) {
			continue
		}
		path := filepath.Join(pluginsDir, name)
		if _, keep := desired[path]; keep {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, NewExitError(ExitFilesystem, "error: cannot remove opencode plugin: "+err.Error())
		}
	}
	return len(desired), nil
}

func isOpenCodePluginFile(name string) bool {
	ext := filepath.Ext(name)
	return ext == ".ts" || ext == ".js"
}

// sameFileContent reports whether dst already holds exactly the bytes of src.
// A missing or unreadable dst reports false so the caller rewrites it.
func sameFileContent(src, dst string) (bool, error) {
	want, err := os.ReadFile(src) //nolint:gosec // Source path comes from the project's APM dependencies.
	if err != nil {
		return false, NewExitError(ExitFilesystem, "error: cannot read opencode plugins: "+err.Error())
	}
	got, err := os.ReadFile(dst) //nolint:gosec // Destination is inside the project's .opencode/plugins.
	if err != nil {
		return false, nil
	}
	return bytes.Equal(want, got), nil
}
