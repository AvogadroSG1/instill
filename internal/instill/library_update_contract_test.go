package instill

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// RED contracts for instill-ahq.8: review-gated library update.
//
// Pinned exported seams (Main-authored; implementers must not edit this file):
//
//	UpdateOptions{Ref string; DryRun, Yes, AcceptMove bool}
//	ConfirmUpdate func(summary string) (bool, error)
//	UpdateRemoteSkillWithOptions(ctx, root, name string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate) error
//	UpdateRemotePluginWithOptions(ctx, root, name string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate) error
//	UpdateSkillRepo(ctx, root, name string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate) error
//	UpdatePluginMarketplaceWithOptions(ctx, root, name string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate) error
//	UpdateAllLibrary(ctx, root string, runner CommandRunner, options UpdateOptions, confirm ConfirmUpdate) error
//
// Gating: when the resolved pin would change, confirm is called with the
// diff-review summary. confirm == nil means no confirmation mechanism is
// available: the update fails cleanly without mutating. DryRun renders the
// summary and never mutates. When the pin is unchanged, confirm is not called.
// CLI mapping: TTY prompts "Update Library pin? [y/N]"; non-TTY requires
// --yes (which supplies an always-true confirm); --dry-run renders read-only.
//
// Diff-review summary must contain, for single entries: old and new 40-char
// SHAs, commit count and subjects between old and new SHA, and changed files
// under the package subpath (or repo scope for root packages). For atomic
// sources it must additionally list added, removed, and subpath-moved
// entries explicitly.
//
// The fake runners below answer only the commands the implementation is
// allowed to use: ls-remote variants, init/remote add/fetch, ls-tree,
// cat-file/show, rev-list (commit count), log (subjects), diff --name-only
// (changed files), checkout (marketplace staging), and rev-parse (HEAD).
// Any other command fails the test.

const (
	ahq8OldSHA = "1111111111111111111111111111111111111111"
	ahq8NewSHA = "2222222222222222222222222222222222222222"
)

func ahq8SkillMD(description string) string {
	return "---\nname: placeholder\ndescription: " + description + "\n---\n# skill\n"
}

func ahq8WriteCatalog(t *testing.T, root string, typ LibraryType, entries []CatalogEntry) {
	t.Helper()
	if err := WriteCatalog(root, typ, entries); err != nil {
		t.Fatalf("WriteCatalog(%s) error = %v", typ, err)
	}
}

func ahq8Load(t *testing.T, root string, typ LibraryType) []CatalogEntry {
	t.Helper()
	entries, err := LoadCatalog(root, typ)
	if err != nil {
		t.Fatalf("LoadCatalog(%s) error = %v", typ, err)
	}
	return entries
}

func ahq8EntryByName(t *testing.T, entries []CatalogEntry, name string) CatalogEntry {
	t.Helper()
	for _, entry := range entries {
		if entry.Name == name {
			return entry
		}
	}
	t.Fatalf("entry %q not found in %+v", name, entries)
	return CatalogEntry{}
}

func ahq8CatalogBytes(t *testing.T, root string, typ LibraryType) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, string(typ), "catalog.csv"))
	if err != nil {
		t.Fatalf("read %s catalog: %v", typ, err)
	}
	return data
}

// ahq8GitRunner fakes a repository whose HEAD moved from oldSHA to newSHA.
// files maps repo-relative paths to contents at newSHA; oldFiles maps paths
// to contents at oldSHA. logSubjects are the commit subjects between the
// SHAs; changedFiles are the files changed under the package scope.
func ahq8GitRunner(t *testing.T, url, oldSHA, newSHA string, files, oldFiles map[string]string, logSubjects, changedFiles []string) CommandRunner {
	t.Helper()
	return func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "git ls-remote --symref "+url+" HEAD":
			return []byte("ref: refs/heads/main\tHEAD\n" + newSHA + "\tHEAD\n"), nil
		case command == "git ls-remote "+url:
			return []byte(newSHA + "\trefs/heads/main\n" + oldSHA + "\trefs/heads/old\n"), nil
		case strings.Contains(command, " init "),
			strings.Contains(command, " remote add origin "),
			strings.HasSuffix(command, " fetch --depth 1 origin "+newSHA),
			strings.HasSuffix(command, " fetch --depth 1 origin "+oldSHA):
			return nil, nil
		case strings.Contains(command, " merge-base --is-ancestor "):
			return nil, nil
		case strings.Contains(command, " fetch --deepen "):
			return nil, nil
		case strings.Contains(command, " rev-list --count "):
			return []byte("2\n"), nil
		case strings.Contains(command, " log --format="):
			return []byte(strings.Join(logSubjects, "\n") + "\n"), nil
		case strings.Contains(command, " diff --name-status -M "):
			return []byte(""), nil
		case strings.Contains(command, " diff --name-only "):
			return []byte(strings.Join(changedFiles, "\n") + "\n"), nil
		case strings.Contains(command, " rev-parse HEAD"):
			return []byte(newSHA + "\n"), nil
		case strings.HasPrefix(command, "git -C ") && strings.Contains(command, " ls-tree -r --name-only "):
			sha := ahq8CommandSHA(command)
			source := files
			if sha == oldSHA {
				source = oldFiles
			}
			var names []string
			for name := range source {
				names = append(names, name)
			}
			sortStrings(names)
			return []byte(strings.Join(names, "\n") + "\n"), nil
		case strings.Contains(command, " ls-tree ") && strings.Contains(command, " -- "):
			// Exact-path probe: answer only when the file exists at the
			// requested SHA.
			parts := strings.Fields(command)
			sha, file := parts[len(parts)-2], parts[len(parts)-1]
			source := files
			if sha == oldSHA {
				source = oldFiles
			}
			if _, ok := source[file]; ok {
				return []byte("100644 blob abc\t" + file + "\n"), nil
			}
			return nil, nil
		case strings.Contains(command, " cat-file -s "):
			parts := strings.Fields(command)
			// cat-file -s <sha>:<file>
			loc := parts[len(parts)-1]
			sha, file, _ := strings.Cut(loc, ":")
			source := files
			if sha == oldSHA {
				source = oldFiles
			}
			if content, ok := source[file]; ok {
				return []byte(strconv.Itoa(len(content)) + "\n"), nil
			}
			return nil, nil
		case strings.Contains(command, " show "):
			parts := strings.Fields(command)
			loc := parts[len(parts)-1]
			sha, file, _ := strings.Cut(loc, ":")
			source := files
			if sha == oldSHA {
				source = oldFiles
			}
			if content, ok := source[file]; ok {
				return []byte(content), nil
			}
			return nil, nil
		default:
			t.Fatalf("unexpected command: %s", command)
			return nil, nil
		}
	}
}

func ahq8CommandSHA(command string) string {
	for _, field := range strings.Fields(command) {
		if len(field) == 40 && strings.Trim(field, "0123456789abcdef") == "" {
			return field
		}
	}
	return ""
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// ahq8Confirm records confirmations and answers from the given queue.
type ahq8Confirm struct {
	answers   []bool
	summaries []string
}

func (c *ahq8Confirm) confirm(summary string) (bool, error) {
	c.summaries = append(c.summaries, summary)
	if len(c.answers) == 0 {
		return false, nil
	}
	answer := c.answers[0]
	c.answers = c.answers[1:]
	return answer, nil
}

func TestContractLibraryUpdateSingleSkillGatedByConfirm(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/skills.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{{
		Name: "docker", Category: "devops", Path: "docker", Source: "git",
		Repository: url, Ref: ahq8OldSHA, Description: "Docker skill",
	}})
	runner := ahq8GitRunner(t, url, ahq8OldSHA, ahq8NewSHA,
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"fix docker docs", "add docker compose"}, []string{"docker/SKILL.md"})

	confirm := &ahq8Confirm{answers: []bool{true}}
	if err := UpdateRemoteSkillWithOptions(context.Background(), root, "docker", runner, UpdateOptions{}, confirm.confirm); err != nil {
		t.Fatalf("UpdateRemoteSkillWithOptions error = %v", err)
	}
	if len(confirm.summaries) != 1 {
		t.Fatalf("confirm calls = %d, want 1", len(confirm.summaries))
	}
	summary := confirm.summaries[0]
	for _, want := range []string{ahq8OldSHA, ahq8NewSHA, "fix docker docs", "add docker compose", "docker/SKILL.md"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing %q:\n%s", want, summary)
		}
	}
	entry := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypeSkill), "docker")
	if entry.Ref != ahq8NewSHA {
		t.Fatalf("Ref = %q, want %q", entry.Ref, ahq8NewSHA)
	}
	if entry.Description != "Docker skill" {
		t.Fatalf("Description = %q, want curated description preserved", entry.Description)
	}
}

func TestContractLibraryUpdateSingleSkillDeclinedLeavesCatalogUntouched(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/skills.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{{
		Name: "docker", Category: "devops", Path: "docker", Source: "git",
		Repository: url, Ref: ahq8OldSHA, Description: "Docker skill",
	}})
	before := ahq8CatalogBytes(t, root, LibraryTypeSkill)
	runner := ahq8GitRunner(t, url, ahq8OldSHA, ahq8NewSHA,
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"fix docker docs"}, []string{"docker/SKILL.md"})

	confirm := &ahq8Confirm{answers: []bool{false}}
	if err := UpdateRemoteSkillWithOptions(context.Background(), root, "docker", runner, UpdateOptions{}, confirm.confirm); err != nil {
		t.Fatalf("UpdateRemoteSkillWithOptions error = %v, want nil on decline", err)
	}
	if !bytes.Equal(before, ahq8CatalogBytes(t, root, LibraryTypeSkill)) {
		t.Fatal("catalog mutated after declined update")
	}
}

func TestContractLibraryUpdateWithoutConfirmFailsCleanly(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/skills.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{{
		Name: "docker", Category: "devops", Path: "docker", Source: "git",
		Repository: url, Ref: ahq8OldSHA, Description: "Docker skill",
	}})
	before := ahq8CatalogBytes(t, root, LibraryTypeSkill)
	runner := ahq8GitRunner(t, url, ahq8OldSHA, ahq8NewSHA,
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"fix docker docs"}, []string{"docker/SKILL.md"})

	if err := UpdateRemoteSkillWithOptions(context.Background(), root, "docker", runner, UpdateOptions{}, nil); err == nil {
		t.Fatal("UpdateRemoteSkillWithOptions error = nil, want failure without confirmation mechanism")
	}
	if !bytes.Equal(before, ahq8CatalogBytes(t, root, LibraryTypeSkill)) {
		t.Fatal("catalog mutated without confirmation")
	}
}

func TestContractLibraryUpdateDryRunRendersWithoutMutating(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/skills.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{{
		Name: "docker", Category: "devops", Path: "docker", Source: "git",
		Repository: url, Ref: ahq8OldSHA, Description: "Docker skill",
	}})
	before := ahq8CatalogBytes(t, root, LibraryTypeSkill)
	runner := ahq8GitRunner(t, url, ahq8OldSHA, ahq8NewSHA,
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"fix docker docs"}, []string{"docker/SKILL.md"})

	confirm := &ahq8Confirm{answers: []bool{true}}
	if err := UpdateRemoteSkillWithOptions(context.Background(), root, "docker", runner, UpdateOptions{DryRun: true}, confirm.confirm); err != nil {
		t.Fatalf("dry-run error = %v", err)
	}
	if len(confirm.summaries) != 1 || !strings.Contains(confirm.summaries[0], ahq8NewSHA) {
		t.Fatalf("dry-run summaries = %v, want one summary with new SHA", confirm.summaries)
	}
	if !bytes.Equal(before, ahq8CatalogBytes(t, root, LibraryTypeSkill)) {
		t.Fatal("catalog mutated during dry-run")
	}
}

func TestContractLibraryUpdateUnchangedPinSkipsConfirm(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/skills.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{{
		Name: "docker", Category: "devops", Path: "docker", Source: "git",
		Repository: url, Ref: ahq8NewSHA, Description: "Docker skill",
	}})
	runner := ahq8GitRunner(t, url, ahq8OldSHA, ahq8NewSHA,
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"fix docker docs"}, []string{"docker/SKILL.md"})

	confirm := &ahq8Confirm{answers: []bool{true}}
	if err := UpdateRemoteSkillWithOptions(context.Background(), root, "docker", runner, UpdateOptions{}, confirm.confirm); err != nil {
		t.Fatalf("UpdateRemoteSkillWithOptions error = %v", err)
	}
	if len(confirm.summaries) != 0 {
		t.Fatalf("confirm called %d times for unchanged pin, want 0", len(confirm.summaries))
	}
}

func TestContractLibraryUpdateFixedSHAStaysPinnedWithoutRef(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/skills.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{{
		Name: "docker", Category: "devops", Path: "docker", Source: "git",
		Repository: url, Ref: ahq8OldSHA, Description: "Docker skill", RefTracking: "fixed",
	}})
	runner := ahq8GitRunner(t, url, ahq8OldSHA, ahq8NewSHA,
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"fix docker docs"}, []string{"docker/SKILL.md"})

	confirm := &ahq8Confirm{answers: []bool{true}}
	if err := UpdateRemoteSkillWithOptions(context.Background(), root, "docker", runner, UpdateOptions{}, confirm.confirm); err != nil {
		t.Fatalf("UpdateRemoteSkillWithOptions error = %v", err)
	}
	if len(confirm.summaries) != 0 {
		t.Fatalf("confirm called for fixed pin without --ref, want 0")
	}
	if entry := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypeSkill), "docker"); entry.Ref != ahq8OldSHA {
		t.Fatalf("Ref = %q, want fixed pin %q", entry.Ref, ahq8OldSHA)
	}
}

func TestContractLibraryUpdateSingleSkillRepoMemberRefused(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/ai_support.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{{
		Name: "ai_support/devops/docker", Category: "devops", Path: "skills/devops/docker",
		Source: "git", Repository: url, Ref: ahq8OldSHA, Description: "Docker skill",
	}})
	before := ahq8CatalogBytes(t, root, LibraryTypeSkill)
	runner := ahq8GitRunner(t, url, ahq8OldSHA, ahq8NewSHA,
		map[string]string{"skills/devops/docker/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"skills/devops/docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"fix docker docs"}, []string{"skills/devops/docker/SKILL.md"})

	err := UpdateRemoteSkillWithOptions(context.Background(), root, "ai_support/devops/docker", runner, UpdateOptions{}, (&ahq8Confirm{answers: []bool{true}}).confirm)
	if err == nil {
		t.Fatal("UpdateRemoteSkillWithOptions error = nil, want refusal for skill-repo member")
	}
	if !strings.Contains(err.Error(), "skill-repo") {
		t.Fatalf("error = %q, want pointer to skill-repo update", err)
	}
	if !bytes.Equal(before, ahq8CatalogBytes(t, root, LibraryTypeSkill)) {
		t.Fatal("catalog mutated by refused single-member update")
	}
}

func TestContractLibraryUpdateSkillRepoAtomicSharedSHA(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/ai_support.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{
		{Name: "ai_support/devops/docker", Category: "devops", Path: "skills/devops/docker", Source: "git", Repository: url, Ref: ahq8OldSHA, Description: "Docker skill"},
		{Name: "ai_support/devops/k8s", Category: "devops", Path: "skills/devops/k8s", Source: "git", Repository: url, Ref: ahq8OldSHA, Description: "K8s skill"},
	})
	runner := ahq8GitRunner(t, url, ahq8OldSHA, ahq8NewSHA,
		map[string]string{
			"skills/devops/docker/SKILL.md":    ahq8SkillMD("Docker skill v2"),
			"skills/devops/k8s/SKILL.md":       ahq8SkillMD("K8s skill v2"),
			"skills/devops/terraform/SKILL.md": ahq8SkillMD("Terraform skill"),
		},
		map[string]string{
			"skills/devops/docker/SKILL.md": ahq8SkillMD("Docker skill"),
			"skills/devops/k8s/SKILL.md":    ahq8SkillMD("K8s skill"),
		},
		[]string{"add terraform"}, []string{"skills/devops/terraform/SKILL.md", "skills/devops/docker/SKILL.md"})

	confirm := &ahq8Confirm{answers: []bool{true}}
	if err := UpdateSkillRepo(context.Background(), root, "ai_support", runner, UpdateOptions{}, confirm.confirm); err != nil {
		t.Fatalf("UpdateSkillRepo error = %v", err)
	}
	if len(confirm.summaries) != 1 {
		t.Fatalf("confirm calls = %d, want 1 atomic confirmation", len(confirm.summaries))
	}
	summary := confirm.summaries[0]
	for _, want := range []string{ahq8OldSHA, ahq8NewSHA, "skills/devops/terraform"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing %q:\n%s", want, summary)
		}
	}
	entries := ahq8Load(t, root, LibraryTypeSkill)
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3 (added terraform)", len(entries))
	}
	for _, entry := range entries {
		if entry.Ref != ahq8NewSHA {
			t.Fatalf("entry %s Ref = %q, want shared new SHA %q", entry.Name, entry.Ref, ahq8NewSHA)
		}
	}
	if entry := ahq8EntryByName(t, entries, "ai_support/devops/docker"); entry.Description != "Docker skill" {
		t.Fatalf("Description = %q, want curated description preserved", entry.Description)
	}
}

func TestContractLibraryUpdateSkillRepoDeclinedLeavesCatalogUntouched(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/ai_support.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{
		{Name: "ai_support/devops/docker", Category: "devops", Path: "skills/devops/docker", Source: "git", Repository: url, Ref: ahq8OldSHA, Description: "Docker skill"},
	})
	before := ahq8CatalogBytes(t, root, LibraryTypeSkill)
	runner := ahq8GitRunner(t, url, ahq8OldSHA, ahq8NewSHA,
		map[string]string{"skills/devops/docker/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"skills/devops/docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"fix docker docs"}, []string{"skills/devops/docker/SKILL.md"})

	confirm := &ahq8Confirm{answers: []bool{false}}
	if err := UpdateSkillRepo(context.Background(), root, "ai_support", runner, UpdateOptions{}, confirm.confirm); err != nil {
		t.Fatalf("UpdateSkillRepo error = %v, want nil on decline", err)
	}
	if !bytes.Equal(before, ahq8CatalogBytes(t, root, LibraryTypeSkill)) {
		t.Fatal("catalog mutated after declined skill-repo update")
	}
}

func TestContractLibraryUpdateAllRefreshesEligibleSources(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/skills.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{
		{Name: "docker", Category: "devops", Path: "docker", Source: "git", Repository: url, Ref: ahq8OldSHA, Description: "Docker skill"},
		{Name: "local-only", Category: "devops", Path: "local-only", Source: "local", Description: "Local skill"},
	})
	runner := ahq8GitRunner(t, url, ahq8OldSHA, ahq8NewSHA,
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"fix docker docs"}, []string{"docker/SKILL.md"})

	confirm := &ahq8Confirm{answers: []bool{true}}
	if err := UpdateAllLibrary(context.Background(), root, runner, UpdateOptions{}, confirm.confirm); err != nil {
		t.Fatalf("UpdateAllLibrary error = %v", err)
	}
	if len(confirm.summaries) != 1 {
		t.Fatalf("confirm calls = %d, want 1 (only the remote entry)", len(confirm.summaries))
	}
	entries := ahq8Load(t, root, LibraryTypeSkill)
	if entry := ahq8EntryByName(t, entries, "docker"); entry.Ref != ahq8NewSHA {
		t.Fatalf("docker Ref = %q, want %q", entry.Ref, ahq8NewSHA)
	}
	if entry := ahq8EntryByName(t, entries, "local-only"); entry.Ref != "" {
		t.Fatalf("local-only Ref = %q, want untouched", entry.Ref)
	}
}

func TestContractLibraryUpdateSingleEntryMoveFailsClosed(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/skills.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{{
		Name: "docker", Category: "devops", Path: "docker", Source: "git",
		Repository: url, Ref: ahq8OldSHA, Description: "Docker skill",
	}})
	before := ahq8CatalogBytes(t, root, LibraryTypeSkill)
	// The tracked subpath "docker" disappears at the new SHA; the skill
	// reappears under "docker-ng".
	runner := ahq8GitRunner(t, url, ahq8OldSHA, ahq8NewSHA,
		map[string]string{"docker-ng/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"move docker"}, []string{"docker-ng/SKILL.md"})

	confirm := &ahq8Confirm{answers: []bool{true}}
	err := UpdateRemoteSkillWithOptions(context.Background(), root, "docker", runner, UpdateOptions{}, confirm.confirm)
	if err == nil {
		t.Fatal("UpdateRemoteSkillWithOptions error = nil, want fail-closed on subpath move")
	}
	if !strings.Contains(err.Error(), "accept-move") {
		t.Fatalf("error = %q, want --accept-move pointer", err)
	}
	if !bytes.Equal(before, ahq8CatalogBytes(t, root, LibraryTypeSkill)) {
		t.Fatal("catalog mutated on failed move handling")
	}
}

func TestContractLibraryUpdateSingleEntryMoveAcceptedWithFlag(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/skills.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{{
		Name: "docker", Category: "devops", Path: "docker", Source: "git",
		Repository: url, Ref: ahq8OldSHA, Description: "Docker skill",
	}})
	runner := ahq8GitRunner(t, url, ahq8OldSHA, ahq8NewSHA,
		map[string]string{"docker-ng/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"move docker"}, []string{"docker-ng/SKILL.md"})

	confirm := &ahq8Confirm{answers: []bool{true}}
	if err := UpdateRemoteSkillWithOptions(context.Background(), root, "docker", runner, UpdateOptions{AcceptMove: true}, confirm.confirm); err != nil {
		t.Fatalf("UpdateRemoteSkillWithOptions error = %v", err)
	}
	entry := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypeSkill), "docker")
	if entry.Path != "docker-ng" || entry.Ref != ahq8NewSHA {
		t.Fatalf("entry = %+v, want Path docker-ng at new SHA", entry)
	}
	if entry.Description != "Docker skill" {
		t.Fatalf("Description = %q, want curated description preserved", entry.Description)
	}
}

func TestContractLibraryUpdatePersistsTrackingOnlyChange(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/skills.git"
	// Same SHA and Path, but the stored tracking is legacy "branch"
	// while an explicit --ref main resolves as branch:main. The
	// update must persist the tracking change instead of early-returning.
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{{
		Name: "docker", Category: "devops", Path: "docker", Source: "git",
		Repository: url, Ref: ahq8NewSHA, RefTracking: "branch", Description: "Docker skill",
	}})
	runner := ahq8GitRunner(t, url, ahq8OldSHA, ahq8NewSHA,
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"fix docker docs"}, []string{"docker/SKILL.md"})
	confirm := &ahq8Confirm{answers: []bool{true}}
	if err := UpdateRemoteSkillWithOptions(context.Background(), root, "docker", runner, UpdateOptions{Ref: "main"}, confirm.confirm); err != nil {
		t.Fatalf("UpdateRemoteSkillWithOptions error = %v", err)
	}
	entry := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypeSkill), "docker")
	if entry.RefTracking != "branch:main" {
		t.Fatalf("RefTracking = %q, want branch:main", entry.RefTracking)
	}
}
