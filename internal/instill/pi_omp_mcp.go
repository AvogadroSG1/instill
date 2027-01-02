package instill

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/smm-h/go-toml-edit"
	"github.com/tailscale/hujson"
)

const ompMCPSchema = "https://raw.githubusercontent.com/can1357/oh-my-pi/main/schemas/mcp.schema.json"

const (
	ompMCPFileName   = ".omp/mcp.json"
	ompMCPLedgerName = ".omp/.instill-mcp.json"
	ompMCPLedgerPerm = 0o644
	ompMCPFilePerm   = 0o644
	piMCPAdapterName = ".pi/mcp-adapter.json"
)

// ompMCPConnectionKeys are the fields Instill owns on a rendered server
// entry. Reconciliation rewrites exactly these and preserves every other
// key (enabled, timeout, platforms, instructions, oauth, auth,
// requestIdFormat, and any user additions).
var ompMCPConnectionKeys = []string{"type", "command", "args", "env", "cwd", "url", "headers"}

// isSelfDefinedMCPDependency reports whether a dependency is Instill-owned
// (registry: false) rather than registry-sourced. Anything other than an
// explicit false — omitted, true, or a registry reference — is
// registry-only.
func isSelfDefinedMCPDependency(dep MCPDependency) bool {
	switch value := dep.Registry.(type) {
	case bool:
		return !value
	case *bool:
		return value != nil && !*value
	default:
		return false
	}
}

func mcpDefaultEnabledFalse(dep MCPDependency) bool {
	if dep.Extra == nil {
		return false
	}
	value, ok := dep.Extra["default_enabled"].(bool)
	return ok && !value
}

func normalizeOMPMCPTransport(dep MCPDependency) string {
	switch strings.ToLower(strings.TrimSpace(dep.Transport)) {
	case "http":
		return "http"
	case "sse":
		return "sse"
	case "stdio":
		return "stdio"
	default:
		if strings.TrimSpace(dep.Command) != "" || strings.TrimSpace(dep.URL) == "" {
			return "stdio"
		}
		return "http"
	}
}

func mcpHeadersFromExtra(extra map[string]any) (map[string]any, bool) {
	if extra == nil {
		return nil, false
	}
	switch headers := extra["headers"].(type) {
	case map[string]any:
		if len(headers) == 0 {
			return nil, false
		}
		copied := make(map[string]any, len(headers))
		for key, value := range headers {
			copied[key] = value
		}
		return copied, true
	case map[string]string:
		if len(headers) == 0 {
			return nil, false
		}
		copied := make(map[string]any, len(headers))
		for key, value := range headers {
			copied[key] = value
		}
		return copied, true
	default:
		return nil, false
	}
}

// ompServerEntry renders the connection fields for one self-defined
// dependency verbatim: no install-time environment expansion or escaping.
func ompServerEntry(dep MCPDependency) map[string]any {
	entry := map[string]any{"type": normalizeOMPMCPTransport(dep)}
	switch entry["type"] {
	case "stdio":
		if dep.Command != "" {
			entry["command"] = dep.Command
		}
		if len(dep.Args) > 0 {
			args := make([]any, len(dep.Args))
			for i, arg := range dep.Args {
				args[i] = arg
			}
			entry["args"] = args
		}
	case "http", "sse":
		if dep.URL != "" {
			entry["url"] = dep.URL
		}
	}
	if len(dep.Env) > 0 {
		env := make(map[string]any, len(dep.Env))
		for key, value := range dep.Env {
			env[key] = value
		}
		entry["env"] = env
	}
	if cwd, ok := dep.Extra["cwd"].(string); ok && cwd != "" {
		entry["cwd"] = cwd
	}
	if headers, ok := mcpHeadersFromExtra(dep.Extra); ok {
		entry["headers"] = headers
	}
	return entry
}

func ompMCPDesiredServers(manifest APMManifest, stdout io.Writer) map[string]MCPDependency {
	desired := make(map[string]MCPDependency)
	for _, dep := range manifest.Dependencies.MCP {
		if dep.Name == "" {
			continue
		}
		if !isSelfDefinedMCPDependency(dep) {
			_ = writeLine(stdout, fmt.Sprintf("warning: skipping registry-only MCP server %q; only self-defined (registry: false) servers are rendered to .omp/mcp.json", dep.Name))
			continue
		}
		desired[dep.Name] = dep
	}
	return desired
}

func sortedNames(values map[string]struct{}) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func readOMPMCPDocument(path string) (map[string]any, bool, error) {
	data, err := os.ReadFile(path) //nolint:gosec // Path is a fixed project-relative .omp location.
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot read %s: %v", path, err))
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]any{}, true, nil
	}
	value, err := hujson.Parse(data)
	if err != nil {
		return nil, true, NewExitError(ExitGeneral, fmt.Sprintf("error: malformed %s: %v", path, err))
	}
	value.Standardize()
	var doc map[string]any
	if err := json.Unmarshal(value.Pack(), &doc); err != nil || doc == nil {
		return nil, true, NewExitError(ExitGeneral, fmt.Sprintf("error: malformed %s: root must be a JSON object", path))
	}
	return doc, true, nil
}

func readOMPMCPLedger(path string) (map[string]struct{}, bool, error) {
	data, err := os.ReadFile(path) //nolint:gosec // Path is a fixed project-relative .omp location.
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot read %s: %v", path, err))
	}
	var ledger struct {
		Servers []string `json:"servers"`
	}
	if err := json.Unmarshal(data, &ledger); err != nil {
		return nil, true, NewExitError(ExitGeneral, fmt.Sprintf("error: malformed %s: %v", path, err))
	}
	owned := make(map[string]struct{}, len(ledger.Servers))
	for _, name := range ledger.Servers {
		owned[name] = struct{}{}
	}
	return owned, true, nil
}

func writeOMPMCPFile(path string, doc map[string]any) error {
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode %s: %v", path, err))
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot create .omp directory: %v", err))
	}
	if err := writeFileAtomic(path, data, ompMCPFilePerm); err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot write %s: %v", path, err))
	}
	return nil
}

func writeOMPMCPLedger(path string, names []string) error {
	data, err := json.MarshalIndent(struct {
		Servers []string `json:"servers"`
	}{Servers: names}, "", "  ")
	if err != nil {
		return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode %s: %v", path, err))
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot create .omp directory: %v", err))
	}
	if err := writeFileAtomic(path, data, ompMCPLedgerPerm); err != nil {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot write %s: %v", path, err))
	}
	return nil
}

func removeOMPMCPFile(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return NewExitError(ExitFilesystem, fmt.Sprintf("error: cannot remove %s: %v", path, err))
	}
	return nil
}

// ReconcileOMPMCP renders .omp/mcp.json and the .omp/.instill-mcp.json
// ownership ledger from self-defined dependencies.mcp entries. It is a
// no-op for projects without the omp target.
func ReconcileOMPMCP(root string, manifest APMManifest, stdout io.Writer) error {
	if !ompActive(manifest) {
		return nil
	}
	desired := ompMCPDesiredServers(manifest, stdout)

	mcpPath := filepath.Join(root, ompMCPFileName)
	ledgerPath := filepath.Join(root, ompMCPLedgerName)
	doc, existed, err := readOMPMCPDocument(mcpPath)
	if err != nil {
		return err
	}
	owned, _, err := readOMPMCPLedger(ledgerPath)
	if err != nil {
		return err
	}

	servers, err := parseOMPMCPServers(doc, existed, mcpPath)
	if err != nil {
		return err
	}
	if !existed {
		doc = map[string]any{}
	}

	if err := filterHandManagedOMPMCPCollisions(mcpPath, desired, owned, servers, stdout); err != nil {
		return err
	}

	for name := range owned {
		if _, keep := desired[name]; !keep {
			delete(servers, name)
		}
	}
	for name, dep := range desired {
		rendered := ompServerEntry(dep)
		if existing, ok := servers[name].(map[string]any); ok {
			for _, key := range ompMCPConnectionKeys {
				delete(existing, key)
			}
			for key, value := range rendered {
				existing[key] = value
			}
		} else {
			if _, wasOwned := owned[name]; !wasOwned && mcpDefaultEnabledFalse(dep) {
				rendered["enabled"] = false
			}
			servers[name] = rendered
		}
	}

	if len(servers) == 0 {
		if existed {
			// Delete the file only when nothing user-owned remains:
			// no other top-level keys besides mcpServers, and any
			// $schema is absent or the generated ompMCPSchema URL.
			// A user-authored custom $schema must survive, as must
			// hand-managed servers or other top-level keys.
			remaining := 0
			for key := range doc {
				if key != "mcpServers" && key != "$schema" {
					remaining++
				}
			}
			schema, hasSchema := doc["$schema"].(string)
			customSchema := hasSchema && schema != ompMCPSchema
			delete(doc, "mcpServers")
			if remaining == 0 && !customSchema {
				delete(doc, "$schema")
				if len(doc) == 0 {
					if err := removeOMPMCPFile(mcpPath); err != nil {
						return err
					}
				} else {
					doc["mcpServers"] = map[string]any{}
					if err := writeOMPMCPFile(mcpPath, doc); err != nil {
						return err
					}
				}
			} else {
				doc["mcpServers"] = map[string]any{}
				if err := writeOMPMCPFile(mcpPath, doc); err != nil {
					return err
				}
			}
		}
	} else {
		if !existed {
			doc["$schema"] = ompMCPSchema
		}
		doc["mcpServers"] = servers
		if err := writeOMPMCPFile(mcpPath, doc); err != nil {
			return err
		}
	}

	ledgerNames := make(map[string]struct{}, len(desired))
	for name := range desired {
		ledgerNames[name] = struct{}{}
	}
	if len(ledgerNames) == 0 {
		return removeOMPMCPLedgerFile(ledgerPath)
	}
	return writeOMPMCPLedger(ledgerPath, sortedNames(ledgerNames))
}

func removeOMPMCPLedgerFile(path string) error {
	return removeOMPMCPFile(path)
}

func filterHandManagedOMPMCPCollisions(mcpPath string, desired map[string]MCPDependency, owned map[string]struct{}, servers map[string]any, stdout io.Writer) error {
	for name := range desired {
		if _, isOwned := owned[name]; isOwned {
			continue
		}
		rawEntry, present := servers[name]
		if !present {
			continue
		}
		if _, ok := rawEntry.(map[string]any); !ok {
			return NewExitError(ExitGeneral, fmt.Sprintf("error: malformed %s: mcpServers.%s must be an object", mcpPath, name))
		}
		_ = writeLine(stdout, fmt.Sprintf("warning: MCP server %q in %s is hand-managed and not in the Instill ledger; leaving it untouched", name, ompMCPFileName))
		delete(desired, name)
	}
	return nil
}

func parseOMPMCPServers(doc map[string]any, existed bool, mcpPath string) (map[string]any, error) {
	servers := map[string]any{}
	if !existed {
		return servers, nil
	}
	raw, ok := doc["mcpServers"]
	if !ok {
		return servers, nil
	}
	parsed, ok := raw.(map[string]any)
	if !ok {
		return nil, NewExitError(ExitGeneral, fmt.Sprintf("error: malformed %s: mcpServers must be an object", mcpPath))
	}
	return parsed, nil
}

// VerifyOMPMCP is the read-only counterpart of ReconcileOMPMCP for
// --frozen sync: it performs zero writes and fails closed on drift or
// malformed JSON.
func VerifyOMPMCP(root string, manifest APMManifest) error {
	if !ompActive(manifest) {
		return nil
	}
	desired := ompMCPDesiredServers(manifest, io.Discard)

	mcpPath := filepath.Join(root, ompMCPFileName)
	ledgerPath := filepath.Join(root, ompMCPLedgerName)
	doc, existed, err := readOMPMCPDocument(mcpPath)
	if err != nil {
		return err
	}
	owned, ledgerExisted, err := readOMPMCPLedger(ledgerPath)
	if err != nil {
		return err
	}
	servers, err := parseOMPMCPServers(doc, existed, mcpPath)
	if err != nil {
		return err
	}
	if owned == nil {
		owned = make(map[string]struct{})
	}
	if err := filterHandManagedOMPMCPCollisions(mcpPath, desired, owned, servers, io.Discard); err != nil {
		return err
	}
	desiredNames := make(map[string]struct{}, len(desired))
	for name := range desired {
		desiredNames[name] = struct{}{}
	}
	if len(desired) == 0 && ledgerExisted {
		return NewExitError(ExitGeneral, fmt.Sprintf("error: frozen verification failed: %s should not exist when no servers are managed", ledgerPath))
	}
	if len(desired) > 0 && !ledgerExisted {
		return NewExitError(ExitGeneral, fmt.Sprintf("error: frozen verification failed: %s is missing", ledgerPath))
	}
	if !reflect.DeepEqual(owned, desiredNames) {
		return NewExitError(ExitGeneral, fmt.Sprintf("error: frozen verification failed: %s does not match apm.yml MCP servers", ledgerPath))
	}
	if len(desired) == 0 {
		return nil
	}
	if !existed {
		return NewExitError(ExitGeneral, fmt.Sprintf("error: frozen verification failed: %s is missing", mcpPath))
	}
	if _, ok := doc["mcpServers"]; !ok {
		return NewExitError(ExitGeneral, fmt.Sprintf("error: frozen verification failed: %s has no mcpServers", mcpPath))
	}
	for name, dep := range desired {
		rawEntry, present := servers[name]
		if !present {
			return NewExitError(ExitGeneral, fmt.Sprintf("error: frozen verification failed: MCP server %q is missing from %s", name, mcpPath))
		}
		actual, ok := rawEntry.(map[string]any)
		if !ok {
			return NewExitError(ExitGeneral, fmt.Sprintf("error: malformed %s: mcpServers.%s must be an object", mcpPath, name))
		}
		expected := ompServerEntry(dep)
		normalized, err := json.Marshal(expected)
		if err != nil {
			return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode MCP server %q: %v", name, err))
		}
		var expectedJSON map[string]any
		if err := json.Unmarshal(normalized, &expectedJSON); err != nil {
			return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot encode MCP server %q: %v", name, err))
		}
		for _, key := range ompMCPConnectionKeys {
			want, wantPresent := expectedJSON[key]
			got, gotPresent := actual[key]
			if wantPresent != gotPresent || (wantPresent && !reflect.DeepEqual(want, got)) {
				return NewExitError(ExitGeneral, fmt.Sprintf("error: frozen verification failed: MCP server %q field %q drifted in %s", name, key, mcpPath))
			}
		}
	}
	return nil
}

func piTargetActive(manifest APMManifest) bool {
	if containsString(manifest.Targets, "pi") {
		return true
	}
	return manifest.XInstill != nil && containsString(manifest.XInstill.Targets, "pi")
}

// PiMCPDiagnostics reports Pi limitations for the manifest's MCP servers:
// static literal env values, sse transport, default_enabled=false, the
// workspace-trust requirement, and a legacy .pi/mcp-adapter.json. It is
// silent when pi is not a target or the manifest declares no MCP servers.
func PiMCPDiagnostics(root string, manifest APMManifest, stdout io.Writer) error {
	if !piTargetActive(manifest) {
		return nil
	}
	if len(manifest.Dependencies.MCP) > 0 {
		for _, dep := range manifest.Dependencies.MCP {
			if dep.Name == "" {
				continue
			}
			skip := false
			for _, value := range dep.Env {
				if strings.HasPrefix(value, "!") {
					skip = true
					break
				}
			}
			rewritten := !skip
			if rewritten {
				rewritten = false
				for _, value := range dep.Env {
					if !piEnvContainsSimpleRef(value) {
						rewritten = true
						break
					}
				}
			}
			if rewritten {
				if err := writeLine(stdout, fmt.Sprintf("warning: pi: MCP server %q uses static literal env values in apm.yml; APM rewrites static literal env values to ${KEY} references in .pi/mcp.json, so define those environment variables at runtime instead of putting secrets in apm.yml", dep.Name)); err != nil {
					return err
				}
			}
			if strings.EqualFold(strings.TrimSpace(dep.Transport), "sse") {
				if err := writeLine(stdout, fmt.Sprintf("warning: pi: MCP server %q uses the sse transport, which Pi does not support; use stdio or http instead", dep.Name)); err != nil {
					return err
				}
			}
			if mcpDefaultEnabledFalse(dep) {
				if err := writeLine(stdout, fmt.Sprintf("warning: pi: MCP server %q sets default_enabled=false, but Pi enables all declared MCP servers by default; disable it in Pi after sync", dep.Name)); err != nil {
					return err
				}
			}
		}
		if err := writeLine(stdout, "warning: pi: Pi requires workspace trust for MCP servers; run `pi --approve` or use `/trust` in Pi to approve this workspace"); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(root, piMCPAdapterName)); err == nil {
		if err := writeLine(stdout, fmt.Sprintf("warning: pi: legacy %s found alongside apm.yml MCP declarations; the adapter config is not reconciled by instill and may shadow declared servers", piMCPAdapterName)); err != nil {
			return err
		}
	}
	return nil
}

// piSimpleEnvRefPattern matches any simple ${VAR} placeholder, where VAR
// is a non-empty [A-Za-z_][A-Za-z0-9_]* identifier. APM 1.0.2 preserves a
// value containing such a placeholder and rewrites values without one to
// a ${KEY} reference.
var piSimpleEnvRefPattern = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)

func piEnvContainsSimpleRef(value string) bool {
	return piSimpleEnvRefPattern.MatchString(value)
}

var siblingMCPJSONFiles = []string{
	".omp/.mcp.json",
	".claude/.mcp.json",
	"mcp.json",
	".mcp.json",
	"opencode.json",
	"opencode.jsonc",
	".opencode/opencode.json",
	".opencode/opencode.jsonc",
}

func siblingJSONServerNames(data []byte) []string {
	value, err := hujson.Parse(data)
	if err != nil {
		return nil
	}
	value.Standardize()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(value.Pack(), &doc); err != nil || doc == nil {
		return nil
	}
	var names []string
	for _, key := range []string{"mcpServers", "mcp"} {
		raw, ok := doc[key]
		if !ok {
			continue
		}
		var servers map[string]json.RawMessage
		if err := json.Unmarshal(raw, &servers); err != nil {
			continue
		}
		for name := range servers {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func siblingCodexServerNames(data []byte) []string {
	doc, err := tomledit.Parse(data)
	if err != nil {
		return nil
	}
	entry, exists := doc.Root().Get("mcp_servers")
	if !exists {
		return nil
	}
	record, ok := entry.Record()
	if !ok {
		return nil
	}
	var names []string
	for child := range record.Entries() {
		names = append(names, child.Key())
	}
	sort.Strings(names)
	return names
}

// SiblingMCPWarnings warns about servers exposed by OMP-importable sibling
// configs that are absent from apm.yml. Malformed sibling files are
// skipped; the check never fails the caller.
func SiblingMCPWarnings(root string, manifest APMManifest, stdout io.Writer) error {
	declared := make(map[string]struct{}, len(manifest.Dependencies.MCP))
	for _, dep := range manifest.Dependencies.MCP {
		if dep.Name != "" {
			declared[dep.Name] = struct{}{}
		}
	}
	warn := func(rel, name string) error {
		return writeLine(stdout, fmt.Sprintf("warning: sibling MCP config %s exposes server %q that is not declared in apm.yml", rel, name))
	}
	for _, rel := range siblingMCPJSONFiles {
		data, err := os.ReadFile(filepath.Join(root, rel)) //nolint:gosec // Sibling config names are fixed project-relative paths.
		if err != nil {
			continue
		}
		for _, name := range siblingJSONServerNames(data) {
			if _, ok := declared[name]; !ok {
				if err := warn(rel, name); err != nil {
					return err
				}
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, ".codex", "config.toml")); err == nil { //nolint:gosec // Fixed project-relative sibling path under the selected root.
		for _, name := range siblingCodexServerNames(data) {
			if _, ok := declared[name]; !ok {
				if err := warn(".codex/config.toml", name); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func ompOnlyManifest(manifest APMManifest) bool {
	if !ompActive(manifest) || manifest.XInstill == nil || len(manifest.XInstill.Targets) != 1 || manifest.XInstill.Targets[0] != "omp" {
		return false
	}
	return onlyAgentSkillsBacking(manifest.Targets)
}

// OMPOnlyAuditWaiver returns a copy of report with failing
// "config-consistency" checks waived (Passed=true, message annotated) when
// the project is OMP-only and every dependencies.mcp server is
// Instill-owned. The input report is never mutated and no other check is
// waived.
func OMPOnlyAuditWaiver(report APMAuditReport, manifest APMManifest) APMAuditReport {
	waived := report
	if len(report.Checks) > 0 {
		waived.Checks = make([]APMAuditCheck, len(report.Checks))
		for i, check := range report.Checks {
			waived.Checks[i] = check
			if check.Details != nil {
				waived.Checks[i].Details = append([]string(nil), check.Details...)
			}
		}
	}
	if !ompOnlyManifest(manifest) || len(manifest.Dependencies.MCP) == 0 {
		return waived
	}
	for _, dep := range manifest.Dependencies.MCP {
		if !isSelfDefinedMCPDependency(dep) {
			return waived
		}
	}
	for i := range waived.Checks {
		if waived.Checks[i].Name != "config-consistency" || waived.Checks[i].Passed {
			continue
		}
		waived.Checks[i].Passed = true
		waived.Checks[i].Message += " (waived: OMP-only project; all MCP servers are Instill-owned)"
		waived.Summary.Passed++
		waived.Summary.Failed--
	}
	allPassed := true
	for _, check := range waived.Checks {
		if !check.Passed {
			allPassed = false
			break
		}
	}
	if allPassed {
		waived.Passed = true
	}
	return waived
}
