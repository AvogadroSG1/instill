package instill

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var githubRepositoryPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[A-Za-z0-9._-]+$`)
var fullGitSHAPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// remoteGitTimeout is the total production deadline applied to one remote Git
// resolution (ADR 0007). It is a var, not a const, so tests can override it;
// production callers MUST NOT change it.
var remoteGitTimeout = 60 * time.Second //nolint:gochecknoglobals // ADR 0007 test override seam.

// gitCommandWaitDelay bounds how long a killed default git subprocess is
// given to exit after its context completes, so a child process holding
// inherited descriptors cannot extend the resolution bound (ADR 0007).
const gitCommandWaitDelay = 5 * time.Second

type gitSnapshot struct {
	// ctx propagates the bounded resolution deadline to every subsequent
	// invocation issued through this snapshot (ADR 0007).
	ctx      context.Context
	dir      string
	sha      string
	url      string
	runner   CommandRunner
	executor *boundedGitExecutor
	parsed   parsedGitRepository
}

// boundedGitExecutor runs git via exec.CommandContext so the bounded
// resolution deadline actually kills the subprocess, and tracks outstanding
// invocations so a caller that abandons a blocked call can still reap the
// process before removing the temporary directory it may be writing into
// (ADR 0007 implementation notes).
type boundedGitExecutor struct {
	ctx context.Context
	wg  sync.WaitGroup
}

func newBoundedGitExecutor(ctx context.Context) *boundedGitExecutor {
	return &boundedGitExecutor{ctx: ctx}
}

func (e *boundedGitExecutor) run(name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(e.ctx, name, args...) //nolint:gosec // Command name is fixed to git; args are controlled by the caller.
	cmd.WaitDelay = gitCommandWaitDelay
	return cmd.CombinedOutput()
}

// wait blocks until every invocation issued through this executor has
// returned, so cleanup does not race a subprocess still writing to disk.
func (e *boundedGitExecutor) wait() {
	e.wg.Wait()
}

// runGitBounded executes one git invocation and returns ctx.Err() as soon as
// ctx completes, even if the runner has not returned. ctx is checked before
// launching and again once the runner returns, so an already-done context
// always wins the race against a runner result that happened to be ready at
// the same instant — select chooses randomly between ready cases, so relying
// on it alone would make an already-cancelled call nondeterministically
// proceed (ADR 0007). executor, when non-nil, is the default (real
// subprocess) path; its WaitGroup is incremented here, on the caller's
// goroutine, before the worker goroutine is launched, so a concurrent
// gitSnapshot.close cannot observe a zero count and remove the directory
// before the worker has registered.
func runGitBounded(ctx context.Context, executor *boundedGitExecutor, runner CommandRunner, name string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type outcome struct {
		output []byte
		err    error
	}
	if executor != nil {
		executor.wg.Add(1)
	}
	done := make(chan outcome, 1)
	go func() {
		if executor != nil {
			defer executor.wg.Done()
		}
		output, err := runner(name, args...)
		done <- outcome{output, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case out := <-done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return out.output, out.err
	}
}

// isBoundedContextError reports whether err is (or wraps) the deadline or
// cancellation sentinel produced by a bounded remote Git operation.
func isBoundedContextError(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// classifyGitError maps a git invocation failure to its exit classification.
// Context failures are classified ExitGeneral, preserve their cause, and name
// the canonical repository url per ADR 0007; other failures keep the existing
// remote access error shape.
func classifyGitError(err error, output []byte, url string) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return newExitErrorWithCause(ExitGeneral, "error: remote git operation timed out for repository "+url, context.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) {
		return newExitErrorWithCause(ExitGeneral, "error: remote git operation cancelled for repository "+url, context.Canceled)
	}
	return remoteGitError(err, output)
}

// boundedContextError returns a classified ADR 0007 error naming url when ctx
// has already completed, or nil when the operation may proceed.
func boundedContextError(ctx context.Context, url string) error {
	if err := ctx.Err(); err != nil {
		return classifyGitError(err, nil, url)
	}
	return nil
}

// parsedGitRepository is the transport-independent identity of a repository
// reference. cloneURL preserves the user's configured transport verbatim
// (expanded to https://github.com/<owner>/<repo>.git for bare shorthand),
// while host and repoPath form the canonical identity shared by every
// transport that reaches the same repository.
type parsedGitRepository struct {
	host     string
	port     string
	repoPath string
	cloneURL string
}

func (p parsedGitRepository) hostKey() string {
	if p.port != "" {
		return p.host + ":" + p.port
	}
	return p.host
}

func parseGitRepository(input string) (parsedGitRepository, error) {
	input = strings.TrimSpace(input)
	if input == "" || strings.ContainsAny(input, " \t\r\n") {
		return parsedGitRepository{}, NewExitError(ExitGeneral, "error: repository must be a GitHub owner/repo or a Git URL")
	}
	if strings.Contains(input, "://") {
		u, err := url.Parse(input)
		if err != nil || u.Host == "" || u.Path == "" {
			return parsedGitRepository{}, NewExitError(ExitGeneral, "error: repository must be a GitHub owner/repo or a Git URL")
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "ssh", "git":
		default:
			return parsedGitRepository{}, NewExitError(ExitGeneral, "error: repository must be a GitHub owner/repo or a Git URL")
		}
		host := strings.ToLower(u.Hostname())
		if host == "" {
			return parsedGitRepository{}, NewExitError(ExitGeneral, "error: repository must be a GitHub owner/repo or a Git URL")
		}
		repoPath := strings.TrimSuffix(strings.TrimRight(u.Path, "/"), ".git")
		repoPath = strings.TrimPrefix(repoPath, "/")
		if !validGitRepoPath(repoPath) {
			return parsedGitRepository{}, NewExitError(ExitGeneral, "error: repository must be a GitHub owner/repo or a Git URL")
		}
		return parsedGitRepository{host: host, port: u.Port(), repoPath: repoPath, cloneURL: input}, nil
	}
	if idx := strings.Index(input, ":"); idx > 0 && !strings.Contains(input[:idx], "/") {
		left, right := input[:idx], input[idx+1:]
		hostPart := left
		if at := strings.LastIndex(left, "@"); at >= 0 {
			hostPart = left[at+1:]
		}
		repoPath := strings.TrimSuffix(strings.TrimRight(right, "/"), ".git")
		if hostPart == "" || !validGitRepoPath(repoPath) {
			return parsedGitRepository{}, NewExitError(ExitGeneral, "error: repository must be a GitHub owner/repo or a Git URL")
		}
		return parsedGitRepository{host: strings.ToLower(hostPart), repoPath: repoPath, cloneURL: input}, nil
	}
	repoPath := strings.TrimSuffix(strings.TrimRight(input, "/"), ".git")
	if !githubRepositoryPattern.MatchString(repoPath) {
		return parsedGitRepository{}, NewExitError(ExitGeneral, "error: repository must be a GitHub owner/repo or a Git URL")
	}
	return parsedGitRepository{host: "github.com", repoPath: repoPath, cloneURL: "https://github.com/" + repoPath + ".git"}, nil
}

func validGitRepoPath(repoPath string) bool {
	if repoPath == "" {
		return false
	}
	for _, segment := range strings.Split(repoPath, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// canonicalGitRepositoryKey returns the transport-independent host/repo key
// shared by HTTPS, SSH, and shorthand references to the same repository.
func canonicalGitRepositoryKey(repository string) (string, bool) {
	parsed, err := parseGitRepository(repository)
	if err != nil {
		return "", false
	}
	if key, ok := azureDevOpsCanonicalKey(parsed); ok {
		return key, true
	}
	return parsed.hostKey() + "/" + strings.ToLower(parsed.repoPath), true
}

// azureDevOpsCanonicalKey maps Azure DevOps transports (dev.azure.com,
// ssh.dev.azure.com, and legacy <org>.visualstudio.com) onto one
// dev.azure.com/<org>/<project>/<repo> identity. It only shapes the
// canonical key; parsed.cloneURL is preserved verbatim elsewhere.
func azureDevOpsCanonicalKey(parsed parsedGitRepository) (string, bool) {
	segments := strings.Split(parsed.repoPath, "/")
	switch parsed.host {
	case "dev.azure.com":
		// <org>/<project>/_git/<repo>
		if len(segments) == 4 && strings.EqualFold(segments[2], "_git") && segments[0] != "" && segments[1] != "" && segments[3] != "" {
			return "dev.azure.com/" + strings.ToLower(strings.Join(segments[:2], "/")+"/"+segments[3]), true
		}
	case "ssh.dev.azure.com":
		// v3/<org>/<project>/<repo>
		if len(segments) == 4 && strings.EqualFold(segments[0], "v3") && segments[1] != "" && segments[2] != "" && segments[3] != "" {
			return "dev.azure.com/" + strings.ToLower(strings.Join(segments[1:], "/")), true
		}
	default:
		if strings.HasSuffix(parsed.host, ".visualstudio.com") {
			org := strings.TrimSuffix(parsed.host, ".visualstudio.com")
			if org == "" || strings.Contains(org, ".") {
				return "", false
			}
			// [DefaultCollection/]<project>/_git/<repo>
			if len(segments) == 4 && strings.EqualFold(segments[0], "DefaultCollection") && strings.EqualFold(segments[2], "_git") {
				return "dev.azure.com/" + strings.ToLower(org+"/"+segments[1]+"/"+segments[3]), true
			}
			if len(segments) == 3 && strings.EqualFold(segments[1], "_git") {
				return "dev.azure.com/" + strings.ToLower(org+"/"+segments[0]+"/"+segments[2]), true
			}
		}
	}
	return "", false
}

func isCanonicalRemoteRepository(repository string) bool {
	_, err := parseGitRepository(repository)
	return err == nil
}

// resolveOptions controls ref resolution for openGitSnapshotWithTracking.
type resolveOptions struct {
	// BranchOnly resolves a named ref under refs/heads/ only, never
	// falling back to a same-named tag. Used when an update re-resolves
	// a stored "branch:<name>" tracking: a deleted branch must fail
	// rather than silently pinning a tag.
	BranchOnly bool
}

func openGitSnapshotWithOptions(ctx context.Context, repository, ref string, runner CommandRunner, validateReachable bool) (*gitSnapshot, string, error) {
	snapshot, _, err := openGitSnapshotWithTracking(ctx, repository, ref, runner, validateReachable, resolveOptions{})
	if snapshot != nil {
		return snapshot, snapshot.url, err
	}
	if parsed, perr := parseGitRepository(repository); perr == nil {
		return nil, parsed.cloneURL, err
	}
	return nil, repository, err
}

// openGitSnapshotWithTracking resolves ref and reports the tracking to
// persist: "" for HEAD, "fixed" for a SHA or tag-only ref, and
// "branch:<name>" when refs/heads/<ref> wins over any same-named tag.
func openGitSnapshotWithTracking(ctx context.Context, repository, ref string, runner CommandRunner, validateReachable bool, opts resolveOptions) (*gitSnapshot, string, error) {
	parsed, err := parseGitRepository(repository)
	if err != nil {
		return nil, "", err
	}
	url := parsed.cloneURL

	var executor *boundedGitExecutor
	if runner == nil {
		executor = newBoundedGitExecutor(ctx)
		runner = executor.run
	}

	var sha, tracking string
	var proof *gitSnapshot
	switch {
	case ref != "" && opts.BranchOnly:
		output, err := runGitBounded(ctx, executor, runner, "git", "ls-remote", url)
		if err != nil {
			return nil, "", classifyGitError(err, output, url)
		}
		sha, tracking, err = resolveRefWithTracking(string(output), ref, url, true)
		if err != nil {
			return nil, "", err
		}
	case isFullGitSHA(ref):
		sha, tracking = ref, "fixed"
		if validateReachable {
			proof, err = validateSHAReachable(ctx, executor, runner, url, sha)
			if err != nil {
				return nil, "", err
			}
		}
	case ref != "":
		output, err := runGitBounded(ctx, executor, runner, "git", "ls-remote", url)
		if err != nil {
			return nil, "", classifyGitError(err, output, url)
		}
		sha, tracking, err = resolveRefWithTracking(string(output), ref, url, opts.BranchOnly)
		if err != nil {
			return nil, "", err
		}
	default:
		symrefOut, err := runGitBounded(ctx, executor, runner, "git", "ls-remote", "--symref", url, "HEAD")
		if err != nil {
			return nil, "", classifyGitError(err, symrefOut, url)
		}
		sha, err = remoteHeadSHA(string(symrefOut))
		if err != nil {
			return nil, "", err
		}
		if validateReachable {
			proof, err = validateSHAReachableWithSymref(ctx, executor, runner, url, sha, string(symrefOut))
			if err != nil {
				return nil, "", err
			}
		}
	}
	if proof != nil {
		// The ancestry proof already fetched sha (and its branch/tag
		// history); reuse it instead of fetching sha a second time.
		return proof, tracking, nil
	}
	snapshot, err := initGitSnapshot(ctx, executor, runner, parsed, sha)
	if err != nil {
		return nil, "", err
	}
	var output []byte
	if output, err = runGitBounded(ctx, executor, runner, "git", "-C", snapshot.dir, "fetch", "--depth", "1", "origin", sha); err != nil {
		snapshot.close()
		return nil, "", classifyGitError(err, output, url)
	}
	return snapshot, tracking, nil
}

// openGitSnapshotWithSHAs opens one snapshot fetching every given SHA with
// its own shallow fetch, so range queries (rev-list/log/diff old..new) have
// both endpoints present. snapshot.sha is the last SHA. Use this for
// diff-review paths; single-pin resolution keeps openGitSnapshotWithOptions.
func openGitSnapshotWithSHAs(ctx context.Context, repository string, shas []string, runner CommandRunner) (*gitSnapshot, string, error) {
	parsed, err := parseGitRepository(repository)
	if err != nil {
		return nil, "", err
	}
	url := parsed.cloneURL
	var executor *boundedGitExecutor
	if runner == nil {
		executor = newBoundedGitExecutor(ctx)
		runner = executor.run
	}
	var unique []string
	seen := make(map[string]bool, len(shas))
	for _, sha := range shas {
		if sha == "" || seen[sha] {
			continue
		}
		seen[sha] = true
		unique = append(unique, sha)
	}
	if len(unique) == 0 {
		return nil, "", NewExitError(ExitGeneral, "error: no commit SHA to fetch for repository "+url)
	}
	snapshot, err := initGitSnapshot(ctx, executor, runner, parsed, unique[len(unique)-1])
	if err != nil {
		return nil, "", err
	}
	for _, sha := range unique {
		var output []byte
		if output, err = runGitBounded(ctx, executor, runner, "git", "-C", snapshot.dir, "fetch", "--depth", "1", "origin", sha); err != nil {
			// An unadvertised OID may be rejected (e.g. protocol-v0
			// origins). Fall back to bounded advertised branch/tag
			// history, which carries the SHA when it is an ancestor
			// of an advertised tip.
			if ctx.Err() != nil {
				snapshot.close()
				return nil, "", classifyGitError(err, output, url)
			}
			if _, advErr := runGitBounded(ctx, executor, runner, "git", "-C", snapshot.dir, "fetch", "--depth", "1024", "origin", "+refs/heads/*:refs/remotes/origin/heads/*", "+refs/tags/*:refs/remotes/origin/tags/*"); advErr == nil {
				if _, probeErr := runGitBounded(ctx, executor, runner, "git", "-C", snapshot.dir, "cat-file", "-e", sha); probeErr == nil {
					continue
				}
			}
			snapshot.close()
			return nil, "", classifyGitError(err, output, url)
		}
	}
	// --depth 1 fetches leave old..new ranges disconnected, so rev-list/log
	// would report a false single-commit history. Deepen both endpoints
	// until old is an ancestor of new (or the bounded cap is reached).
	if len(unique) == 2 {
		if err := deepenForAncestry(ctx, executor, runner, snapshot, unique[0], unique[1]); err != nil {
			snapshot.close()
			return nil, "", err
		}
	}
	return snapshot, url, nil
}

// initGitSnapshot creates a temporary directory with origin added, ready
// for shallow fetches. The caller owns fetching and closing it.
func initGitSnapshot(ctx context.Context, executor *boundedGitExecutor, runner CommandRunner, parsed parsedGitRepository, sha string) (*gitSnapshot, error) {
	dir, err := os.MkdirTemp("", "instill-git-")
	if err != nil {
		return nil, NewExitError(ExitFilesystem, "error: cannot create temporary git directory: "+err.Error())
	}
	snapshot := &gitSnapshot{ctx: ctx, dir: dir, sha: sha, url: parsed.cloneURL, runner: runner, executor: executor, parsed: parsed}
	var output []byte
	if output, err = runGitBounded(ctx, executor, runner, "git", "init", dir); err != nil {
		snapshot.close()
		return nil, classifyGitError(err, output, parsed.cloneURL)
	}
	if output, err = runGitBounded(ctx, executor, runner, "git", "-C", dir, "remote", "add", "origin", parsed.cloneURL); err != nil {
		snapshot.close()
		return nil, classifyGitError(err, output, parsed.cloneURL)
	}
	return snapshot, nil
}

// validateSHAReachable requires sha to be reachable from a refs/heads/*
// or refs/tags/* ref. A symref-backed HEAD match or an advertised tip
// match returns immediately with no snapshot; a non-tip ancestor is
// proved by fetching bounded branch/tag history (never fetching the
// unadvertised sha first) and returns that snapshot for reuse.
func validateSHAReachable(ctx context.Context, executor *boundedGitExecutor, runner CommandRunner, url, sha string) (*gitSnapshot, error) {
	symref, symErr := runGitBounded(ctx, executor, runner, "git", "ls-remote", "--symref", url, "HEAD")
	if symErr != nil {
		return validateSHAReachableWithSymref(ctx, executor, runner, url, sha, "", true)
	}
	return validateSHAReachableWithSymref(ctx, executor, runner, url, sha, string(symref), true)
}

func validateSHAReachableWithSymref(ctx context.Context, executor *boundedGitExecutor, runner CommandRunner, url, sha, symref string, explicitSHA ...bool) (*gitSnapshot, error) {
	isExplicitSHA := len(explicitSHA) > 0 && explicitSHA[0]
	symErr := symref == ""
	symrefTarget := ""
	headSHA := ""
	if !symErr {
		for _, line := range strings.Split(symref, "\n") {
			if strings.HasPrefix(line, "ref: ") {
				if fields := strings.Fields(line); len(fields) >= 2 {
					symrefTarget = fields[1]
				}
				continue
			}
			if fields := strings.Fields(line); len(fields) == 2 && fields[1] == "HEAD" && isFullGitSHA(fields[0]) {
				headSHA = fields[0]
			}
		}
	}
	output, err := runGitBounded(ctx, executor, runner, "git", "ls-remote", url)
	if err != nil || output == nil {
		if err != nil {
			if !isExplicitSHA && !symErr && headSHA == sha && (strings.HasPrefix(symrefTarget, "refs/heads/") || strings.HasPrefix(symrefTarget, "refs/tags/")) {
				return nil, nil
			}
			return nil, classifyGitError(err, output, url)
		}
		return nil, NewExitError(ExitGeneral, "error: remote commit "+sha+" is not reachable from any branch or tag at "+url)
	}
	// Cross-check the symref claim against the bare listing: a symref
	// line alone does not prove the target ref points at sha.
	if headSHA == sha && (strings.HasPrefix(symrefTarget, "refs/heads/") || strings.HasPrefix(symrefTarget, "refs/tags/")) {
		for _, line := range strings.Split(string(output), "\n") {
			if fields := strings.Fields(line); len(fields) == 2 && fields[1] == symrefTarget && fields[0] == sha {
				return nil, nil
			}
		}
	}
	var tips []string
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && (strings.HasPrefix(fields[1], "refs/heads/") || strings.HasPrefix(fields[1], "refs/tags/")) {
			if fields[0] == sha {
				return nil, nil
			}
			if isFullGitSHA(fields[0]) {
				tips = append(tips, fields[0])
			}
		}
	}
	if len(tips) == 0 {
		return nil, NewExitError(ExitGeneral, "error: remote commit "+sha+" is not reachable from any branch or tag at "+url)
	}
	parsed, err := parseGitRepository(url)
	if err != nil {
		return nil, err
	}
	snapshot, err := initGitSnapshot(ctx, executor, runner, parsed, sha)
	if err != nil {
		return nil, err
	}
	for _, depth := range []int{64, 256, 1024} {
		if err := ctx.Err(); err != nil {
			snapshot.close()
			return nil, classifyGitError(err, nil, url)
		}
		fetchOut, fetchErr := runGitBounded(ctx, executor, runner, "git", "-C", snapshot.dir, "fetch", "--depth", strconv.Itoa(depth), "origin", "+refs/heads/*:refs/remotes/origin/heads/*", "+refs/tags/*:refs/remotes/origin/tags/*")
		if fetchErr != nil {
			snapshot.close()
			return nil, classifyGitError(fetchErr, fetchOut, url)
		}
		for _, tip := range tips {
			if _, isAnc := runGitBounded(ctx, executor, runner, "git", "-C", snapshot.dir, "merge-base", "--is-ancestor", sha, tip); isAnc == nil {
				return snapshot, nil
			}
		}
	}
	return nil, NewExitError(ExitGeneral, "error: remote commit "+sha+" is not reachable from any branch or tag at "+url+" (ancestry proof incomplete: not an ancestor of any advertised tip within the bounded fetch depth)")
}

// shallowInRange reports whether any commit in oldSHA..newSHA is still a
// shallow boundary. It reads .git/shallow first so fakes without a real
// checkout never see an extra git invocation.
func shallowInRange(ctx context.Context, executor *boundedGitExecutor, runner CommandRunner, snapshot *gitSnapshot, oldSHA, newSHA string) bool {
	data, err := os.ReadFile(filepath.Join(snapshot.dir, ".git", "shallow"))
	if err != nil {
		return false
	}
	shallow := make(map[string]bool)
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			shallow[line] = true
		}
	}
	if len(shallow) == 0 {
		return false
	}
	for _, rev := range []string{oldSHA, newSHA, oldSHA + ".." + newSHA} {
		output, err := runGitBounded(ctx, executor, runner, "git", "-C", snapshot.dir, "rev-list", rev)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(output), "\n") {
			if shallow[strings.TrimSpace(line)] {
				return true
			}
		}
	}
	return false
}

// deepenForAncestry deepens a two-SHA snapshot until oldSHA is an ancestor
// of newSHA with no shallow boundary reachable from either endpoint.
// Reaching the root or the bounded cap stops deepening; the caller then
// surfaces an explicit non-fast-forward / shallow-boundary note.
func deepenForAncestry(ctx context.Context, executor *boundedGitExecutor, runner CommandRunner, snapshot *gitSnapshot, oldSHA, newSHA string) error {
	for _, step := range []int{32, 128, 512} {
		if _, err := runGitBounded(ctx, executor, runner, "git", "-C", snapshot.dir, "merge-base", "--is-ancestor", oldSHA, newSHA); err == nil && !shallowInRange(ctx, executor, runner, snapshot, oldSHA, newSHA) {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return classifyGitError(err, nil, snapshot.url)
		}
		if _, err := runGitBounded(ctx, executor, runner, "git", "-C", snapshot.dir, "fetch", "--deepen", strconv.Itoa(step), "origin", newSHA, oldSHA); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return classifyGitError(ctxErr, nil, snapshot.url)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return classifyGitError(err, nil, snapshot.url)
	}
	return nil
}

// resolveRefWithTracking resolves ref from one ls-remote listing. A
// refs/heads/<ref> match wins over a same-named tag and reports
// "branch:<ref>"; a tag-only match reports "fixed". When branchOnly is
// set, only refs/heads/<ref> is considered.
func resolveRefWithTracking(output, ref, url string, branchOnly bool) (string, string, error) {
	var tagSHA, tagPeel string
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || !isFullGitSHA(fields[0]) {
			continue
		}
		switch fields[1] {
		case "refs/heads/" + ref:
			return fields[0], "branch:" + ref, nil
		case "refs/tags/" + ref + "^{}":
			if !branchOnly {
				tagPeel = fields[0]
			}
		case "refs/tags/" + ref:
			if !branchOnly {
				tagSHA = fields[0]
			}
		}
	}
	if tagPeel != "" {
		return tagPeel, "fixed", nil
	}
	if tagSHA != "" {
		return tagSHA, "fixed", nil
	}
	return "", "", NewExitError(ExitGeneral, "error: remote ref not found: "+ref+" at "+url)
}

func (s *gitSnapshot) close() {
	// Cleanup is best-effort and MUST NOT replace the primary operation result.
	// A killed default subprocess is reaped before its directory is removed so
	// cleanup does not race a process still writing to it (ADR 0007).
	if s.executor != nil {
		s.executor.wait()
	}
	_ = os.RemoveAll(s.dir)
}

// run executes one git invocation scoped to this snapshot's directory and
// bounded context, translating a completed context into a classified error.
func (s *gitSnapshot) run(args ...string) ([]byte, error) {
	output, err := runGitBounded(s.ctx, s.executor, s.runner, "git", args...)
	if err != nil && isBoundedContextError(err) {
		return nil, classifyGitError(err, output, s.url)
	}
	return output, err
}

func (s *gitSnapshot) regularFile(file string, maxBytes ...int64) ([]byte, error) {
	mode, typ, err := s.object(file)
	if err != nil {
		return nil, err
	}
	if typ != "blob" || (mode != "100644" && mode != "100755") {
		return nil, NewExitError(ExitGeneral, "error: remote path is not a regular file: "+file)
	}
	if len(maxBytes) > 0 {
		output, err := s.run("-C", s.dir, "cat-file", "-s", s.sha+":"+file)
		if err != nil {
			if isBoundedContextError(err) {
				return nil, err
			}
			return nil, NewExitError(ExitGeneral, "error: cannot inspect remote file "+file+": "+strings.TrimSpace(string(output)))
		}
		size, err := strconv.ParseInt(strings.TrimSpace(string(output)), 10, 64)
		if err != nil || size < 0 {
			return nil, NewExitError(ExitGeneral, "error: cannot inspect remote file size: "+file)
		}
		if size > maxBytes[0] {
			return nil, NewExitError(ExitGeneral, "error: remote file exceeds size limit: "+file)
		}
	}
	output, err := s.run("-C", s.dir, "show", s.sha+":"+file)
	if err != nil {
		if isBoundedContextError(err) {
			return nil, err
		}
		return nil, NewExitError(ExitGeneral, "error: cannot read remote file "+file+": "+strings.TrimSpace(string(output)))
	}
	return output, nil
}

// checkoutTo writes the snapshot commit's tree into dest (absolute, empty) without a .git directory.
func (s *gitSnapshot) checkoutTo(dest string) error {
	output, err := s.run("--git-dir="+filepath.Join(s.dir, ".git"), "--work-tree="+dest, "-c", "advice.detachedHead=false", "checkout", "--force", "--detach", s.sha)
	if err != nil {
		if isBoundedContextError(err) {
			return err
		}
		return NewExitError(ExitGeneral, "error: cannot check out remote repository: "+strings.TrimSpace(string(output)))
	}
	return nil
}

func (s *gitSnapshot) object(name string) (string, string, error) {
	output, err := s.run("-C", s.dir, "ls-tree", s.sha, "--", name)
	if err != nil {
		if isBoundedContextError(err) {
			return "", "", err
		}
		return "", "", NewExitError(ExitGeneral, "error: remote path is missing: "+name)
	}
	line := strings.TrimSpace(string(output))
	metadata, listed, ok := strings.Cut(line, "\t")
	fields := strings.Fields(metadata)
	if !ok || listed != name || len(fields) != 3 {
		return "", "", NewExitError(ExitGeneral, "error: remote path is missing: "+name)
	}
	return fields[0], fields[1], nil
}

// listFiles enumerates every file path in the snapshot commit, sorted.
func (s *gitSnapshot) listFiles() ([]string, error) {
	output, err := s.run("-C", s.dir, "ls-tree", "-r", "--name-only", s.sha)
	if err != nil {
		if isBoundedContextError(err) {
			return nil, err
		}
		return nil, NewExitError(ExitGeneral, "error: cannot list remote repository files: "+strings.TrimSpace(string(output)))
	}
	files := []string{}
	for _, line := range strings.Split(string(output), "\n") {
		if line != "" {
			files = append(files, line)
		}
	}
	sort.Strings(files)
	return files, nil
}

// fileExists reports whether file exists in the snapshot commit.
func (s *gitSnapshot) fileExists(file string) bool {
	output, err := s.run("-C", s.dir, "ls-tree", s.sha, "--", file)
	if err != nil || isBoundedContextError(err) {
		return false
	}
	return strings.TrimSpace(string(output)) != ""
}

// isAncestor reports whether oldSHA is reachable from newSHA in this
// snapshot, false when the history is still shallow-disconnected.
func (s *gitSnapshot) isAncestor(oldSHA, newSHA string) bool {
	_, err := s.run("-C", s.dir, "merge-base", "--is-ancestor", oldSHA, newSHA)
	return err == nil
}

// commitCount returns the number of commits in oldSHA..newSHA, or -1 when
// ancestry is still unproven after bounded deepening (non-fast-forward or
// shallow boundary) so callers can say so instead of reporting a false 1.
func (s *gitSnapshot) commitCount(oldSHA, newSHA string) (int, error) {
	if !s.isAncestor(oldSHA, newSHA) || shallowInRange(s.ctx, s.executor, s.runner, s, oldSHA, newSHA) {
		return -1, nil
	}
	output, err := s.run("-C", s.dir, "rev-list", "--count", oldSHA+".."+newSHA)
	if err != nil {
		if isBoundedContextError(err) {
			return 0, err
		}
		return 0, NewExitError(ExitGeneral, "error: cannot count commits between "+oldSHA+" and "+newSHA+": "+strings.TrimSpace(string(output)))
	}
	count, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil || count < 0 {
		return 0, NewExitError(ExitGeneral, "error: cannot count commits between "+oldSHA+" and "+newSHA)
	}
	return count, nil
}

// commitSubjects returns the commit subjects in oldSHA..newSHA, oldest first.
// When ancestry is unproven it returns nil without error so the summary
// can carry the explicit non-fast-forward / shallow-boundary note.
func (s *gitSnapshot) commitSubjects(oldSHA, newSHA string) ([]string, error) {
	if !s.isAncestor(oldSHA, newSHA) || shallowInRange(s.ctx, s.executor, s.runner, s, oldSHA, newSHA) {
		return nil, nil
	}
	output, err := s.run("-C", s.dir, "log", "--format=%s", "--reverse", oldSHA+".."+newSHA)
	if err != nil {
		if isBoundedContextError(err) {
			return nil, err
		}
		return nil, NewExitError(ExitGeneral, "error: cannot list commits between "+oldSHA+" and "+newSHA+": "+strings.TrimSpace(string(output)))
	}
	var subjects []string
	for _, line := range strings.Split(string(output), "\n") {
		if line != "" {
			subjects = append(subjects, line)
		}
	}
	return subjects, nil
}

// changedFiles returns the files changed between oldSHA and newSHA, scoped
// to subpath when it is not "." or empty (repo scope otherwise).
func (s *gitSnapshot) changedFiles(oldSHA, newSHA, subpath string) ([]string, error) {
	args := []string{"-C", s.dir, "diff", "--name-only", oldSHA, newSHA}
	if subpath != "" && subpath != "." {
		args = append(args, "--", subpath)
	}
	output, err := s.run(args...)
	if err != nil {
		if isBoundedContextError(err) {
			return nil, err
		}
		return nil, NewExitError(ExitGeneral, "error: cannot diff "+oldSHA+" and "+newSHA+": "+strings.TrimSpace(string(output)))
	}
	var files []string
	for _, line := range strings.Split(string(output), "\n") {
		if line != "" {
			files = append(files, line)
		}
	}
	sort.Strings(files)
	return files, nil
}

// renamedFiles returns exact Git rename pairs (status R...) between
// oldSHA and newSHA, keyed by old file path.
func (s *gitSnapshot) renamedFiles(oldSHA, newSHA string) (map[string]string, error) {
	output, err := s.run("-C", s.dir, "diff", "--name-status", "-M", oldSHA, newSHA)
	if err != nil {
		if isBoundedContextError(err) {
			return nil, err
		}
		return nil, NewExitError(ExitGeneral, "error: cannot diff "+oldSHA+" and "+newSHA+": "+strings.TrimSpace(string(output)))
	}
	renames := make(map[string]string)
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || !strings.HasPrefix(fields[0], "R") {
			continue
		}
		renames[fields[1]] = fields[2]
	}
	return renames, nil
}

func remoteHeadSHA(output string) (string, error) {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == "HEAD" && isFullGitSHA(fields[0]) {
			return fields[0], nil
		}
	}
	return "", NewExitError(ExitGeneral, "error: could not resolve remote default branch to a full commit SHA")
}

func remoteGitError(err error, output []byte) error {
	message := strings.TrimSpace(string(output))
	if message != "" {
		return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot access remote repository: %v\n%s", err, message))
	}
	return NewExitError(ExitGeneral, fmt.Sprintf("error: cannot access remote repository: %v", err))
}

func isFullGitSHA(value string) bool { return fullGitSHAPattern.MatchString(value) }

func normalizedGitPath(value string) string {
	return path.Clean(strings.ReplaceAll(value, "\\", "/"))
}

func stableGitIdentity(repository, packagePath string) string {
	key, ok := canonicalGitRepositoryKey(repository)
	if !ok {
		key = strings.ToLower(repository)
	}
	return "git:" + key + ":" + normalizedGitPath(packagePath)
}

func exactGitIdentity(repository, packagePath, ref string) string {
	key, ok := canonicalGitRepositoryKey(repository)
	if !ok {
		key = repository
	}
	return "git:" + key + ":" + normalizedGitPath(packagePath) + ":" + ref
}

func remotePackageGitPath(entryPath string) string {
	slash := filepath.ToSlash(entryPath)
	if slash == "" || slash == "." {
		return ""
	}
	return slash
}

func stableCatalogGitIdentity(entry CatalogEntry) string {
	return stableGitIdentity(entry.Repository, entry.Path)
}

func exactCatalogGitIdentity(entry CatalogEntry) string {
	return exactGitIdentity(entry.Repository, entry.Path, entry.Ref)
}

func catalogRowSnapshotEqual(left CatalogEntry, right CatalogEntry) bool {
	return left.Name == right.Name &&
		left.Source == right.Source &&
		left.Repository == right.Repository &&
		stableCatalogGitIdentity(left) == stableCatalogGitIdentity(right) &&
		left.Ref == right.Ref &&
		left.RefTracking == right.RefTracking
}
