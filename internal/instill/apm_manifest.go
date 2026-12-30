package instill

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

const apmManifestFileName = "apm.yml"

type MCPDependency struct {
	Name      string            `yaml:"name,omitempty"`
	Transport string            `yaml:"transport,omitempty"`
	Registry  any               `yaml:"registry,omitempty"`
	Command   string            `yaml:"command,omitempty"`
	Args      []string          `yaml:"args,omitempty"`
	Env       map[string]string `yaml:"env,omitempty"`
	URL       string            `yaml:"url,omitempty"`
	Extra     map[string]any    `yaml:",inline"`
}

type APMDependencies struct {
	APM []APMDependency `yaml:"apm,omitempty"`
	MCP []MCPDependency `yaml:"mcp,omitempty"`
}

// APMDependency preserves APM's legacy local path string, a local dependency object, or a Git source object.
type APMDependency struct {
	Local        string
	LocalOptions *LocalDependencyOptions
	Git          *GitDependency
}

type LocalDependencyOptions struct {
	Alias   string         `yaml:"alias,omitempty"`
	Skills  []string       `yaml:"skills,omitempty"`
	Targets []string       `yaml:"targets,omitempty"`
	Extra   map[string]any `yaml:",inline"`
}

type localDependencyYAML struct {
	Path    string         `yaml:"path"`
	Alias   string         `yaml:"alias,omitempty"`
	Skills  []string       `yaml:"skills,omitempty"`
	Targets []string       `yaml:"targets,omitempty"`
	Extra   map[string]any `yaml:",inline"`
}

type GitDependency struct {
	Repository string         `yaml:"git"`
	Path       string         `yaml:"path,omitempty"`
	Ref        string         `yaml:"ref"`
	Alias      string         `yaml:"alias,omitempty"`
	Targets    []string       `yaml:"targets,omitempty"`
	Extra      map[string]any `yaml:",inline"`
}

type XInstillManifest struct {
	Targets []string `yaml:"targets,omitempty"`
}

type APMManifest struct {
	Name         string            `yaml:"name,omitempty"`
	Version      string            `yaml:"version,omitempty"`
	Targets      []string          `yaml:"targets"`
	Dependencies APMDependencies   `yaml:"dependencies"`
	XInstill     *XInstillManifest `yaml:"x-instill,omitempty"`
}

func ReadAPMManifest(path string) (APMManifest, error) {
	document, err := loadManifestDocument(path)
	if err != nil {
		return APMManifest{}, err
	}
	if !document.existed {
		return APMManifest{}, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot read manifest: %v", os.ErrNotExist))
	}
	return document.projection, nil
}

func (d *APMDependency) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		d.Local = node.Value
		d.LocalOptions = nil
		d.Git = nil
		return nil
	}
	if node.Kind == yaml.MappingNode {
		_, class := inspectAPMNode(node, "")
		switch class {
		case apmNodeLocalObject:
			var raw localDependencyYAML
			if err := node.Decode(&raw); err != nil {
				return err
			}
			if len(raw.Extra) == 0 {
				raw.Extra = nil
			}
			d.Local = raw.Path
			d.LocalOptions = &LocalDependencyOptions{
				Alias:   raw.Alias,
				Skills:  raw.Skills,
				Targets: raw.Targets,
				Extra:   raw.Extra,
			}
			d.Git = nil
			return nil
		case apmNodeMalformedLocal:
			return fmt.Errorf("invalid local dependency; provide one explicit local path")
		}
	}
	var git GitDependency
	if err := node.Decode(&git); err != nil {
		return err
	}
	d.Local = ""
	d.LocalOptions = nil
	d.Git = &git
	return nil
}

func (d APMDependency) MarshalYAML() (any, error) {
	if d.Git != nil {
		return d.Git, nil
	}
	if d.LocalOptions != nil {
		return localDependencyYAML{
			Path:    d.Local,
			Alias:   d.LocalOptions.Alias,
			Skills:  d.LocalOptions.Skills,
			Targets: d.LocalOptions.Targets,
			Extra:   d.LocalOptions.Extra,
		}, nil
	}
	return d.Local, nil
}

func normalizeAPMDependencies(values []APMDependency) []APMDependency {
	if values == nil {
		return []APMDependency{}
	}
	seen := make(map[string]struct{}, len(values))
	normalized := make([]APMDependency, 0, len(values))
	for _, value := range values {
		key := value.identity()
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		normalized = append(normalized, value)
	}
	return normalized
}

func localDependencies(values ...string) []APMDependency {
	dependencies := make([]APMDependency, 0, len(values))
	for _, value := range values {
		dependencies = append(dependencies, APMDependency{Local: value})
	}
	return dependencies
}

// LocalDependencies constructs legacy local-path dependencies.
func LocalDependencies(values ...string) []APMDependency { return localDependencies(values...) }

func (d APMDependency) identity() string {
	if d.Git != nil {
		return exactGitIdentity(d.Git.Repository, d.Git.Path, d.Git.Ref)
	}
	return "local:" + d.Local
}

func (d APMDependency) stableIdentity() string {
	if d.Git != nil {
		return stableGitIdentity(d.Git.Repository, d.Git.Path)
	}
	return "local:" + filepath.Clean(d.Local)
}

func ProjectAPMPath(root string) string {
	return filepath.Join(root, apmManifestFileName)
}

func normalizeStringSlice(values []string) []string {
	if values == nil {
		return []string{}
	}

	seen := make(map[string]struct{}, len(values))
	normalized := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		normalized = append(normalized, value)
	}

	return normalized
}
