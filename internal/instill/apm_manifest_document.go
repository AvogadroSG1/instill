package instill

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

type manifestDocument struct {
	path        string
	document    *yaml.Node
	projection  APMManifest
	digest      [sha256.Size]byte
	mode        os.FileMode
	existed     bool
	dirty       bool
	parents     map[*yaml.Node]*yaml.Node
	aliases     map[*yaml.Node][]*yaml.Node
	metrics     *manifestIOMetrics
	atomicWrite func(string, []byte, os.FileMode) error
}

type manifestIOMetrics struct {
	authoritativeLoads  int
	authoritativeParses int
	rawDigestRereads    int
	atomicReplacements  int
	events              []string
}

type apmMutationOwnership struct {
	localRoots       []string
	localIdentities  map[string]struct{}
	stableIdentities map[string]struct{}
}

func ownershipForDependencies(dependencies []APMDependency, localRoots []string) apmMutationOwnership {
	ownership := apmMutationOwnership{
		localRoots:       append([]string{}, localRoots...),
		localIdentities:  make(map[string]struct{}),
		stableIdentities: make(map[string]struct{}),
	}
	for _, dependency := range dependencies {
		if dependency.Git != nil {
			ownership.stableIdentities[dependency.stableIdentity()] = struct{}{}
			continue
		}
		ownership.localIdentities[filepath.Clean(dependency.Local)] = struct{}{}
	}
	return ownership
}

func dependencyNames(dependencies []MCPDependency) map[string]struct{} {
	names := make(map[string]struct{}, len(dependencies))
	for _, dependency := range dependencies {
		names[dependency.Name] = struct{}{}
	}
	return names
}

func loadManifestDocument(path string) (*manifestDocument, error) {
	return loadManifestDocumentObserved(path, nil)
}

func loadManifestDocumentObserved(path string, metrics *manifestIOMetrics) (*manifestDocument, error) {
	emitMutationTestEvent("dependent-read:manifest:" + path)
	if metrics != nil {
		metrics.authoritativeLoads++
		metrics.events = append(metrics.events, "authoritative-load")
	}
	file, err := os.Open(path) //nolint:gosec // The selected project owns the manifest path.
	existed := err == nil
	var data []byte
	mode := os.FileMode(0o644)
	if err != nil && !os.IsNotExist(err) {
		return nil, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot read manifest: %v", err))
	}
	if existed {
		defer func() { _ = file.Close() }()
		info, statErr := file.Stat()
		if statErr != nil {
			return nil, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot inspect manifest: %v", statErr))
		}
		mode = info.Mode().Perm()
		var buf bytes.Buffer
		if size := info.Size(); size > 0 && size < 1<<30 {
			buf.Grow(int(size) + bytes.MinRead)
		}
		if _, err = buf.ReadFrom(file); err != nil {
			return nil, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot read manifest: %v", err))
		}
		data = buf.Bytes()
	}

	document := emptyAPMManifestDocument()
	if existed {
		if metrics != nil {
			metrics.authoritativeParses++
			metrics.events = append(metrics.events, "authoritative-parse")
		}
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		if err := decoder.Decode(document); err != nil {
			return nil, NewExitError(ExitGeneral, fmt.Sprintf("error: malformed manifest: %v", err))
		}
		var extra yaml.Node
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
			if err == nil {
				return nil, NewExitError(ExitGeneral, "error: malformed manifest: expected exactly one YAML document")
			}
			return nil, NewExitError(ExitGeneral, fmt.Sprintf("error: malformed manifest: %v", err))
		}
	}
	if _, err := apmManifestMapping(document); err != nil {
		return nil, err
	}

	d := &manifestDocument{
		path:     path,
		document: document,
		digest:   sha256.Sum256(data),
		mode:     mode,
		existed:  existed,
		metrics:  metrics,
	}
	d.reindex()
	d.projection = projectManifest(document, d.dir(), false)
	return d, nil
}

// refreshProjection recomputes the cached projection from the current
// YAML document. Mutators that edit target nodes (setTargets,
// setXInstillTargets) do not refresh it, so callers that read
// document.projection after seeding must refresh first.
func (d *manifestDocument) refreshProjection() {
	d.projection = projectManifest(d.document, d.dir(), false)
}

func (d *manifestDocument) dir() string {
	if d.path == "" {
		return ""
	}
	return filepath.Dir(d.path)
}

func projectManifest(document *yaml.Node, manifestDir string, projectUNC bool) APMManifest {
	manifest := APMManifest{}
	root, err := apmManifestMapping(document)
	if err != nil {
		return manifest
	}
	decodeScalar(mappingValue(root, "name"), &manifest.Name)
	decodeScalar(mappingValue(root, "version"), &manifest.Version)
	decodeStringSequence(mappingValue(root, "targets"), &manifest.Targets)
	if xInstill := decodeXInstillProjection(mappingValue(root, "x-instill")); xInstill != nil {
		manifest.XInstill = xInstill
	}
	dependencies := derefYAMLNode(mappingValue(root, "dependencies"))
	if dependencies == nil || dependencies.Kind != yaml.MappingNode {
		normalizeAPMManifest(&manifest)
		return manifest
	}
	manifest.Dependencies.APM = projectRawAPMDependencies(document, manifestDir, projectUNC)
	if mcp := derefYAMLNode(mappingValue(dependencies, "mcp")); mcp != nil && mcp.Kind == yaml.SequenceNode {
		for _, node := range mcp.Content {
			resolved := derefYAMLNode(node)
			if dependency, ok := projectMCPDependency(resolved); ok {
				manifest.Dependencies.MCP = append(manifest.Dependencies.MCP, dependency)
			}
		}
	}
	normalizeAPMManifest(&manifest)
	return manifest
}

func projectRawAPMDependencies(document *yaml.Node, manifestDir string, projectUNC bool) []APMDependency {
	root, err := apmManifestMapping(document)
	if err != nil {
		return nil
	}
	dependencies := mappingValue(root, "dependencies")
	if dependencies == nil || dependencies.Kind != yaml.MappingNode {
		return nil
	}
	apm := mappingValue(dependencies, "apm")
	if apm == nil || apm.Kind != yaml.SequenceNode {
		return nil
	}
	result := make([]APMDependency, 0, len(apm.Content))
	for _, node := range apm.Content {
		if dependency, ok := projectAPMDependency(node, manifestDir, projectUNC); ok {
			result = append(result, dependency)
		}
	}
	return result
}

func (d *manifestDocument) rawAPMDependencies() []APMDependency {
	return projectRawAPMDependencies(d.document, d.dir(), false)
}

type apmNodeClass int

const (
	apmNodeOpaque apmNodeClass = iota
	apmNodeLocalScalar
	apmNodeLocalObject
	apmNodeMalformedLocal
	apmNodeGit
	apmNodeMalformedGit
)

func inspectAPMNode(node *yaml.Node, manifestDir string, projectUNC bool) (APMDependency, apmNodeClass) {
	if node.Kind == yaml.ScalarNode {
		if node.Tag == "!!str" && isInstillReadableLocalPath(node.Value) {
			return APMDependency{Local: node.Value}, apmNodeLocalScalar
		}
		if node.Tag == "!!str" && (isLibraryTokenPath(node.Value) || (projectUNC && isUNCPath(node.Value))) {
			return APMDependency{Local: node.Value}, apmNodeLocalScalar
		}
		return APMDependency{}, apmNodeOpaque
	}
	if node.Kind != yaml.MappingNode {
		return APMDependency{}, apmNodeOpaque
	}
	if mappingValue(node, "marketplace") != nil || mappingValue(node, "registry") != nil || mappingValue(node, "id") != nil {
		return APMDependency{}, apmNodeOpaque
	}
	if git := mappingValue(node, "git"); git != nil {
		path := mappingValue(node, "path")
		ref := mappingValue(node, "ref")
		if !nonEmptyScalar(git) || (path != nil && !nonEmptyScalar(path)) || (ref != nil && ref.Kind != yaml.ScalarNode) {
			return APMDependency{}, apmNodeMalformedGit
		}
		dependency := GitDependency{Repository: git.Value}
		if path != nil {
			dependency.Path = path.Value
		}
		if ref != nil {
			dependency.Ref = ref.Value
		}
		decodeScalar(mappingValue(node, "alias"), &dependency.Alias)
		decodeStringSequence(mappingValue(node, "targets"), &dependency.Targets)
		dependency.Extra = projectExtraFields(node, map[string]struct{}{
			"git": {}, "path": {}, "ref": {}, "alias": {}, "targets": {},
		})
		return APMDependency{Git: &dependency}, apmNodeGit
	}
	if mappingValue(node, "path") != nil {
		if mappingKeyCount(node, "path") != 1 {
			return APMDependency{}, apmNodeMalformedLocal
		}
		keyNode, pathNode := mappingEntry(node, "path")
		if keyNode == nil || keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" {
			return APMDependency{}, apmNodeMalformedLocal
		}
		trimmedPath := strings.TrimSpace(pathNode.Value)
		if pathNode == nil || pathNode.Kind != yaml.ScalarNode || pathNode.Tag != "!!str" || (!isExplicitLocalObjectPath(trimmedPath) && !isLibraryTokenPath(trimmedPath) && (!projectUNC || (!isUNCPath(trimmedPath) && !strings.HasPrefix(trimmedPath, "/")))) {
			return APMDependency{}, apmNodeMalformedLocal
		}
		options := &LocalDependencyOptions{}
		decodeScalar(mappingValue(node, "alias"), &options.Alias)
		decodeStringSequence(mappingValue(node, "skills"), &options.Skills)
		decodeStringSequence(mappingValue(node, "targets"), &options.Targets)
		options.Extra = projectExtraFields(node, map[string]struct{}{
			"path": {}, "alias": {}, "skills": {}, "targets": {},
		})
		resolved := resolveLocalObjectComparisonPath(pathNode.Value, manifestDir)
		dependency := APMDependency{Local: resolved, LocalOptions: options}
		if pathNode.Value != resolved {
			dependency.RawLocal = pathNode.Value
		}
		return dependency, apmNodeLocalObject
	}
	return APMDependency{}, apmNodeOpaque
}

func projectAPMDependency(node *yaml.Node, manifestDir string, projectUNC bool) (APMDependency, bool) {
	dependency, class := inspectAPMNode(node, manifestDir, projectUNC)
	switch class {
	case apmNodeLocalScalar, apmNodeLocalObject, apmNodeGit:
		return dependency, true
	default:
		return APMDependency{}, false
	}
}

func isWindowsDrivePath(value string) bool {
	if len(value) >= 3 && value[1] == ':' && (value[2] == '/' || value[2] == '\\') {
		first := value[0]
		return first >= 'A' && first <= 'Z' || first >= 'a' && first <= 'z'
	}
	return false
}

func isLibraryTokenPath(value string) bool {
	value = strings.TrimSpace(value)
	return strings.HasPrefix(value, "$LIBRARY") || strings.HasPrefix(value, "${LIBRARY}")
}

func isInstillReadableLocalPath(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	if filepath.IsAbs(value) || strings.HasPrefix(value, "./") || strings.HasPrefix(value, "../") || strings.HasPrefix(value, "~/") {
		return true
	}
	return isWindowsDrivePath(value)
}

func isExplicitLocalObjectPath(value string) bool {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, `\\`) {
		return false
	}
	if isInstillReadableLocalPath(trimmed) {
		return true
	}
	return strings.HasPrefix(trimmed, `.\`) || strings.HasPrefix(trimmed, `..\`) || strings.HasPrefix(trimmed, `~\`)
}

func resolveLocalObjectComparisonPath(raw string, manifestDir string) string {
	if manifestDir == "" {
		return raw
	}
	resolved := expandPathLeadingHome(raw)
	if !filepath.IsAbs(resolved) && !isWindowsDrivePath(resolved) {
		resolved = filepath.Join(manifestDir, resolved)
	}
	return filepath.Clean(resolved)
}
func projectMCPDependency(node *yaml.Node) (MCPDependency, bool) {
	if node == nil || node.Kind != yaml.MappingNode {
		return MCPDependency{}, false
	}
	name := mappingValue(node, "name")
	if !nonEmptyScalar(name) {
		return MCPDependency{}, false
	}
	dependency := MCPDependency{Name: name.Value}
	decodeScalar(mappingValue(node, "transport"), &dependency.Transport)
	decodeAny(mappingValue(node, "registry"), &dependency.Registry)
	decodeScalar(mappingValue(node, "command"), &dependency.Command)
	decodeStringSequence(mappingValue(node, "args"), &dependency.Args)
	decodeStringMap(mappingValue(node, "env"), &dependency.Env)
	decodeScalar(mappingValue(node, "url"), &dependency.URL)
	dependency.Extra = projectExtraFields(node, map[string]struct{}{
		"name": {}, "transport": {}, "registry": {}, "command": {}, "args": {}, "env": {}, "url": {},
	})
	return dependency, true
}

func projectExtraFields(node *yaml.Node, owned map[string]struct{}) map[string]any {
	extra := make(map[string]any)
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i].Value
		if _, ok := owned[key]; ok {
			continue
		}
		var value any
		if node.Content[i+1].Decode(&value) == nil {
			extra[key] = value
		}
	}
	if len(extra) == 0 {
		return nil
	}
	return extra
}

func decodeXInstillProjection(raw *yaml.Node) *XInstillManifest {
	if raw == nil {
		return nil
	}
	resolved := derefYAMLNode(raw)
	if resolved == nil || resolved.Kind != yaml.MappingNode {
		return nil
	}
	search := &xInstillTargetSearch{visited: map[*yaml.Node]struct{}{}}
	targetsNode, found := search.findTargets(resolved)
	if !found {
		return &XInstillManifest{}
	}
	var values []string
	decodeStringSequence(targetsNode, &values)
	return &XInstillManifest{Targets: normalizeStringSlice(values)}
}

func hasMergedXInstillTargets(mapping *yaml.Node) bool {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return false
	}
	search := &xInstillTargetSearch{visited: map[*yaml.Node]struct{}{mapping: {}}}
	targetsNode, found := search.findMergedTargets(mapping)
	if !found {
		return false
	}
	var values []string
	decodeStringSequence(targetsNode, &values)
	return len(normalizeStringSlice(values)) > 0
}

type xInstillTargetSearch struct {
	visited map[*yaml.Node]struct{}
}

func (s *xInstillTargetSearch) visit(node *yaml.Node) bool {
	if node == nil {
		return false
	}
	if _, seen := s.visited[node]; seen {
		return false
	}
	s.visited[node] = struct{}{}
	return true
}

func isYAMLMergeKey(key *yaml.Node) bool {
	return key != nil && key.Kind == yaml.ScalarNode && key.Tag == "!!merge"
}

func (s *xInstillTargetSearch) findTargets(mapping *yaml.Node) (*yaml.Node, bool) {
	if mapping == nil || mapping.Kind != yaml.MappingNode || !s.visit(mapping) {
		return nil, false
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		key := derefYAMLNode(mapping.Content[i])
		if isYAMLMergeKey(key) {
			continue
		}
		if key == nil || key.Kind != yaml.ScalarNode {
			continue
		}
		if key.Value == "targets" {
			return mapping.Content[i+1], true
		}
	}
	return s.findMergedTargets(mapping)
}

func (s *xInstillTargetSearch) findMergedTargets(mapping *yaml.Node) (*yaml.Node, bool) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		key := derefYAMLNode(mapping.Content[i])
		if !isYAMLMergeKey(key) {
			continue
		}
		merge := derefYAMLNode(mapping.Content[i+1])
		if merge == nil {
			continue
		}
		switch merge.Kind {
		case yaml.MappingNode:
			if value, ok := s.findTargets(merge); ok {
				return value, true
			}
		case yaml.SequenceNode:
			if !s.visit(merge) {
				continue
			}
			for _, item := range merge.Content {
				resolved := derefYAMLNode(item)
				if resolved == nil || resolved.Kind != yaml.MappingNode {
					continue
				}
				if value, ok := s.findTargets(resolved); ok {
					return value, true
				}
			}
		}
	}
	return nil, false
}
func derefYAMLNode(node *yaml.Node) *yaml.Node {
	for steps := 0; node != nil && node.Kind == yaml.AliasNode && steps < 32; steps++ {
		node = node.Alias
	}
	if node != nil && node.Kind == yaml.AliasNode {
		return nil
	}
	return node
}

func decodeScalar(node *yaml.Node, destination *string) {
	node = derefYAMLNode(node)
	if node != nil && node.Kind == yaml.ScalarNode && node.Tag != "!!null" {
		*destination = node.Value
	}
}

func decodeStringSequence(node *yaml.Node, destination *[]string) {
	node = derefYAMLNode(node)
	if node == nil || node.Kind != yaml.SequenceNode {
		return
	}
	values := make([]string, 0, len(node.Content))
	for _, rawItem := range node.Content {
		item := derefYAMLNode(rawItem)
		if item == nil || item.Kind != yaml.ScalarNode {
			return
		}
		values = append(values, item.Value)
	}
	*destination = values
}

func decodeStringMap(node *yaml.Node, destination *map[string]string) {
	node = derefYAMLNode(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return
	}
	values := make(map[string]string, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode := derefYAMLNode(node.Content[i])
		valNode := derefYAMLNode(node.Content[i+1])
		if keyNode == nil || valNode == nil || keyNode.Kind != yaml.ScalarNode || valNode.Kind != yaml.ScalarNode {
			return
		}
		values[keyNode.Value] = valNode.Value
	}
	*destination = values
}

func decodeAny(node *yaml.Node, destination *any) {
	if node == nil {
		return
	}
	var value any
	if node.Decode(&value) == nil {
		*destination = value
	}
}

func (d *manifestDocument) repairIdentity(root string, force bool) error {
	mapping, _ := apmManifestMapping(d.document)
	values := []struct {
		key   string
		value string
	}{
		{key: "name", value: filepath.Base(root)},
		{key: "version", value: "0.1.0"},
	}
	for _, identity := range values {
		current := mappingValue(mapping, identity.key)
		if current == nil {
			if err := d.checkMutation(mapping, mapping, identity.key, "add identity"); err != nil {
				return err
			}
			setMappingValue(mapping, identity.key, scalarNode(identity.value))
			d.dirty = true
			continue
		}
		if !force {
			if !nonEmptyScalar(current) {
				return malformedManifestError(identity.key, "must be a non-empty scalar; correct the value and retry")
			}
			continue
		}
		if current.Kind == yaml.AliasNode {
			return d.unsafeMutationError(current, current, identity.key, "replace identity", "replace the alias with an explicit scalar")
		}
		if current.Kind != yaml.ScalarNode || current.Value != identity.value || current.Tag != "!!str" {
			if err := d.checkMappingKeyMutation(mapping, identity.key, mapping, identity.key, "replace identity"); err != nil {
				return err
			}
			if err := d.checkMutation(current, current, identity.key, "replace identity"); err != nil {
				return err
			}
			current.Kind = yaml.ScalarNode
			current.Tag = "!!str"
			current.Value = identity.value
			current.Content = nil
			d.dirty = true
		}
	}
	return nil
}

func (d *manifestDocument) setTargets(targets []string, onlyIfAbsent bool) error {
	mapping, _ := apmManifestMapping(d.document)
	current := mappingValue(mapping, "targets")
	if current != nil && onlyIfAbsent {
		return nil
	}
	next, _ := yamlNode(normalizeStringSlice(targets))
	if current == nil {
		if err := d.checkMutation(mapping, mapping, "targets", "add targets"); err != nil {
			return err
		}
		setMappingValue(mapping, "targets", next)
		d.dirty = true
		return nil
	}
	if nodeValueEqual(current, next) {
		return nil
	}
	if err := d.checkMappingKeyMutation(mapping, "targets", mapping, "targets", "set targets"); err != nil {
		return err
	}
	if err := d.checkMutation(current, current, "targets", "set targets"); err != nil {
		return err
	}
	copyNodeValue(current, next)
	d.dirty = true
	return nil
}

// setXInstillTargets writes the instill-owned targets under x-instill,
// preserving any other x-instill keys. When targets is empty the targets
// key is removed, and the x-instill node itself is removed when it then
// holds no other keys.
func (d *manifestDocument) setXInstillTargets(targets []string) error {
	mapping, _ := apmManifestMapping(d.document)
	targets = normalizeStringSlice(targets)
	current := mappingValue(mapping, "x-instill")
	if len(targets) == 0 {
		if current == nil {
			return nil
		}
		if current.Kind != yaml.MappingNode {
			if err := d.checkRemoval(current, mapping, "x-instill", "remove x-instill"); err != nil {
				return err
			}
			removeMappingValue(mapping, "x-instill")
			d.dirty = true
			return nil
		}
		if hasMergedXInstillTargets(current) {
			return d.unsafeMutationError(current, current, "x-instill.targets", "clear x-instill targets", "replace the YAML merge key with an explicit x-instill mapping")
		}
		if mappingKeyCount(current, "targets") == 0 {
			return nil
		}
		if err := d.checkMappingFieldRemoval(current, "targets", current, "x-instill.targets", "remove x-instill targets"); err != nil {
			return err
		}
		removeMappingValue(current, "targets")
		d.dirty = true
		if len(current.Content) == 0 {
			if err := d.checkRemoval(current, mapping, "x-instill", "remove x-instill"); err != nil {
				return err
			}
			removeMappingValue(mapping, "x-instill")
		}
		return nil
	}
	next, _ := yamlNode(targets)
	if current == nil {
		if err := d.checkMutation(mapping, mapping, "x-instill", "add x-instill"); err != nil {
			return err
		}
		node := &yaml.Node{
			Kind:    yaml.MappingNode,
			Tag:     "!!map",
			Content: []*yaml.Node{scalarNode("targets"), next},
		}
		setMappingValue(mapping, "x-instill", node)
		d.dirty = true
		return nil
	}
	if current.Kind != yaml.MappingNode {
		if err := d.checkMutation(current, current, "x-instill", "set x-instill targets"); err != nil {
			return err
		}
		node := &yaml.Node{
			Kind:    yaml.MappingNode,
			Tag:     "!!map",
			Content: []*yaml.Node{scalarNode("targets"), next},
		}
		copyNodeValue(current, node)
		d.dirty = true
		return nil
	}
	existing := mappingValue(current, "targets")
	if existing != nil && nodeValueEqual(existing, next) {
		return nil
	}
	if existing == nil {
		if err := d.checkMutation(current, current, "x-instill.targets", "add x-instill targets"); err != nil {
			return err
		}
		setMappingValue(current, "targets", next)
		d.dirty = true
		return nil
	}
	if err := d.checkMappingKeyMutation(current, "targets", current, "x-instill.targets", "set x-instill targets"); err != nil {
		return err
	}
	if err := d.checkMutation(existing, current, "x-instill.targets", "set x-instill targets"); err != nil {
		return err
	}
	copyNodeValue(existing, next)
	d.dirty = true
	return nil
}

func (d *manifestDocument) mutateAPM(desired []APMDependency, ownership apmMutationOwnership, relocations map[string]string) error {
	sequence, err := d.dependencySequence("apm", len(desired) > 0)
	if err != nil || sequence == nil {
		return err
	}
	manifestDir := d.dir()
	type currentDependency struct {
		node       *yaml.Node
		dependency APMDependency
		supported  bool
	}
	current := make([]currentDependency, 0, len(sequence.Content))
	stable := make(map[string]*yaml.Node)
	for index, node := range sequence.Content {
		dependency, supported, malformedReason := classifyAPMNode(node, manifestDir, ownership, relocations)
		if malformedReason != "" {
			return malformedManifestError(fmt.Sprintf("dependencies.apm[%d]", index), malformedReason)
		}
		if supported && dependency.Git != nil {
			key := dependency.stableIdentity()
			if _, duplicate := stable[key]; duplicate {
				return malformedManifestError("dependencies.apm", "contains duplicate Git identities; remove the duplicate and retry")
			}
			stable[key] = node
		}
		current = append(current, currentDependency{node: node, dependency: dependency, supported: supported})
	}

	desiredByStable := make(map[string]APMDependency, len(desired))
	desiredLocals := make(map[string]APMDependency, len(desired))
	for _, dependency := range desired {
		if dependency.Git != nil {
			desiredByStable[dependency.stableIdentity()] = dependency
			continue
		}
		desiredLocals[filepath.Clean(dependency.Local)] = dependency
	}

	hasObjectForLocal := make(map[string]bool)
	for _, item := range current {
		if !item.supported || item.dependency.Git != nil || item.node.Kind != yaml.MappingNode {
			continue
		}
		key := filepath.Clean(item.dependency.Local)
		wanted, ok := desiredLocals[key]
		if !ok {
			if canonicalPath, found := relocations[key]; found {
				wanted, ok = desiredLocals[filepath.Clean(canonicalPath)]
			}
		}
		if ok {
			hasObjectForLocal[filepath.Clean(wanted.Local)] = true
		}
	}

	nextContent := make([]*yaml.Node, 0, len(sequence.Content)+len(desired))
	matched := make(map[string]struct{}, len(desired))
	sequenceChecked := false
	checkSequenceMutation := func(change string) error {
		if sequenceChecked {
			return nil
		}
		d.reindex()
		parent := d.parents[sequence]
		if err := d.checkMappingKeyMutation(parent, "apm", sequence, "dependencies.apm", change); err != nil {
			return err
		}
		if err := d.checkMutation(sequence, sequence, "dependencies.apm", change); err != nil {
			return err
		}
		sequenceChecked = true
		return nil
	}
	for _, item := range current {
		if !item.supported {
			nextContent = append(nextContent, item.node)
			continue
		}
		if item.dependency.Git == nil {
			key := filepath.Clean(item.dependency.Local)
			wanted, ok := desiredLocals[key]
			relocated := false
			hasRelocation := false
			if !ok {
				if canonicalPath, found := relocations[key]; found {
					hasRelocation = true
					wanted, ok = desiredLocals[filepath.Clean(canonicalPath)]
					relocated = ok
				}
			}
			if ok {
				canonicalKey := filepath.Clean(wanted.Local)
				matchKey := "local:" + canonicalKey
				if _, duplicate := matched[matchKey]; duplicate && !hasObjectForLocal[canonicalKey] {
					if err := d.checkRemoval(item.node, item.node, "dependencies.apm", "remove duplicate local dependency"); err != nil {
						return err
					}
					if err := checkSequenceMutation("remove duplicate local dependency"); err != nil {
						return err
					}
					d.dirty = true
					continue
				}
				if relocated {
					if err := d.reconcileLocalNode(item.node, wanted.Local); err != nil {
						return err
					}
				}
				matched[matchKey] = struct{}{}
				nextContent = append(nextContent, item.node)
				continue
			}
			if !ownership.ownsLocal(item.dependency.Local) && !hasRelocation {
				nextContent = append(nextContent, item.node)
				continue
			}
			if err := d.checkRemoval(item.node, item.node, "dependencies.apm", "remove local dependency"); err != nil {
				return err
			}
			if err := checkSequenceMutation("remove local dependency"); err != nil {
				return err
			}
			d.dirty = true
			continue
		}

		key := item.dependency.stableIdentity()
		wanted, ok := desiredByStable[key]
		if !ok {
			if _, owned := ownership.stableIdentities[key]; !owned {
				nextContent = append(nextContent, item.node)
				continue
			}
			if err := d.checkRemoval(item.node, item.node, "dependencies.apm", "remove Git dependency"); err != nil {
				return err
			}
			if err := checkSequenceMutation("remove Git dependency"); err != nil {
				return err
			}
			d.dirty = true
			continue
		}
		matched[key] = struct{}{}
		if err := d.reconcileGitNode(item.node, wanted.Git); err != nil {
			return err
		}
		nextContent = append(nextContent, item.node)
	}

	for _, dependency := range desired {
		key := "local:" + filepath.Clean(dependency.Local)
		owned := ownership.ownsLocal(dependency.Local)
		if dependency.Git != nil {
			key = dependency.stableIdentity()
			_, owned = ownership.stableIdentities[key]
		}
		if _, ok := matched[key]; ok || !owned {
			continue
		}
		node, encodeErr := yamlNode(dependency)
		if encodeErr != nil {
			return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode manifest dependency: %v", encodeErr))
		}
		if err := checkSequenceMutation("add dependency"); err != nil {
			return err
		}
		nextContent = append(nextContent, node)
		d.dirty = true
	}
	if len(nextContent) > 0 {
		sequence.Style = 0
	}
	sequence.Content = nextContent
	return nil
}

func (d *manifestDocument) reconcileLocalNode(node *yaml.Node, wantedPath string) error {
	if node.Kind == yaml.MappingNode {
		pathNode := mappingValue(node, "path")
		if pathNode == nil {
			return malformedManifestError("dependencies.apm.path", "contains an invalid local dependency; provide one explicit local path")
		}
		if pathNode.Value == wantedPath && pathNode.Kind == yaml.ScalarNode {
			return nil
		}
		if err := d.checkMappingKeyMutation(node, "path", node, "dependencies.apm.path", "relocate local dependency"); err != nil {
			return err
		}
		if err := d.checkMutation(pathNode, node, "dependencies.apm.path", "relocate local dependency"); err != nil {
			return err
		}
		pathNode.Value = wantedPath
		d.dirty = true
		return nil
	}
	if node.Value == wantedPath && node.Kind == yaml.ScalarNode {
		return nil
	}
	if err := d.checkMutation(node, node, "dependencies.apm", "relocate local dependency"); err != nil {
		return err
	}
	node.Value = wantedPath
	d.dirty = true
	return nil
}

func (o apmMutationOwnership) ownsLocal(path string) bool {
	if _, ok := o.localIdentities[filepath.Clean(path)]; ok {
		return true
	}
	for _, root := range o.localRoots {
		if isInOrUnderDir(root, path) {
			return true
		}
	}
	return false
}

func classifyAPMNode(node *yaml.Node, manifestDir string, ownership apmMutationOwnership, relocations map[string]string) (APMDependency, bool, string) {
	if node.Kind == yaml.ScalarNode {
		if node.Tag != "!!str" || strings.TrimSpace(node.Value) == "" {
			return APMDependency{}, false, ""
		}
		cleanVal := filepath.Clean(node.Value)
		if !ownership.ownsLocal(cleanVal) {
			if _, relocated := relocations[cleanVal]; !relocated {
				return APMDependency{}, false, ""
			}
		}
		return APMDependency{Local: node.Value}, true, ""
	}
	dependency, class := inspectAPMNode(node, manifestDir, false)
	switch class {
	case apmNodeMalformedGit:
		return APMDependency{}, false, "contains an invalid Git dependency; provide non-empty scalar git and path values and an optional scalar ref"
	case apmNodeMalformedLocal:
		return APMDependency{}, false, "contains an invalid local dependency; provide one explicit local path"
	case apmNodeGit:
		return dependency, true, ""
	case apmNodeLocalObject:
		cleanVal := filepath.Clean(dependency.Local)
		if !ownership.ownsLocal(cleanVal) {
			if _, relocated := relocations[cleanVal]; !relocated {
				return APMDependency{}, false, ""
			}
		}
		return dependency, true, ""
	default:
		return APMDependency{}, false, ""
	}
}

func (d *manifestDocument) setAPMDependencyTargets(identities map[string]struct{}, targets []string) error {
	if len(identities) == 0 {
		return nil
	}
	sequence, err := d.dependencySequence("apm", false)
	if err != nil {
		return err
	}
	manifestDir := d.dir()
	type matchedNode struct {
		index int
		node  *yaml.Node
	}
	matchedIdentities := make(map[string]struct{}, len(identities))
	matches := make([]matchedNode, 0, len(identities))
	if sequence != nil {
		for index, node := range sequence.Content {
			dep, ok := projectAPMDependency(node, manifestDir, false)
			if !ok {
				continue
			}
			id := dep.stableIdentity()
			if _, want := identities[id]; !want {
				continue
			}
			matchedIdentities[id] = struct{}{}
			matches = append(matches, matchedNode{index: index, node: node})
		}
	}
	orderedIdentities := make([]string, 0, len(identities))
	for id := range identities {
		orderedIdentities = append(orderedIdentities, id)
	}
	sort.Strings(orderedIdentities)
	for _, id := range orderedIdentities {
		if _, ok := matchedIdentities[id]; !ok {
			return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot set dependency targets; no manifest declaration matched %s", id))
		}
	}

	sequenceChecked := false
	checkSequenceMutation := func(change string) error {
		if sequenceChecked {
			return nil
		}
		d.reindex()
		parent := d.parents[sequence]
		if err := d.checkMappingKeyMutation(parent, "apm", sequence, "dependencies.apm", change); err != nil {
			return err
		}
		if err := d.checkMutation(sequence, sequence, "dependencies.apm", change); err != nil {
			return err
		}
		sequenceChecked = true
		return nil
	}

	for _, match := range matches {
		node := match.node
		itemPath := fmt.Sprintf("dependencies.apm[%d]", match.index)
		if node.Kind == yaml.ScalarNode {
			if err := d.checkMutation(node, node, itemPath, "set dependency targets"); err != nil {
				return err
			}
			if err := checkSequenceMutation("set dependency targets"); err != nil {
				return err
			}
			targetsNode, encodeErr := yamlNode(targets)
			if encodeErr != nil {
				return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode dependency targets: %v", encodeErr))
			}
			pathValue := &yaml.Node{
				Kind:        yaml.ScalarNode,
				Tag:         "!!str",
				Value:       node.Value,
				Style:       node.Style,
				LineComment: node.LineComment,
			}
			mapping := &yaml.Node{
				Kind:        yaml.MappingNode,
				Tag:         "!!map",
				HeadComment: node.HeadComment,
				FootComment: node.FootComment,
				Anchor:      node.Anchor,
				Content: []*yaml.Node{
					scalarNode("path"), pathValue,
					scalarNode("targets"), targetsNode,
				},
			}
			sequence.Content[match.index] = mapping
			d.dirty = true
			continue
		}

		if node.Kind != yaml.MappingNode {
			continue
		}
		targetsPath := itemPath + ".targets"
		if mappingKeyCount(node, "targets") > 1 {
			return malformedManifestError(targetsPath, "contains duplicate keys; correct the manifest and retry")
		}
		current := mappingValue(node, "targets")
		if current == nil {
			if err := d.checkMutation(node, node, targetsPath, "add dependency targets"); err != nil {
				return err
			}
			targetsNode, encodeErr := yamlNode(targets)
			if encodeErr != nil {
				return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode dependency targets: %v", encodeErr))
			}
			setMappingValue(node, "targets", targetsNode)
			d.dirty = true
			continue
		}
		if targetsSequenceSemanticallyEqual(current, targets) {
			continue
		}
		if err := d.checkMappingKeyMutation(node, "targets", node, targetsPath, "set dependency targets"); err != nil {
			return err
		}
		if err := d.checkMutation(current, node, targetsPath, "set dependency targets"); err != nil {
			return err
		}
		if current.Kind != yaml.SequenceNode {
			if err := d.checkRemoval(current, node, targetsPath, "set dependency targets"); err != nil {
				return err
			}
			targetsNode, encodeErr := yamlNode(targets)
			if encodeErr != nil {
				return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode dependency targets: %v", encodeErr))
			}
			copyNodeValue(current, targetsNode)
			d.dirty = true
			continue
		}
		wantedSet := make(map[string]struct{}, len(targets))
		for _, target := range targets {
			wantedSet[target] = struct{}{}
		}
		retainedByNorm := make(map[string]*yaml.Node, len(targets))
		for _, item := range current.Content {
			if item.Kind == yaml.ScalarNode && item.Tag == "!!str" {
				norm := strings.ToLower(strings.TrimSpace(item.Value))
				if _, want := wantedSet[norm]; want {
					if _, already := retainedByNorm[norm]; !already {
						retainedByNorm[norm] = item
						continue
					}
				}
			}
			if err := d.checkRemoval(item, node, targetsPath, "remove dependency target"); err != nil {
				return err
			}
		}
		nextContent := make([]*yaml.Node, 0, len(targets))
		for _, target := range targets {
			if retained, ok := retainedByNorm[target]; ok {
				nextContent = append(nextContent, retained)
			} else {
				nextContent = append(nextContent, scalarNode(target))
			}
		}
		current.Content = nextContent
		d.dirty = true
	}
	return nil
}

func targetsSequenceSemanticallyEqual(node *yaml.Node, wanted []string) bool {
	if node == nil || node.Kind != yaml.SequenceNode || len(node.Content) != len(wanted) {
		return false
	}
	seen := make(map[string]struct{}, len(node.Content))
	normalized := make([]string, 0, len(node.Content))
	for _, item := range node.Content {
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
			return false
		}
		value := strings.ToLower(strings.TrimSpace(item.Value))
		if value == "" {
			return false
		}
		if _, dup := seen[value]; dup {
			return false
		}
		seen[value] = struct{}{}
		normalized = append(normalized, value)
	}
	sort.Strings(normalized)
	for i := range wanted {
		if normalized[i] != wanted[i] {
			return false
		}
	}
	return true
}
func (d *manifestDocument) reconcileGitNode(node *yaml.Node, wanted *GitDependency) error {
	if wanted.Path == "" {
		if pathNode := mappingValue(node, "path"); pathNode != nil && pathNode.Kind == yaml.ScalarNode && pathNode.Value == "." {
			if err := d.checkMappingFieldRemoval(node, "path", node, "dependencies.apm.path", "remove root Git path"); err != nil {
				return err
			}
			removeMappingValue(node, "path")
			d.dirty = true
		}
	}
	ref := mappingValue(node, "ref")
	if wanted.Ref == "" {
		if ref == nil {
			return nil
		}
		if err := d.checkMappingFieldRemoval(node, "ref", node, "dependencies.apm.ref", "remove Git ref"); err != nil {
			return err
		}
		removeMappingValue(node, "ref")
		d.dirty = true
		return nil
	}
	if ref == nil {
		if err := d.checkMutation(node, node, "dependencies.apm.ref", "add Git ref"); err != nil {
			return err
		}
		setMappingValue(node, "ref", scalarNode(wanted.Ref))
		d.dirty = true
		return nil
	}
	if ref.Value == wanted.Ref && ref.Kind == yaml.ScalarNode {
		return nil
	}
	if err := d.checkMutation(ref, node, "dependencies.apm.ref", "update Git ref"); err != nil {
		return err
	}
	if err := d.checkMappingKeyMutation(node, "ref", node, "dependencies.apm.ref", "update Git ref"); err != nil {
		return err
	}
	ref.Kind = yaml.ScalarNode
	ref.Tag = "!!str"
	ref.Value = wanted.Ref
	ref.Content = nil
	d.dirty = true
	return nil
}

// mcpOwnedEqual reports whether two MCP dependencies agree on every
// field mutateMCP owns (see reconcileMCPNode), ignoring unowned Extra
// fields. Nil and empty Args/Env are equivalent; a missing registry
// is not equivalent to an explicit registry: false.
func mcpOwnedEqual(have, want MCPDependency) bool {
	if have.Name != want.Name || have.Transport != want.Transport || have.Command != want.Command || have.URL != want.URL {
		return false
	}
	if !mcpRegistryEqual(have.Registry, want.Registry) {
		return false
	}
	return slices.Equal(have.Args, want.Args) && maps.Equal(have.Env, want.Env) &&
		reflect.DeepEqual(have.Extra["headers"], want.Extra["headers"]) &&
		mcpDefaultEnabledFalse(have) == mcpDefaultEnabledFalse(want)
}

func mcpRegistryEqual(have, want any) bool {
	haveBool, haveOK := have.(bool)
	wantBool, wantOK := want.(bool)
	if haveOK || wantOK {
		return haveOK && wantOK && haveBool == wantBool
	}
	return have == nil && want == nil
}

func (d *manifestDocument) mutateMCP(desired []MCPDependency, ownedNames map[string]struct{}) error {
	sequence, err := d.dependencySequence("mcp", len(desired) > 0)
	if err != nil || sequence == nil {
		return err
	}
	desiredByName := make(map[string]MCPDependency, len(desired))
	for _, dependency := range desired {
		desiredByName[dependency.Name] = dependency
	}
	// Resolve identities before editing anything. The raw node, not its
	// projection, determines whether a requested change is safe.
	seen := make(map[string]struct{}, len(sequence.Content))
	for index, node := range sequence.Content {
		resolved := derefYAMLNode(node)
		if resolved == nil || resolved.Kind != yaml.MappingNode {
			continue
		}
		name := mappingValue(resolved, "name")
		if name == nil {
			continue
		}
		if !nonEmptyScalar(name) {
			return malformedManifestError(fmt.Sprintf("dependencies.mcp[%d].name", index), "must be a non-empty scalar; correct or remove it and retry")
		}
		if _, duplicate := seen[name.Value]; duplicate {
			return malformedManifestError("dependencies.mcp", "contains duplicate MCP names; remove the duplicate and retry")
		}
		seen[name.Value] = struct{}{}
	}

	nextContent := make([]*yaml.Node, 0, len(sequence.Content)+len(desired))
	matched := make(map[string]struct{}, len(desired))
	sequenceChecked := false
	checkSequenceMutation := func(change string) error {
		if sequenceChecked {
			return nil
		}
		d.reindex()
		parent := d.parents[sequence]
		if err := d.checkMappingKeyMutation(parent, "mcp", sequence, "dependencies.mcp", change); err != nil {
			return err
		}
		if err := d.checkMutation(sequence, sequence, "dependencies.mcp", change); err != nil {
			return err
		}
		sequenceChecked = true
		return nil
	}
	for _, node := range sequence.Content {
		dependency, supported := projectMCPDependency(derefYAMLNode(node))
		if !supported {
			nextContent = append(nextContent, node)
			continue
		}
		wanted, wantedExists := desiredByName[dependency.Name]
		_, owned := ownedNames[dependency.Name]
		if !wantedExists {
			if !owned {
				nextContent = append(nextContent, node)
				continue
			}
			if err := d.checkRemoval(node, node, "dependencies.mcp", "remove MCP dependency"); err != nil {
				return err
			}
			if err := checkSequenceMutation("remove MCP dependency"); err != nil {
				return err
			}
			d.dirty = true
			continue
		}
		matched[dependency.Name] = struct{}{}
		if !owned {
			nextContent = append(nextContent, node)
			continue
		}
		if node.Kind == yaml.AliasNode {
			// Aliases are preserved raw: only a semantic no-op may pass
			// through; any owned difference is an unsafe update.
			if !mcpOwnedEqual(dependency, wanted) {
				if err := d.checkMutation(node, node, "dependencies.mcp", "update MCP dependency"); err != nil {
					return err
				}
			}
			nextContent = append(nextContent, node)
			continue
		}
		if err := d.reconcileMCPNode(node, wanted); err != nil {
			return err
		}
		nextContent = append(nextContent, node)
	}
	for _, dependency := range desired {
		if _, ok := matched[dependency.Name]; ok {
			continue
		}
		if _, owned := ownedNames[dependency.Name]; !owned {
			continue
		}
		node, encodeErr := yamlNode(dependency)
		if encodeErr != nil {
			return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode MCP dependency: %v", encodeErr))
		}
		if err := checkSequenceMutation("add MCP dependency"); err != nil {
			return err
		}
		nextContent = append(nextContent, node)
		d.dirty = true
	}
	sequence.Content = nextContent
	return nil
}

// replaceAPM reconciles the complete APM dependency sequence against the requested
// selection, retaining existing nodes (and their options/comments) for selected
// dependencies while removing all unselected or opaque entries.
func (d *manifestDocument) replaceAPM(desired []APMDependency, relocations map[string]string) error {
	if desired == nil {
		desired = []APMDependency{}
	}
	root, err := apmManifestMapping(d.document)
	if err != nil {
		return err
	}
	if mappingKeyCount(root, "dependencies") > 1 {
		return malformedManifestError("dependencies", "contains duplicate keys; correct the manifest and retry")
	}
	dependencies := mappingValue(root, "dependencies")
	if dependencies == nil {
		return d.replaceDependencySequence("apm", desired)
	}
	if dependencies.Kind != yaml.MappingNode {
		return malformedManifestError("dependencies", "must be a mapping; correct it and retry")
	}
	if mappingKeyCount(dependencies, "apm") > 1 {
		return malformedManifestError("dependencies.apm", "contains duplicate keys; correct the manifest and retry")
	}
	sequence := mappingValue(dependencies, "apm")
	if sequence == nil || sequence.Kind != yaml.SequenceNode {
		return d.replaceDependencySequence("apm", desired)
	}

	manifestDir := d.dir()
	desiredByStable := make(map[string]APMDependency, len(desired))
	desiredLocals := make(map[string]APMDependency, len(desired))
	for _, dependency := range desired {
		if dependency.Git != nil {
			desiredByStable[dependency.stableIdentity()] = dependency
			continue
		}
		desiredLocals[filepath.Clean(dependency.Local)] = dependency
	}

	type rawEntry struct {
		node       *yaml.Node
		dependency APMDependency
		supported  bool
	}
	raw := make([]rawEntry, 0, len(sequence.Content))
	retainedGit := make(map[string]struct{})
	hasObjectForLocal := make(map[string]bool)
	for _, node := range sequence.Content {
		dependency, supported := projectAPMDependency(node, manifestDir, false)
		if supported {
			if dependency.Git != nil {
				key := dependency.stableIdentity()
				if _, want := desiredByStable[key]; want {
					if _, dup := retainedGit[key]; dup {
						return malformedManifestError("dependencies.apm", "contains duplicate Git identities; remove the duplicate and retry")
					}
					retainedGit[key] = struct{}{}
				}
			} else if node.Kind == yaml.MappingNode {
				key := filepath.Clean(dependency.Local)
				wanted, ok := desiredLocals[key]
				if !ok {
					if canonicalPath, found := relocations[key]; found {
						wanted, ok = desiredLocals[filepath.Clean(canonicalPath)]
					}
				}
				if ok {
					hasObjectForLocal[filepath.Clean(wanted.Local)] = true
				}
			}
		}
		raw = append(raw, rawEntry{node: node, dependency: dependency, supported: supported})
	}

	nextContent := make([]*yaml.Node, 0, len(sequence.Content)+len(desired))
	matched := make(map[string]struct{}, len(desired))
	sequenceChecked := false
	checkSequenceMutation := func(change string) error {
		if sequenceChecked {
			return nil
		}
		if err := d.checkMappingKeyMutation(dependencies, "apm", sequence, "dependencies.apm", change); err != nil {
			return err
		}
		if err := d.checkMutation(sequence, sequence, "dependencies.apm", change); err != nil {
			return err
		}
		sequenceChecked = true
		return nil
	}

	for _, item := range raw {
		if !item.supported {
			if err := d.checkRemoval(item.node, item.node, "dependencies.apm", "remove unselected dependency"); err != nil {
				return err
			}
			if err := checkSequenceMutation("remove unselected dependency"); err != nil {
				return err
			}
			d.dirty = true
			continue
		}
		if item.dependency.Git == nil {
			key := filepath.Clean(item.dependency.Local)
			wanted, ok := desiredLocals[key]
			relocated := false
			if !ok {
				if canonicalPath, found := relocations[key]; found {
					wanted, ok = desiredLocals[filepath.Clean(canonicalPath)]
					relocated = ok
				}
			}
			if !ok {
				if err := d.checkRemoval(item.node, item.node, "dependencies.apm", "remove unselected local dependency"); err != nil {
					return err
				}
				if err := checkSequenceMutation("remove unselected local dependency"); err != nil {
					return err
				}
				d.dirty = true
				continue
			}
			canonicalKey := filepath.Clean(wanted.Local)
			matchKey := "local:" + canonicalKey
			if _, duplicate := matched[matchKey]; duplicate && !hasObjectForLocal[canonicalKey] {
				if err := d.checkRemoval(item.node, item.node, "dependencies.apm", "remove duplicate local dependency"); err != nil {
					return err
				}
				if err := checkSequenceMutation("remove duplicate local dependency"); err != nil {
					return err
				}
				d.dirty = true
				continue
			}
			if relocated {
				if err := d.reconcileLocalNode(item.node, wanted.Local); err != nil {
					return err
				}
			}
			matched[matchKey] = struct{}{}
			nextContent = append(nextContent, item.node)
			continue
		}

		key := item.dependency.stableIdentity()
		wanted, ok := desiredByStable[key]
		if !ok {
			if err := d.checkRemoval(item.node, item.node, "dependencies.apm", "remove unselected Git dependency"); err != nil {
				return err
			}
			if err := checkSequenceMutation("remove unselected Git dependency"); err != nil {
				return err
			}
			d.dirty = true
			continue
		}
		matched[key] = struct{}{}
		if err := d.reconcileGitNode(item.node, wanted.Git); err != nil {
			return err
		}
		nextContent = append(nextContent, item.node)
	}

	for _, dependency := range desired {
		key := "local:" + filepath.Clean(dependency.Local)
		if dependency.Git != nil {
			key = dependency.stableIdentity()
		}
		if _, ok := matched[key]; ok {
			continue
		}
		node, encodeErr := yamlNode(dependency)
		if encodeErr != nil {
			return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode manifest dependency: %v", encodeErr))
		}
		if err := checkSequenceMutation("add dependency"); err != nil {
			return err
		}
		nextContent = append(nextContent, node)
		d.dirty = true
	}

	if len(nextContent) == 0 && len(sequence.Content) > 0 {
		sequence.Style = yaml.FlowStyle
	} else if len(nextContent) > 0 {
		sequence.Style = 0
	}
	sequence.Content = nextContent
	return nil
}

// replaceMCP replaces the complete MCP dependency sequence without preserving
// declarations that are not represented by the requested selection.
func (d *manifestDocument) replaceMCP(desired []MCPDependency) error {
	if desired == nil {
		desired = []MCPDependency{}
	}
	return d.replaceDependencySequence("mcp", desired)
}

func (d *manifestDocument) replaceDependencySequence(key string, desired any) error {
	root, err := apmManifestMapping(d.document)
	if err != nil {
		return err
	}
	if mappingKeyCount(root, "dependencies") > 1 {
		return malformedManifestError("dependencies", "contains duplicate keys; correct the manifest and retry")
	}
	dependencies := mappingValue(root, "dependencies")
	if dependencies == nil {
		if err := d.checkMutation(root, root, "dependencies", "add dependencies mapping"); err != nil {
			return err
		}
		dependencies = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setMappingValue(root, "dependencies", dependencies)
		d.dirty = true
	}
	if dependencies.Kind != yaml.MappingNode {
		return malformedManifestError("dependencies", "must be a mapping; correct it and retry")
	}
	if mappingKeyCount(dependencies, key) > 1 {
		return malformedManifestError("dependencies."+key, "contains duplicate keys; correct the manifest and retry")
	}
	next, err := yamlNode(desired)
	if err != nil {
		return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode manifest dependency sequence: %v", err))
	}
	if len(next.Content) == 0 {
		next.Style = yaml.FlowStyle
	}
	current := mappingValue(dependencies, key)
	if current == nil {
		if err := d.checkMutation(dependencies, dependencies, "dependencies."+key, "add dependency sequence"); err != nil {
			return err
		}
		setMappingValue(dependencies, key, next)
		d.dirty = true
		return nil
	}
	if nodeValueEqual(current, next) {
		return nil
	}
	if err := d.checkMappingKeyMutation(dependencies, key, dependencies, "dependencies."+key, "replace dependency sequence"); err != nil {
		return err
	}
	if err := d.checkRemoval(current, current, "dependencies."+key, "replace dependency sequence"); err != nil {
		return err
	}
	if err := d.checkMutation(current, current, "dependencies."+key, "replace dependency sequence"); err != nil {
		return err
	}
	copyNodeValue(current, next)
	d.dirty = true
	return nil
}

func (d *manifestDocument) reconcileMCPNode(node *yaml.Node, dependency MCPDependency) error {
	headers, hasHeaders := dependency.Extra["headers"]
	owned := []struct {
		key     string
		value   any
		present bool
	}{
		{key: "name", value: dependency.Name, present: dependency.Name != ""},
		{key: "transport", value: dependency.Transport, present: dependency.Transport != ""},
		{key: "registry", value: false, present: true},
		{key: "command", value: dependency.Command, present: dependency.Command != ""},
		{key: "args", value: dependency.Args, present: len(dependency.Args) > 0},
		{key: "env", value: dependency.Env, present: len(dependency.Env) > 0},
		{key: "url", value: dependency.URL, present: dependency.URL != ""},
		{key: "headers", value: headers, present: hasHeaders},
		{key: "default_enabled", value: false, present: mcpDefaultEnabledFalse(dependency)},
	}
	for _, field := range owned {
		current := mappingValue(node, field.key)
		if !field.present {
			if current == nil {
				continue
			}
			if err := d.checkMappingFieldRemoval(node, field.key, node, "dependencies.mcp."+field.key, "remove MCP field"); err != nil {
				return err
			}
			removeMappingValue(node, field.key)
			d.dirty = true
			continue
		}
		next, encodeErr := yamlNode(field.value)
		if encodeErr != nil {
			return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode MCP field %s: %v", field.key, encodeErr))
		}
		if current == nil {
			if err := d.checkMutation(node, node, "dependencies.mcp."+field.key, "add MCP field"); err != nil {
				return err
			}
			setMappingValue(node, field.key, next)
			d.dirty = true
			continue
		}
		if nodeValueEqual(current, next) {
			continue
		}
		if err := d.checkMappingKeyMutation(node, field.key, node, "dependencies.mcp."+field.key, "update MCP field"); err != nil {
			return err
		}
		if err := d.checkMutation(current, node, "dependencies.mcp."+field.key, "update MCP field"); err != nil {
			return err
		}
		copyNodeValue(current, next)
		d.dirty = true
	}
	return nil
}

func (d *manifestDocument) dependencySequence(key string, create bool) (*yaml.Node, error) {
	root, _ := apmManifestMapping(d.document)
	dependencies := mappingValue(root, "dependencies")
	if dependencies == nil {
		if !create {
			return nil, nil
		}
		if err := d.checkMutation(root, root, "dependencies", "add dependencies mapping"); err != nil {
			return nil, err
		}
		dependencies = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setMappingValue(root, "dependencies", dependencies)
		d.dirty = true
	}
	if dependencies.Kind != yaml.MappingNode {
		return nil, malformedManifestError("dependencies", "must be a mapping; correct it and retry")
	}
	sequence := mappingValue(dependencies, key)
	if sequence == nil {
		if !create {
			return nil, nil
		}
		if err := d.checkMutation(dependencies, dependencies, "dependencies."+key, "add dependency sequence"); err != nil {
			return nil, err
		}
		sequence = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		setMappingValue(dependencies, key, sequence)
		d.dirty = true
	}
	if sequence.Kind != yaml.SequenceNode {
		return nil, malformedManifestError("dependencies."+key, "must be a sequence; correct it and retry")
	}
	return sequence, nil
}

type manifestRollback struct {
	path            string
	existed         bool
	originalBytes   []byte
	originalMode    os.FileMode
	wasSymlink      bool
	symlinkTarget   string
	publishedDigest [sha256.Size]byte
	publishedInfo   os.FileInfo
}

func (d *manifestDocument) write() error {
	_, err := d.writeInternal(false)
	return err
}

func (d *manifestDocument) writeWithRollback() (*manifestRollback, error) {
	return d.writeInternal(true)
}

func (d *manifestDocument) writeInternal(captureRollback bool) (*manifestRollback, error) {
	if !d.dirty {
		return nil, nil
	}
	var encoded bytes.Buffer
	encoder := yaml.NewEncoder(&encoded)
	encoder.SetIndent(2)
	if err := encoder.Encode(d.document); err != nil {
		return nil, NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode manifest: %v", err))
	}
	if err := encoder.Close(); err != nil {
		return nil, NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode manifest: %v", err))
	}

	var (
		wasSymlink    bool
		symlinkTarget string
	)
	if captureRollback && d.existed {
		lstatInfo, lstatErr := os.Lstat(d.path) //nolint:gosec // The selected project owns the manifest path.
		if lstatErr != nil && !os.IsNotExist(lstatErr) {
			return nil, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot inspect manifest before writing: %v", lstatErr))
		}
		if lstatErr == nil && lstatInfo.Mode()&os.ModeSymlink != 0 {
			wasSymlink = true
			var readlinkErr error
			symlinkTarget, readlinkErr = os.Readlink(d.path)
			if readlinkErr != nil {
				return nil, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot read manifest symlink before writing: %v", readlinkErr))
			}
		}
	}

	current, err := os.ReadFile(d.path) //nolint:gosec // Raw reread checks the selected manifest before replacement.
	if d.metrics != nil {
		d.metrics.rawDigestRereads++
		d.metrics.events = append(d.metrics.events, "raw-digest-reread")
	}
	conflict := d.existed && err != nil || !d.existed && err == nil
	if err != nil && !os.IsNotExist(err) {
		return nil, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot re-read manifest before writing: %v", err))
	}
	if !conflict && d.existed {
		conflict = sha256.Sum256(current) != d.digest
	}
	if conflict {
		return nil, NewExitError(ExitFilesystem, "error: apm.yml changed after Instill read it; review the concurrent edit and retry")
	}
	writer := d.atomicWrite
	if writer == nil {
		writer = writeFileAtomic
		if !d.existed {
			writer = writeNewFileAtomic
		}
	}
	publishedBytes := encoded.Bytes()
	emitMutationTestEvent("first-write:" + d.path)
	if err := writer(d.path, publishedBytes, d.mode); err != nil {
		return nil, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot write manifest: %v", err))
	}
	if d.metrics != nil {
		d.metrics.atomicReplacements++
		d.metrics.events = append(d.metrics.events, "atomic-replacement")
	}
	d.dirty = false
	if !captureRollback {
		return nil, nil
	}
	publishedInfo, statErr := os.Lstat(d.path) //nolint:gosec // The selected project owns the manifest path.
	if statErr != nil {
		return nil, filesystemError("error: cannot inspect published apm.yml for rollback", statErr)
	}
	if publishedInfo.Mode()&os.ModeSymlink != 0 || !publishedInfo.Mode().IsRegular() {
		return nil, filesystemError("error: published apm.yml is not a regular file; cannot snapshot for rollback")
	}
	if publishedInfo.Size() != int64(len(publishedBytes)) {
		return nil, filesystemError("error: published apm.yml changed before rollback snapshot")
	}
	return &manifestRollback{
		path:            d.path,
		existed:         d.existed,
		originalBytes:   current,
		originalMode:    d.mode,
		wasSymlink:      wasSymlink,
		symlinkTarget:   symlinkTarget,
		publishedDigest: sha256.Sum256(publishedBytes),
		publishedInfo:   publishedInfo,
	}, nil
}

func (r *manifestRollback) restore(ctx context.Context, held *heldLocks, projectRoot string) error {
	if held == nil {
		return errors.New("project lock is not held")
	}
	if err := held.requireContext(ctx, projectRoot); err != nil {
		return err
	}
	info, err := os.Lstat(r.path)
	if err != nil {
		return fmt.Errorf("cannot inspect apm.yml: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("apm.yml is no longer the regular file Instill published")
	}
	if !os.SameFile(info, r.publishedInfo) {
		return errors.New("apm.yml was replaced externally")
	}
	if info.Mode().Perm() != r.publishedInfo.Mode().Perm() {
		return errors.New("apm.yml permissions changed externally")
	}
	current, err := os.ReadFile(r.path) //nolint:gosec // Verifies published manifest digest before restoring.
	if err != nil {
		return fmt.Errorf("cannot read apm.yml: %w", err)
	}
	if sha256.Sum256(current) != r.publishedDigest {
		return errors.New("apm.yml contents changed externally")
	}
	if !r.existed {
		return os.Remove(r.path)
	}
	if r.wasSymlink {
		tmpDir, err := os.MkdirTemp(filepath.Dir(r.path), ".apm.yml.restore.*")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(tmpDir) }()
		tmpLink := filepath.Join(tmpDir, filepath.Base(r.path))
		if err := os.Symlink(r.symlinkTarget, tmpLink); err != nil {
			return err
		}
		return os.Rename(tmpLink, r.path)
	}
	return writeFileAtomic(r.path, r.originalBytes, r.originalMode)
}

func (d *manifestDocument) reindex() {
	d.parents = make(map[*yaml.Node]*yaml.Node)
	d.aliases = make(map[*yaml.Node][]*yaml.Node)
	var walk func(*yaml.Node)
	walk = func(node *yaml.Node) {
		if node.Kind == yaml.AliasNode && node.Alias != nil {
			d.aliases[node.Alias] = append(d.aliases[node.Alias], node)
		}
		for _, child := range node.Content {
			d.parents[child] = node
			walk(child)
		}
	}
	walk(d.document)
}

func (d *manifestDocument) checkMutation(target *yaml.Node, ownedRoot *yaml.Node, path string, change string) error {
	d.reindex()
	if target.Kind == yaml.AliasNode {
		return d.unsafeMutationError(target, ownedRoot, path, change, "replace the alias with an explicit value")
	}
	for node := target; node != nil; node = d.parents[node] {
		if node.Anchor != "" {
			for _, alias := range d.aliases[node] {
				if !nodeContains(ownedRoot, alias) {
					return d.unsafeMutationError(node, ownedRoot, path, change, "remove the anchor or replace the external alias with an explicit value")
				}
			}
		}
	}
	return nil
}

func (d *manifestDocument) checkMappingFieldRemoval(mapping *yaml.Node, key string, ownedRoot *yaml.Node, path string, change string) error {
	keyNode, valueNode := mappingEntry(mapping, key)
	if keyNode == nil {
		return nil
	}
	if err := d.checkRemoval(keyNode, ownedRoot, path, change); err != nil {
		return err
	}
	return d.checkRemoval(valueNode, ownedRoot, path, change)
}

func (d *manifestDocument) checkMappingKeyMutation(mapping *yaml.Node, key string, ownedRoot *yaml.Node, path string, change string) error {
	keyNode, _ := mappingEntry(mapping, key)
	if keyNode == nil {
		return nil
	}
	return d.checkMutation(keyNode, ownedRoot, path, change)
}

func (d *manifestDocument) checkRemoval(target *yaml.Node, ownedRoot *yaml.Node, path string, change string) error {
	if err := d.checkMutation(target, ownedRoot, path, change); err != nil {
		return err
	}
	d.reindex()
	var anchoredWithAlias *yaml.Node
	walkNode(target, func(node *yaml.Node) {
		if anchoredWithAlias == nil && node.Anchor != "" && len(d.aliases[node]) > 0 {
			anchoredWithAlias = node
		}
	})
	if anchoredWithAlias != nil {
		return d.unsafeMutationError(anchoredWithAlias, ownedRoot, path, change, "remove references to the anchor before retrying")
	}
	return nil
}

func (d *manifestDocument) unsafeMutationError(node *yaml.Node, _ *yaml.Node, path string, change string, remediation string) error {
	anchor := ""
	if node.Anchor != "" {
		anchor = fmt.Sprintf(" anchor %q", node.Anchor)
	}
	return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot safely %s at %s in %s:%s %s", change, path, d.path, anchor, remediation))
}

func walkNode(node *yaml.Node, visit func(*yaml.Node)) {
	visit(node)
	for _, child := range node.Content {
		walkNode(child, visit)
	}
}

func nodeContains(root *yaml.Node, target *yaml.Node) bool {
	found := false
	walkNode(root, func(node *yaml.Node) {
		if node == target {
			found = true
		}
	})
	return found
}

func nodeValueEqual(left *yaml.Node, right *yaml.Node) bool {
	if left.Kind != right.Kind || left.Tag != right.Tag || left.Value != right.Value || len(left.Content) != len(right.Content) {
		return false
	}
	for index := range left.Content {
		if !nodeValueEqual(left.Content[index], right.Content[index]) {
			return false
		}
	}
	if left.Kind != yaml.AliasNode {
		return true
	}
	return left.Alias != nil && right.Alias != nil && left.Alias.Anchor == right.Alias.Anchor
}

func copyNodeValue(destination *yaml.Node, source *yaml.Node) {
	head, line, foot := destination.HeadComment, destination.LineComment, destination.FootComment
	style, anchor := destination.Style, destination.Anchor
	*destination = *source
	destination.HeadComment, destination.LineComment, destination.FootComment = head, line, foot
	destination.Style, destination.Anchor = style, anchor
}

func nonEmptyScalar(node *yaml.Node) bool {
	return node != nil && node.Kind == yaml.ScalarNode && node.Tag != "!!null" && strings.TrimSpace(node.Value) != ""
}

func malformedManifestError(path string, remediation string) error {
	return NewExitError(ExitGeneral, fmt.Sprintf("error: malformed manifest: %s %s", path, remediation))
}

func emptyAPMManifestDocument() *yaml.Node {
	return &yaml.Node{
		Kind: yaml.DocumentNode,
		Content: []*yaml.Node{{
			Kind: yaml.MappingNode,
			Tag:  "!!map",
		}},
	}
}

func apmManifestMapping(document *yaml.Node) (*yaml.Node, error) {
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, NewExitError(ExitGeneral, "error: malformed manifest: expected exactly one YAML document with a mapping root")
	}
	return document.Content[0], nil
}

func mappingValue(mapping *yaml.Node, key string) *yaml.Node {
	_, value := mappingEntry(mapping, key)
	return value
}

func mappingEntry(mapping *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mappingKeyMatches(mapping.Content[i], key) {
			return mapping.Content[i], mapping.Content[i+1]
		}
	}
	return nil, nil
}

func mappingKeyMatches(node *yaml.Node, key string) bool {
	if node.Kind == yaml.ScalarNode {
		return node.Value == key
	}
	return node.Kind == yaml.AliasNode && node.Alias != nil && node.Alias.Kind == yaml.ScalarNode && node.Alias.Value == key
}

func mappingKeyCount(mapping *yaml.Node, key string) int {
	count := 0
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		if mappingKeyMatches(mapping.Content[index], key) {
			count++
		}
	}
	return count
}

func setMappingValue(mapping *yaml.Node, key string, value *yaml.Node) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mappingKeyMatches(mapping.Content[i], key) {
			mapping.Content[i+1] = value
			return
		}
	}
	mapping.Content = append(mapping.Content, scalarNode(key), value)
}

func removeMappingValue(mapping *yaml.Node, key string) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mappingKeyMatches(mapping.Content[i], key) {
			mapping.Content = append(mapping.Content[:i], mapping.Content[i+2:]...)
			return
		}
	}
}

func yamlNode(value any) (*yaml.Node, error) {
	node := &yaml.Node{}
	if err := node.Encode(value); err != nil {
		return nil, err
	}
	return node, nil
}

func scalarNode(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}
