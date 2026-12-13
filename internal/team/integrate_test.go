package team

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/atakanttl/relay/internal/backend"
)

func timeNowUTC() time.Time { return time.Now().UTC() }

// gitRun runs git in dir and fails the test on error, returning stdout+stderr.
func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := backend.GitCmd(dir, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out.String())
	}
	return out.String()
}

// gitOk reports whether git in dir succeeds.
func gitOk(t *testing.T, dir string, args ...string) bool {
	t.Helper()
	cmd := backend.GitCmd(dir, args...)
	return cmd.Run() == nil
}

// newTestRepo creates a real git repo with one commit on "main" and returns
// its path and the base commit SHA.
func newTestRepo(t *testing.T) (repo, base string) {
	t.Helper()
	dir := t.TempDir()
	repo = filepath.Join(dir, "proj")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "init", "-b", "main")
	gitRun(t, repo, "config", "user.email", "relay@example.com")
	gitRun(t, repo, "config", "user.name", "relay test")
	gitRun(t, repo, "config", "commit.gpgsign", "false")
	writeFile(t, repo, "README.md", "# proj\n")
	writeFile(t, repo, ".gitignore", ".local.txt\n")
	gitRun(t, repo, "add", "-A")
	gitRun(t, repo, "commit", "-m", "init")
	base = strings.TrimSpace(gitRun(t, repo, "rev-parse", "HEAD"))
	return repo, base
}

// writeFile creates dir/rel with content, making parent directories.
func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// gitCommitAll stages everything in dir and commits it.
func gitCommitAll(t *testing.T, dir, msg string) {
	t.Helper()
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-m", msg)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// --- Worktree lifecycle --------------------------------------------------------

func TestCreateIntegrationWorktree(t *testing.T) {
	repo, base := newTestRepo(t)
	wt, br, err := CreateIntegrationWorktree(repo, "t4k2", base)
	if err != nil {
		t.Fatalf("CreateIntegrationWorktree: %v", err)
	}
	if want := filepath.Join(filepath.Dir(repo), "proj-relay-team-t4k2"); wt != want {
		t.Errorf("worktree path = %q, want %q", wt, want)
	}
	if br != "relay/team-t4k2" {
		t.Errorf("branch = %q, want relay/team-t4k2", br)
	}
	if !dirExists(wt) {
		t.Fatalf("worktree dir %s missing", wt)
	}
	if got := strings.TrimSpace(gitRun(t, wt, "rev-parse", "HEAD")); got != base {
		t.Errorf("worktree HEAD = %s, want base %s", got, base)
	}
	if got := strings.TrimSpace(gitRun(t, wt, "symbolic-ref", "--short", "HEAD")); got != br {
		t.Errorf("worktree branch = %q, want %q", got, br)
	}

	if err := RemoveWorktree(repo, wt, br, true); err != nil {
		t.Fatalf("RemoveWorktree: %v", err)
	}
	if dirExists(wt) {
		t.Error("worktree dir should be gone")
	}
	if gitOk(t, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+br) {
		t.Error("branch should be deleted")
	}
}

func TestCreateTaskWorktree(t *testing.T) {
	repo, base := newTestRepo(t)
	wt, br, err := CreateTaskWorktree(repo, "t4k2", "cli", base)
	if err != nil {
		t.Fatalf("CreateTaskWorktree: %v", err)
	}
	if want := filepath.Join(filepath.Dir(repo), "proj-relay-t4k2-cli"); wt != want {
		t.Errorf("worktree path = %q, want %q", wt, want)
	}
	if br != "relay/t4k2-cli" {
		t.Errorf("branch = %q, want relay/t4k2-cli", br)
	}
	if _, _, err := CreateTaskWorktree(repo, "t4k2", "Bad ID", base); err == nil {
		t.Error("invalid task id should be rejected")
	}
}

func TestCreateWorktreeErrors(t *testing.T) {
	repo, base := newTestRepo(t)
	if _, _, err := CreateIntegrationWorktree(repo, "t4k2", "no-such-commit"); err == nil {
		t.Error("unknown base commit should error")
	}
	if _, _, err := CreateIntegrationWorktree(repo, "-evil", base); err == nil {
		t.Error("invalid run id should be rejected")
	}
	wt, br, err := CreateIntegrationWorktree(repo, "t4k2", "")
	if err != nil {
		t.Fatalf("empty base commit should resolve to HEAD: %v", err)
	}
	defer func() { _ = RemoveWorktree(repo, wt, br, true) }()
	// Same path and branch again: error, no half-created state.
	if _, _, err := CreateIntegrationWorktree(repo, "t4k2", base); err == nil {
		t.Error("duplicate worktree should error")
	}
}

func TestRemoveWorktreeSafety(t *testing.T) {
	repo, _ := newTestRepo(t)
	// The main checkout is never removed.
	if err := RemoveWorktree(repo, repo, "main", false); err != nil {
		t.Fatalf("RemoveWorktree on main checkout = %v", err)
	}
	if !dirExists(repo) {
		t.Fatal("main checkout was removed")
	}
	// Deleting a checked-out branch surfaces as an error (joined), not silence.
	if err := RemoveWorktree(repo, "", "main", true); err == nil {
		t.Error("deleting the checked-out branch should error")
	}
	// Missing paths are not an error.
	if err := RemoveWorktree(repo, filepath.Join(t.TempDir(), "gone"), "relay/nope", true); err != nil {
		t.Errorf("RemoveWorktree on missing paths = %v, want nil", err)
	}
}

func TestCleanupRunWorktrees(t *testing.T) {
	repo, base := newTestRepo(t)
	mk := func(runID string) (*RunState, []string, []string, string) {
		integ, integBr, err := CreateIntegrationWorktree(repo, runID, base)
		if err != nil {
			t.Fatal(err)
		}
		w1, b1, err := CreateTaskWorktree(repo, runID, "a", base)
		if err != nil {
			t.Fatal(err)
		}
		w2, b2, err := CreateTaskWorktree(repo, runID, "b", base)
		if err != nil {
			t.Fatal(err)
		}
		run := &RunState{
			ID:                  runID,
			Repo:                repo,
			IntegrationBranch:   integBr,
			IntegrationWorktree: integ,
			Tasks: map[string]*TaskState{
				"a": {ID: "a", Worktree: w1, Branch: b1},
				"b": {ID: "b", Worktree: w2, Branch: b2},
			},
		}
		return run, []string{integ, w1, w2}, []string{integBr, b1, b2}, integ
	}

	t.Run("delete everything", func(t *testing.T) {
		run, wts, brs, _ := mk("ta01")
		if warns := CleanupRunWorktrees(run, true); len(warns) != 0 {
			t.Fatalf("warnings = %v, want none", warns)
		}
		for _, wt := range wts {
			if dirExists(wt) {
				t.Errorf("worktree %s still exists", wt)
			}
		}
		for _, br := range brs {
			if gitOk(t, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+br) {
				t.Errorf("branch %s still exists", br)
			}
		}
	})

	t.Run("keep integration branch", func(t *testing.T) {
		run, wts, brs, _ := mk("ta02")
		if warns := CleanupRunWorktrees(run, false); len(warns) != 0 {
			t.Fatalf("warnings = %v, want none", warns)
		}
		for _, wt := range wts {
			if dirExists(wt) {
				t.Errorf("worktree %s still exists", wt)
			}
		}
		if !gitOk(t, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+brs[0]) {
			t.Error("integration branch should be kept")
		}
		for _, br := range brs[1:] {
			if gitOk(t, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+br) {
				t.Errorf("task branch %s should be deleted", br)
			}
		}
	})

	t.Run("warnings never abort", func(t *testing.T) {
		run, _, _, integ := mk("ta03")
		notARepo := filepath.Join(t.TempDir(), "notarepo")
		if err := os.MkdirAll(notARepo, 0o755); err != nil {
			t.Fatal(err)
		}
		run.Repo = notARepo // git commands fail, but cleanup must not panic or abort
		run.Tasks["ghost"] = &TaskState{ID: "ghost", Worktree: "/nonexistent/ghost", Branch: "relay/ta03-ghost"}
		warns := CleanupRunWorktrees(run, true)
		if len(warns) == 0 {
			t.Fatal("expected warnings for the unusable repo, got none")
		}
		if !strings.HasPrefix(warns[0], "integration worktree:") {
			t.Errorf("first warning = %q, want the integration worktree failure", warns[0])
		}
		if !dirExists(integ) {
			t.Log("worktree could not be removed against a non-repo (expected); dir remains:", integ)
		}
	})

	t.Run("empty run state", func(t *testing.T) {
		if warns := CleanupRunWorktrees(nil, true); len(warns) != 1 {
			t.Errorf("nil run should produce one warning, got %v", warns)
		}
	})
}

// --- Ownership and requests ----------------------------------------------------

func TestChangedFiles(t *testing.T) {
	repo, base := newTestRepo(t)
	wt, _, err := CreateTaskWorktree(repo, "t4k2", "cli", base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = RemoveWorktree(repo, wt, "", false) }()

	// Committed change vs base.
	writeFile(t, wt, "internal/cli/a.go", "package cli\n")
	gitCommitAll(t, wt, "a")
	// Tracked file modified and staged.
	writeFile(t, wt, "README.md", "# edited\n")
	gitRun(t, wt, "add", "README.md")
	// Untracked file.
	writeFile(t, wt, "internal/cli/b.go", "package cli\n")
	// Ignored file: must not appear.
	writeFile(t, wt, ".local.txt", "ignored\n")

	files, err := ChangedFiles(wt, base)
	if err != nil {
		t.Fatalf("ChangedFiles: %v", err)
	}
	want := []string{"README.md", "internal/cli/a.go", "internal/cli/b.go"}
	if len(files) != len(want) {
		t.Fatalf("ChangedFiles = %v, want %v", files, want)
	}
	for i := range want {
		if files[i] != want[i] {
			t.Errorf("ChangedFiles[%d] = %q, want %q (full: %v)", i, files[i], want[i], files)
		}
	}

	if _, err := ChangedFiles(wt, ""); err == nil {
		t.Error("empty base commit should error")
	}
	if _, err := ChangedFiles(wt, "-bad"); err == nil {
		t.Error("dash-prefixed base commit should error")
	}
	if _, err := ChangedFiles(filepath.Join(t.TempDir(), "nowhere"), base); err == nil {
		t.Error("non-repo worktree should error")
	}
}

func TestCheckOwnership(t *testing.T) {
	repo, base := newTestRepo(t)
	wt, _, err := CreateTaskWorktree(repo, "t4k2", "cli", base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = RemoveWorktree(repo, wt, "", false) }()

	writeFile(t, wt, "cmd/main.go", "package main\n")
	writeFile(t, wt, "internal/provider/claude/x.go", "package claude\n")
	writeFile(t, wt, "internal/other/z.go", "package other\n")
	writeFile(t, wt, RequestsFile, "- please bump go.mod\n")

	owns := []string{"cmd/**", "internal/provider/claude/**"}
	violations, changed, err := CheckOwnership(wt, base, owns, nil)
	if err != nil {
		t.Fatalf("CheckOwnership: %v", err)
	}
	if len(violations) != 1 || violations[0] != "internal/other/z.go" {
		t.Errorf("violations = %v, want [internal/other/z.go]", violations)
	}
	if len(changed) != 4 || !contains(changed, RequestsFile) {
		t.Errorf("changed = %v, want all four files including the requests file", changed)
	}

	// A custom matcher replaces the fallback entirely.
	ownsEverything := []string{"mine"}
	custom := func(pattern, path string) bool { return pattern == "mine" }
	violations, _, err = CheckOwnership(wt, base, ownsEverything, custom)
	if err != nil {
		t.Fatalf("CheckOwnership with custom matcher: %v", err)
	}
	if len(violations) != 0 {
		t.Errorf("custom matcher should own everything, violations = %v", violations)
	}
	// The same owns list under the fallback matcher flags everything.
	violations, _, err = CheckOwnership(wt, base, ownsEverything, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 3 {
		t.Errorf("fallback matcher violations = %v, want the three unowned files", violations)
	}

	// Brace globs work in the fallback matcher.
	ownsBrace := []string{"cmd/**", "internal/provider/{agy,claude}/**", RequestsFile}
	violations, _, err = CheckOwnership(wt, base, ownsBrace, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 1 || violations[0] != "internal/other/z.go" {
		t.Errorf("brace-glob violations = %v, want [internal/other/z.go]", violations)
	}
}

func TestReadAndRemoveRequests(t *testing.T) {
	repo, base := newTestRepo(t)
	wt, _, err := CreateTaskWorktree(repo, "t4k2", "cli", base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = RemoveWorktree(repo, wt, "", false) }()

	// Missing file: empty string, no error.
	if got, err := ReadAndRemoveRequests(wt); err != nil || got != "" {
		t.Fatalf("ReadAndRemoveRequests on missing = (%q, %v), want empty and nil", got, err)
	}

	writeFile(t, wt, RequestsFile, "\n- add zod to go.mod: needed for validation\n\n")
	got, err := ReadAndRemoveRequests(wt)
	if err != nil {
		t.Fatalf("ReadAndRemoveRequests: %v", err)
	}
	if want := "- add zod to go.mod: needed for validation"; got != want {
		t.Errorf("requests = %q, want %q (trimmed)", got, want)
	}
	if _, err := os.Stat(filepath.Join(wt, RequestsFile)); !os.IsNotExist(err) {
		t.Errorf("requests file should be removed, stat err = %v", err)
	}
}

func TestCommitLeftovers(t *testing.T) {
	repo, base := newTestRepo(t)
	wt, _, err := CreateTaskWorktree(repo, "t4k2", "cli", base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = RemoveWorktree(repo, wt, "", false) }()

	writeFile(t, wt, "internal/cli/wip.go", "package cli\n")
	writeFile(t, wt, RequestsFile, "- deferred: rename Report.Run\n")

	committed, err := CommitLeftovers(wt, "wip: cli leftovers")
	if err != nil {
		t.Fatalf("CommitLeftovers: %v", err)
	}
	if !committed {
		t.Fatal("CommitLeftovers should create a commit")
	}
	names := gitRun(t, wt, "show", "--pretty=format:", "--name-only", "HEAD")
	if !strings.Contains(names, "internal/cli/wip.go") {
		t.Errorf("commit should contain the leftover file:\n%s", names)
	}
	if strings.Contains(names, RequestsFile) {
		t.Errorf("commit must never contain the requests file:\n%s", names)
	}
	if _, err := os.Stat(filepath.Join(wt, RequestsFile)); !os.IsNotExist(err) {
		t.Error("requests file should have been removed before committing")
	}
	if st, err := gitStatusClean(t, wt); err != nil || !st {
		t.Errorf("worktree should be clean after commit: err=%v", err)
	}

	// Nothing left: no new commit.
	committed, err = CommitLeftovers(wt, "wip: cli leftovers")
	if err != nil {
		t.Fatalf("CommitLeftovers again: %v", err)
	}
	if committed {
		t.Error("CommitLeftovers should report no commit when the tree is clean")
	}

	// Only a requests file: removed, nothing committed.
	writeFile(t, wt, RequestsFile, "- only a request\n")
	committed, err = CommitLeftovers(wt, "wip: cli leftovers")
	if err != nil {
		t.Fatalf("CommitLeftovers with only requests: %v", err)
	}
	if committed {
		t.Error("a lone requests file must not produce a commit")
	}
	if _, err := os.Stat(filepath.Join(wt, RequestsFile)); !os.IsNotExist(err) {
		t.Error("lone requests file should have been removed")
	}
}

func gitStatusClean(t *testing.T, dir string) (bool, error) {
	t.Helper()
	st, err := gitStatusRaw(dir)
	return st == "", err
}

func gitStatusRaw(dir string) (string, error) {
	cmd := backend.GitCmd(dir, "status", "--porcelain")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

// --- Merging -------------------------------------------------------------------

func TestMergeBranches(t *testing.T) {
	repo, base := newTestRepo(t)
	integ, integBr, err := CreateIntegrationWorktree(repo, "t4k2", base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = RemoveWorktree(repo, integ, integBr, true) }()

	wtA, brA, err := CreateTaskWorktree(repo, "t4k2", "prov-a", base)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, wtA, "internal/a/a.go", "package a\n")
	gitCommitAll(t, wtA, "a")

	wtB, brB, err := CreateTaskWorktree(repo, "t4k2", "prov-b", base)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, wtB, "internal/b/b.go", "package b\n")
	gitCommitAll(t, wtB, "b")

	if err := MergeBranches(integ, []string{brA, brB}); err != nil {
		t.Fatalf("MergeBranches: %v", err)
	}
	for _, rel := range []string{"internal/a/a.go", "internal/b/b.go"} {
		if _, err := os.Stat(filepath.Join(integ, filepath.FromSlash(rel))); err != nil {
			t.Errorf("merged file %s missing: %v", rel, err)
		}
	}
	if err := MergeBranches(integ, nil); err != nil {
		t.Errorf("MergeBranches with no branches = %v, want nil", err)
	}
	if err := MergeBranches(integ, []string{"relay/nope"}); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("missing branch error = %v, want 'does not exist'", err)
	}

	// Dirty integration worktree: refuse before touching anything.
	writeFile(t, integ, "dirty.go", "package dirty\n")
	if err := MergeBranches(integ, []string{brA}); err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Errorf("dirty integration error = %v, want 'uncommitted changes'", err)
	}
	if err := os.Remove(filepath.Join(integ, "dirty.go")); err != nil {
		t.Fatal(err)
	}
}

func TestMergeBranchesConflict(t *testing.T) {
	repo, base := newTestRepo(t)
	integ, integBr, err := CreateIntegrationWorktree(repo, "t4k2", base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = RemoveWorktree(repo, integ, integBr, true) }()

	wtA, brA, err := CreateTaskWorktree(repo, "t4k2", "left", base)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, wtA, "shared.txt", "A wins\n")
	gitCommitAll(t, wtA, "a")

	wtB, brB, err := CreateTaskWorktree(repo, "t4k2", "right", base)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, wtB, "shared.txt", "B wins\n")
	gitCommitAll(t, wtB, "b")

	err = MergeBranches(integ, []string{brA, brB})
	if err == nil {
		t.Fatal("conflicting branches should fail to merge")
	}
	if !strings.Contains(err.Error(), brB) {
		t.Errorf("conflict error should name the branch: %v", err)
	}
	// The merge was aborted: no conflicted files, first merge preserved.
	st, err := gitStatusRaw(integ)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(st, "UU") {
		t.Errorf("merge was not aborted, status:\n%s", st)
	}
	data, err := os.ReadFile(filepath.Join(integ, "shared.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(data)); got != "A wins" {
		t.Errorf("integration content after abort = %q, want %q", got, "A wins")
	}
}

func TestMergeIntegrationIntoTask(t *testing.T) {
	repo, base := newTestRepo(t)
	integ, integBr, err := CreateIntegrationWorktree(repo, "t4k2", base)
	if err != nil {
		t.Fatal(err)
	}
	// The lead applies a request on the integration branch.
	writeFile(t, integ, "internal/report/report.go", "package report\n")
	gitCommitAll(t, integ, "lead: apply blocking request")

	wt, _, err := CreateTaskWorktree(repo, "t4k2", "cli", base)
	if err != nil {
		t.Fatal(err)
	}
	if err := MergeIntegrationIntoTask(wt, integBr); err != nil {
		t.Fatalf("MergeIntegrationIntoTask: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(wt, "internal", "report", "report.go"))
	if err != nil || !strings.Contains(string(data), "package report") {
		t.Errorf("merged integration file missing in task worktree: %v", err)
	}

	// A worker that already committed its own version of the same file gets a
	// conflict; the merge must be aborted cleanly.
	wt2, _, err := CreateTaskWorktree(repo, "t4k2", "cli2", base)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt2, "internal/report/report.go", "package report // worker edit\n")
	gitCommitAll(t, wt2, "worker hack")
	if err := MergeIntegrationIntoTask(wt2, integBr); err == nil {
		t.Fatal("conflicting merge should fail")
	}
	st, err := gitStatusRaw(wt2)
	if err != nil {
		t.Fatal(err)
	}
	if st != "" {
		t.Errorf("merge should be aborted cleanly, status:\n%s", st)
	}

	// Dirty worker worktree: refuse before touching anything.
	writeFile(t, wt2, "uncommitted.go", "package x\n")
	if err := MergeIntegrationIntoTask(wt2, integBr); err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Errorf("dirty worktree error = %v, want 'uncommitted changes'", err)
	}
	if err := MergeIntegrationIntoTask(wt2, ""); err == nil {
		t.Error("empty branch should error")
	}
}

// --- Failure attribution ---------------------------------------------------------

func TestAttributeFailure(t *testing.T) {
	tasks := []TaskSpec{
		{ID: "claude", Owns: []string{"internal/provider/claude/**", "testdata/claude/**"}},
		{ID: "codex", Owns: []string{"internal/provider/codex/**"}},
		{ID: "cli", Owns: []string{"cmd/**"}},
	}

	output := `--- FAIL: TestFetch (0.00s)
    internal/provider/claude/server_test.go:12: want ok, got error
FAIL	github.com/atakanttl/relay/internal/provider/claude
FAIL github.com/atakanttl/relay/cmd/tokleft [build failed]
./internal/provider/codex/codex.go:10: nil map write
time=17:04 host=localhost:8080 level=warn something at main.go:42 exploded
`
	got := AttributeFailure(output, tasks, nil)
	want := []string{"claude", "cli", "codex"}
	if len(got) != len(want) {
		t.Fatalf("AttributeFailure = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("AttributeFailure[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}

	// Short-form package lines and root-level files.
	short := []TaskSpec{
		{ID: "codex", Owns: []string{"internal/provider/codex/**"}},
		{ID: "root", Owns: []string{"main.go"}},
	}
	got = AttributeFailure("FAIL internal/provider/codex\nerror at main.go:42", short, nil)
	if len(got) != 2 || got[0] != "codex" || got[1] != "root" {
		t.Errorf("short-form attribution = %v, want [codex root]", got)
	}

	// Unattributable output yields an empty slice.
	got = AttributeFailure("exit status 1\nmake: *** [all] Error 2\nconnection to localhost:8080 refused", tasks, nil)
	if len(got) != 0 {
		t.Errorf("unattributable output = %v, want empty", got)
	}
	// Paths that belong to no task are unattributable too.
	got = AttributeFailure("docs/README.md:3: typo", tasks, nil)
	if len(got) != 0 {
		t.Errorf("unowned path = %v, want empty", got)
	}
	// Deduplicated task IDs.
	got = AttributeFailure("a.go:1 failed\na.go:2 also failed", []TaskSpec{{ID: "solo", Owns: []string{"a.go"}}}, nil)
	if len(got) != 1 || got[0] != "solo" {
		t.Errorf("dedupe attribution = %v, want [solo]", got)
	}
	// No tasks: empty.
	if got := AttributeFailure("x.go:1 boom", nil, nil); len(got) != 0 {
		t.Errorf("no tasks attribution = %v, want empty", got)
	}
}

func TestAttributeFailureCustomMatcher(t *testing.T) {
	tasks := []TaskSpec{{ID: "cli", Owns: []string{"internal/cli/**"}}}
	match := func(pattern, path string) bool {
		return pattern == "internal/cli/**" && strings.HasPrefix(path, "internal/cli/")
	}
	got := AttributeFailure("./internal/cli/run.go:3: boom", tasks, match)
	if len(got) != 1 || got[0] != "cli" {
		t.Errorf("custom matcher attribution = %v, want [cli]", got)
	}
	// The same output under a matcher that rejects everything goes to the lead.
	reject := func(pattern, path string) bool { return false }
	if got := AttributeFailure("./internal/cli/run.go:3: boom", tasks, reject); len(got) != 0 {
		t.Errorf("rejecting matcher attribution = %v, want empty", got)
	}
}

// --- Finish -----------------------------------------------------------------------

func TestFinishRunMerge(t *testing.T) {
	testStateHome(t)
	repo, base := newTestRepo(t)
	integ, integBr, err := CreateIntegrationWorktree(repo, "t4k2", base)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, integ, "internal/x/x.go", "package x\n")
	gitCommitAll(t, integ, "wave 1")
	wt, br, err := CreateTaskWorktree(repo, "t4k2", "cli", base)
	if err != nil {
		t.Fatal(err)
	}

	run := &RunState{
		ID:                  "t4k2",
		Repo:                repo,
		BaseBranch:          "main",
		BaseCommit:          base,
		IntegrationBranch:   integBr,
		IntegrationWorktree: integ,
		LeadSession:         "t4k2-lead",
		Tasks: map[string]*TaskState{
			"cli": {ID: "cli", Session: "t4k2-cli", Worktree: wt, Branch: br},
		},
		CreatedAt: timeNowUTC(),
	}
	var killed []string
	killer := func(name string) error {
		killed = append(killed, name)
		return nil
	}

	if err := FinishRun(run, true, killer); err != nil {
		t.Fatalf("FinishRun: %v", err)
	}

	// Merged into main with --no-ff (merge commit with two parents).
	data, err := os.ReadFile(filepath.Join(repo, "internal", "x", "x.go"))
	if err != nil || !strings.Contains(string(data), "package x") {
		t.Errorf("merged file missing on main: %v", err)
	}
	parents := strings.Fields(strings.TrimSpace(gitRun(t, repo, "log", "-1", "--pretty=%P")))
	if len(parents) != 2 {
		t.Errorf("HEAD should be a merge commit with 2 parents, got %d (%v)", len(parents), parents)
	}

	// Sessions killed, worktrees and branches gone.
	if !contains(killed, "t4k2-lead") || !contains(killed, "t4k2-cli") {
		t.Errorf("killed sessions = %v, want lead and cli", killed)
	}
	if dirExists(integ) || dirExists(wt) {
		t.Error("worktrees should be removed")
	}
	if gitOk(t, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+integBr) ||
		gitOk(t, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+br) {
		t.Error("integration and task branches should be deleted")
	}

	// Run record marked done and persisted.
	if run.Phase != PhaseDone || run.FinishedAt == nil {
		t.Errorf("run phase = %q, finished = %v, want done and set", run.Phase, run.FinishedAt)
	}
	loaded, err := LoadRun("t4k2")
	if err != nil {
		t.Fatalf("LoadRun after finish: %v", err)
	}
	if loaded.Phase != PhaseDone || loaded.FinishedAt == nil {
		t.Errorf("persisted run = phase %q finished %v, want done and set", loaded.Phase, loaded.FinishedAt)
	}
}

func TestFinishRunNoMerge(t *testing.T) {
	testStateHome(t)
	repo, base := newTestRepo(t)
	integ, integBr, err := CreateIntegrationWorktree(repo, "t4k2", base)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, integ, "internal/y/y.go", "package y\n")
	gitCommitAll(t, integ, "wave 2")

	run := &RunState{
		ID:                  "t4k2",
		Repo:                repo,
		BaseBranch:          "main",
		IntegrationBranch:   integBr,
		IntegrationWorktree: integ,
		CreatedAt:           timeNowUTC(),
	}
	if err := FinishRun(run, false, func(string) error { return nil }); err != nil {
		t.Fatalf("FinishRun: %v", err)
	}
	// Main untouched; integration branch kept for a later manual merge.
	if _, err := os.Stat(filepath.Join(repo, "internal", "y", "y.go")); !os.IsNotExist(err) {
		t.Error("main checkout should not have the integration change")
	}
	if !gitOk(t, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+integBr) {
		t.Error("integration branch should be kept without --merge")
	}
	if dirExists(integ) {
		t.Error("integration worktree should be removed")
	}
	if run.Phase != PhaseDone {
		t.Errorf("phase = %q, want done", run.Phase)
	}
}

func TestFinishRunPreconditions(t *testing.T) {
	testStateHome(t)
	mkRun := func(t *testing.T) (*RunState, string, string) {
		repo, base := newTestRepo(t)
		integ, integBr, err := CreateIntegrationWorktree(repo, "t4k2", base)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, integ, "internal/z/z.go", "package z\n")
		gitCommitAll(t, integ, "wave 1")
		return &RunState{
			ID:                  "t4k2",
			Repo:                repo,
			BaseBranch:          "main",
			IntegrationBranch:   integBr,
			IntegrationWorktree: integ,
			CreatedAt:           timeNowUTC(),
		}, repo, integBr
	}

	t.Run("dirty main checkout", func(t *testing.T) {
		run, repo, _ := mkRun(t)
		writeFile(t, repo, "README.md", "# dirty\n")
		var killed []string
		err := FinishRun(run, true, func(name string) error { killed = append(killed, name); return nil })
		if err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
			t.Fatalf("dirty main error = %v, want 'uncommitted changes'", err)
		}
		if len(killed) != 0 {
			t.Errorf("no sessions should be killed on a failed finish: %v", killed)
		}
		if run.Phase == PhaseDone {
			t.Error("run must not be marked done on a failed finish")
		}
	})

	t.Run("wrong branch checked out", func(t *testing.T) {
		run, repo, _ := mkRun(t)
		gitRun(t, repo, "switch", "-c", "other-branch")
		err := FinishRun(run, true, func(string) error { return nil })
		if err == nil || !strings.Contains(err.Error(), `"other-branch"`) {
			t.Fatalf("wrong branch error = %v, want it to name the current branch", err)
		}
	})

	t.Run("detached base branch", func(t *testing.T) {
		run, _, _ := mkRun(t)
		run.BaseBranch = "HEAD"
		err := FinishRun(run, true, func(string) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "detached HEAD") {
			t.Fatalf("detached base error = %v, want 'detached HEAD'", err)
		}
	})

	t.Run("missing integration branch", func(t *testing.T) {
		run, _, _ := mkRun(t)
		run.IntegrationBranch = ""
		if err := FinishRun(run, true, func(string) error { return nil }); err == nil {
			t.Fatal("empty integration branch should error")
		}
	})
}
