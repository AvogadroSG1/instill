package instill

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fixOldSHA/fixNewSHA are the pins the fix tests move between. They are
// distinct from the contract fake's SHAs so a regression in one fake
// cannot silently satisfy the other.
const (
	fixOldSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fixNewSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// fixGitRunner answers git invocations against a fake remote whose HEAD is
// newSHA. It tracks fetch order: a rev-list/log/diff oldSHA..newSHA query
// that runs before oldSHA has been fetched fails the test, so a passing
// test proves the implementation fetched both endpoints first.
func fixGitRunner(t *testing.T, url, oldSHA, newSHA string, files, oldFiles map[string]string, logSubjects, changedFiles []string) CommandRunner {
	t.Helper()
	var fetchedOld, fetchedNew bool
	requireFetched := func(command string) {
		if !fetchedOld || !fetchedNew {
			t.Errorf("range query %q ran before both endpoints were fetched (old=%v new=%v)", command, fetchedOld, fetchedNew)
		}
	}
	return func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "git ls-remote --symref "+url+" HEAD":
			return []byte("ref: refs/heads/main\tHEAD\n" + newSHA + "\tHEAD\n"), nil
		case command == "git ls-remote "+url:
			return []byte(newSHA + "\trefs/heads/main\n" + oldSHA + "\trefs/heads/old\n"), nil
		case strings.Contains(command, " init "),
			strings.Contains(command, " remote add origin "):
			return nil, nil
		case strings.HasSuffix(command, " fetch --depth 1 origin "+newSHA):
			fetchedNew = true
			return nil, nil
		case strings.HasSuffix(command, " fetch --depth 1 origin "+oldSHA):
			fetchedOld = true
			return nil, nil
		case strings.Contains(command, " merge-base --is-ancestor "):
			return nil, nil
		case strings.Contains(command, " fetch --deepen "):
			return nil, nil
		case strings.Contains(command, " rev-list --count "):
			requireFetched(command)
			return []byte("2\n"), nil
		case strings.Contains(command, " log --format="):
			requireFetched(command)
			return []byte(strings.Join(logSubjects, "\n") + "\n"), nil
		case strings.Contains(command, " diff --name-status -M "):
			requireFetched(command)
			return []byte(""), nil
		case strings.Contains(command, " diff --name-only "):
			requireFetched(command)
			return []byte(strings.Join(changedFiles, "\n") + "\n"), nil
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
			loc := parts[len(parts)-1]
			sha, file, _ := strings.Cut(loc, ":")
			source := files
			if sha == oldSHA {
				source = oldFiles
			}
			if content, ok := source[file]; ok {
				return []byte(itoa(len(content)) + "\n"), nil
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

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// TestFixDiffReviewFetchesBothSHAs proves the diff-review path fetches the
// old SHA before running rev-list/log/diff: the runner fails the test if
// the old SHA is fetched only after a range query, or if a range query
// runs without the old SHA having been fetched at all.
func TestFixDiffReviewFetchesBothSHAs(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/skills.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{{
		Name: "docker", Category: "devops", Path: "docker", Source: "git",
		Repository: url, Ref: fixOldSHA, Description: "Docker skill",
	}})
	runner := fixGitRunner(t, url, fixOldSHA, fixNewSHA,
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"fix docker docs"}, []string{"docker/SKILL.md"})

	confirm := &ahq8Confirm{answers: []bool{true}}
	if err := UpdateRemoteSkillWithOptions(context.Background(), root, "docker", runner, UpdateOptions{}, confirm.confirm); err != nil {
		t.Fatalf("UpdateRemoteSkillWithOptions error = %v", err)
	}
	if len(confirm.summaries) != 1 {
		t.Fatalf("confirm calls = %d, want 1", len(confirm.summaries))
	}
	if !strings.Contains(confirm.summaries[0], "fix docker docs") {
		t.Fatalf("summary missing commit subject:\n%s", confirm.summaries[0])
	}
	if entry := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypeSkill), "docker"); entry.Ref != fixNewSHA {
		t.Fatalf("Ref = %q, want %q", entry.Ref, fixNewSHA)
	}
}

// TestFixRealGitSkillUpdateFetchesBothSHAs exercises a pin change against
// a real local bare repository with the real exec runner: the shallow
// fetch of only the new SHA would make rev-list old..new fail on real git,
// so success proves both endpoints are fetched before diffing. A local
// git:// daemon is required; the test skips when none is reachable.
func TestFixRealGitSkillUpdateFetchesBothSHAs(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	base := t.TempDir()
	bare := filepath.Join(base, "skills.git")
	work := filepath.Join(base, "work")
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(base, "init", "--bare", bare)
	run(base, "--git-dir="+bare, "symbolic-ref", "HEAD", "refs/heads/main")
	run(base, "init", work)
	run(work, "remote", "add", "origin", bare)
	run(work, "symbolic-ref", "HEAD", "refs/heads/main")
	writeFile := func(rel, content string) {
		t.Helper()
		path := filepath.Join(work, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("SKILL.md", "---\nname: docker\ndescription: Docker skill\n---\n# docker\n")
	run(work, "add", ".")
	run(work, "commit", "-m", "initial docker skill")
	run(work, "push", "origin", "main")
	oldSHA := run(work, "rev-parse", "HEAD")

	writeFile("SKILL.md", "---\nname: docker\ndescription: Docker skill v2\n---\n# docker\n")
	run(work, "commit", "-am", "fix docker docs")
	run(work, "push", "origin", "main")
	newSHA := run(work, "rev-parse", "HEAD")

	// Sanity: the bare repo must have both commits before serving.
	if out, err := exec.Command("git", "--git-dir="+bare, "rev-parse", "HEAD").CombinedOutput(); err != nil || !strings.Contains(string(out), newSHA) {
		t.Skipf("bare repo not populated: err=%v out=%q want %s", err, string(out), newSHA)
	}

	// Pick a free port first so parallel test runs don't collide on a fixed
	// port and silently skip the only real-git both-SHA coverage.
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("cannot probe a free port: " + err.Error())
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close() //nolint:errcheck // best-effort release of the probe port
	// Serve the bare repo over git:// so parseGitRepository accepts the
	// transport; skip cleanly when no daemon is available.
	pidFile := filepath.Join(base, "git-daemon.pid")
	daemon := exec.Command("git", "daemon", "--base-path="+base, "--export-all", "--reuseaddr", "--listen=127.0.0.1", "--port="+strconv.Itoa(port), "--pid-file="+pidFile)
	daemon.Dir = base
	daemon.Env = os.Environ()
	if err := daemon.Start(); err != nil {
		t.Skip("cannot start git daemon: " + err.Error())
	}
	t.Cleanup(func() {
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
				killTestDaemon(pid)
			}
		}
		_ = daemon.Process.Kill() //nolint:errcheck // best-effort cleanup
		_ = daemon.Wait()         //nolint:errcheck // reap the daemon process
	})
	repoURL := "git://127.0.0.1:" + strconv.Itoa(port) + "/skills.git"
	deadline := time.Now().Add(5 * time.Second)
	var lastOut []byte
	var lastErr error
	for {
		lastOut, lastErr = exec.Command("git", "ls-remote", repoURL, "HEAD").CombinedOutput()
		if lastErr == nil && strings.Contains(string(lastOut), newSHA) {
			break
		}
		if time.Now().After(deadline) {
			t.Skipf("git daemon not reachable on %s: ls-remote err=%v out=%q want %s", repoURL, lastErr, string(lastOut), newSHA)
		}
		time.Sleep(100 * time.Millisecond)
	}

	root := t.TempDir()
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{{
		Name: "skills", Category: "devops", Path: ".", Source: "git",
		Repository: repoURL, Ref: oldSHA, Description: "Docker skill",
	}})
	confirm := &ahq8Confirm{answers: []bool{true}}
	if err := UpdateRemoteSkillWithOptions(context.Background(), root, "skills", defaultCommandRunner, UpdateOptions{}, confirm.confirm); err != nil {
		t.Fatalf("UpdateRemoteSkillWithOptions error = %v", err)
	}
	if len(confirm.summaries) != 1 {
		t.Fatalf("confirm calls = %d, want 1", len(confirm.summaries))
	}
	if !strings.Contains(confirm.summaries[0], "fix docker docs") {
		t.Fatalf("summary missing commit subject:\n%s", confirm.summaries[0])
	}
	entry := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypeSkill), "skills")
	if entry.Ref != newSHA {
		t.Fatalf("Ref = %q, want %q", entry.Ref, newSHA)
	}
}

// TestFixRefTrackingForTagsAndBranches pins the tag-vs-branch detection:
// a ref resolving under refs/tags/ records "fixed", a branch records
// "branch:<name>", and a 40-char SHA records "fixed" without any lookup.
// A branch wins over a same-named tag.
func TestFixRefTrackingForTagsAndBranches(t *testing.T) {
	url := "https://github.com/owner/skills.git"
	output := "3333333333333333333333333333333333333333\trefs/heads/main\n" +
		"4444444444444444444444444444444444444444\trefs/tags/v1.2.3\n" +
		"5555555555555555555555555555555555555555\trefs/tags/v1.2.3^{}\n" +
		"6666666666666666666666666666666666666666\trefs/heads/release\n" +
		"7777777777777777777777777777777777777777\trefs/tags/release\n"
	if _, got, err := resolveRefWithTracking(output, "v1.2.3", url, false); err != nil || got != "fixed" {
		t.Fatalf("resolveRefWithTracking(v1.2.3) = %q, %v; want fixed", got, err)
	}
	if _, got, err := resolveRefWithTracking(output, "main", url, false); err != nil || got != "branch:main" {
		t.Fatalf("resolveRefWithTracking(main) = %q, %v; want branch:main", got, err)
	}
	if _, got, err := resolveRefWithTracking(output, "release", url, false); err != nil || got != "branch:release" {
		t.Fatalf("resolveRefWithTracking(release) = %q, %v; want branch:release", got, err)
	}
	if _, got, err := resolveRefWithTracking(output, "release", url, true); err != nil || got != "branch:release" {
		t.Fatalf("resolveRefWithTracking(release, branchOnly) = %q, %v; want branch:release", got, err)
	}
	if _, _, err := resolveRefWithTracking(output, "v1.2.3", url, true); err == nil {
		t.Fatalf("resolveRefWithTracking(v1.2.3, branchOnly) expected error, got nil")
	}
}

// TestFixSkillRepoUpdatePreservesCuratedCategory proves a curated Category
// survives a skill-repo update even when discovery would assign a
// different one.
func TestFixSkillRepoUpdatePreservesCuratedCategory(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/ai_support.git"
	ahq8WriteCatalog(t, root, LibraryTypeSkill, []CatalogEntry{
		{Name: "ai_support/devops/docker", Category: "curated", Path: "skills/devops/docker", Source: "git", Repository: url, Ref: fixOldSHA, Description: "Docker skill"},
	})
	runner := ahq8GitRunner(t, url, fixOldSHA, fixNewSHA,
		map[string]string{"skills/devops/docker/SKILL.md": ahq8SkillMD("Docker skill v2")},
		map[string]string{"skills/devops/docker/SKILL.md": ahq8SkillMD("Docker skill")},
		[]string{"fix docker docs"}, []string{"skills/devops/docker/SKILL.md"})

	confirm := &ahq8Confirm{answers: []bool{true}}
	if err := UpdateSkillRepo(context.Background(), root, "ai_support", runner, UpdateOptions{}, confirm.confirm); err != nil {
		t.Fatalf("UpdateSkillRepo error = %v", err)
	}
	entry := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypeSkill), "ai_support/devops/docker")
	if entry.Category != "curated" {
		t.Fatalf("Category = %q, want curated preserved", entry.Category)
	}
	if entry.Ref != fixNewSHA {
		t.Fatalf("Ref = %q, want %q", entry.Ref, fixNewSHA)
	}
}

// TestFixAtomicSummaryFlagsBundledChanges proves the atomic summary flags
// bundled MCP/hook/script changes the same way the single-entry summary
// does.
func TestFixAtomicSummaryFlagsBundledChanges(t *testing.T) {
	summary := atomicSummary("skill-repo", "ai_support", fixOldSHA, fixNewSHA, 1,
		[]string{"update hooks"}, []string{"skills/devops/docker/SKILL.md", "skills/devops/docker/hooks/pre.sh", "skills/devops/docker/mcp.json"},
		nil, nil, nil)
	if !strings.Contains(summary, "bundled MCP configs, hooks, or scripts changed:") {
		t.Fatalf("summary missing bundled-change flag:\n%s", summary)
	}
	if !strings.Contains(summary, "  - skills/devops/docker/hooks/pre.sh") {
		t.Fatalf("summary missing flagged hook:\n%s", summary)
	}
	if !strings.Contains(summary, "  - skills/devops/docker/mcp.json") {
		t.Fatalf("summary missing flagged mcp.json:\n%s", summary)
	}
}

// TestFixMarketplaceUpdateHonorsRef proves --ref reaches marketplace
// resolution: the update resolves the v1.2.3 tag SHA, not HEAD.
func TestFixMarketplaceUpdateHonorsRef(t *testing.T) {
	root := t.TempDir()
	url := "https://github.com/owner/repo.git"
	tagSHA := "6666666666666666666666666666666666666666"
	headSHA := "7777777777777777777777777777777777777777"
	files := map[string]string{
		".claude-plugin/marketplace.json":      `{"name":"mkt","plugins":[{"name":"a","source":"./plugins/a"}]}`,
		"plugins/a/.claude-plugin/plugin.json": `{"name":"a"}`,
	}
	ahq8WriteCatalog(t, root, LibraryTypePlugin, []CatalogEntry{{
		Name: "mkt/a", Category: "mkt", Path: "plugins/a", Source: "git",
		Repository: url, Ref: fixOldSHA, MarketplaceFormat: PluginMarketplaceFormatClaude,
	}})
	runner := func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case command == "git ls-remote --symref "+url+" HEAD":
			return []byte("ref: refs/heads/main\tHEAD\n" + headSHA + "\tHEAD\n"), nil
		case command == "git ls-remote "+url:
			return []byte(headSHA + "\trefs/heads/main\n" + tagSHA + "\trefs/tags/v1.2.3\n"), nil
		case strings.Contains(command, " init "),
			strings.Contains(command, " remote add origin "),
			strings.HasSuffix(command, " fetch --depth 1 origin "+tagSHA),
			strings.HasSuffix(command, " fetch --depth 1 origin "+fixOldSHA):
			return nil, nil
		case strings.HasSuffix(command, " fetch --depth 1 origin "+headSHA):
			t.Errorf("fetched HEAD %s; --ref v1.2.3 must resolve the tag instead", headSHA)
			return nil, nil
		case strings.Contains(command, " checkout --force --detach "+tagSHA):
			workTree := ""
			for _, arg := range args {
				if strings.HasPrefix(arg, "--work-tree=") {
					workTree = strings.TrimPrefix(arg, "--work-tree=")
				}
			}
			for rel, content := range files {
				path := filepath.Join(workTree, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			return nil, nil
		case strings.Contains(command, " rev-list --count "):
			return []byte("1\n"), nil
		case strings.Contains(command, " log --format="):
			return []byte("release v1.2.3\n"), nil
		case strings.Contains(command, " diff --name-status -M "):
			return []byte(""), nil
		case strings.Contains(command, " diff --name-only "):
			return []byte("plugins/a/.claude-plugin/plugin.json\n"), nil
		default:
			return nil, errUnexpectedFixCommand(command)
		}
	}

	confirm := &ahq8Confirm{answers: []bool{true}}
	if err := UpdatePluginMarketplaceWithOptions(context.Background(), root, "mkt", runner, UpdateOptions{Ref: "v1.2.3"}, confirm.confirm); err != nil {
		t.Fatalf("UpdatePluginMarketplaceWithOptions error = %v", err)
	}
	if len(confirm.summaries) != 1 {
		t.Fatalf("confirm calls = %d, want 1", len(confirm.summaries))
	}
	entry := ahq8EntryByName(t, ahq8Load(t, root, LibraryTypePlugin), "mkt/a")
	if entry.Ref != tagSHA {
		t.Fatalf("Ref = %q, want tag SHA %q", entry.Ref, tagSHA)
	}
	if entry.RefTracking != "fixed" {
		t.Fatalf("RefTracking = %q, want fixed for tag ref", entry.RefTracking)
	}
}
func errUnexpectedFixCommand(command string) error {
	return &fixUnexpectedError{command: command}
}

type fixUnexpectedError struct{ command string }

func (e *fixUnexpectedError) Error() string { return "unexpected command: " + e.command }
