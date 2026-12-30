package instill

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/smm-h/go-toml-edit"
	"github.com/tailscale/hujson"
)

// Read-only MCP configuration helpers retained by the overwrite reset path.
// These parse and validate existing project MCP files; they never reconcile
// enable state or write runtime overlays.

func mcpConfigurationError(path, detail string) error {
	return NewExitError(ExitGeneral, "error: malformed MCP configuration: "+path+": "+detail)
}

func checkMCPWritablePath(path string) error {
	for _, candidate := range []string{filepath.Dir(path), path} {
		info, err := os.Lstat(candidate) //nolint:gosec // Writable config names are fixed under selected roots; Lstat checks for symlinks without following the final component.
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return NewExitError(ExitFilesystem, "error: cannot inspect MCP configuration: "+path+": "+err.Error())
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return NewExitError(ExitFilesystem, "error: refusing to replace symlinked MCP configuration: "+path)
		}
		if candidate != path && !info.IsDir() {
			return NewExitError(ExitFilesystem, "error: MCP configuration parent is not a directory: "+path)
		}
	}
	return nil
}

func readMCPFile(path string, writable bool) ([]byte, os.FileMode, error) {
	if writable {
		if err := checkMCPWritablePath(path); err != nil {
			return nil, 0, err
		}
	}
	mode := os.FileMode(0600)
	info, err := os.Stat(path) //nolint:gosec // The caller selects the config source, which can intentionally be outside the project.
	if os.IsNotExist(err) {
		return nil, mode, nil
	}
	if err != nil {
		return nil, 0, NewExitError(ExitFilesystem, "error: cannot inspect MCP configuration: "+path+": "+err.Error())
	}
	mode = info.Mode().Perm()
	data, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	if err != nil {
		return nil, 0, NewExitError(ExitFilesystem, "error: cannot read MCP configuration: "+path+": "+err.Error())
	}
	return data, mode, nil
}

const mcpJSONBOM = "\xef\xbb\xbf"

func writeMCPFile(path string, before, next []byte, mode os.FileMode) error {
	if bytes.HasPrefix(before, []byte(mcpJSONBOM)) && !bytes.HasPrefix(next, []byte(mcpJSONBOM)) {
		next = append([]byte(mcpJSONBOM), next...)
	}
	if bytes.Equal(before, next) {
		return nil
	}
	if err := checkMCPWritablePath(path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return NewExitError(ExitFilesystem, "error: cannot create MCP configuration directory: "+path+": "+err.Error())
	}
	emitMutationTestEvent("mcp-before-write:" + path)
	current, _, err := readMCPFile(path, true)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, before) {
		return NewExitError(ExitFilesystem, "error: MCP enable state changed before writing: "+path)
	}
	if err := writeFileAtomic(path, next, mode); err != nil {
		return NewExitError(ExitFilesystem, "error: cannot write MCP configuration: "+path+": "+err.Error())
	}
	return nil
}

func parseMCPJSON(path string, data []byte) (hujson.Value, map[string]json.RawMessage, error) {
	source := bytes.TrimPrefix(data, []byte(mcpJSONBOM))
	if data == nil {
		source = []byte("{}")
	}
	value, err := hujson.Parse(source)
	if err != nil {
		return value, nil, mcpConfigurationError(path, err.Error())
	}
	standard := value.Clone()
	standard.Standardize()
	object, err := mcpJSONObject(path, standard.Pack(), "root")
	return value, object, err
}

func mcpJSONObject(path string, raw json.RawMessage, label string) (map[string]json.RawMessage, error) {
	object := map[string]json.RawMessage{}
	if raw == nil {
		return object, nil
	}
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, mcpConfigurationError(path, label+" must be an object")
	}
	return object, nil
}

func mcpJSONPointer(key string) string {
	return strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

func patchMCPMember(value *hujson.Value, pointer string, raw json.RawMessage) (bool, error) {
	existing := value.Find(pointer)
	if existing == nil && raw == nil {
		return false, nil
	}
	if existing != nil && raw != nil {
		clone := existing.Clone()
		clone.Standardize()
		var current, next any
		if json.Unmarshal(clone.Pack(), &current) == nil && json.Unmarshal(raw, &next) == nil && reflect.DeepEqual(current, next) {
			return false, nil
		}
	}
	operation := struct {
		Op    string          `json:"op"`
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value,omitempty"`
	}{Op: "add", Path: pointer, Value: raw}
	if raw == nil {
		operation.Op = "remove"
	} else if existing != nil {
		operation.Op = "replace"
	}
	patch, err := json.Marshal([]any{operation})
	if err != nil {
		return false, err
	}
	if err := value.Patch(patch); err != nil {
		return false, err
	}
	return true, nil
}

func readCodexWritableDocument(path string) (*tomledit.Document, []byte, os.FileMode, error) {
	data, mode, err := readMCPFile(path, true)
	if err != nil {
		return nil, nil, 0, err
	}
	if data == nil {
		return nil, nil, mode, nil
	}
	doc, err := tomledit.Parse(data)
	if err != nil {
		return nil, nil, 0, malformedCodex(path, "document", err)
	}
	return doc, data, mode, nil
}

func malformedCodex(path, field string, err error) error {
	return NewExitError(ExitGeneral, fmt.Sprintf("error: malformed Codex config: %s: %s: %v", path, field, err))
}

func piExclusiveMode() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("PI_MCP_CONFIG_MODE")), "exclusive")
}

func ensureSettingsLocalDir(path string) error {
	//nolint:gosec // Project metadata directory must be user-accessible in the repository.
	if err := os.MkdirAll(path, 0o755); err != nil {
		return NewExitError(ExitFilesystem, "error: cannot create .claude directory: "+err.Error())
	}

	info, err := os.Lstat(path)
	if err != nil {
		return NewExitError(ExitFilesystem, "error: cannot inspect .claude directory: "+err.Error())
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return NewExitError(ExitFilesystem, "error: refusing to write through symlinked .claude directory")
	}
	if !info.IsDir() {
		return NewExitError(ExitFilesystem, "error: .claude path is not a directory")
	}
	return nil
}
