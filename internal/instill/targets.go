package instill

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SetTargetsOptions configures target agent updates on an existing project.
type SetTargetsOptions struct {
	Project         Project
	Targets         []string
	Stdout          io.Writer
	manifestMetrics *manifestIOMetrics
}

// SetProjectTargets updates the targets in the project's APM manifest.
// pi is a native APM target; omp is persisted only under x-instill and
// backed by the agent-skills APM target when no other .agents/skills
// target is present.
func SetProjectTargets(opts SetTargetsOptions) error {
	return withRootLocks(context.Background(), []string{opts.Project.Root}, func(ctx context.Context, held *heldLocks) error {
		return setProjectTargetsLocked(ctx, held, opts)
	})
}

func setProjectTargetsLocked(ctx context.Context, held *heldLocks, opts SetTargetsOptions) error {
	if err := held.requireContext(ctx, opts.Project.Root); err != nil {
		return err
	}
	document, err := loadManifestDocumentObserved(opts.Project.ManifestPath, opts.manifestMetrics)
	if err != nil {
		return err
	}
	effective := normalizeStringSlice(opts.Targets)
	projection := projectTargets(effective)
	if err := document.setTargets(projection.apm, false); err != nil {
		return err
	}
	if err := document.setXInstillTargets(projection.instill); err != nil {
		return err
	}
	if err := document.repairIdentity(opts.Project.Root, false); err != nil {
		return err
	}
	if err := document.write(); err != nil {
		return err
	}
	if opts.Stdout != nil {
		if len(effective) == 0 {
			return writeLine(opts.Stdout, "ok: targets cleared")
		}
		return writeLine(opts.Stdout, fmt.Sprintf("ok: targets set to %s", strings.Join(effective, ", ")))
	}
	return nil
}

// GetProjectTargets retrieves the currently configured targets for a project,
// as the union of the top-level targets: and x-instill.targets. A synthesized
// agent-skills backing for omp is hidden when no other .agents/skills APM
// target is present.
func GetProjectTargets(project Project) ([]string, error) {
	manifest, err := ReadAPMManifest(project.ManifestPath)
	if err != nil {
		return nil, err
	}
	return effectiveProjectTargets(manifest), nil
}

func projectHasPi(root string) bool {
	info, err := os.Stat(filepath.Join(root, ".pi"))
	return err == nil && info.IsDir()
}

// agentsSkillsTargets are APM targets that already write .agents/skills,
// so an omp backing does not need a synthesized agent-skills entry.
var agentsSkillsTargets = map[string]struct{}{
	"agent-skills": {}, "antigravity": {}, "codex": {}, "copilot": {},
	"cursor": {}, "gemini": {}, "hermes": {}, "opencode": {},
	"pi": {}, "vscode": {}, "windsurf": {},
}

type targetProjection struct {
	apm     []string
	instill []string
}

// projectTargets splits effective targets into the top-level APM targets:
// and the instill-owned x-instill.targets. omp is instill-owned only.
func projectTargets(effective []string) targetProjection {
	var apm, instill []string
	hasOMP := false
	for _, target := range normalizeStringSlice(effective) {
		if target == "omp" {
			hasOMP = true
			continue
		}
		apm = append(apm, target)
	}
	if hasOMP {
		instill = []string{"omp"}
		covered := false
		for _, target := range apm {
			if _, ok := agentsSkillsTargets[target]; ok {
				covered = true
				break
			}
		}
		if !covered {
			apm = append(apm, "agent-skills")
		}
	}
	return targetProjection{apm: normalizeStringSlice(apm), instill: normalizeStringSlice(instill)}
}

// effectiveProjectTargets merges a manifest's APM and instill-owned targets
// into the effective set, hiding a synthesized agent-skills backing.
func effectiveProjectTargets(manifest APMManifest) []string {
	apm := normalizeStringSlice(manifest.Targets)
	var instill []string
	if manifest.XInstill != nil {
		instill = normalizeStringSlice(manifest.XInstill.Targets)
	}
	if containsString(instill, "omp") {
		covered := false
		for _, target := range apm {
			if target != "agent-skills" {
				if _, ok := agentsSkillsTargets[target]; ok {
					covered = true
					break
				}
			}
		}
		if !covered {
			filtered := make([]string, 0, len(apm))
			for _, target := range apm {
				if target != "agent-skills" {
					filtered = append(filtered, target)
				}
			}
			apm = filtered
		}
	}
	effective := append(append([]string{}, apm...), instill...)
	sort.Strings(effective)
	return normalizeStringSlice(effective)
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// prepareAPMProjectTargets re-projects a manifest whose representation
// differs from its effective targets, leaving pi and omp declarations
// untouched when they already match the projection. Ordering alone does
// not count as a difference.
func prepareAPMProjectTargets(_ string, document *manifestDocument) ([]string, error) {
	effective := effectiveProjectTargets(document.projection)
	projection := projectTargets(effective)
	if !sameStringSet(projection.apm, document.projection.Targets) {
		if err := document.setTargets(projection.apm, false); err != nil {
			return nil, err
		}
	}
	var currentInstill []string
	if document.projection.XInstill != nil {
		currentInstill = document.projection.XInstill.Targets
	}
	if !sameStringSet(projection.instill, currentInstill) {
		if err := document.setXInstillTargets(projection.instill); err != nil {
			return nil, err
		}
	}
	return effective, nil
}

func sameStringSet(a, b []string) bool {
	if len(normalizeStringSlice(a)) != len(normalizeStringSlice(b)) {
		return false
	}
	for _, value := range a {
		if !containsString(b, value) {
			return false
		}
	}
	return true
}
