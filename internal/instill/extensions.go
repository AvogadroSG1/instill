package instill

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// extensionReconcileOptions configures a non-frozen extension reconcile.
type extensionReconcileOptions struct {
	Root     string
	Manifest APMManifest
	Stdout   io.Writer
	Stderr   io.Writer
	Stdin    *os.File
	IsTTY    func(*os.File) bool
	// PreserveInactiveHarnesses leaves inactive harnesses' ledgers and
	// managed paths untouched. Overwrite resets only touch active
	// harnesses, so a stale inactive ledger must survive the post-reset
	// reconcile instead of being pruned.
	PreserveInactiveHarnesses bool
}

// extDesired is one managed destination computed from discovery.
type extDesired struct {
	harness    string // "pi" or "omp"
	destRel    string // project-relative destination, slash form
	sourceRel  string // project-relative source, slash form
	sourceAbs  string
	linkTarget string // relative symlink target from the destination directory
}

// extensionLedgerEntry is one deterministic entry in a sidecar ledger:
// path is the project-relative destination, target the project-relative source.
type extensionLedgerEntry struct {
	Path   string `json:"path"`
	Target string `json:"target"`
}

type extensionLedger struct {
	Entries []extensionLedgerEntry `json:"entries"`
}

// extensionPlan is the desired state recomputed from the project tree.
type extensionPlan struct {
	entries     []extDesired // sorted by destRel
	hookIndex   []byte       // non-nil when an index should exist
	hookIndexOK bool
}

var bridgeHookEvents = map[string]bool{
	"PreToolUse": true, "PostToolUse": true, "SessionStart": true,
	"UserPromptSubmit": true, "Stop": true, "PreCompact": true,
}

func isExtensionFile(name string) bool {
	return strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".js")
}

// discoverExtensions scans .agents/skills/<name>/ and apm_modules/** for
// extension and hook sources and computes the desired managed state.
func discoverExtensions(root string, stdout io.Writer, manifest APMManifest) (*extensionPlan, error) {
	plan := &extensionPlan{}
	bundles, err := discoverBundleRoots(root)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var hooks []hookIndexEntry
	for _, bundle := range bundles {
		entries, native, bundleHooks, err := discoverBundle(bundle, stdout)
		if err != nil {
			return nil, err
		}
		// Per-bundle suppression: a package shipping a native TS/JS
		// extension (any layout) handles its own hooks, so none of its
		// declarative hooks are indexed.
		if !native {
			hooks = append(hooks, bundleHooks...)
		}
		for _, entry := range entries {
			if !harnessActive(manifest, entry.harness) {
				continue
			}
			if seen[entry.destRel] {
				_ = writeLine(stdout, fmt.Sprintf("duplicate extension destination %s from package %s; keeping first bundle", entry.destRel, bundle.pkg))
				continue
			}
			seen[entry.destRel] = true
			plan.entries = append(plan.entries, entry)
		}
	}
	sort.Slice(plan.entries, func(i, j int) bool { return plan.entries[i].destRel < plan.entries[j].destRel })
	if len(hooks) == 0 || !anyHarnessActive(manifest) {
		return plan, nil
	}
	sort.SliceStable(hooks, func(i, j int) bool {
		if hooks[i].Package != hooks[j].Package {
			return hooks[i].Package < hooks[j].Package
		}
		if hooks[i].Event != hooks[j].Event {
			return hooks[i].Event < hooks[j].Event
		}
		return hooks[i].Command < hooks[j].Command
	})
	data, err := json.MarshalIndent(struct {
		Version int              `json:"version"`
		Hooks   []hookIndexEntry `json:"hooks"`
	}{Version: 1, Hooks: hooks}, "", "  ")
	if err != nil {
		return nil, filesystemError("error: cannot encode hook index", err)
	}
	plan.hookIndex = append(data, '\n')
	plan.hookIndexOK = true
	if !bridgeWired(plan.entries) {
		_ = writeLine(stdout, "warning: hooks indexed without pi-omp-hooks-bridge wired; install pi-omp-hooks-bridge for hook execution")
	}
	return plan, nil
}

func bridgeWired(entries []extDesired) bool {
	for _, entry := range entries {
		for _, segment := range strings.Split(entry.sourceRel, "/") {
			if segment == "pi-omp-hooks-bridge" {
				return true
			}
		}
	}
	return false
}

func harnessActive(manifest APMManifest, harness string) bool {
	if harness == "pi" {
		return piTargetActive(manifest)
	}
	if harness == "omp" {
		return ompActive(manifest)
	}
	return false
}

func anyHarnessActive(manifest APMManifest) bool {
	return piTargetActive(manifest) || ompActive(manifest)
}

func activeHarnesses(manifest APMManifest) []string {
	var out []string
	if piTargetActive(manifest) {
		out = append(out, "pi")
	}
	if ompActive(manifest) {
		out = append(out, "omp")
	}
	return out
}

type bundleRoot struct {
	abs string // resolved absolute path
	rel string // project-relative, slash form
	pkg string // package name for the hook index
}

func discoverBundleRoots(root string) ([]bundleRoot, error) {
	var bundles []bundleRoot
	skillsDir := filepath.Join(root, ".agents", "skills")
	if info, err := os.Lstat(skillsDir); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		children, err := os.ReadDir(skillsDir)
		if err != nil {
			return nil, filesystemError("error: cannot read .agents/skills", err)
		}
		for _, child := range children {
			if !child.IsDir() && child.Type()&os.ModeSymlink == 0 {
				continue
			}
			abs := filepath.Join(skillsDir, child.Name())
			resolved, err := filepath.EvalSymlinks(abs)
			if err != nil {
				resolved = abs
			}
			bundles = append(bundles, bundleRoot{
				abs: resolved,
				rel: filepath.ToSlash(filepath.Join(".agents", "skills", child.Name())),
				pkg: child.Name(),
			})
		}
	} else if err != nil && !os.IsNotExist(err) {
		return nil, filesystemError("error: cannot inspect .agents/skills", err)
	}
	modulesDir := filepath.Join(root, "apm_modules")
	if _, err := os.Lstat(modulesDir); err == nil {
		var candidates []string
		walkErr := filepath.WalkDir(modulesDir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() || path == modulesDir {
				return nil
			}
			if isBundleCandidate(path) {
				candidates = append(candidates, path)
				return filepath.SkipDir
			}
			return nil
		})
		if walkErr != nil {
			return nil, filesystemError("error: cannot walk apm_modules", walkErr)
		}
		sort.Strings(candidates)
		for _, candidate := range candidates {
			resolved, err := filepath.EvalSymlinks(candidate)
			if err != nil {
				resolved = candidate
			}
			rel, err := filepath.Rel(root, candidate)
			if err != nil {
				return nil, filesystemError("error: cannot relativize bundle root", err)
			}
			bundles = append(bundles, bundleRoot{
				abs: resolved,
				rel: filepath.ToSlash(rel),
				pkg: strings.TrimPrefix(filepath.ToSlash(rel), "apm_modules/"),
			})
		}
	} else if err != nil && !os.IsNotExist(err) {
		return nil, filesystemError("error: cannot inspect apm_modules", err)
	}
	sort.Slice(bundles, func(i, j int) bool { return bundles[i].rel < bundles[j].rel })
	return bundles, nil
}

func isBundleCandidate(dir string) bool {
	if fileExists(filepath.Join(dir, "package.json")) {
		return true
	}
	for _, sub := range []string{"extensions", filepath.Join("pi", "extensions"), filepath.Join("omp", "extensions"), "hooks", filepath.Join(".apm", "hooks")} {
		if info, err := os.Lstat(filepath.Join(dir, sub)); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

func fileExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && !info.IsDir()
}

// discoverBundle returns desired entries, whether the bundle ships a native
// TS/JS extension, and its valid declarative hooks.
func discoverBundle(bundle bundleRoot, stdout io.Writer) ([]extDesired, bool, []hookIndexEntry, error) {
	var entries []extDesired
	native := false
	add := func(harness, destRel, sourceRelSlash string) {
		entries = append(entries, extDesired{
			harness:   harness,
			destRel:   destRel,
			sourceRel: filepath.ToSlash(filepath.Join(bundle.rel, sourceRelSlash)),
			sourceAbs: filepath.Join(bundle.abs, filepath.FromSlash(sourceRelSlash)),
		})
	}
	// Generic extensions/*.{ts,js} and extensions/*/index.{ts,js} -> both harnesses.
	extDir := filepath.Join(bundle.abs, "extensions")
	if children, err := sortedReadDir(extDir); err == nil {
		for _, child := range children {
			if !child.IsDir() {
				if isExtensionFile(child.Name()) {
					for _, harness := range []string{"pi", "omp"} {
						add(harness, "."+harness+"/extensions/"+child.Name(), "extensions/"+child.Name())
					}
					native = true
				}
				continue
			}
			for _, indexName := range []string{"index.ts", "index.js"} {
				if fileExists(filepath.Join(extDir, child.Name(), indexName)) {
					for _, harness := range []string{"pi", "omp"} {
						add(harness, "."+harness+"/extensions/"+child.Name()+"/"+indexName, "extensions/"+child.Name()+"/"+indexName)
					}
					native = true
					break
				}
			}
			if pkgJSON := filepath.Join(extDir, child.Name(), "package.json"); fileExists(pkgJSON) {
				resolved, err := resolvePackageExtensions(pkgJSON, bundle, stdout)
				if err != nil {
					return nil, false, nil, err
				}
				for _, item := range resolved {
					add(item.harness, item.destRel, item.sourceRel)
					native = true
				}
			}
		}
	}
	// Harness-specific extension trees.
	for _, spec := range []struct{ harness, src, dest string }{
		{"pi", "pi/extensions", ".pi/extensions"},
		{"omp", "omp/extensions", ".omp/extensions"},
	} {
		base := filepath.Join(bundle.abs, filepath.FromSlash(spec.src))
		walkErr := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !isExtensionFile(d.Name()) {
				return err
			}
			rel, relErr := filepath.Rel(base, path)
			if relErr != nil {
				return relErr
			}
			add(spec.harness, spec.dest+"/"+filepath.ToSlash(rel), spec.src+"/"+filepath.ToSlash(rel))
			native = true
			return nil
		})
		if walkErr != nil && !os.IsNotExist(walkErr) {
			return nil, false, nil, filesystemError("error: cannot walk "+spec.src, walkErr)
		}
	}
	// OMP native hooks.
	for _, kind := range []string{"pre", "post"} {
		hookDir := filepath.Join(bundle.abs, "hooks", kind)
		if children, err := sortedReadDir(hookDir); err == nil {
			for _, child := range children {
				if !child.IsDir() && isExtensionFile(child.Name()) {
					add("omp", ".omp/hooks/"+kind+"/"+child.Name(), "hooks/"+kind+"/"+child.Name())
				}
			}
		}
	}
	// Declarative JSON hooks.
	var hooks []hookIndexEntry
	hookFiles := []string{filepath.Join(bundle.abs, "hooks", "hooks.json")}
	if children, err := sortedReadDir(filepath.Join(bundle.abs, ".apm", "hooks")); err == nil {
		for _, child := range children {
			if !child.IsDir() && strings.HasSuffix(child.Name(), ".json") {
				hookFiles = append(hookFiles, filepath.Join(bundle.abs, ".apm", "hooks", child.Name()))
			}
		}
	}
	for _, hookFile := range hookFiles {
		if !fileExists(hookFile) {
			continue
		}
		bundleHooks, err := parseHookFile(hookFile, bundle, stdout)
		if err != nil {
			return nil, false, nil, err
		}
		hooks = append(hooks, bundleHooks...)
	}
	return entries, native, hooks, nil
}

func sortedReadDir(dir string) ([]os.DirEntry, error) {
	children, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	sort.Slice(children, func(i, j int) bool { return children[i].Name() < children[j].Name() })
	return children, nil
}

type packageExtension struct {
	harness   string
	destRel   string
	sourceRel string // relative to bundle root, slash form
}

func resolvePackageExtensions(pkgJSONPath string, bundle bundleRoot, stdout io.Writer) ([]packageExtension, error) {
	data, err := os.ReadFile(pkgJSONPath) //nolint:gosec // Bundle file inside the project.
	if err != nil {
		return nil, filesystemError("error: cannot read extension package.json", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, filesystemError("error: cannot parse extension package.json", err)
	}
	var out []packageExtension
	for _, harness := range []string{"pi", "omp"} {
		var raw json.RawMessage
		if nested, ok := doc[harness]; ok {
			var nestedDoc map[string]json.RawMessage
			if err := json.Unmarshal(nested, &nestedDoc); err == nil {
				raw = nestedDoc["extensions"]
			} else {
				raw = nested // direct array form: "pi": [...]
			}
		}
		if raw == nil {
			raw = doc[harness+".extensions"]
		}
		if raw == nil {
			continue
		}
		var names []string
		if err := json.Unmarshal(raw, &names); err != nil {
			continue
		}
		pkgDir := filepath.Dir(pkgJSONPath)
		for _, name := range names {
			name = strings.TrimSpace(strings.TrimPrefix(name, "./"))
			if name == "" {
				continue
			}
			sourceRel, ok := resolveExtensionName(bundle, pkgDir, name)
			if !ok {
				_ = writeLine(stdout, fmt.Sprintf("skipping unresolvable %s extension %q in package %s", harness, name, bundle.pkg))
				continue
			}
			out = append(out, packageExtension{
				harness:   harness,
				destRel:   "." + harness + "/extensions/" + destSuffix(harness, sourceRel),
				sourceRel: sourceRel,
			})
		}
	}
	return out, nil
}

// destSuffix strips the layout prefix so package-declared extensions land
// under the harness extensions directory without duplication.
func destSuffix(harness, sourceRel string) string {
	for _, prefix := range []string{"extensions/", harness + "/extensions/"} {
		if strings.HasPrefix(sourceRel, prefix) {
			return strings.TrimPrefix(sourceRel, prefix)
		}
	}
	return sourceRel
}

func resolveExtensionName(bundle bundleRoot, pkgDir, name string) (string, bool) {
	candidates := []string{
		filepath.Join(pkgDir, filepath.FromSlash(name)),
		filepath.Join(bundle.abs, filepath.FromSlash(name)),
		filepath.Join(bundle.abs, "extensions", filepath.FromSlash(name)),
	}
	for _, candidate := range candidates {
		info, err := os.Lstat(candidate)
		if err != nil {
			continue
		}
		if info.IsDir() {
			for _, indexName := range []string{"index.ts", "index.js"} {
				if fileExists(filepath.Join(candidate, indexName)) {
					rel, err := filepath.Rel(bundle.abs, filepath.Join(candidate, indexName))
					if err == nil && !pathEscapesBundle(rel) {
						return filepath.ToSlash(rel), true
					}
				}
			}
			continue
		}
		if isExtensionFile(info.Name()) {
			rel, err := filepath.Rel(bundle.abs, candidate)
			if err == nil && !pathEscapesBundle(rel) {
				return filepath.ToSlash(rel), true
			}
		}
	}
	return "", false
}

// pathEscapesBundle reports whether a bundle-relative path leaves the
// bundle root (via ".." segments or an absolute path). Declared extension
// names come from package.json and must never escape the bundle.
func pathEscapesBundle(rel string) bool {
	if filepath.IsAbs(rel) {
		return true
	}
	clean := filepath.Clean(rel)
	return clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator))
}

type rawHookEntry struct {
	Type    string          `json:"type"`
	Command string          `json:"command"`
	Matcher json.RawMessage `json:"matcher"`
	Timeout json.RawMessage `json:"timeout"`
}

type hookIndexEntry struct {
	Package    string      `json:"package"`
	BundleRoot string      `json:"bundleRoot"`
	Event      string      `json:"event"`
	Type       string      `json:"type"`
	Command    string      `json:"command"`
	Matcher    string      `json:"matcher,omitempty"`
	Timeout    json.Number `json:"timeout,omitempty"`
}

func parseHookFile(path string, bundle bundleRoot, stdout io.Writer) ([]hookIndexEntry, error) {
	data, err := os.ReadFile(path) //nolint:gosec // Bundle file inside the project.
	if err != nil {
		return nil, filesystemError("error: cannot read hooks file", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var doc struct {
		Hooks map[string][]json.RawMessage `json:"hooks"`
	}
	if err := decoder.Decode(&doc); err != nil {
		return nil, filesystemError("error: cannot parse hooks file", err)
	}
	events := make([]string, 0, len(doc.Hooks))
	for event := range doc.Hooks {
		events = append(events, event)
	}
	sort.Strings(events)
	var out []hookIndexEntry
	for _, event := range events {
		for _, rawElement := range doc.Hooks[event] {
			var probe struct {
				Hooks json.RawMessage `json:"hooks"`
			}
			if err := json.Unmarshal(rawElement, &probe); err != nil {
				return nil, filesystemError("error: cannot parse hooks file", err)
			}
			if len(probe.Hooks) > 0 && string(probe.Hooks) != "null" {
				var group struct {
					Matcher json.RawMessage   `json:"matcher"`
					Hooks   []json.RawMessage `json:"hooks"`
				}
				if err := json.Unmarshal(rawElement, &group); err != nil {
					return nil, filesystemError("error: cannot parse hooks file", err)
				}
				outerMatcher := ""
				hasOuter := false
				if len(group.Matcher) > 0 && string(group.Matcher) != "null" {
					if err := json.Unmarshal(group.Matcher, &outerMatcher); err != nil {
						_ = writeLine(stdout, fmt.Sprintf("skipping non-string matcher for event %s in package %s", event, bundle.pkg))
						continue
					}
					hasOuter = true
				}
				for _, innerRaw := range group.Hooks {
					var entry rawHookEntry
					if err := json.Unmarshal(innerRaw, &entry); err != nil {
						return nil, filesystemError("error: cannot parse hooks file", err)
					}
					if hasOuter && (len(entry.Matcher) == 0 || string(entry.Matcher) == "null" || string(entry.Matcher) == `""`) {
						entry.Matcher = group.Matcher
					}
					if hook, ok := buildHookIndexEntry(entry, event, bundle, stdout); ok {
						out = append(out, hook)
					}
				}
				continue
			}
			var entry rawHookEntry
			if err := json.Unmarshal(rawElement, &entry); err != nil {
				return nil, filesystemError("error: cannot parse hooks file", err)
			}
			if hook, ok := buildHookIndexEntry(entry, event, bundle, stdout); ok {
				out = append(out, hook)
			}
		}
	}
	return out, nil
}

func buildHookIndexEntry(entry rawHookEntry, event string, bundle bundleRoot, stdout io.Writer) (hookIndexEntry, bool) {
	if entry.Type != "command" {
		_ = writeLine(stdout, fmt.Sprintf("skipping hook type %q for event %s in package %s", entry.Type, event, bundle.pkg))
		return hookIndexEntry{}, false
	}
	if !bridgeHookEvents[event] {
		_ = writeLine(stdout, fmt.Sprintf("skipping hook for unmapped event %q in package %s", event, bundle.pkg))
		return hookIndexEntry{}, false
	}
	if strings.TrimSpace(entry.Command) == "" {
		_ = writeLine(stdout, fmt.Sprintf("skipping hook with empty command for event %s in package %s", event, bundle.pkg))
		return hookIndexEntry{}, false
	}
	hook := hookIndexEntry{Package: bundle.pkg, BundleRoot: bundle.rel, Event: event, Type: "command", Command: entry.Command}
	if len(entry.Matcher) > 0 && string(entry.Matcher) != "null" {
		var matcher string
		if err := json.Unmarshal(entry.Matcher, &matcher); err != nil {
			_ = writeLine(stdout, fmt.Sprintf("skipping non-string matcher for event %s in package %s", event, bundle.pkg))
			return hookIndexEntry{}, false
		}
		hook.Matcher = matcher
	}
	if len(entry.Timeout) > 0 && string(entry.Timeout) != "null" {
		if entry.Timeout[0] == '"' {
			_ = writeLine(stdout, fmt.Sprintf("skipping non-numeric timeout for event %s in package %s", event, bundle.pkg))
		} else {
			hook.Timeout = json.Number(string(entry.Timeout))
		}
	}
	return hook, true
}

func ledgerPath(root, harness string) string {
	return filepath.Join(root, "."+harness, ".instill-extensions.json")
}

func indexPath(root, harness string) string {
	return filepath.Join(root, "."+harness, ".instill-hooks.json")
}

func loadLedger(path string) (extensionLedger, error) {
	data, err := os.ReadFile(path) //nolint:gosec // Ledger inside the project.
	if err != nil {
		if os.IsNotExist(err) {
			return extensionLedger{}, nil
		}
		return extensionLedger{}, filesystemError("error: cannot read extension ledger", err)
	}
	var ledger extensionLedger
	if err := json.Unmarshal(data, &ledger); err != nil {
		return extensionLedger{}, filesystemError("error: cannot parse extension ledger", err)
	}
	return ledger, nil
}

func marshalLedger(entries []extensionLedgerEntry) []byte {
	if entries == nil {
		entries = []extensionLedgerEntry{}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	data, err := json.MarshalIndent(extensionLedger{Entries: entries}, "", "  ")
	if err != nil {
		return []byte("{\"entries\": []}\n")
	}
	return append(data, '\n')
}

func writeIfChanged(path string, data []byte) error {
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) { //nolint:gosec // Project-owned file.
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return filesystemError("error: cannot create directory for "+path, err)
	}
	if err := writeFileAtomic(path, data, 0o644); err != nil {
		return filesystemError("error: cannot write "+path, err)
	}
	return nil
}

func fillLinkTargets(root string, plan *extensionPlan) error {
	for i := range plan.entries {
		destAbs := filepath.Join(root, filepath.FromSlash(plan.entries[i].destRel))
		// Compute from the project-relative source, not sourceAbs: the
		// latter may be EvalSymlinks-resolved (macOS /var -> /private/var),
		// which would produce non-portable, wrong link targets.
		sourceAbs := filepath.Join(root, filepath.FromSlash(plan.entries[i].sourceRel))
		target, err := filepath.Rel(filepath.Dir(destAbs), sourceAbs)
		if err != nil {
			return filesystemError("error: cannot compute relative symlink target", err)
		}
		plan.entries[i].linkTarget = filepath.ToSlash(target)
	}
	return nil
}

func desiredLedgerEntries(plan *extensionPlan, harness string) []extensionLedgerEntry {
	var entries []extensionLedgerEntry
	for _, entry := range plan.entries {
		if entry.harness == harness {
			entries = append(entries, extensionLedgerEntry{Path: entry.destRel, Target: entry.sourceRel})
		}
	}
	if plan.hookIndexOK {
		entries = append(entries, extensionLedgerEntry{Path: "." + harness + "/.instill-hooks.json", Target: ""})
	}
	return entries
}

// generatedLedgerEntries returns the generated instill-sync entries
// currently recorded in the harness ledger, preserving their exact
// target values. Generated entries are not discovery plan entries, so
// reconcile and frozen verification must carry them through explicitly
// instead of treating them as stale.
func generatedLedgerEntries(root, harness string) ([]extensionLedgerEntry, error) {
	ledger, err := loadLedgerValidated(root, harness)
	if err != nil {
		return nil, err
	}
	var entries []extensionLedgerEntry
	for _, entry := range ledger.Entries {
		if generated, ok := isGeneratedLedgerEntry(entry); ok && generated == harness {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

// validateHarnessContainment rejects symlinked harness directory
// components below root before any file underneath is read, created, or
// removed.
func validateHarnessContainment(root, harness string) error {
	for _, rel := range []string{
		"." + harness,
		"." + harness + "/extensions",
		"." + harness + "/hooks",
		"." + harness + "/hooks/pre",
		"." + harness + "/hooks/post",
	} {
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return filesystemError("error: cannot inspect "+rel, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return NewExitError(ExitGeneral, "error: refusing symlinked harness directory "+rel)
		}
	}
	return nil
}

// validateLedgerEntry ensures a ledger entry stays inside its harness
// subtree and has no symlinked ancestor directory.
func validateLedgerEntry(root, harness string, entry extensionLedgerEntry) error {
	outside := func() error {
		return NewExitError(ExitGeneral, "error: extension ledger entry outside project: "+entry.Path)
	}
	if entry.Path == "" {
		return outside()
	}
	clean := filepath.Clean(filepath.FromSlash(entry.Path))
	slash := filepath.ToSlash(clean)
	if slash == "." || slash == ".." || strings.HasPrefix(slash, "../") || filepath.IsAbs(clean) {
		return outside()
	}
	prefix := "." + harness + "/"
	if !strings.HasPrefix(slash, prefix) {
		return outside()
	}
	if slash != prefix+".instill-hooks.json" &&
		!strings.HasPrefix(slash, prefix+"extensions/") &&
		!strings.HasPrefix(slash, prefix+"hooks/") {
		return outside()
	}
	dir := filepath.Dir(clean)
	cur := root
	for _, part := range strings.Split(dir, string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				break
			}
			return filesystemError("error: cannot inspect "+filepath.ToSlash(filepath.Join(root, clean)), err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return outside()
		}
	}
	return nil
}

func loadLedgerValidated(root, harness string) (extensionLedger, error) {
	ledger, err := loadLedger(ledgerPath(root, harness))
	if err != nil {
		return extensionLedger{}, err
	}
	for _, entry := range ledger.Entries {
		if err := validateLedgerEntry(root, harness, entry); err != nil {
			return extensionLedger{}, err
		}
	}
	return ledger, nil
}

func reconcileIsInteractive(opts extensionReconcileOptions) bool {
	if opts.Stdin == nil {
		return false
	}
	isTTY := opts.IsTTY
	if isTTY == nil {
		isTTY = IsTerminal
	}
	return isTTY(opts.Stdin)
}

func reconcilePromptWriter(opts extensionReconcileOptions) io.Writer {
	if opts.Stderr != nil {
		return opts.Stderr
	}
	if opts.Stdout != nil {
		return opts.Stdout
	}
	return io.Discard
}

// confirmCollisions fails fast when not interactive, otherwise prompts
// [y/N] and aborts on anything other than y/yes.
func confirmCollisions(opts extensionReconcileOptions, collisions []string) error {
	if len(collisions) == 0 {
		return nil
	}
	if !reconcileIsInteractive(opts) {
		return NewExitError(ExitGeneral, "error: extension destinations already exist and are not managed by instill: "+strings.Join(collisions, ", ")+"; remove or move them and retry")
	}
	writer := reconcilePromptWriter(opts)
	for _, path := range collisions {
		_ = writeLine(writer, "collision: "+path+" already exists")
	}
	_ = writeLine(writer, "Replace the colliding destinations listed above? [y/N]")
	line, readErr := bufio.NewReader(opts.Stdin).ReadString('\n')
	if readErr != nil {
		return NewExitError(ExitGeneral, "error: aborted; extension destinations already exist and are not managed by instill")
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	if answer != "y" && answer != "yes" {
		return NewExitError(ExitGeneral, "error: aborted; extension destinations already exist and are not managed by instill")
	}
	return nil
}

// mergeGeneratedLedgerEntries appends generated entries that are not
// already present in entries, keeping the merged set sorted by path.
func mergeGeneratedLedgerEntries(entries, generated []extensionLedgerEntry) []extensionLedgerEntry {
	present := make(map[string]bool, len(entries))
	for _, entry := range entries {
		present[entry.Path] = true
	}
	merged := append([]extensionLedgerEntry(nil), entries...)
	for _, entry := range generated {
		if !present[entry.Path] {
			merged = append(merged, entry)
		}
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].Path < merged[j].Path })
	return merged
}

// verifyGeneratedExtension checks that the generated instill-sync file
// for a harness exists as a regular file with exactly the deterministic
// bytes AddHooks writes. It fails closed on missing, symlinked, or
// drifted content.
func verifyGeneratedExtension(root, harness string) error {
	relPath := generatedExtensionRelPath(harness)
	destAbs := filepath.Join(root, filepath.FromSlash(relPath))
	info, err := os.Lstat(destAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return NewExitError(ExitGeneral, "error: frozen verification failed: missing generated extension "+relPath)
		}
		return filesystemError("error: cannot inspect "+relPath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return NewExitError(ExitGeneral, "error: frozen verification failed: unexpected generated extension type for "+relPath)
	}
	got, err := os.ReadFile(destAbs) //nolint:gosec // Generated destination inside the project.
	if err != nil || !bytes.Equal(got, generatedExtensionContent(harness)) {
		return NewExitError(ExitGeneral, "error: frozen verification failed: generated extension drift for "+relPath)
	}
	return nil
}

// filterGeneratedOwnedPlanEntries drops discovered bundle entries whose
// destination is already owned by a generated add-hooks entry
// (Target == ""), preserving the generated regular file and ledger entry.
func filterGeneratedOwnedPlanEntries(entries []extDesired, generatedByHarness map[string][]extensionLedgerEntry, stdout io.Writer) []extDesired {
	owned := map[string]bool{}
	for _, generated := range generatedByHarness {
		for _, entry := range generated {
			owned[entry.Path] = true
		}
	}
	if len(owned) == 0 {
		return entries
	}
	filtered := entries[:0]
	for _, entry := range entries {
		if owned[entry.destRel] {
			_ = writeLine(stdout, "duplicate extension destination "+entry.destRel+"; keeping generated add-hooks extension")
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

// pruneRemovedAncestors best-effort removes empty ancestor directories of
// paths actually removed during this call, walking up to .<harness>
// itself (never root). Candidates are tried deepest-first so shared
// parents are removed after their children. Symlinks are never touched
// and os.Remove only succeeds on empty directories, so unmanaged files
// keep their parents. When removedRelPaths is empty, nothing is touched.
func pruneRemovedAncestors(root, harness string, removedRelPaths []string) {
	if len(removedRelPaths) == 0 {
		return
	}
	harnessRel := "." + harness
	seen := map[string]bool{}
	var candidates []string
	for _, rel := range removedRelPaths {
		dir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(rel)))
		for dir == harnessRel || strings.HasPrefix(dir, harnessRel+"/") {
			if !seen[dir] {
				seen[dir] = true
				candidates = append(candidates, dir)
			}
			if dir == harnessRel {
				break
			}
			dir = filepath.ToSlash(filepath.Dir(filepath.FromSlash(dir)))
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		di, dj := strings.Count(candidates[i], "/"), strings.Count(candidates[j], "/")
		if di != dj {
			return di > dj
		}
		return candidates[i] < candidates[j]
	})
	for _, rel := range candidates {
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel))) //nolint:gosec // Validated harness-relative directory inside project root.
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		_ = os.Remove(filepath.Join(root, filepath.FromSlash(rel))) //nolint:gosec // Validated harness-relative directory inside project root.
	}
}

// reconcileExtensions wires discovered extensions and hooks, prunes stale
// managed paths, and rewrites ledgers and hook indexes.
func reconcileExtensions(opts extensionReconcileOptions) error {
	root := opts.Root
	for _, harness := range activeHarnesses(opts.Manifest) {
		if err := validateHarnessContainment(root, harness); err != nil {
			return err
		}
	}
	plan, err := discoverExtensions(root, opts.Stdout, opts.Manifest)
	if err != nil {
		return err
	}
	for _, entry := range plan.entries {
		if err := validateLedgerEntry(root, entry.harness, extensionLedgerEntry{Path: entry.destRel, Target: entry.sourceRel}); err != nil {
			return err
		}
	}
	if err := fillLinkTargets(root, plan); err != nil {
		return err
	}
	oldLedgers := map[string]map[string]bool{}
	ledgerEntries := map[string][]extensionLedgerEntry{}
	for _, harness := range []string{"pi", "omp"} {
		if !harnessActive(opts.Manifest, harness) && opts.PreserveInactiveHarnesses {
			// Inactive harnesses are preserved completely: do not read,
			// parse, or containment-check their ledgers at all.
			oldLedgers[harness] = map[string]bool{}
			continue
		}
		if !harnessActive(opts.Manifest, harness) {
			if err := validateHarnessContainment(root, harness); err != nil {
				return err
			}
		}
		ledger, err := loadLedgerValidated(root, harness)
		if err != nil {
			return err
		}
		ledgerEntries[harness] = ledger.Entries
		byPath := make(map[string]bool, len(ledger.Entries))
		for _, entry := range ledger.Entries {
			byPath[entry.Path] = true
		}
		oldLedgers[harness] = byPath
	}
	// A generated add-hooks entry owns its destination: skip discovered
	// bundle entries claiming the same path so they cannot overwrite it.
	generatedByHarness := map[string][]extensionLedgerEntry{}
	for _, harness := range activeHarnesses(opts.Manifest) {
		generated, err := generatedLedgerEntries(root, harness)
		if err != nil {
			return err
		}
		generatedByHarness[harness] = generated
	}
	plan.entries = filterGeneratedOwnedPlanEntries(plan.entries, generatedByHarness, opts.Stdout)
	// Collision scan: collect every colliding path before writing anything.
	var collisions []string
	adopted := make(map[string]bool)
	for _, entry := range plan.entries {
		if oldLedgers[entry.harness][entry.destRel] {
			continue
		}
		destAbs := filepath.Join(root, filepath.FromSlash(entry.destRel))
		info, err := os.Lstat(destAbs)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return filesystemError("error: cannot inspect "+entry.destRel, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if current, readErr := os.Readlink(destAbs); readErr == nil && current == entry.linkTarget {
				adopted[entry.destRel] = true
				continue
			}
		}
		collisions = append(collisions, entry.destRel)
	}
	if plan.hookIndexOK {
		for _, harness := range activeHarnesses(opts.Manifest) {
			rel := "." + harness + "/.instill-hooks.json"
			if oldLedgers[harness][rel] {
				continue
			}
			if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel))); err == nil {
				if opts.PreserveInactiveHarnesses {
					// Overwrite preserves a user-owned unledgered hook
					// index (preflight rejects inspectable conflicts;
					// a brand-new uncached Git package may only be
					// discovered here). Preserve it and skip writing
					// the generated index for this harness rather
					// than failing after destructive writes.
					plan.hookIndexOK = false
					break
				}
				collisions = append(collisions, rel)
			} else if !os.IsNotExist(err) {
				return filesystemError("error: cannot inspect "+rel, err)
			}
		}
	}
	if err := confirmCollisions(opts, collisions); err != nil {
		return err
	}
	// Apply desired entries.
	for _, entry := range plan.entries {
		if adopted[entry.destRel] {
			_ = writeLine(opts.Stdout, "adopted existing symlink: "+entry.destRel)
			continue
		}
		destAbs := filepath.Join(root, filepath.FromSlash(entry.destRel))
		if err := os.MkdirAll(filepath.Dir(destAbs), 0o750); err != nil {
			return filesystemError("error: cannot create directory for "+entry.destRel, err)
		}
		if _, err := os.Lstat(destAbs); err == nil {
			if err := os.RemoveAll(destAbs); err != nil { //nolint:gosec // Approved or previously managed destination.
				return filesystemError("error: cannot replace "+entry.destRel, err)
			}
		}
		if err := os.Symlink(entry.linkTarget, destAbs); err == nil { //nolint:gosec // Destination inside the project.
			continue
		}
		data, err := os.ReadFile(entry.sourceAbs) //nolint:gosec // Discovered source inside the project.
		if err != nil {
			return filesystemError("error: cannot read extension source for "+entry.destRel, err)
		}
		if err := os.WriteFile(destAbs, data, 0o644); err != nil { //nolint:gosec // Destination inside the project.
			return filesystemError("error: cannot copy extension to "+entry.destRel, err)
		}
	}
	desiredByHarness := map[string]map[string]bool{"pi": {}, "omp": {}}
	for _, entry := range plan.entries {
		desiredByHarness[entry.harness][entry.destRel] = true
	}
	if plan.hookIndexOK {
		for _, harness := range activeHarnesses(opts.Manifest) {
			desiredByHarness[harness]["."+harness+"/.instill-hooks.json"] = true
		}
	}
	// Prune stale managed paths for active harnesses, preserving generated
	// instill-sync entries; prune ALL ledger paths for inactive harnesses
	// unless PreserveInactiveHarnesses is set (overwrite path).
	removedByHarness := map[string][]string{}
	for _, harness := range []string{"pi", "omp"} {
		if !harnessActive(opts.Manifest, harness) && opts.PreserveInactiveHarnesses {
			continue
		}
		for _, entry := range ledgerEntries[harness] {
			path := entry.Path
			if harnessActive(opts.Manifest, harness) {
				if desiredByHarness[harness][path] {
					continue
				}
				if _, generated := isGeneratedLedgerEntry(entry); generated {
					continue
				}
			}
			abs := filepath.Join(root, filepath.FromSlash(path))
			if info, err := os.Lstat(abs); err == nil && (info.Mode()&os.ModeSymlink != 0 || info.Mode().IsRegular()) {
				if err := os.Remove(abs); err != nil { //nolint:gosec // Previously managed destination.
					return filesystemError("error: cannot prune stale "+path, err)
				}
			}
			// The ledger entry is being pruned regardless of whether the
			// leaf still exists, so its ancestors may now be empty.
			removedByHarness[harness] = append(removedByHarness[harness], path)
		}
	}
	for _, harness := range []string{"pi", "omp"} {
		pruneRemovedAncestors(root, harness, removedByHarness[harness])
	}
	if plan.hookIndexOK {
		for _, harness := range activeHarnesses(opts.Manifest) {
			if err := writeIfChanged(indexPath(root, harness), plan.hookIndex); err != nil {
				return err
			}
		}
	}
	// Rewrite ledgers for active harnesses only; delete inactive ledgers
	// unless PreserveInactiveHarnesses is set (overwrite path).
	for _, harness := range []string{"pi", "omp"} {
		path := ledgerPath(root, harness)
		if !harnessActive(opts.Manifest, harness) {
			if opts.PreserveInactiveHarnesses {
				continue
			}
			if err := os.Remove(path); err == nil { //nolint:gosec // Ledger inside the project.
				removedByHarness[harness] = append(removedByHarness[harness], "."+harness+"/.instill-extensions.json")
			} else if !os.IsNotExist(err) {
				return filesystemError("error: cannot delete empty ledger "+path, err)
			}
			continue
		}
		entries := desiredLedgerEntries(plan, harness)
		generated, err := generatedLedgerEntries(root, harness)
		if err != nil {
			return err
		}
		entries = mergeGeneratedLedgerEntries(entries, generated)
		if len(entries) == 0 {
			if err := os.Remove(path); err == nil { //nolint:gosec // Ledger inside the project.
				removedByHarness[harness] = append(removedByHarness[harness], "."+harness+"/.instill-extensions.json")
			} else if !os.IsNotExist(err) {
				return filesystemError("error: cannot delete empty ledger "+path, err)
			}
			continue
		}
		if err := writeIfChanged(path, marshalLedger(entries)); err != nil {
			return err
		}
	}
	for _, harness := range []string{"pi", "omp"} {
		pruneRemovedAncestors(root, harness, removedByHarness[harness])
	}
	return nil
}

// verifyExtensionsFrozen recomputes desired state and compares it against
// the project tree without writing anything.
func verifyExtensionsFrozen(root string, manifest APMManifest, stdout io.Writer) error {
	return verifyExtensionsFrozenMode(root, manifest, stdout, false)
}

// verifyExtensionsFrozenMode is verifyExtensionsFrozen with an overwrite
// mode that tolerates stale inactive-harness ledgers (preserved by the
// overwrite reconcile). The frozen sync path keeps the strict check.
func verifyExtensionsFrozenMode(root string, manifest APMManifest, stdout io.Writer, overwrite bool) error {
	for _, harness := range []string{"pi", "omp"} {
		if !harnessActive(manifest, harness) && overwrite {
			// Overwrite preserves inactive harnesses entirely; skip
			// containment checks on their (possibly stale) trees.
			continue
		}
		if err := validateHarnessContainment(root, harness); err != nil {
			return err
		}
	}
	plan, err := discoverExtensions(root, stdout, manifest)
	if err != nil {
		return err
	}
	for _, entry := range plan.entries {
		if err := validateLedgerEntry(root, entry.harness, extensionLedgerEntry{Path: entry.destRel, Target: entry.sourceRel}); err != nil {
			return err
		}
	}
	generatedByHarness := map[string][]extensionLedgerEntry{}
	for _, harness := range activeHarnesses(manifest) {
		generated, err := generatedLedgerEntries(root, harness)
		if err != nil {
			return err
		}
		generatedByHarness[harness] = generated
	}
	plan.entries = filterGeneratedOwnedPlanEntries(plan.entries, generatedByHarness, stdout)
	if err := fillLinkTargets(root, plan); err != nil {
		return err
	}
	for _, harness := range []string{"pi", "omp"} {
		ledgerRel := filepath.ToSlash(filepath.Join("."+harness, ".instill-extensions.json"))
		if !harnessActive(manifest, harness) {
			if overwrite {
				// Overwrite preserves inactive harnesses entirely; a
				// stale ledger is expected and not drift.
				continue
			}
			if _, err := os.Lstat(ledgerPath(root, harness)); err == nil {
				// An inactive ledger holding only preserved generated
				// instill-sync entries is not drift: overwrite (and
				// add-hooks) intentionally leave those behind when a
				// harness drops out of targets. Any other entry is a
				// stale managed ledger and still fails closed.
				ledger, loadErr := loadLedger(ledgerPath(root, harness))
				if loadErr != nil {
					return loadErr
				}
				onlyGenerated := len(ledger.Entries) > 0
				for _, entry := range ledger.Entries {
					if _, generated := isGeneratedLedgerEntry(entry); !generated {
						onlyGenerated = false
						break
					}
				}
				if !onlyGenerated {
					return NewExitError(ExitGeneral, "error: frozen verification failed: unexpected ledger "+ledgerRel)
				}
			} else if !os.IsNotExist(err) {
				return filesystemError("error: cannot inspect "+ledgerPath(root, harness), err)
			}
			continue
		}
		entries := desiredLedgerEntries(plan, harness)
		generated, err := generatedLedgerEntries(root, harness)
		if err != nil {
			return err
		}
		entries = mergeGeneratedLedgerEntries(entries, generated)
		path := ledgerPath(root, harness)
		if len(entries) == 0 {
			if _, err := os.Lstat(path); err == nil {
				return NewExitError(ExitGeneral, "error: frozen verification failed: unexpected ledger "+ledgerRel)
			} else if !os.IsNotExist(err) {
				return filesystemError("error: cannot inspect "+path, err)
			}
			continue
		}
		data, err := os.ReadFile(path) //nolint:gosec // Ledger inside the project.
		if err != nil || !bytes.Equal(data, marshalLedger(entries)) {
			return NewExitError(ExitGeneral, "error: frozen verification failed: ledger drift in "+ledgerRel)
		}
		if len(generated) > 0 {
			if err := verifyGeneratedExtension(root, harness); err != nil {
				return err
			}
		}
	}
	for _, entry := range plan.entries {
		destAbs := filepath.Join(root, filepath.FromSlash(entry.destRel))
		info, err := os.Lstat(destAbs)
		if err != nil {
			return NewExitError(ExitGeneral, "error: frozen verification failed: missing managed path "+entry.destRel)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			current, readErr := os.Readlink(destAbs)
			if readErr != nil || current != entry.linkTarget {
				return NewExitError(ExitGeneral, "error: frozen verification failed: symlink drift for "+entry.destRel)
			}
			continue
		}
		if info.Mode().IsRegular() {
			want, wantErr := os.ReadFile(entry.sourceAbs) //nolint:gosec // Discovered source inside the project.
			got, gotErr := os.ReadFile(destAbs)           //nolint:gosec // Managed destination inside the project.
			if wantErr != nil || gotErr != nil || !bytes.Equal(want, got) {
				return NewExitError(ExitGeneral, "error: frozen verification failed: copy drift for "+entry.destRel)
			}
			continue
		}
		return NewExitError(ExitGeneral, "error: frozen verification failed: unexpected managed path type for "+entry.destRel)
	}
	for _, harness := range activeHarnesses(manifest) {
		path := indexPath(root, harness)
		// An unledgered .instill-hooks.json is user-owned and never
		// overwritten (reconcileExtensions preserves it, setting
		// hookIndexOK=false). Respect that in both modes: when the
		// index exists on disk but is not claimed by the extension
		// ledger, do not demand the ledger claim ownership of it.
		ledger, err := loadLedger(ledgerPath(root, harness))
		if err != nil {
			return err
		}
		tracked := false
		for _, entry := range ledger.Entries {
			if entry.Path == "."+harness+"/.instill-hooks.json" {
				tracked = true
				break
			}
		}
		if !tracked {
			if _, err := os.Lstat(path); err == nil {
				continue
			} else if !os.IsNotExist(err) {
				return filesystemError("error: cannot inspect "+path, err)
			}
		}
		if !plan.hookIndexOK {
			// A ledger-tracked index that reconcile would not write
			// must not exist.
			if _, err := os.Lstat(path); err == nil {
				return NewExitError(ExitGeneral, "error: frozen verification failed: unexpected hook index "+filepath.ToSlash(filepath.Join("."+harness, ".instill-hooks.json")))
			} else if !os.IsNotExist(err) {
				return filesystemError("error: cannot inspect "+path, err)
			}
			continue
		}
		data, err := os.ReadFile(path) //nolint:gosec // Index inside the project.
		if err != nil || !bytes.Equal(data, plan.hookIndex) {
			return NewExitError(ExitGeneral, "error: frozen verification failed: hook index drift for "+filepath.ToSlash(filepath.Join("."+harness, ".instill-hooks.json")))
		}
	}
	return nil
}
