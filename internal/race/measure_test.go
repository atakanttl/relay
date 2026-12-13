package race

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func run(t *testing.T, dir string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func gitEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo creates a repo with one commit (a.txt: 3 lines) and returns dir and base SHA.
func newRepo(t *testing.T) (string, string) {
	t.Helper()
	gitEnv(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run(t, dir, "git", "init", "-q", "-b", "main")
	write(t, dir, "a.txt", "one\ntwo\nthree\n")
	run(t, dir, "git", "add", "-A")
	run(t, dir, "git", "commit", "-q", "-m", "init")
	return dir, run(t, dir, "git", "rev-parse", "HEAD")
}

func TestInspectRepo(t *testing.T) {
	dir, base := newRepo(t)
	sub := filepath.Join(dir, "sub")
	_ = os.MkdirAll(sub, 0o755)

	info, err := InspectRepo(sub)
	if err != nil {
		t.Fatal(err)
	}
	if info.Root != dir || info.Branch != "main" || info.Commit != base || info.ShortCommit != base[:7] || info.Status != "" {
		t.Fatalf("info = %+v", info)
	}

	write(t, dir, "a.txt", "changed\n")
	write(t, dir, "new.txt", "x")
	info, err = InspectRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Status != " M a.txt\n?? new.txt" {
		t.Errorf("status = %q", info.Status)
	}
	st, err := GitStatus(dir)
	if err != nil || st != info.Status {
		t.Errorf("GitStatus = %q, %v", st, err)
	}

	run(t, dir, "git", "checkout", "-q", "--detach")
	info, err = InspectRepo(dir)
	if err != nil || info.Branch != "HEAD" {
		t.Errorf("detached: %+v, %v", info, err)
	}
}

func TestInspectRepoIgnoresGitDirEnv(t *testing.T) {
	dir, _ := newRepo(t)
	other := t.TempDir()
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	info, err := InspectRepo(dir)
	if err != nil || info.Root != dir {
		t.Fatalf("info = %+v, err = %v", info, err)
	}
}

func TestInspectRepoErrors(t *testing.T) {
	gitEnv(t)
	plain := t.TempDir()
	if _, err := InspectRepo(plain); err == nil || !strings.Contains(err.Error(), "git repository") {
		t.Errorf("non-repo err = %v", err)
	}
	empty := t.TempDir()
	run(t, empty, "git", "init", "-q")
	if _, err := InspectRepo(empty); err == nil || !strings.Contains(err.Error(), "at least one commit") {
		t.Errorf("no-commit err = %v", err)
	}
}

func TestMeasureDiffClean(t *testing.T) {
	dir, base := newRepo(t)
	d, err := MeasureDiff(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	if *d != (DiffStat{}) {
		t.Fatalf("clean diff = %+v", d)
	}
	txt, err := DiffStatText(dir, base)
	if err != nil || strings.TrimSpace(txt) != "" {
		t.Errorf("stat text = %q, %v", txt, err)
	}
	full, err := DiffFull(dir, base)
	if err != nil || full != "" {
		t.Errorf("full = %q, %v", full, err)
	}
}

func TestMeasureDiffUncommitted(t *testing.T) {
	dir, base := newRepo(t)
	write(t, dir, "a.txt", "one\nTWO\nthree\nfour\n") // +2 -1
	d, err := MeasureDiff(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	if *d != (DiffStat{Files: 1, Insertions: 2, Deletions: 1}) {
		t.Fatalf("diff = %+v", d)
	}
}

func TestMeasureDiffUntracked(t *testing.T) {
	dir, base := newRepo(t)
	write(t, dir, "new/b.txt", "x\ny\n")
	write(t, dir, "c.txt", "z\n")
	d, err := MeasureDiff(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	if *d != (DiffStat{Files: 2, Insertions: 3, Deletions: 0}) {
		t.Fatalf("diff = %+v", d)
	}
	txt, _ := DiffStatText(dir, base)
	if !strings.Contains(txt, "new/b.txt") || !strings.Contains(txt, "c.txt") {
		t.Errorf("stat text missing untracked:\n%s", txt)
	}
	full, _ := DiffFull(dir, base)
	if !strings.Contains(full, "+++ b/new/b.txt") || !strings.Contains(full, "+x") {
		t.Errorf("full diff missing untracked:\n%s", full)
	}
}

func TestMeasureDiffCommitted(t *testing.T) {
	dir, base := newRepo(t)
	write(t, dir, "a.txt", "one\n") // -2
	run(t, dir, "git", "commit", "-q", "-am", "shrink")
	write(t, dir, "d.txt", "1\n2\n3\n") // committed +3
	run(t, dir, "git", "add", "-A")
	run(t, dir, "git", "commit", "-q", "-m", "add d")

	d, err := MeasureDiff(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	if *d != (DiffStat{Files: 2, Insertions: 3, Deletions: 2}) {
		t.Fatalf("committed diff = %+v", d)
	}
}

func TestMeasureDiffMixed(t *testing.T) {
	dir, base := newRepo(t)
	write(t, dir, "committed.txt", "c1\n")
	run(t, dir, "git", "add", "-A")
	run(t, dir, "git", "commit", "-q", "-m", "c")
	write(t, dir, "a.txt", "one\ntwo\n")  // uncommitted -1
	write(t, dir, "untracked.txt", "u\n") // untracked +1
	d, err := MeasureDiff(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	if *d != (DiffStat{Files: 3, Insertions: 2, Deletions: 1}) {
		t.Fatalf("mixed diff = %+v", d)
	}
}

func TestMeasureDiffLinkedWorktreeAndIgnored(t *testing.T) {
	dir, base := newRepo(t)
	write(t, dir, ".gitignore", "*.log\n")
	run(t, dir, "git", "add", "-A")
	run(t, dir, "git", "commit", "-q", "-m", "ignore")
	base = run(t, dir, "git", "rev-parse", "HEAD")
	wt := filepath.Join(filepath.Dir(dir), filepath.Base(dir)+"-wt")
	run(t, dir, "git", "worktree", "add", "-q", "-b", "relay/x", wt, base)
	defer os.RemoveAll(wt)

	write(t, wt, "f.go", "package f\n")
	write(t, wt, "noise.log", "ignored\n")
	d, err := MeasureDiff(wt, base)
	if err != nil {
		t.Fatal(err)
	}
	if *d != (DiffStat{Files: 1, Insertions: 1}) {
		t.Fatalf("diff = %+v", d)
	}
	// Main checkout is untouched.
	if st, _ := GitStatus(dir); st != "" {
		t.Errorf("main status = %q", st)
	}
}

func TestMeasureDiffBadBase(t *testing.T) {
	dir, _ := newRepo(t)
	if _, err := MeasureDiff(dir, ""); err == nil {
		t.Error("empty base should fail")
	}
	if _, err := MeasureDiff(dir, "--output=/tmp/x"); err == nil {
		t.Error("option-like base should fail")
	}
	if _, err := MeasureDiff(dir, "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"); err == nil {
		t.Error("unknown base should fail")
	}
	if _, err := DiffFull(dir, ""); err == nil {
		t.Error("empty base should fail")
	}
}

func TestParseShortstat(t *testing.T) {
	cases := map[string]DiffStat{
		"":                                  {},
		" 1 file changed, 1 insertion(+)\n": {1, 1, 0},
		" 1 file changed, 1 deletion(-)\n":  {1, 0, 1},
		" 3 files changed, 41 insertions(+), 12 deletions(-)": {3, 41, 12},
		" 2 files changed\n": {2, 0, 0},
	}
	for in, want := range cases {
		if got := parseShortstat(in); *got != want {
			t.Errorf("parseShortstat(%q) = %+v, want %+v", in, got, want)
		}
	}
}

func TestRunCheckPass(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "sub", "dir", "c.log")
	res, err := RunCheck(context.Background(), dir, "echo out; echo err 1>&2; pwd", 10*time.Second, log)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || res.TimedOut || res.DurationMs < 0 {
		t.Fatalf("res = %+v", res)
	}
	data, _ := os.ReadFile(log)
	real, _ := filepath.EvalSymlinks(dir)
	for _, want := range []string{"out\n", "err\n", real} {
		if !strings.Contains(string(data), want) {
			t.Errorf("log missing %q:\n%s", want, data)
		}
	}
	st, _ := os.Stat(log)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("log perm = %v", st.Mode().Perm())
	}
	pst, _ := os.Stat(filepath.Dir(log))
	if pst.Mode().Perm() != 0o700 {
		t.Errorf("log dir perm = %v", pst.Mode().Perm())
	}
}

func TestRunCheckFail(t *testing.T) {
	log := filepath.Join(t.TempDir(), "c.log")
	res, err := RunCheck(context.Background(), t.TempDir(), "echo boom; exit 3", 10*time.Second, log)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || res.TimedOut {
		t.Fatalf("res = %+v", res)
	}
	if data, _ := os.ReadFile(log); string(data) != "boom\n" {
		t.Errorf("log = %q", data)
	}
	// Command not found => sh exit 127, not an error.
	res, err = RunCheck(context.Background(), t.TempDir(), "definitely-not-a-command-xyz", 10*time.Second, log)
	if err != nil || res.ExitCode != 127 {
		t.Errorf("not found: %+v, %v", res, err)
	}
}

func TestRunCheckTruncatesOldLog(t *testing.T) {
	log := filepath.Join(t.TempDir(), "c.log")
	_ = os.WriteFile(log, []byte("old old old old old old\n"), 0o644)
	if _, err := RunCheck(context.Background(), t.TempDir(), "echo new", 0, log); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(log); string(data) != "new\n" {
		t.Errorf("log = %q", data)
	}
	if st, _ := os.Stat(log); st.Mode().Perm() != 0o600 {
		t.Errorf("perm = %v", st.Mode().Perm())
	}
}

func TestRunCheckErrors(t *testing.T) {
	log := filepath.Join(t.TempDir(), "c.log")
	if _, err := RunCheck(context.Background(), t.TempDir(), "  ", time.Second, log); err == nil {
		t.Error("empty command should fail")
	}
	if _, err := RunCheck(context.Background(), filepath.Join(t.TempDir(), "missing"), "true", time.Second, log); err == nil {
		t.Error("missing worktree should fail")
	}
}

func TestRunCheckUsesCleanGitEnv(t *testing.T) {
	t.Setenv("GIT_DIR", "/nonexistent/.git")
	t.Setenv("KEEP_ME", "yes")
	log := filepath.Join(t.TempDir(), "c.log")
	res, err := RunCheck(context.Background(), t.TempDir(), `echo "[${GIT_DIR-unset}] [$KEEP_ME]"`, 5*time.Second, log)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	if data, _ := os.ReadFile(log); string(data) != "[unset] [yes]\n" {
		t.Errorf("log = %q", data)
	}
}

func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

func waitDead(pid int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return !processAlive(pid)
}

func readPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pid file %s never appeared", path)
	return 0
}

func TestRunCheckTimeoutKillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	log := filepath.Join(t.TempDir(), "c.log")
	// Background grandchild holds the log fd; parent shell waits on it.
	cmd := "echo started; sleep 60 & echo $! > child.pid; wait"

	start := time.Now()
	res, err := RunCheck(context.Background(), dir, cmd, 700*time.Millisecond, log)
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut {
		t.Fatalf("expected TimedOut: %+v", res)
	}
	if res.ExitCode == 0 {
		t.Errorf("timed out exit code should be non-zero: %+v", res)
	}
	if el := time.Since(start); el > 10*time.Second {
		t.Errorf("took %v", el)
	}
	child := readPID(t, pidFile)
	if !waitDead(child, 3*time.Second) {
		_ = syscall.Kill(child, syscall.SIGKILL)
		t.Fatalf("grandchild %d survived timeout", child)
	}
	if data, _ := os.ReadFile(log); !strings.Contains(string(data), "started") {
		t.Errorf("partial output lost: %q", data)
	}
}

func TestRunCheckTimeoutEscalatesToSIGKILL(t *testing.T) {
	old := checkKillGrace
	checkKillGrace = 300 * time.Millisecond
	defer func() { checkKillGrace = old }()

	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "c.log")
	// Everything in the group ignores SIGTERM.
	cmd := "trap '' TERM; (trap '' TERM; echo $$ > child.pid; sleep 60) & while :; do sleep 1; done"
	res, err := RunCheck(context.Background(), dir, cmd, 500*time.Millisecond, log)
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut {
		t.Fatalf("expected TimedOut: %+v", res)
	}
	child := readPID(t, filepath.Join(dir, "child.pid"))
	if !waitDead(child, 3*time.Second) {
		_ = syscall.Kill(child, syscall.SIGKILL)
		t.Fatalf("SIGTERM-ignoring child %d survived", child)
	}
}

func TestRunCheckSIGKILLsSurvivorsAfterLeaderExitsOnTerm(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "c.log")
	// Leader dies on SIGTERM, but a child ignores it and must still be reaped.
	cmd := "(trap '' TERM; echo $$ > child.pid; sleep 60) & wait"
	res, err := RunCheck(context.Background(), dir, cmd, 500*time.Millisecond, log)
	if err != nil || !res.TimedOut {
		t.Fatalf("%+v, %v", res, err)
	}
	child := readPID(t, filepath.Join(dir, "child.pid"))
	if !waitDead(child, 3*time.Second) {
		_ = syscall.Kill(child, syscall.SIGKILL)
		t.Fatalf("child %d survived", child)
	}
}

func TestRunCheckParentContextCancel(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "c.log")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()
	res, err := RunCheck(ctx, dir, "sleep 60 & echo $! > child.pid; wait", time.Minute, log)
	if err == nil || res != nil {
		t.Fatalf("want ctx error, got %+v, %v", res, err)
	}
	child := readPID(t, filepath.Join(dir, "child.pid"))
	if !waitDead(child, 3*time.Second) {
		_ = syscall.Kill(child, syscall.SIGKILL)
		t.Fatalf("child %d survived cancel", child)
	}
}

func TestRunCheckNoTimeout(t *testing.T) {
	log := filepath.Join(t.TempDir(), "c.log")
	res, err := RunCheck(context.Background(), t.TempDir(), "sleep 0.2", 0, log)
	if err != nil || res.ExitCode != 0 || res.TimedOut {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestTailFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.log")

	var sb strings.Builder
	for i := 1; i <= 5000; i++ {
		sb.WriteString("line " + strconv.Itoa(i) + "\n")
	}
	_ = os.WriteFile(p, []byte(sb.String()), 0o600)
	got, err := TailFile(p, 3)
	if err != nil || got != "line 4998\nline 4999\nline 5000" {
		t.Errorf("tail 3 = %q, %v", got, err)
	}
	got, _ = TailFile(p, 20)
	if lines := strings.Split(got, "\n"); len(lines) != 20 || lines[0] != "line 4981" {
		t.Errorf("tail 20: %d lines, first %q", len(lines), lines[0])
	}
	got, _ = TailFile(p, 100000)
	if strings.Count(got, "\n") != 4999 || !strings.HasPrefix(got, "line 1\n") {
		t.Errorf("whole file tail wrong (%d newlines)", strings.Count(got, "\n"))
	}

	small := map[string]string{
		"a\nb\nc":     "b\nc", // no trailing newline
		"a\nb\nc\n\n": "b\nc", // trailing blank lines trimmed
		"only":        "only", // single line
		"":            "",     // empty
		"\n\n\n":      "",     // only newlines
		"x\n\ny\n":    "\ny",  // blank line inside the window
	}
	for content, want := range small {
		_ = os.WriteFile(p, []byte(content), 0o600)
		if got, err := TailFile(p, 2); err != nil || got != want {
			t.Errorf("TailFile(%q, 2) = %q, %v; want %q", content, got, err, want)
		}
	}
	if got, err := TailFile(p, 0); err != nil || got != "" {
		t.Errorf("lines=0: %q, %v", got, err)
	}
	if _, err := TailFile(filepath.Join(dir, "missing"), 5); err == nil || !os.IsNotExist(err) {
		t.Errorf("missing file err = %v", err)
	}
}

func TestTailFileLongLinesAcrossChunks(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.log")
	l1 := strings.Repeat("a", 20000)
	l2 := strings.Repeat("b", 20000)
	_ = os.WriteFile(p, []byte("first\n"+l1+"\n"+l2+"\n"), 0o600)
	got, err := TailFile(p, 2)
	if err != nil || got != l1+"\n"+l2 {
		t.Errorf("long lines: len=%d err=%v", len(got), err)
	}
	got, _ = TailFile(p, 1)
	if got != l2 {
		t.Errorf("tail 1 len=%d", len(got))
	}
}

func TestDiffDoesNotMutateGitIndex(t *testing.T) {
	dir, base := newRepo(t)
	write(t, dir, "untracked.txt", "hello\nworld\n")

	before, err := GitStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if before != "?? untracked.txt" {
		t.Fatalf("unexpected initial status: %q", before)
	}

	stat, err := MeasureDiff(dir, base)
	if err != nil {
		t.Fatalf("MeasureDiff: %v", err)
	}
	if stat.Files != 1 || stat.Insertions != 2 {
		t.Fatalf("MeasureDiff = %+v, want 1 file / 2 insertions", stat)
	}
	if full, err := DiffFull(dir, base); err != nil || !strings.Contains(full, "+hello") {
		t.Fatalf("DiffFull = %q, %v", full, err)
	}
	if text, err := DiffStatText(dir, base); err != nil || !strings.Contains(text, "untracked.txt") {
		t.Fatalf("DiffStatText = %q, %v", text, err)
	}

	after, err := GitStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("git status changed after read-only diff: before=%q after=%q", before, after)
	}
}
