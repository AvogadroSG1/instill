package instill

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// Picking an MCP already present only as a YAML alias must be a byte
// no-op when the owned fields are semantically identical, even when the
// projection and the catalog-derived desired value differ only in
// nil-vs-empty representation (env/args) and registry: false.
func TestMCPAliasIdenticalPickIsByteNoOp(t *testing.T) {
	cases := []struct {
		name    string
		fixture string
		wanted  []MCPDependency
	}{
		{
			name: "alias with registry false and no env versus empty env",
			fixture: `name: project
version: 1.0.0
x-server: &server
  name: server
  registry: false
  command: run
dependencies:
  mcp:
    - *server
`,
			wanted: []MCPDependency{{
				Name:     "server",
				Registry: false,
				Command:  "run",
				Env:      map[string]string{},
			}},
		},
		{
			name: "alias with empty env and args versus nil env and args",
			fixture: `name: project
version: 1.0.0
x-server: &server
  name: server
  registry: false
  command: run
  args: []
  env: {}
dependencies:
  mcp:
    - *server
`,
			wanted: []MCPDependency{{
				Name:     "server",
				Registry: false,
				Command:  "run",
			}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeManifestFixture(t, tc.fixture)
			document, err := loadManifestDocument(path)
			requireNoError(t, err)
			requireNoError(t, document.mutateMCP(tc.wanted, dependencyNames(tc.wanted)))
			if document.dirty {
				t.Fatal("mutateMCP() marked document dirty for identical aliased MCP")
			}
			sequence, err := document.dependencySequence("mcp", false)
			requireNoError(t, err)
			if len(sequence.Content) != 1 || sequence.Content[0].Kind != yaml.AliasNode {
				t.Fatalf("aliased MCP node was not preserved as alias: %#v", sequence.Content)
			}
			requireNoError(t, document.write())
			requireEqual(t, tc.fixture, readFile(t, path))
		})
	}
}

// A concrete entry and an alias resolving to the same MCP name are the
// same identity. Both orders must be rejected before any unrelated MCP
// in the sequence is mutated in memory.
func TestMCPAliasDuplicateConcreteAndAliasRejectedBeforeUnrelatedMutation(t *testing.T) {
	cases := []struct {
		name    string
		fixture string
	}{
		{
			name: "concrete then alias",
			fixture: `name: project
version: 1.0.0
dependencies:
  mcp:
    - name: unrelated
      registry: false
      command: old
    - &server
      name: server
      registry: false
      command: run
    - *server
`,
		},
		{
			name: "alias then concrete",
			fixture: `name: project
version: 1.0.0
x-server: &server
  name: server
  registry: false
  command: run
dependencies:
  mcp:
    - name: unrelated
      registry: false
      command: old
    - *server
    - name: server
      registry: false
      command: run
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeManifestFixture(t, tc.fixture)
			document, err := loadManifestDocument(path)
			requireNoError(t, err)
			wanted := []MCPDependency{
				{Name: "unrelated", Registry: false, Command: "new"},
				{Name: "server", Registry: false, Command: "run"},
			}
			err = document.mutateMCP(wanted, dependencyNames(wanted))
			if err == nil {
				t.Fatal("mutateMCP() error = nil, want duplicate MCP identity error")
			}
			requireContains(t, ErrorMessage(err), "duplicate")
			if document.dirty {
				t.Fatal("mutateMCP() marked document dirty before rejecting duplicate")
			}
			sequence, err := document.dependencySequence("mcp", false)
			requireNoError(t, err)
			unrelated := sequence.Content[0]
			if got := mappingValue(unrelated, "command").Value; got != "old" {
				t.Fatalf("unrelated MCP was mutated before duplicate rejection: command = %q, want %q", got, "old")
			}
			requireEqual(t, tc.fixture, readFile(t, path))
		})
	}
}

// An aliased MCP that differs from the desired owned value, or that is
// being removed, is not a no-op: it must be rejected rather than
// silently rewritten through the alias.
func TestMCPAliasChangedOrRemovedIsRejected(t *testing.T) {
	fixture := `name: project
version: 1.0.0
x-server: &server
  name: server
  registry: false
  command: run
dependencies:
  mcp:
    - *server
`
	t.Run("changed command", func(t *testing.T) {
		path := writeManifestFixture(t, fixture)
		document, err := loadManifestDocument(path)
		requireNoError(t, err)
		wanted := []MCPDependency{{Name: "server", Registry: false, Command: "other"}}
		if err := document.mutateMCP(wanted, dependencyNames(wanted)); err == nil {
			t.Fatal("mutateMCP() error = nil, want unsafe alias update error")
		}
		if document.dirty {
			t.Fatal("mutateMCP() marked document dirty for rejected alias update")
		}
		requireEqual(t, fixture, readFile(t, path))
	})
	t.Run("removal", func(t *testing.T) {
		path := writeManifestFixture(t, fixture)
		document, err := loadManifestDocument(path)
		requireNoError(t, err)
		if err := document.mutateMCP(nil, map[string]struct{}{"server": {}}); err == nil {
			t.Fatal("mutateMCP() error = nil, want unsafe alias removal error")
		}
		if document.dirty {
			t.Fatal("mutateMCP() marked document dirty for rejected alias removal")
		}
		requireEqual(t, fixture, readFile(t, path))
	})
}
