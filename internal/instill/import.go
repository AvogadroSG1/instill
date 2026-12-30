package instill

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type ImportDirectoryOptions struct {
	LibraryPath string
	Path        string
}

func ImportDirectory(opts ImportDirectoryOptions) error {
	source := opts.Path
	if strings.TrimSpace(source) == "" {
		source = opts.LibraryPath
	}
	identities, err := canonicalRoots([]string{source, opts.LibraryPath})
	if err != nil {
		return filesystemError("error: cannot resolve directory import roots", err)
	}
	sameRoot := len(identities) == 1
	return withRootLocks(context.Background(), []string{opts.LibraryPath}, func(ctx context.Context, held *heldLocks) error {
		if err := held.requireContext(ctx, opts.LibraryPath); err != nil {
			return err
		}
		if !sameRoot {
			if err := importDirectoryContent(source, opts.LibraryPath); err != nil {
				return err
			}
		}
		return scanLibraryTypesLocked(ctx, held, opts.LibraryPath, nil, []LibraryType{
			LibraryTypeSkill,
			LibraryTypePlugin,
			LibraryTypeMCP,
			LibraryTypeInstruction,
		})
	})
}

func importDirectoryContent(source string, libraryPath string) error {
	err := filepath.WalkDir(source, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		typ, ok := libraryTypeForMarker(d.Name())
		if !ok {
			return nil
		}

		contentDir := filepath.Dir(path)
		relative, err := filepath.Rel(source, contentDir)
		if err != nil {
			return err
		}
		if relative == "." {
			relative = filepath.Base(contentDir)
		}
		targetBase := filepath.Join(libraryPath, librarySubdirName(typ))
		return copyDirectoryTree(contentDir, filepath.Join(targetBase, relative))
	})
	if err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot import directory: %v", err))
	}
	return nil
}

func libraryTypeForMarker(name string) (LibraryType, bool) {
	for _, typ := range []LibraryType{LibraryTypeSkill, LibraryTypePlugin, LibraryTypeMCP, LibraryTypeInstruction} {
		if name == catalogMarkerFileName(typ) {
			return typ, true
		}
	}
	return "", false
}

func librarySubdirName(typ LibraryType) string {
	switch typ {
	case LibraryTypeSkill:
		return "skills"
	case LibraryTypePlugin:
		return "plugins"
	case LibraryTypeMCP:
		return "mcp"
	case LibraryTypeInstruction:
		return "instructions"
	default:
		return ""
	}
}

func copyDirectoryTree(source string, target string) error {
	return filepath.WalkDir(source, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		targetPath := filepath.Join(target, relative)

		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(targetPath, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path) //nolint:gosec // Import copies user-selected local library content.
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o750); err != nil {
			return err
		}
		return writeFileAtomic(targetPath, data, info.Mode().Perm())
	})
}

func normalizeAPMManifest(manifest *APMManifest) {
	manifest.Dependencies.APM = normalizeAPMDependencies(manifest.Dependencies.APM)
	if manifest.Dependencies.MCP == nil {
		manifest.Dependencies.MCP = []MCPDependency{}
	}
}

type mcpServer struct {
	Type      string            `json:"type"`
	Transport string            `json:"transport"`
	Command   string            `json:"command"`
	Args      []string          `json:"args"`
	URL       string            `json:"url"`
	Env       map[string]string `json:"env"`
	Headers   map[string]string `json:"headers"`
}

func claudeConfigPath() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); dir != "" {
		return filepath.Join(dir, ".claude.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", NewExitError(ExitEnvironment, "error: cannot resolve home directory: "+err.Error())
	}
	return filepath.Join(home, ".claude.json"), nil
}

func catalogEntryFromMCPServer(name string, server mcpServer, redactEnv bool) CatalogEntry {
	entry := CatalogEntry{
		Type:    LibraryTypeMCP,
		Name:    name,
		Command: server.Command,
		Args:    append([]string{}, server.Args...),
		URL:     server.URL,
	}
	if strings.TrimSpace(server.Command) != "" {
		entry.Transport = "stdio"
	} else if strings.TrimSpace(server.URL) != "" {
		entry.Transport = strings.TrimSpace(server.Transport)
		if entry.Transport == "" {
			entry.Transport = strings.TrimSpace(server.Type)
		}
		if entry.Transport == "" {
			entry.Transport = "http"
		}
	}
	entry.Env = formatEnvList(server.Env, redactEnv)
	entry.Headers = formatEnvList(server.Headers, redactEnv)
	return entry
}

func writeMCPConfigMarkerLocked(ctx context.Context, held *heldLocks, libraryPath string, entry CatalogEntry) error {
	if err := held.requireContext(ctx, libraryPath); err != nil {
		return err
	}
	markerPath, err := mcpConfigMarkerPath(libraryPath, entry.Name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(markerPath), 0o750); err != nil {
		return NewExitError(ExitFilesystem, "error: cannot write mcp config: "+err.Error())
	}

	config := struct {
		Transport      string   `json:"transport"`
		Command        string   `json:"command,omitempty"`
		Args           []string `json:"args,omitempty"`
		URL            string   `json:"url,omitempty"`
		Env            []string `json:"env,omitempty"`
		Headers        []string `json:"headers,omitempty"`
		Description    string   `json:"description,omitempty"`
		DefaultEnabled *bool    `json:"default_enabled,omitempty"`
	}{
		Transport:      entry.Transport,
		Command:        entry.Command,
		Args:           append([]string{}, entry.Args...),
		URL:            entry.URL,
		Env:            append([]string{}, entry.Env...),
		Headers:        append([]string{}, entry.Headers...),
		Description:    entry.Description,
		DefaultEnabled: entry.DefaultEnabled,
	}
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return NewExitError(ExitGeneral, "error: cannot encode mcp config: "+err.Error())
	}
	data = append(data, '\n')
	if err := writeFileAtomic(markerPath, data, 0o644); err != nil {
		return NewExitError(ExitFilesystem, "error: cannot write mcp config: "+err.Error())
	}
	return nil
}

func mcpConfigMarkerPath(libraryPath string, name string) (string, error) {
	localName, err := filepath.Localize(name)
	if err != nil {
		return "", NewExitError(ExitGeneral, "error: invalid mcp name: "+name)
	}
	return filepath.Join(libraryPath, "mcp", localName, "config.json"), nil
}

func formatEnvList(values map[string]string, redact bool) []string {
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	env := make([]string, 0, len(keys))
	for _, key := range keys {
		value := values[key]
		if redact {
			value = "${" + key + "}"
		}
		env = append(env, key+"="+value)
	}
	return env
}
