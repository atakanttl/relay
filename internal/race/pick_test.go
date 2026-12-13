package race

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/atakanttl/relay/internal/state"
)

type pickFixture struct {
	repo string
	base string
	rec  *RaceRecord
}

func (f *pickFixture) entry(name string) *EntryRecord {
	for i := range f.rec.Entries {
		if f.rec.Entries[i].Entry == name {
			return &f.rec.Entries[i]
		}
	}
	panic("no entry " + name)
}

// newPickFixture creates a repo plus one real worktree/branch per entry name.
func newPickFixture(t *testing.T, names ...string) *pickFixture {
	t.Helper()
	setupState(t)
	repo, base := newRepo(t)
	run(t, repo, "git", "config", "user.name", "t")
	run(t, repo, "git", "config", "user.email", "t@example.com")
	wtRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec := &RaceRecord{
		ID: "r7f3", Task: "Fix the flaky TestCacheExpiry\nmore details", Repo: repo,
		BaseBranch: "main", BaseCommit: base, Status: StatusDone,
	}
	for _, n := range names {
		wt := filepath.Join(wtRoot, "wt-"+n)
		br := "relay/r7f3-" + n
		run(t, repo, "git", "worktree", "add", "-q", "-b", br, wt, base)
		run(t, wt, "git", "config", "user.name", "t")
		run(t, wt, "git", "config", "user.email", "t@example.com")
		rec.Entries = append(rec.Entries, EntryRecord{
			Entry: n, Session: "r7f3-" + n, Brand: n, Worktree: wt, Branch: br, Status: StatusDone,
		})
	}
	return &pickFixture{repo: repo, base: base, rec: rec}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func hasBranch(repo, b string) bool {
	return exec.Command("git", "-C", repo, "show-ref", "--verify", "--quiet", "refs/heads/"+b).Run() == nil
}

func commitIn(t *testing.T, dir, file, content, msg string) {
	t.Helper()
	write(t, dir, file, content)
	run(t, dir, "git", "add", "-A")
	run(t, dir, "git", "commit", "-q", "-m", msg)
}

// fakeKiller records calls and mimics backend.Kill: a clean worktree is
// removed, and a branch with no commits ahead of base is deleted with it.
type fakeKiller struct {
	mu     sync.Mutex
	t      *testing.T
	f      *pickFixture
	mimic  bool
	err    map[string]error
	called []string
}

func (k *fakeKiller) kill(name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.called = append(k.called, name)
	if e, ok := k.err[name]; ok {
		return e
	}
	if !k.mimic {
		return nil
	}
	for _, e := range k.f.rec.Entries {
		if e.Session != name || !exists(e.Worktree) {
			continue
		}
		st, _ := GitStatus(e.Worktree)
		if st != "" {
			return nil
		}
		head := run(k.t, e.Worktree, "git", "rev-parse", "HEAD")
		run(k.t, k.f.repo, "git", "worktree", "remove", e.Worktree)
		if head == k.f.base {
			run(k.t, k.f.repo, "git", "branch", "-D", e.Branch)
		}
	}
	return nil
}

func (k *fakeKiller) killed(name string) bool {
	for _, c := range k.called {
		if c == name {
			return true
		}
	}
	return false
}

func TestPickDirtyWinnerCommittedAndLosersDiscarded(t *testing.T) {
	f := newPickFixture(t, "win", "dirty", "committed")
	w, d, c := f.entry("win"), f.entry("dirty"), f.entry("committed")
	write(t, w.Worktree, "a.txt", "one\ntwo\nthree\nfour\n")
	write(t, w.Worktree, "new.txt", "hello\n")
	write(t, d.Worktree, "junk.txt", "junk\n")
	commitIn(t, c.Worktree, "c.txt", "c\n", "c work")
	write(t, c.Worktree, "more.txt", "dirty too\n")

	k := &fakeKiller{t: t, f: f, mimic: true}
	res, err := Pick(f.rec, "win", PickOpts{KillSession: k.kill})
	if err != nil {
		t.Fatal(err)
	}
	if !res.CommittedLeftovers || res.Merged || res.BranchKept != w.Branch {
		t.Fatalf("res = %+v", res)
	}
	if strings.Join(res.DiscardedLosers, ",") != "dirty,committed" {
		t.Fatalf("discarded = %v", res.DiscardedLosers)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("warnings = %v", res.Warnings)
	}

	subject := run(t, f.repo, "git", "log", "-1", "--format=%s", w.Branch)
	if want := "race r7f3: win — Fix the flaky TestCacheExpiry"; subject != want {
		t.Fatalf("subject = %q, want %q", subject, want)
	}
	if got := run(t, f.repo, "git", "show", w.Branch+":new.txt"); got != "hello" {
		t.Fatalf("new.txt on branch = %q", got)
	}
	if got := run(t, f.repo, "git", "show", w.Branch+":a.txt"); !strings.HasSuffix(got, "four") {
		t.Fatalf("a.txt on branch = %q", got)
	}
	if exists(w.Worktree) {
		t.Fatal("winner worktree still exists")
	}
	for _, l := range []*EntryRecord{d, c} {
		if exists(l.Worktree) || hasBranch(f.repo, l.Branch) {
			t.Fatalf("loser %s not discarded (wt=%v branch=%v)", l.Entry, exists(l.Worktree), hasBranch(f.repo, l.Branch))
		}
		if !k.killed(l.Session) {
			t.Fatalf("session %s not killed", l.Session)
		}
	}
	if !k.killed(w.Session) {
		t.Fatal("winner session not killed")
	}
	if wl := run(t, f.repo, "git", "worktree", "list", "--porcelain"); strings.Count(wl, "worktree ") != 1 {
		t.Fatalf("worktrees left:\n%s", wl)
	}
}

func TestPickWinnerNoMergePersistsRecord(t *testing.T) {
	f := newPickFixture(t, "win", "lose")
	w := f.entry("win")
	commitIn(t, w.Worktree, "x.txt", "x\n", "x")

	res, err := Pick(f.rec, "win", PickOpts{KillSession: (&fakeKiller{t: t, f: f, mimic: true}).kill})
	if err != nil {
		t.Fatal(err)
	}
	if res.CommittedLeftovers {
		t.Fatal("nothing to commit but CommittedLeftovers set")
	}
	if exists(w.Worktree) || !hasBranch(f.repo, w.Branch) {
		t.Fatal("expected worktree removed and branch kept")
	}
	loaded, err := LoadRecord("r7f3")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Winner != "win" || loaded.PickedAt == nil || loaded.PickedAt.IsZero() {
		t.Fatalf("record not updated: winner=%q picked=%v", loaded.Winner, loaded.PickedAt)
	}
}

func TestPickZeroChangeWinnerKeepsBranchWhenKillerDeletesIt(t *testing.T) {
	f := newPickFixture(t, "win", "lose")
	w := f.entry("win")
	k := &fakeKiller{t: t, f: f, mimic: true}

	res, err := Pick(f.rec, "win", PickOpts{KillSession: k.kill})
	if err != nil {
		t.Fatal(err)
	}
	if !hasBranch(f.repo, w.Branch) {
		t.Fatal("winner branch was not kept")
	}
	if got := run(t, f.repo, "git", "rev-parse", w.Branch); got != f.base {
		t.Fatalf("branch tip = %s, want base %s", got, f.base)
	}
	if exists(w.Worktree) {
		t.Fatal("winner worktree still exists")
	}
	if res.BranchKept != w.Branch {
		t.Fatalf("BranchKept = %q", res.BranchKept)
	}
	found := false
	for _, s := range res.Warnings {
		found = found || strings.Contains(s, "recreated branch")
	}
	if !found {
		t.Fatalf("expected a recreated-branch warning, got %v", res.Warnings)
	}
}

func TestPickMergeSucceeds(t *testing.T) {
	f := newPickFixture(t, "win", "lose")
	w := f.entry("win")
	write(t, w.Worktree, "feature.txt", "feature\n") // dirty: committed by Pick

	res, err := Pick(f.rec, "win", PickOpts{Merge: true, KillSession: (&fakeKiller{t: t, f: f}).kill})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Merged || res.BranchKept != w.Branch {
		t.Fatalf("res = %+v", res)
	}
	if got := run(t, f.repo, "git", "rev-parse", "--abbrev-ref", "HEAD"); got != "main" {
		t.Fatalf("HEAD = %s", got)
	}
	if got := run(t, f.repo, "git", "show", "main:feature.txt"); got != "feature" {
		t.Fatalf("feature.txt on main = %q", got)
	}
	if parents := strings.Fields(run(t, f.repo, "git", "log", "-1", "--format=%P", "main")); len(parents) != 2 {
		t.Fatalf("expected a --no-ff merge commit, parents = %v", parents)
	}
	if st, _ := GitStatus(f.repo); st != "" {
		t.Fatalf("main checkout dirty: %q", st)
	}
	if !hasBranch(f.repo, w.Branch) {
		t.Fatal("winner branch should be kept after merge")
	}
	if loaded, _ := LoadRecord("r7f3"); loaded == nil || loaded.Winner != "win" {
		t.Fatalf("record = %+v", loaded)
	}
}

func assertUntouched(t *testing.T, f *pickFixture, k *fakeKiller) {
	t.Helper()
	for _, e := range f.rec.Entries {
		if !exists(e.Worktree) || !hasBranch(f.repo, e.Branch) {
			t.Fatalf("entry %s was modified (wt=%v branch=%v)", e.Entry, exists(e.Worktree), hasBranch(f.repo, e.Branch))
		}
	}
	if len(k.called) != 0 {
		t.Fatalf("sessions killed: %v", k.called)
	}
	if st, _ := GitStatus(f.entry("win").Worktree); st != "?? w.txt" {
		t.Fatalf("winner leftovers were touched: %q", st)
	}
	if f.rec.Winner != "" || f.rec.PickedAt != nil {
		t.Fatalf("record modified: %+v", f.rec)
	}
	if _, err := LoadRecord("r7f3"); err == nil {
		t.Fatal("record should not have been saved")
	}
}

func TestPickMergeRefusesDirtyCheckoutBeforeDiscarding(t *testing.T) {
	f := newPickFixture(t, "win", "lose1", "lose2")
	write(t, f.entry("win").Worktree, "w.txt", "w\n")
	write(t, f.repo, "a.txt", "locally modified\n")
	k := &fakeKiller{t: t, f: f}

	_, err := Pick(f.rec, "win", PickOpts{Merge: true, KillSession: k.kill})
	if err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("err = %v", err)
	}
	assertUntouched(t, f, k)
}

func TestPickMergeRefusesWrongBranchBeforeDiscarding(t *testing.T) {
	f := newPickFixture(t, "win", "lose")
	write(t, f.entry("win").Worktree, "w.txt", "w\n")
	run(t, f.repo, "git", "checkout", "-q", "-b", "other")
	k := &fakeKiller{t: t, f: f}

	_, err := Pick(f.rec, "win", PickOpts{Merge: true, KillSession: k.kill})
	if err == nil || !strings.Contains(err.Error(), `"other"`) || !strings.Contains(err.Error(), "main") {
		t.Fatalf("err = %v", err)
	}
	assertUntouched(t, f, k)
}

func TestPickMergeRefusesDetachedHeads(t *testing.T) {
	f := newPickFixture(t, "win", "lose")
	write(t, f.entry("win").Worktree, "w.txt", "w\n")
	k := &fakeKiller{t: t, f: f}

	for _, bb := range []string{"", "HEAD"} {
		f.rec.BaseBranch = bb
		if _, err := Pick(f.rec, "win", PickOpts{Merge: true, KillSession: k.kill}); err == nil || !strings.Contains(err.Error(), "detached") {
			t.Fatalf("BaseBranch %q: err = %v", bb, err)
		}
	}
	f.rec.BaseBranch = "main"
	run(t, f.repo, "git", "checkout", "-q", "--detach")
	if _, err := Pick(f.rec, "win", PickOpts{Merge: true, KillSession: k.kill}); err == nil || !strings.Contains(err.Error(), "detached") {
		t.Fatalf("detached checkout: err = %v", err)
	}
	assertUntouched(t, f, k)
}

func TestPickMergeConflictAbortsCleanly(t *testing.T) {
	f := newPickFixture(t, "win", "lose")
	w := f.entry("win")
	commitIn(t, w.Worktree, "a.txt", "WINNER\ntwo\nthree\n", "winner edit")
	// Main moves on after the race started, conflicting with the winner.
	commitIn(t, f.repo, "a.txt", "MAIN\ntwo\nthree\n", "main edit")
	mainTip := run(t, f.repo, "git", "rev-parse", "HEAD")

	res, err := Pick(f.rec, "win", PickOpts{Merge: true, KillSession: (&fakeKiller{t: t, f: f}).kill})
	if err == nil {
		t.Fatal("expected merge conflict error")
	}
	for _, want := range []string{"merge", w.Branch, "main", "aborted", "kept"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
	if res == nil || res.Merged || res.BranchKept != w.Branch {
		t.Fatalf("res = %+v", res)
	}
	if exec.Command("git", "-C", f.repo, "rev-parse", "-q", "--verify", "MERGE_HEAD").Run() == nil {
		t.Fatal("MERGE_HEAD still present")
	}
	if st, _ := GitStatus(f.repo); st != "" {
		t.Fatalf("main checkout not clean: %q", st)
	}
	if got := run(t, f.repo, "git", "rev-parse", "HEAD"); got != mainTip {
		t.Fatal("main HEAD moved")
	}
	if !hasBranch(f.repo, w.Branch) {
		t.Fatal("winner branch not kept")
	}
	if loaded, _ := LoadRecord("r7f3"); loaded == nil || loaded.Winner != "win" || loaded.PickedAt == nil {
		t.Fatalf("record = %+v", loaded)
	}
}

func TestPickKillErrorsAreWarnings(t *testing.T) {
	f := newPickFixture(t, "win", "lose")
	k := &fakeKiller{t: t, f: f, err: map[string]error{
		"r7f3-lose": errors.New("boom"),
		"r7f3-win":  state.ErrNotFound,
	}}
	res, err := Pick(f.rec, "win", PickOpts{KillSession: k.kill})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "boom") {
		t.Fatalf("warnings = %v", res.Warnings)
	}
	if exists(f.entry("lose").Worktree) || hasBranch(f.repo, "relay/r7f3-lose") {
		t.Fatal("loser should still be discarded after a kill error")
	}
}

func TestPickDefaultsToBackendKill(t *testing.T) {
	// No sessions exist in the isolated state dir, so backend.Kill returns
	// state.ErrNotFound for each, which must be ignored.
	f := newPickFixture(t, "win", "lose")
	res, err := Pick(f.rec, "win", PickOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("warnings = %v", res.Warnings)
	}
}

func TestPickKeepsBaseBranchEvenIfLoserRecordsIt(t *testing.T) {
	f := newPickFixture(t, "win", "lose")
	f.entry("lose").Branch = "main"
	f.entry("lose").Worktree = ""
	if _, err := Pick(f.rec, "win", PickOpts{KillSession: (&fakeKiller{t: t, f: f}).kill}); err != nil {
		t.Fatal(err)
	}
	if !hasBranch(f.repo, "main") {
		t.Fatal("base branch must never be deleted")
	}
}

func TestPickLongMultilineTaskCommitMessage(t *testing.T) {
	f := newPickFixture(t, "win")
	f.rec.Task = "\n  " + strings.Repeat("x", 300) + "  \nsecond line"
	write(t, f.entry("win").Worktree, "w.txt", "w\n")
	if _, err := Pick(f.rec, "win", PickOpts{KillSession: (&fakeKiller{t: t, f: f}).kill}); err != nil {
		t.Fatal(err)
	}
	subject := run(t, f.repo, "git", "log", "-1", "--format=%s", "relay/r7f3-win")
	want := "race r7f3: win — " + strings.Repeat("x", maxCommitSubjectRunes) + "…"
	if subject != want {
		t.Fatalf("subject = %q", subject)
	}
}

func TestPickIgnoresInheritedGitDir(t *testing.T) {
	f := newPickFixture(t, "win", "lose")
	write(t, f.entry("win").Worktree, "w.txt", "w\n")
	other, _ := newRepo(t)
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	if _, err := Pick(f.rec, "win", PickOpts{KillSession: (&fakeKiller{t: t, f: f}).kill}); err != nil {
		t.Fatal(err)
	}
	os.Unsetenv("GIT_DIR") // restored by t.Setenv cleanup; lets the run helper see f.repo
	os.Unsetenv("GIT_WORK_TREE")
	if got := run(t, f.repo, "git", "show", "relay/r7f3-win:w.txt"); got != "w" {
		t.Fatalf("w.txt = %q", got)
	}
}

func TestPlanPick(t *testing.T) {
	f := newPickFixture(t, "a", "b", "c")
	f.rec.Entries = append(f.rec.Entries, EntryRecord{Entry: "failed", Session: "r7f3-failed", Status: StatusError, Error: "cli missing"})

	if _, err := PlanPick(nil, "a", false); err == nil {
		t.Fatal("nil record should error")
	}
	if _, err := PlanPick(f.rec, "nope", false); err == nil {
		t.Fatal("unknown entry should error")
	}
	_, err := PlanPick(f.rec, "failed", false)
	if err == nil || !strings.Contains(err.Error(), "no worktree or branch") || !strings.Contains(err.Error(), "cli missing") {
		t.Fatalf("err = %v", err)
	}

	p, err := PlanPick(f.rec, "b", false)
	if err != nil {
		t.Fatal(err)
	}
	if p.RaceID != "r7f3" || p.Winner.Entry != "b" || p.Merge {
		t.Fatalf("plan = %+v", p)
	}
	var losers []string
	for _, l := range p.Losers {
		losers = append(losers, l.Entry)
	}
	if strings.Join(losers, ",") != "a,c,failed" {
		t.Fatalf("losers = %v", losers)
	}
	// Lookup by session name works too, and planning is read-only.
	if p, err := PlanPick(f.rec, "r7f3-c", true); err != nil || p.Winner.Entry != "c" || !p.Merge {
		t.Fatalf("plan = %+v, %v", p, err)
	}
	for _, e := range f.rec.Entries[:3] {
		if !exists(e.Worktree) || !hasBranch(f.repo, e.Branch) {
			t.Fatal("PlanPick modified state")
		}
	}

	f.rec.Repo = filepath.Join(f.repo, "missing")
	if _, err := PlanPick(f.rec, "a", true); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("err = %v", err)
	}
	if _, err := PlanPick(f.rec, "a", false); err != nil {
		t.Fatalf("non-merge plan should not check repo: %v", err)
	}
}

func TestPickFailedWinnerRefusedUpFront(t *testing.T) {
	f := newPickFixture(t, "a")
	f.rec.Entries = append(f.rec.Entries, EntryRecord{Entry: "failed", Session: "r7f3-failed", Status: StatusError})
	k := &fakeKiller{t: t, f: f}
	if _, err := Pick(f.rec, "failed", PickOpts{KillSession: k.kill}); err == nil {
		t.Fatal("expected error")
	}
	if len(k.called) != 0 || !exists(f.entry("a").Worktree) {
		t.Fatal("nothing should be modified")
	}
}

func TestClean(t *testing.T) {
	f := newPickFixture(t, "a", "b", "c")
	write(t, f.entry("a").Worktree, "dirty.txt", "d\n")
	commitIn(t, f.entry("b").Worktree, "b.txt", "b\n", "b work")
	write(t, f.entry("b").Worktree, "dirty2.txt", "d\n")
	f.rec.Entries = append(f.rec.Entries, EntryRecord{Entry: "failed", Session: "r7f3-failed", Status: StatusError})
	f.rec.Winner = "a"
	if err := SaveRecord(f.rec); err != nil {
		t.Fatal(err)
	}
	k := &fakeKiller{t: t, f: f, err: map[string]error{"r7f3-failed": state.ErrNotFound}}

	res, err := Clean(f.rec, k.kill)
	if err != nil {
		t.Fatal(err)
	}
	if len(k.called) != 4 {
		t.Fatalf("kill calls = %v", k.called)
	}
	if strings.Join(res.KilledSessions, ",") != "r7f3-a,r7f3-b,r7f3-c" {
		t.Fatalf("killed = %v", res.KilledSessions)
	}
	if len(res.RemovedWorktrees) != 3 || len(res.DeletedBranches) != 3 || len(res.Warnings) != 0 {
		t.Fatalf("res = %+v", res)
	}
	for _, n := range []string{"a", "b", "c"} {
		e := f.entry(n)
		if exists(e.Worktree) || hasBranch(f.repo, e.Branch) {
			t.Fatalf("entry %s not cleaned", n)
		}
	}
	if !hasBranch(f.repo, "main") {
		t.Fatal("main branch must survive")
	}
	p, _ := RecordPath("r7f3")
	if !exists(p) {
		t.Fatal("race record must be kept")
	}
	if loaded, err := LoadRecord("r7f3"); err != nil || loaded.Winner != "a" {
		t.Fatalf("record = %+v, %v", loaded, err)
	}
	// Idempotent: a second clean has nothing left to do and does not fail.
	res2, err := Clean(f.rec, (&fakeKiller{t: t, f: f}).kill)
	if err != nil || len(res2.RemovedWorktrees) != 0 || len(res2.DeletedBranches) != 0 || len(res2.Warnings) != 0 {
		t.Fatalf("second clean: %+v, %v", res2, err)
	}
	if _, err := Clean(nil, nil); err == nil {
		t.Fatal("nil record should error")
	}
}

func TestCleanKillErrorIsWarning(t *testing.T) {
	f := newPickFixture(t, "a")
	k := &fakeKiller{t: t, f: f, err: map[string]error{"r7f3-a": errors.New("stuck")}}
	res, err := Clean(f.rec, k.kill)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "stuck") || len(res.KilledSessions) != 0 {
		t.Fatalf("res = %+v", res)
	}
	if exists(f.entry("a").Worktree) || hasBranch(f.repo, "relay/r7f3-a") {
		t.Fatal("worktree and branch should still be removed")
	}
}

func TestFirstLine(t *testing.T) {
	for _, c := range []struct {
		in   string
		max  int
		want string
	}{
		{"hello", 10, "hello"},
		{"\n\n  hi there  \nrest", 10, "hi there"},
		{"abcdefghij", 5, "abcde…"},
		{"héllo wörld", 5, "héllo…"},
		{"", 5, ""},
	} {
		if got := firstLine(c.in, c.max); got != c.want {
			t.Errorf("firstLine(%q,%d) = %q, want %q", c.in, c.max, got, c.want)
		}
	}
}
