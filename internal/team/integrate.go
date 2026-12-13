package team

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/race"
	"github.com/atakanttl/relay/internal/state"
)

// git runs a git command in dir (repository-override env stripped, C locale
// so output is parseable) and returns stdout; stderr is folded into the
// error. Same conventions as internal/race.
func git(dir string, args ...string) (string, error) {
	cmd := backend.GitCmd(dir, args...)
	cmd.Env = append(cmd.Env, "LC_ALL=C")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return stdout.String(), fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return stdout.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return stdout.String(), nil
}

// --- Worktree lifecycle (§7.3, §11) -----------------------------------------
// Worktrees are owned by the team runner, never by backend.Kill, so killing
// or swapping a session never deletes the worktree out from under a
// replacement worker.

// CreateIntegrationWorktree creates <parent>/<repo>-relay-team-<runID> on
// branch relay/team-<runID> at baseCommit (HEAD when empty) (§7.1).
func CreateIntegrationWorktree(repoRoot, runID, baseCommit string) (string, string, error) {
	return createWorktree(repoRoot, runID, "team-"+runID, baseCommit)
}

// CreateTaskWorktree creates <parent>/<repo>-relay-<runID>-<taskID> on branch
// relay/<runID>-<taskID> at baseCommit (§7.3).
func CreateTaskWorktree(repoRoot, runID, taskID, baseCommit string) (string, string, error) {
	if err := state.ValidateName(taskID); err != nil {
		return "", "", fmt.Errorf("invalid task id %q: %w", taskID, err)
	}
	return createWorktree(repoRoot, runID, runID+"-"+taskID, baseCommit)
}

func createWorktree(repoRoot, runID, name, baseCommit string) (string, string, error) {
	if err := ValidateID(runID); err != nil {
		return "", "", fmt.Errorf("invalid run id %q: %w", runID, err)
	}
	resolved, err := resolveBaseCommit(repoRoot, baseCommit)
	if err != nil {
		return "", "", err
	}
	wtPath := filepath.Join(filepath.Dir(repoRoot), filepath.Base(repoRoot)+"-relay-"+name)
	branch := "relay/" + name
	if _, err := git(repoRoot, "worktree", "add", "-b", branch, wtPath, resolved); err != nil {
		return "", "", fmt.Errorf("create worktree %s (branch %s) for run %s: %w", wtPath, branch, runID, err)
	}
	return wtPath, branch, nil
}

func resolveBaseCommit(repoRoot, baseCommit string) (string, error) {
	baseCommit = strings.TrimSpace(baseCommit)
	if strings.HasPrefix(baseCommit, "-") {
		return "", fmt.Errorf("invalid base commit %q", baseCommit)
	}
	rev := baseCommit
	if rev == "" {
		rev = "HEAD"
	}
	out, err := git(repoRoot, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve base commit %q in %s: %w", baseCommit, repoRoot, err)
	}
	return strings.TrimSpace(out), nil
}

// RemoveWorktree removes one runner-owned worktree and optionally its branch.
// Missing paths are not an error, and the main checkout is never touched.
func RemoveWorktree(repoRoot, wtPath, branch string, deleteBranch bool) error {
	var errs []error
	if wtPath != "" && dirExists(wtPath) && !samePath(wtPath, repoRoot) {
		if _, err := git(repoRoot, "worktree", "remove", "--force", wtPath); err != nil {
			errs = append(errs, fmt.Errorf("remove worktree %s: %w", wtPath, err))
		}
	}
	_, _ = git(repoRoot, "worktree", "prune")
	if deleteBranch && branch != "" && !strings.HasPrefix(branch, "-") && branchExists(repoRoot, branch) {
		if _, err := git(repoRoot, "branch", "-D", branch); err != nil {
			errs = append(errs, fmt.Errorf("delete branch %s: %w", branch, err))
		}
	}
	return errors.Join(errs...)
}

// CleanupRunWorktrees removes the run's integration and task worktrees,
// deleting task branches always and the integration branch when asked. It
// never aborts on one failure: problems are returned as warnings.
func CleanupRunWorktrees(run *RunState, deleteIntegrationBranch bool) []string {
	if run == nil {
		return []string{"cleanup: nil run state"}
	}
	var warns []string
	if err := RemoveWorktree(run.Repo, run.IntegrationWorktree, run.IntegrationBranch, deleteIntegrationBranch); err != nil {
		warns = append(warns, fmt.Sprintf("integration worktree: %v", err))
	}
	ids := make([]string, 0, len(run.Tasks))
	for id := range run.Tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		task := run.Tasks[id]
		if task == nil || (task.Worktree == "" && task.Branch == "") {
			continue
		}
		if err := RemoveWorktree(run.Repo, task.Worktree, task.Branch, true); err != nil {
			warns = append(warns, fmt.Sprintf("task %s: %v", id, err))
		}
	}
	return warns
}

// --- Ownership and requests (§7.3, §7.4) --------------------------------------

// ChangedFiles returns every file that differs from baseCommit in worktree:
// committed changes (base..HEAD), staged and unstaged edits, and untracked
// non-ignored files — deduplicated and slash-normalized.
func ChangedFiles(worktree, baseCommit string) ([]string, error) {
	baseCommit = strings.TrimSpace(baseCommit)
	if baseCommit == "" {
		return nil, errors.New("empty base commit")
	}
	if strings.HasPrefix(baseCommit, "-") {
		return nil, fmt.Errorf("invalid base commit %q", baseCommit)
	}
	files := map[string]bool{}
	addAll := func(data string) {
		for _, f := range strings.Split(data, "\x00") {
			s := cleanRepoPath(f)
			if s != "" && s != "." {
				files[s] = true
			}
		}
	}
	committed, err := git(worktree, "diff", "--name-only", "--no-renames", "-z", baseCommit+"..HEAD")
	if err != nil {
		return nil, fmt.Errorf("changed files (committed): %w", err)
	}
	addAll(committed)
	uncommitted, err := git(worktree, "diff", "--name-only", "--no-renames", "-z", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("changed files (uncommitted): %w", err)
	}
	addAll(uncommitted)
	untracked, err := git(worktree, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, fmt.Errorf("changed files (untracked): %w", err)
	}
	addAll(untracked)
	out := make([]string, 0, len(files))
	for f := range files {
		out = append(out, f)
	}
	sort.Strings(out)
	return out, nil
}

// CheckOwnership verifies every changed file matches one of the owns globs,
// exempting RequestsFile (§7.3). It returns the violations plus the full
// changed list. A nil match falls back to a filepath.Match/prefix/brace
// matcher.
func CheckOwnership(worktree, baseCommit string, owns []string, match PathMatcher) (violations, changed []string, err error) {
	files, err := ChangedFiles(worktree, baseCommit)
	if err != nil {
		return nil, nil, err
	}
	for _, f := range files {
		if f == RequestsFile {
			continue
		}
		if !ownedBy(owns, f, match) {
			violations = append(violations, f)
		}
	}
	return violations, files, nil
}

// ownedBy reports whether file matches any owns pattern.
func ownedBy(owns []string, file string, match PathMatcher) bool {
	for _, pattern := range owns {
		if strings.TrimSpace(pattern) == "" {
			continue
		}
		if match != nil {
			if match(pattern, file) {
				return true
			}
			continue
		}
		if defaultPathMatch(pattern, file) {
			return true
		}
	}
	return false
}

// cleanRepoPath normalizes a repo-relative path: slash separators, cleaned,
// no leading "./".
func cleanRepoPath(p string) string {
	p = path.Clean(filepath.ToSlash(strings.TrimSpace(p)))
	return strings.TrimPrefix(p, "./")
}

// defaultPathMatch is the simple fallback PathMatcher used when the runner has
// no full segment-level matcher: exact paths, directory prefixes, dir/**
// suffixes, single-segment "*" via filepath.Match, and {a,b} brace expansion.
func defaultPathMatch(pattern, p string) bool {
	pattern = cleanRepoPath(pattern)
	p = cleanRepoPath(p)
	if pattern == "" || pattern == "." || p == "" || p == "." {
		return false
	}
	if pattern == "**" {
		return true
	}
	if pattern == p {
		return true
	}
	// Brace expansion anywhere in the pattern: {a,b}, {a,b}/**, x/{a,b}/y.go
	if i := strings.IndexByte(pattern, '{'); i >= 0 {
		if j := strings.IndexByte(pattern[i:], '}'); j > 0 {
			head, inner, tail := pattern[:i], pattern[i+1:i+j], pattern[i+j+1:]
			if !strings.ContainsAny(inner, "{}") {
				for _, alt := range strings.Split(inner, ",") {
					if defaultPathMatch(head+strings.TrimSpace(alt)+tail, p) {
						return true
					}
				}
				return false
			}
		}
	}
	if strings.HasSuffix(pattern, "/**") {
		dir := strings.TrimSuffix(pattern, "/**")
		return p == dir || strings.HasPrefix(p, dir+"/")
	}
	// A plain directory pattern owns everything beneath it.
	if !strings.ContainsAny(pattern, "*?") {
		return strings.HasPrefix(p, pattern+"/")
	}
	if ok, err := filepath.Match(pattern, p); err == nil && ok {
		return true
	}
	return false
}

// ReadAndRemoveRequests reads RELAY_REQUESTS.md from the worktree root, removes
// it, and returns its trimmed contents (empty when absent) (§7.4).
func ReadAndRemoveRequests(worktree string) (string, error) {
	p := filepath.Join(worktree, RequestsFile)
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("read %s: %w", p, err)
	}
	if err := os.Remove(p); err != nil {
		return "", fmt.Errorf("remove %s: %w", p, err)
	}
	return strings.TrimSpace(string(data)), nil
}

// CommitLeftovers stages and commits everything except RequestsFile (removed
// first), reporting whether a commit was created (§7.3 step 4).
func CommitLeftovers(worktree, msg string) (bool, error) {
	if _, err := ReadAndRemoveRequests(worktree); err != nil {
		return false, err
	}
	status, err := race.GitStatus(worktree)
	if err != nil {
		return false, err
	}
	if status == "" {
		return false, nil
	}
	if _, err := git(worktree, "add", "-A"); err != nil {
		return false, fmt.Errorf("stage leftovers: %w", err)
	}
	if _, err := git(worktree, "commit", "--no-verify", "-m", msg); err != nil {
		// Raced with a concurrent commit: fine when the tree is clean now.
		if st, serr := race.GitStatus(worktree); serr == nil && st == "" {
			return false, nil
		}
		return false, fmt.Errorf("commit leftovers: %w", err)
	}
	return true, nil
}

// --- Merging (§7.6) -----------------------------------------------------------

// MergeBranches merges each branch --no-edit into the integration worktree.
// Disjoint ownership means conflicts are unexpected: the first failure aborts
// the in-progress merge and returns a detailed error.
func MergeBranches(integrationWT string, branches []string) error {
	if len(branches) == 0 {
		return nil
	}
	if status, err := race.GitStatus(integrationWT); err != nil {
		return fmt.Errorf("merge branches: %w", err)
	} else if status != "" {
		return fmt.Errorf("integration worktree %s has uncommitted changes; commit or stash them before merging", integrationWT)
	}
	for _, br := range branches {
		if err := mergeInto(integrationWT, br); err != nil {
			return err
		}
	}
	return nil
}

// MergeIntegrationIntoTask merges the updated integration branch into a
// worker's worktree after a mid-wave blocking request was applied (§7.4).
func MergeIntegrationIntoTask(taskWT, integrationBranch string) error {
	return mergeInto(taskWT, integrationBranch)
}

// mergeInto merges branch into wt's checked-out branch with --no-edit,
// aborting cleanly (with a detailed error) on conflict.
func mergeInto(wt, branch string) error {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return errors.New("empty branch to merge")
	}
	if strings.HasPrefix(branch, "-") {
		return fmt.Errorf("invalid branch name %q", branch)
	}
	if _, err := git(wt, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
		return fmt.Errorf("merge into %s: branch %s does not exist", wt, branch)
	}
	if status, err := race.GitStatus(wt); err != nil {
		return fmt.Errorf("merge %s: %w", branch, err)
	} else if status != "" {
		return fmt.Errorf("%s has uncommitted changes; commit or stash them before merging %s", wt, branch)
	}
	if _, err := git(wt, "merge", "--no-edit", branch); err != nil {
		_, _ = git(wt, "merge", "--abort") // no-op when no merge is in progress
		return fmt.Errorf("merge %s into %s failed (merge aborted; conflicts are unexpected with disjoint ownership — check the plan or merge manually): %w", branch, wt, err)
	}
	return nil
}

// --- Failure attribution (§7.6) -----------------------------------------------

// pathCharClass is the character class for path tokens in check output.
const pathCharClass = `A-Za-z0-9_+.@=\-`

// fileLineRe extracts file references like "pkg/x.go:42", "./cmd/main.go:7"
// or "main.go:3" from check output. The final segment must contain a dot (an
// extension) so plain host:port tokens do not match.
var fileLineRe = regexp.MustCompile(
	`(?:^|[^\w.])` + // boundary: the reference must not continue a longer token
		`((?:\.{1,2}/)?` + // optional ./ or ../ prefix
		`(?:[` + pathCharClass + `]+/)*` + // optional leading path segments
		`[` + pathCharClass + `]+\.[A-Za-z0-9_\-]+` + // final segment with a dot
		`):\d+`)

// failPkgRe extracts Go test package lines such as
// "FAIL github.com/user/repo/internal/provider/claude" or
// "FAIL internal/provider/claude" (including "[build failed]" suffixed forms,
// where the bracket is not captured).
var failPkgRe = regexp.MustCompile(`(?m)^[ \t]*FAIL[ \t]+([` + pathCharClass + `/]+)`)

// AttributeFailure extracts file paths from check output — "path:line"
// references and Go package FAIL lines — maps them to owning tasks through
// their owns globs (via match, or the default fallback when nil), and returns
// deduplicated sorted task IDs. An empty slice means the failure is
// unattributable and goes to the lead (§7.6).
func AttributeFailure(output string, tasks []TaskSpec, match PathMatcher) []string {
	owners := make([]string, 0, len(tasks))
	seen := map[string]bool{}
	for _, p := range extractPaths(output) {
		id, ok := attributePath(p, tasks, match)
		if ok && !seen[id] {
			seen[id] = true
			owners = append(owners, id)
		}
	}
	sort.Strings(owners)
	return owners
}

// extractPaths pulls candidate repo-relative paths from check output:
// file:line references and Go package FAIL lines, deduplicated and cleaned.
func extractPaths(output string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		p = cleanRepoPath(p)
		if p == "" || p == "." || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, m := range fileLineRe.FindAllStringSubmatch(output, -1) {
		add(m[1])
	}
	for _, m := range failPkgRe.FindAllStringSubmatch(output, -1) {
		tok := m[1]
		if !strings.ContainsAny(tok, "./") {
			continue // not an import path
		}
		add(tok)
	}
	return out
}

// attributePath maps one extracted path to a task. Package lines may carry
// the full import path (github.com/user/repo/internal/x), so leading segments
// are stripped until a suffix matches an owns pattern — longest first, so the
// most specific ownership wins.
func attributePath(p string, tasks []TaskSpec, match PathMatcher) (string, bool) {
	segs := strings.Split(p, "/")
	for i := 0; i < len(segs); i++ {
		cand := strings.Join(segs[i:], "/")
		if cand == "" || cand == "." {
			continue
		}
		for _, t := range tasks {
			for _, pattern := range t.Owns {
				if strings.TrimSpace(pattern) == "" {
					continue
				}
				if match != nil {
					if match(pattern, cand) {
						return t.ID, true
					}
					continue
				}
				if defaultPathMatch(pattern, cand) {
					return t.ID, true
				}
			}
		}
	}
	return "", false
}

// --- Finish (§7.8) ------------------------------------------------------------

// FinishRun merges the integration branch into the base branch (when merge is
// true; same clean-checkout preconditions as race.Pick, --no-ff --no-edit),
// tears down the run's worktrees, kills remaining sessions (best effort) and
// marks the run done, persisting the final run state. The integration branch
// is deleted only when it was merged; without merge it is kept for a later
// manual merge.
func FinishRun(run *RunState, merge bool, killSession Killer) error {
	if run == nil {
		return errors.New("nil run state")
	}
	if killSession == nil {
		killSession = backend.Kill
	}
	if merge {
		if strings.TrimSpace(run.IntegrationBranch) == "" {
			return errors.New("cannot merge: run has no integration branch")
		}
		if strings.HasPrefix(run.IntegrationBranch, "-") {
			return fmt.Errorf("cannot merge: invalid integration branch %q", run.IntegrationBranch)
		}
		if err := checkBaseBranchClean(run.Repo, run.BaseBranch); err != nil {
			return err
		}
		if _, err := git(run.Repo, "merge", "--no-ff", "--no-edit", run.IntegrationBranch); err != nil {
			_, _ = git(run.Repo, "merge", "--abort")
			return fmt.Errorf("merge %s into %s failed (merge aborted; branch kept): %w",
				run.IntegrationBranch, run.BaseBranch, err)
		}
	}
	// Kill remaining sessions best effort: never aborts the finish.
	for _, name := range runSessionNames(run) {
		_ = killSession(name)
	}
	// Worktree teardown is best effort too: warnings never abort the finish.
	_ = CleanupRunWorktrees(run, merge)
	now := time.Now().UTC()
	run.Phase = PhaseDone
	run.FinishedAt = &now
	run.UpdatedAt = now
	if err := SaveRun(run); err != nil {
		return fmt.Errorf("save run %s: %w", run.ID, err)
	}
	return nil
}

// checkBaseBranchClean requires repo to be an existing checkout on baseBranch
// with a clean tree — the same merge preconditions as race.Pick.
func checkBaseBranchClean(repo, baseBranch string) error {
	if strings.TrimSpace(repo) == "" {
		return errors.New("cannot merge: run has no repository path")
	}
	if fi, err := os.Stat(repo); err != nil || !fi.IsDir() {
		return fmt.Errorf("cannot merge: repository %s does not exist", repo)
	}
	if baseBranch == "" || baseBranch == "HEAD" {
		return errors.New("cannot merge: the run started from a detached HEAD, so there is no base branch to merge into (merge the integration branch manually)")
	}
	out, err := git(repo, "symbolic-ref", "--short", "-q", "HEAD")
	cur := strings.TrimSpace(out)
	if err != nil || cur == "" {
		return fmt.Errorf("cannot merge: %s has a detached HEAD; check out %s first", repo, baseBranch)
	}
	if cur != baseBranch {
		return fmt.Errorf("cannot merge: %s is on branch %q but the run started from %q; check out %s first",
			repo, cur, baseBranch, baseBranch)
	}
	status, err := race.GitStatus(repo)
	if err != nil {
		return fmt.Errorf("cannot merge: %w", err)
	}
	if status != "" {
		return fmt.Errorf("cannot merge: %s has uncommitted changes; commit or stash them first", repo)
	}
	return nil
}

// runSessionNames lists the run's task session names in deterministic order.
func runSessionNames(run *RunState) []string {
	names := make([]string, 0, len(run.Tasks))
	ids := make([]string, 0, len(run.Tasks))
	for id := range run.Tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if t := run.Tasks[id]; t != nil && t.Session != "" {
			names = append(names, t.Session)
		}
	}
	return names
}

// CleanRun kills task sessions, removes all worktrees and branches, and marks the run stopped.
func CleanRun(run *RunState, killSession Killer) []string {
	if run == nil {
		return []string{"cleanup: nil run state"}
	}
	if killSession == nil {
		killSession = backend.Kill
	}
	var warnings []string
	for _, name := range runSessionNames(run) {
		if err := killSession(name); err != nil && !errors.Is(err, state.ErrNotFound) {
			warnings = append(warnings, fmt.Sprintf("kill %s: %v", name, err))
		}
	}
	warnings = append(warnings, CleanupRunWorktrees(run, true)...)
	now := time.Now().UTC()
	run.Phase, run.FinishedAt, run.UpdatedAt = PhaseStopped, &now, now
	if err := SaveRun(run); err != nil {
		warnings = append(warnings, err.Error())
	}
	return warnings
}

// RunDiff shows task changes against the task base, or all integrated changes.
func RunDiff(run *RunState, taskID string) (string, error) {
	wt, base := run.IntegrationWorktree, run.BaseCommit
	if taskID != "" {
		ts := run.Tasks[taskID]
		if ts == nil {
			return "", fmt.Errorf("unknown task %q", taskID)
		}
		wt, base = ts.Worktree, ts.BaseCommit
	}
	if wt == "" {
		return "", fmt.Errorf("no worktree for %q", taskID)
	}
	return race.DiffFull(wt, base)
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func samePath(a, b string) bool {
	if ra, err := filepath.EvalSymlinks(a); err == nil {
		a = ra
	}
	if rb, err := filepath.EvalSymlinks(b); err == nil {
		b = rb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func branchExists(repo, branch string) bool {
	if branch == "" {
		return false
	}
	_, err := git(repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}
