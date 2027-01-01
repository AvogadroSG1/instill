package instill

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// ApplyProjectSelection replaces the complete typed project selection and resets managed target namespaces.
// It requires APM 1.0.2 or later, then installs, prunes, compiles, and audits the Project with APM.
func ApplyProjectSelection(opts ProjectSelectionOptions) error {
	if err := EnsureAPM(opts.Runner); err != nil {
		return err
	}

	return withRootLocks(context.Background(), []string{opts.LibraryPath, opts.Project.Root}, func(ctx context.Context, held *heldLocks) error {
		return applyProjectSelectionLocked(ctx, held, opts)
	})
}

func applyProjectSelectionLocked(ctx context.Context, held *heldLocks, opts ProjectSelectionOptions) error {
	if err := held.requireContext(ctx, opts.LibraryPath); err != nil {
		return err
	}
	if err := held.requireContext(ctx, opts.Project.Root); err != nil {
		return err
	}
	if report, auditErr := RunAPMAudit(opts.Runner, opts.Project.Root); auditErr != nil {
		return auditErr
	} else {
		for _, check := range report.Checks {
			if check.Passed {
				continue
			}
			found := strings.Contains(check.Message, "LockfileFormatError")
			for _, detail := range check.Details {
				if strings.Contains(detail, "LockfileFormatError") {
					found = true
				}
			}
			if !found {
				continue
			}
			detail := strings.Join(check.Details, "; ")
			if detail != "" {
				detail = ": " + detail
			}
			if remediation := strings.TrimSpace(string(check.Remediation)); remediation != "" {
				detail += " remediation: " + remediation
			}
			return NewExitError(ExitGeneral, fmt.Sprintf("error: pre-flight apm audit found LockfileFormatError: %s%s; run `apm install` to regenerate the lockfile", check.Message, detail))
		}
	}

	selection, err := buildProjectSelectionPlan(opts)
	if err != nil {
		return err
	}
	document, err := loadManifestDocument(opts.Project.ManifestPath)
	if err != nil {
		return err
	}
	creating := !document.existed
	var snapshot firstPickSnapshot
	if creating {
		targets, err := ResolveProjectTargets(opts.Project.Root, opts.Targets, opts.TargetsSet)
		if err != nil {
			return err
		}
		if err := seedImplicitManifestTargets(document, opts.Project.Root, targets); err != nil {
			return err
		}
		snapshot = captureFirstPickSnapshot(opts.Project.Root)
	}
	relocations := apmDependencyRelocations(document.projection.Dependencies.APM, opts.LibraryPath, selection.Skills, selection.Plugins)
	manifest := document.projection
	manifest.Targets, err = declaredOverwriteTargets(document)
	if err != nil {
		return err
	}
	if err := document.replaceAPM(selection.APM, relocations); err != nil {
		return err
	}
	manifest.Dependencies.APM = normalizeAPMDependencies(document.rawAPMDependencies())
	manifest.Dependencies.MCP = selection.MCP
	piActive := piTargetActive(manifest)

	reset, err := prepareProjectOverwrite(opts, manifest, selection.MCPCatalog, document)
	if err != nil {
		return err
	}
	manifest.Targets = reset.resolvedTargets
	if err := document.setTargets(manifest.Targets, false); err != nil {
		return err
	}
	if err := removeLegacyOverwriteTarget(document); err != nil {
		return err
	}
	if err := document.replaceMCP(selection.MCP); err != nil {
		return err
	}
	if err := document.repairIdentity(opts.Project.Root, false); err != nil {
		return err
	}
	var rollback *manifestRollback
	if creating {
		rollback, err = document.writeWithRollback()
	} else {
		err = document.write()
	}
	if err != nil {
		return err
	}
	for _, content := range selection.Content {
		if err := content.publish(); err != nil {
			return err
		}
	}
	root := reset.root
	if err := reset.apply(ctx, held); err != nil {
		return err
	}
	if err := ensureOverwriteTargetRoots(root, reset.resolvedTargets); err != nil {
		return err
	}
	ompOnly := ompOnlyManifest(manifest)
	installArgs := []string{"install", "--no-frozen"}
	if ompOnly {
		installArgs = append(installArgs, "--only=apm")
	}
	installArgs = append(installArgs, "--root", root)
	if err := runOverwriteAPMCommand(opts.Runner, root, installArgs...); err != nil {
		if creating {
			if rollback != nil {
				if restoreErr := rollback.restore(ctx, held, root); restoreErr != nil {
					return filesystemError("error: cannot restore apm.yml after APM install failed; review the manifest before retrying", err, restoreErr)
				}
			}
			return rollbackFirstPick(ctx, held, snapshot, err)
		}
		return err
	}
	if err := runOverwriteAPMCommand(opts.Runner, root, "prune"); err != nil {
		return err
	}
	compileArgs := []string{"compile", "--clean", "--root", root}
	if ompOnly {
		compileArgs = append(compileArgs, "--target", "pi")
	}
	if err := runOverwriteAPMCommand(opts.Runner, root, compileArgs...); err != nil {
		return err
	}
	published, err := ReadAPMManifest(opts.Project.ManifestPath)
	if err != nil {
		return err
	}
	if err := ReconcileOMPMCP(root, published, opts.Stdout); err != nil {
		return err
	}
	if err := VerifyOMPMCP(root, published); err != nil {
		return err
	}
	diagManifest := published
	if piActive {
		diagManifest.Targets = append(append([]string{}, published.Targets...), "pi")
	}
	if err := PiMCPDiagnostics(root, diagManifest, opts.Stdout); err != nil {
		return err
	}
	if err := reconcileExtensions(extensionReconcileOptions{Root: root, Manifest: diagManifest, Stdout: opts.Stdout, Stderr: opts.Stderr, Stdin: opts.Stdin, IsTTY: opts.IsTTY}); err != nil {
		return err
	}
	report, err := RunAPMAudit(opts.Runner, root)
	if err != nil {
		return err
	}
	report = OMPOnlyAuditWaiver(report, published)
	if !report.Passed {
		return NewExitError(ExitGeneral, fmt.Sprintf("error: apm audit failed: %d of %d checks passed", report.Summary.Passed, report.Summary.Total))
	}
	return writeLine(opts.Stdout, "ok: replaced project selection")
}

func declaredOverwriteTargets(document *manifestDocument) ([]string, error) {
	root, err := apmManifestMapping(document.document)
	if err != nil {
		return nil, err
	}
	if targets := mappingValue(root, "targets"); targets != nil {
		if targets.Kind != yaml.SequenceNode {
			return nil, malformedManifestError("targets", "must be a list of target strings")
		}
		if len(targets.Content) > 0 {
			values := make([]string, 0, len(targets.Content))
			for index, target := range targets.Content {
				if target.Kind != yaml.ScalarNode || target.Tag != "!!str" || strings.TrimSpace(target.Value) == "" {
					return nil, malformedManifestError(fmt.Sprintf("targets[%d]", index), "must be a non-empty target string")
				}
				values = append(values, target.Value)
			}
			return values, nil
		}
	}
	target := mappingValue(root, "target")
	if target == nil {
		return []string{}, nil
	}
	if target.Kind == yaml.ScalarNode && target.Tag == "!!str" {
		if strings.TrimSpace(target.Value) == "" {
			return nil, malformedManifestError("target", "must be a non-empty target string or a list of targets")
		}
		return []string{target.Value}, nil
	}
	if target.Kind != yaml.SequenceNode {
		return nil, malformedManifestError("target", "must be a target string or a list of targets")
	}
	targets := make([]string, 0, len(target.Content))
	for index, item := range target.Content {
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" || strings.TrimSpace(item.Value) == "" {
			return nil, malformedManifestError(fmt.Sprintf("target[%d]", index), "must be a non-empty target string")
		}
		targets = append(targets, item.Value)
	}
	return targets, nil
}

func removeLegacyOverwriteTarget(document *manifestDocument) error {
	root, err := apmManifestMapping(document.document)
	if err != nil {
		return err
	}
	if mappingValue(root, "target") == nil {
		return nil
	}
	if err := document.checkMappingKeyMutation(root, "target", root, "target", "remove legacy target"); err != nil {
		return err
	}
	removeMappingValue(root, "target")
	document.dirty = true
	return nil
}

func runOverwriteAPMCommand(runner CommandRunner, root string, args ...string) error {
	var err error
	if runner == nil {
		_, err = runCommandInDir(root, "apm", args...)
	} else {
		err = runCommand(runner, "apm", args...)
	}
	if err != nil {
		return wrapCommandError("apm", err)
	}
	return nil
}

func overwriteTargetRootPaths(targets []string) []string {
	profiles := map[string][]string{
		"agent-skills": {".agents"}, "antigravity": {".agents", ".antigravity"}, "claude": {".claude"},
		"codex": {".codex", ".agents"}, "copilot": {".github", ".agents"}, "cursor": {".cursor", ".agents"},
		"gemini": {".gemini", ".agents"}, "grok-build": {".grok"}, "kiro": {".kiro"},
		"opencode": {".opencode", ".agents"}, "vscode": {".vscode", ".agents"},
	}
	roots := make(map[string]struct{})
	for _, target := range targets {
		for _, rel := range profiles[target] {
			roots[rel] = struct{}{}
		}
	}
	ordered := make([]string, 0, len(roots))
	for rel := range roots {
		ordered = append(ordered, rel)
	}
	sort.Strings(ordered)
	return ordered
}

func validateOverwriteTargetRoots(root string, targets []string) error {
	for _, rel := range overwriteTargetRootPaths(targets) {
		path := filepath.Join(root, rel)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return filesystemError("error: cannot inspect project target root: "+path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return filesystemError("error: refusing unsafe project target root: " + path)
		}
	}
	return nil
}

func ensureOverwriteTargetRoots(root string, targets []string) error {
	if err := validateOverwriteTargetRoots(root, targets); err != nil {
		return err
	}
	for _, rel := range overwriteTargetRootPaths(targets) {
		path := filepath.Join(root, rel)
		if err := os.Mkdir(path, 0o750); err != nil && !os.IsExist(err) {
			if !os.IsNotExist(err) {
				if info, statErr := os.Lstat(path); statErr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
					continue
				}
			}
			return filesystemError("error: cannot create project target root: "+path, err)
		}
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return filesystemError("error: cannot safely create project target root: "+path, err)
		}
	}
	return nil
}
