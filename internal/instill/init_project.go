package instill

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// InitProjectOptions configures project initialization.
type InitProjectOptions struct {
	Root          string
	LibraryPath   string
	Targets       []string
	TargetsSet    bool
	Runner        CommandRunner
	Stdout        io.Writer
	SelectTargets func(detected []string) ([]string, error)
}

// ResolveProjectTargets resolves the effective targets for a new project:
// an explicit flag wins; otherwise the union of harness detection in root
// and the read-only global default_targets. An empty result is an error
// guiding the caller to --targets or default_targets.
func ResolveProjectTargets(root string, explicit []string, explicitSet bool) ([]string, error) {
	if explicitSet || len(explicit) > 0 {
		resolved := normalizeStringSlice(explicit)
		if len(resolved) == 0 {
			return nil, NewExitError(ExitGeneral, "error: no targets resolved; pass --targets or set default_targets in ~/.config/instill/config.json")
		}
		return resolved, nil
	}
	detected := DetectHarnessTargets(root)
	defaults, err := DefaultTargets()
	if err != nil {
		return nil, err
	}
	union := make([]string, 0, len(detected)+len(defaults))
	union = append(union, detected...)
	union = append(union, defaults...)
	resolved := normalizeStringSlice(union)
	sort.Strings(resolved)
	if len(resolved) == 0 {
		return nil, NewExitError(ExitGeneral, "error: no targets resolved; pass --targets or set default_targets in ~/.config/instill/config.json")
	}
	return resolved, nil
}

// InitProject writes a bare ./apm.yml: name, version, and targets only.
// It fails if a manifest already exists and never runs APM install.
func InitProject(opts InitProjectOptions) error {
	root, err := filepath.Abs(opts.Root)
	if err != nil {
		return NewExitError(ExitGeneral, "error: cannot resolve project path: "+err.Error())
	}
	manifestPath := ProjectAPMPath(root)
	if _, err := os.Stat(manifestPath); err == nil {
		return NewExitError(ExitGeneral, "error: manifest already exists")
	} else if err != nil && !os.IsNotExist(err) {
		return NewExitError(ExitFilesystem, "error: cannot inspect manifest: "+err.Error())
	}

	var targets []string
	if opts.TargetsSet || len(opts.Targets) > 0 {
		targets = normalizeStringSlice(opts.Targets)
		if len(targets) == 0 {
			return NewExitError(ExitGeneral, "error: no targets resolved; pass --targets or set default_targets in ~/.config/instill/config.json")
		}
	} else if opts.SelectTargets != nil {
		selected, err := opts.SelectTargets(DetectHarnessTargets(root))
		if err != nil {
			return err
		}
		targets = normalizeStringSlice(selected)
		if len(targets) == 0 {
			return NewExitError(ExitGeneral, "error: no targets selected; pass --targets or set default_targets in ~/.config/instill/config.json")
		}
	} else {
		targets, err = ResolveProjectTargets(root, nil, false)
		if err != nil {
			return err
		}
	}

	data, err := marshalBareManifest(filepath.Base(root), targets)
	if err != nil {
		return err
	}
	if err := EnsureAPM(opts.Runner); err != nil {
		return err
	}
	roots := []string{root}
	if opts.LibraryPath != "" {
		roots = append(roots, opts.LibraryPath)
	}
	return withRootLocks(context.Background(), roots, func(ctx context.Context, held *heldLocks) error {
		if err := held.requireContext(ctx, root); err != nil {
			return err
		}
		// Re-check under the project lock: a concurrent init may have won.
		emitMutationTestEvent("dependent-read:manifest:" + manifestPath)
		if _, err := os.Stat(manifestPath); err == nil {
			return NewExitError(ExitGeneral, "error: manifest already exists")
		} else if err != nil && !os.IsNotExist(err) {
			return NewExitError(ExitFilesystem, "error: cannot inspect manifest: "+err.Error())
		}
		if err := writeNewFileAtomic(manifestPath, data, 0o644); err != nil {
			return NewExitError(ExitFilesystem, "error: cannot write manifest: "+err.Error())
		}
		return nil
	})
}

func marshalBareManifest(name string, targets []string) ([]byte, error) {
	projection := projectTargets(targets)
	var sb strings.Builder
	fmt.Fprintf(&sb, "name: %s\n", yamlScalar(name))
	sb.WriteString("version: \"0.1.0\"\n")
	if len(projection.apm) > 0 {
		sb.WriteString("targets:\n")
		for _, target := range projection.apm {
			fmt.Fprintf(&sb, "  - %s\n", yamlScalar(target))
		}
	}
	if len(projection.instill) > 0 {
		sb.WriteString("x-instill:\n  targets:\n")
		for _, target := range projection.instill {
			fmt.Fprintf(&sb, "    - %s\n", yamlScalar(target))
		}
	}
	sb.WriteString("dependencies:\n  apm: []\n  mcp: []\n")
	return []byte(sb.String()), nil
}

func yamlScalar(value string) string {
	encoded, err := yaml.Marshal(value)
	if err != nil {
		return value
	}
	return strings.TrimSuffix(string(encoded), "\n")
}

func HasAPMManifest(root string) bool {
	_, err := ReadAPMManifest(ProjectAPMPath(root))
	return err == nil
}
