package instill

import (
	"os"
	"path/filepath"
	"testing"
)

func TestImportDirectoryScansMarkersAndWritesCatalogs(t *testing.T) {
	source := t.TempDir()
	library := t.TempDir()
	writeTypedLibraryMarker(t, filepath.Join(source, "vendor", "azure", "SKILL.md"), "# azure\n")
	writeTypedLibraryMarker(t, filepath.Join(source, "shortcuts", "claude", ".claude-plugin", "plugin.json"), `{"name":"shortcuts","description":"Shortcuts plugin"}`)
	writeTypedLibraryMarker(t, filepath.Join(source, "tools", "local-db", "config.json"), `{"transport":"stdio","command":"sqlite-mcp","args":["--db","dev.db"],"default_enabled":false}`)
	writeTypedLibraryMarker(t, filepath.Join(source, "guidance", "python-rules", "INSTRUCTION.md"), "Use typing\n")
	writeTypedLibraryMarker(t, filepath.Join(source, "notes", "scratch.md"), "ignore me\n")

	err := ImportDirectory(ImportDirectoryOptions{
		LibraryPath: library,
		Path:        source,
	})

	requireNoError(t, err)
	wantNames := map[LibraryType]string{
		LibraryTypeSkill:       "vendor/azure",
		LibraryTypePlugin:      "shortcuts/claude",
		LibraryTypeMCP:         "tools/local-db",
		LibraryTypeInstruction: "guidance/python-rules",
	}
	for _, typ := range []LibraryType{LibraryTypeSkill, LibraryTypePlugin, LibraryTypeMCP, LibraryTypeInstruction} {
		entries, loadErr := LoadCatalog(library, typ)
		requireNoError(t, loadErr)
		if len(entries) != 1 || entries[0].Name != wantNames[typ] {
			t.Fatalf("%s catalog = %#v, want one %q entry", typ, entries, wantNames[typ])
		}
		if typ == LibraryTypeMCP && (entries[0].DefaultEnabled == nil || *entries[0].DefaultEnabled) {
			t.Fatal("directory import lost false default")
		}
	}
	if _, err := os.Stat(filepath.Join(library, "notes", "scratch.md")); !os.IsNotExist(err) {
		t.Fatalf("unrecognized content copied; err = %v", err)
	}
}

func TestImportDirectoryLocksOnlyLibraryAndUsesCanonicalIdentity(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source")
	writeTypedLibraryMarker(t, filepath.Join(source, "SKILL.md"), "# source\n")
	library := t.TempDir()
	requireNoError(t, ImportDirectory(ImportDirectoryOptions{LibraryPath: library, Path: source}))
	assertPathMissing(t, filepath.Join(source, lockFileName))

	marker := filepath.Join(library, "skills", "source", "SKILL.md")
	before := readFile(t, marker)
	alias := filepath.Join(library, "skills", "..")
	requireNoError(t, ImportDirectory(ImportDirectoryOptions{LibraryPath: library, Path: alias}))
	requireEqual(t, before, readFile(t, marker))
}

func writeTypedLibraryMarker(t *testing.T, path string, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll(%s) error = %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("WriteFile(%s) error = %v", path, err)
	}
}
