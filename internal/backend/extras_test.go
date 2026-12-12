package backend

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/atakanttl/relay/internal/state"
)

func TestParseHCLsJSON(t *testing.T) {
	arrJSON := []byte(`[{"address":"t1","name":"s1","state":"live"},{"address":"t2","name":"s2","state":"finished"}]`)
	terms, err := parseHCLsJSON(arrJSON)
	if err != nil {
		t.Fatalf("array shape failed: %v", err)
	}
	if len(terms) != 2 || terms[0].Address != "t1" || terms[1].State != "finished" {
		t.Fatalf("unexpected array parse: %+v", terms)
	}

	objJSON := []byte(`{"hidden_finished":3,"terminals":[{"address":"t3","name":"s3","state":"live"}]}`)
	terms, err = parseHCLsJSON(objJSON)
	if err != nil {
		t.Fatalf("object shape failed: %v", err)
	}
	if len(terms) != 1 || terms[0].Address != "t3" || terms[0].Name != "s3" {
		t.Fatalf("unexpected object parse: %+v", terms)
	}
}

func TestReconcileStore(t *testing.T) {
	st := &state.Store{
		Sessions: map[string]*state.Session{
			"hc-live-id":   {Name: "hc-live-id", Backend: "hc", TerminalID: "t1"},
			"hc-live-name": {Name: "hc-live-name", Backend: "hc", TerminalID: "old"},
			"hc-exited":    {Name: "hc-exited", Backend: "hc", TerminalID: "t99"},
			"headless-1":   {Name: "headless-1", Backend: "headless"},
		},
	}

	terms := []hcTerminal{
		{Address: "t1", Name: "other", State: "live"},
		{Address: "t2", Name: "hc-live-name", State: "live"},
		{Address: "t99", Name: "hc-exited", State: "finished"},
	}

	reconcileStore(st, terms, true)

	if st.Sessions["hc-live-id"].Status != "alive" {
		t.Fatalf("hc-live-id status = %q, want alive", st.Sessions["hc-live-id"].Status)
	}
	if st.Sessions["hc-live-name"].Status != "alive" {
		t.Fatalf("hc-live-name status = %q, want alive", st.Sessions["hc-live-name"].Status)
	}
	if st.Sessions["hc-exited"].Status != "exited" {
		t.Fatalf("hc-exited status = %q, want exited", st.Sessions["hc-exited"].Status)
	}
	if st.Sessions["headless-1"].Status != "alive" {
		t.Fatalf("headless-1 status = %q, want alive", st.Sessions["headless-1"].Status)
	}

	// When hc is unavailable, existing statuses should not be marked exited.
	st.Sessions["hc-live-id"].Status = "alive"
	reconcileStore(st, nil, false)
	if st.Sessions["hc-live-id"].Status != "alive" {
		t.Fatalf("expected hc-live-id to stay alive when hcOK=false, got %q", st.Sessions["hc-live-id"].Status)
	}
}

func TestReconcileAndPruneWithMockHC(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	binDir := t.TempDir()
	hcScript := filepath.Join(binDir, "hc")
	script := `#!/bin/sh
if [ "$1" = "ls" ] && [ "$2" = "--json" ]; then
  echo '{"terminals":[{"address":"t-alive","name":"s-alive","state":"live"}]}'
  exit 0
fi
exit 0
`
	if err := os.WriteFile(hcScript, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	now := time.Now()
	if err := state.Put(&state.Session{Name: "s-alive", Backend: "hc", TerminalID: "t-alive", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := state.Put(&state.Session{Name: "s-dead", Backend: "hc", TerminalID: "t-dead", CreatedAt: now.Add(-time.Second)}); err != nil {
		t.Fatal(err)
	}
	if err := state.Put(&state.Session{Name: "s-headless", Backend: "headless", CreatedAt: now.Add(-2 * time.Second)}); err != nil {
		t.Fatal(err)
	}

	list, err := Reconcile()
	if err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("len(list) = %d, want 3", len(list))
	}

	pruned, err := Prune()
	if err != nil {
		t.Fatalf("Prune failed: %v", err)
	}
	if len(pruned) != 1 || pruned[0] != "s-dead" {
		t.Fatalf("pruned = %v, want [s-dead]", pruned)
	}

	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Sessions) != 2 {
		t.Fatalf("remaining sessions = %d, want 2", len(st.Sessions))
	}
	if _, ok := st.Sessions["s-dead"]; ok {
		t.Fatalf("s-dead should have been pruned")
	}
}

func TestParseHCWaitAnyTargets(t *testing.T) {
	t.Setenv("HC_TERMINAL_ID", "t-parent")

	cases := []struct {
		raw  string
		want []string
	}{
		{`{"terminal":"t1"}`, []string{"t1"}},
		{`{"address":"t2","reason":"done"}`, []string{"t2"}},
		{`{"terminals":[{"address":"t3","name":"s3"}]}`, []string{"t3", "s3"}},
		{
			`{
				"terminal": "t-parent",
				"children": [
					{"address": "t-exited", "name": "s-exited", "ended": true, "reason": "exit"},
					{"address": "t-running", "name": "s-running", "ended": false, "reason": "working"},
					{"address": "t-done", "name": "s-done", "ended": true, "reason": "done"}
				]
			}`,
			[]string{"t-done", "s-done"},
		},
	}
	for _, tc := range cases {
		got := parseHCWaitAnyTargets([]byte(tc.raw))
		if len(got) != len(tc.want) {
			t.Fatalf("parseHCWaitAnyTargets(%s) = %v, want %v", tc.raw, got, tc.want)
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Fatalf("parseHCWaitAnyTargets(%s)[%d] = %q, want %q", tc.raw, i, got[i], tc.want[i])
			}
		}
	}
}

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	// Resolve symlinks (e.g. /var -> /private/var on macOS) to match git rev-parse --show-toplevel.
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial")
	return dir
}

func TestWorktreeSetupAndKillWithInfo(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	// Non-git dir should fail clearly.
	nonGit := t.TempDir()
	if _, _, _, err := setupWorktree(nonGit, "bad"); err == nil {
		t.Fatalf("expected error for non-git directory")
	}

	repo := initTempGitRepo(t)

	// 1. Clean worktree with 0 commits ahead -> removed.
	wt1, br1, root1, err := setupWorktree(repo, "clean-wt")
	if err != nil {
		t.Fatalf("setupWorktree failed: %v", err)
	}
	if err := state.Put(&state.Session{
		Name:           "clean-wt",
		Backend:        "headless",
		CWD:            wt1,
		WorktreePath:   wt1,
		WorktreeBranch: br1,
		WorktreeRepo:   root1,
	}); err != nil {
		t.Fatal(err)
	}
	res1, err := KillWithInfo("clean-wt")
	if err != nil {
		t.Fatalf("KillWithInfo(clean-wt) failed: %v", err)
	}
	if !res1.WorktreeRemoved || res1.WorktreeKept {
		t.Fatalf("expected WorktreeRemoved=true, got %+v", res1)
	}
	if _, err := os.Stat(wt1); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %s to be removed", wt1)
	}

	// 2. Dirty worktree -> kept with note.
	wt2, br2, root2, err := setupWorktree(repo, "dirty-wt")
	if err != nil {
		t.Fatalf("setupWorktree dirty failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wt2, "dirty.txt"), []byte("uncommitted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := state.Put(&state.Session{
		Name:           "dirty-wt",
		Backend:        "headless",
		CWD:            wt2,
		WorktreePath:   wt2,
		WorktreeBranch: br2,
		WorktreeRepo:   root2,
	}); err != nil {
		t.Fatal(err)
	}
	res2, err := KillWithInfo("dirty-wt")
	if err != nil {
		t.Fatalf("KillWithInfo(dirty-wt) failed: %v", err)
	}
	if !res2.WorktreeKept || res2.WorktreeRemoved || !strings.Contains(res2.Note, "uncommitted") {
		t.Fatalf("expected WorktreeKept with uncommitted note, got %+v", res2)
	}

	// 3. Clean worktree with 1 commit ahead -> kept with note.
	wt3, br3, root3, err := setupWorktree(repo, "ahead-wt")
	if err != nil {
		t.Fatalf("setupWorktree ahead failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wt3, "committed.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "committed.txt"}, {"commit", "-m", "ahead"}} {
		cmd := exec.Command("git", append([]string{"-C", wt3}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	if err := state.Put(&state.Session{
		Name:           "ahead-wt",
		Backend:        "headless",
		CWD:            wt3,
		WorktreePath:   wt3,
		WorktreeBranch: br3,
		WorktreeRepo:   root3,
	}); err != nil {
		t.Fatal(err)
	}
	res3, err := KillWithInfo("ahead-wt")
	if err != nil {
		t.Fatalf("KillWithInfo(ahead-wt) failed: %v", err)
	}
	if !res3.WorktreeKept || res3.WorktreeRemoved || !strings.Contains(res3.Note, "ahead") {
		t.Fatalf("expected WorktreeKept with ahead note, got %+v", res3)
	}

	// 4. KillAll cleans up clean worktree via KillWithInfo.
	wt4, br4, root4, err := setupWorktree(repo, "killall-wt")
	if err != nil {
		t.Fatalf("setupWorktree killall failed: %v", err)
	}
	if err := state.Put(&state.Session{
		Name:           "killall-wt",
		Backend:        "headless",
		CWD:            wt4,
		WorktreePath:   wt4,
		WorktreeBranch: br4,
		WorktreeRepo:   root4,
	}); err != nil {
		t.Fatal(err)
	}
	killed, err := KillAll()
	if err != nil {
		t.Fatalf("KillAll failed: %v", err)
	}
	if len(killed) != 1 || killed[0] != "killall-wt" {
		t.Fatalf("killed = %v, want [killall-wt]", killed)
	}
	if _, err := os.Stat(wt4); !os.IsNotExist(err) {
		t.Fatalf("expected KillAll to remove clean worktree %s", wt4)
	}
}
