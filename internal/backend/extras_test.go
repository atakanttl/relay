package backend

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

func isolateBackendTestEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("RELAY_TRUST_PATH", "0")
	t.Setenv("RELAY_AUTO_TRUST", "0")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	return home
}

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

	// Unknown JSON object without "terminals" key must fail rather than decoding as empty!
	if _, err := parseHCLsJSON([]byte(`{"unknown":[]}`)); err == nil {
		t.Fatalf("expected error for JSON object missing terminals key")
	}
}

func TestValidateHCWaitJSON(t *testing.T) {
	if err := validateHCWaitJSON([]byte(`{"ended":true,"reason":"status","status":"done"}`)); err != nil {
		t.Fatalf("expected valid done wait JSON, got %v", err)
	}
	if err := validateHCWaitJSON([]byte(`{"ended":false,"reason":"timeout","terminal":"t7"}`)); err == nil {
		t.Fatalf("expected error for timeout wait JSON")
	}
	if err := validateHCWaitJSON([]byte(`{"ended":true,"reason":"status","status":"blocked"}`)); err == nil {
		t.Fatalf("expected error for blocked wait JSON")
	}
}

func TestReconcileStore(t *testing.T) {
	st := &state.Store{
		Sessions: map[string]*state.Session{
			"hc-live-id":  {Name: "hc-live-id", Generation: "g1", Backend: "hc", TerminalID: "t1"},
			"hc-mismatch": {Name: "hc-mismatch", Generation: "g-old", Backend: "hc", TerminalID: "t2"},
			"hc-exited":   {Name: "hc-exited", Backend: "hc", TerminalID: "t99"},
			"headless-1":  {Name: "headless-1", Backend: "headless"},
		},
	}

	terms := []hcTerminal{
		{Address: "t1", Name: "hc-live-id", State: "live", Status: "working", Labels: map[string]string{"relay_gen": "g1"}},
		{Address: "t2", Name: "hc-mismatch", State: "live", Labels: map[string]string{"relay_gen": "g-new"}},
		{Address: "t99", Name: "hc-exited", State: "finished"},
	}

	reconcileStore(st, terms, true)

	if st.Sessions["hc-live-id"].Status != "alive" || st.Sessions["hc-live-id"].Activity != "busy" {
		t.Fatalf("hc-live-id = (%q, %q), want (alive, busy)", st.Sessions["hc-live-id"].Status, st.Sessions["hc-live-id"].Activity)
	}
	// Recycled terminal with a different relay_gen label must NOT be treated as alive.
	if st.Sessions["hc-mismatch"].Status != "exited" {
		t.Fatalf("hc-mismatch status = %q, want exited", st.Sessions["hc-mismatch"].Status)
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
	isolateBackendTestEnv(t)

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
	if err := state.Put(&state.Session{Name: "s-alive", Backend: "hc", TerminalID: "t-alive", CreatedAt: now, Activity: "idle"}); err != nil {
		t.Fatal(err)
	}
	if err := state.Put(&state.Session{Name: "s-dead", Backend: "hc", TerminalID: "t-dead", CreatedAt: now.Add(-time.Second)}); err != nil {
		t.Fatal(err)
	}
	if err := state.Put(&state.Session{Name: "s-busy", Backend: "headless", CreatedAt: now.Add(-time.Hour), LastTurnAt: now.Add(-time.Hour), Activity: "busy"}); err != nil {
		t.Fatal(err)
	}

	list, err := Reconcile()
	if err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("len(list) = %d, want 3", len(list))
	}

	// PruneOlderThan must prune s-dead, and must NOT prune s-busy even though its LastTurnAt is 1h old!
	pruned, err := PruneOlderThan(10 * time.Minute)
	if err != nil {
		t.Fatalf("PruneOlderThan failed: %v", err)
	}
	if len(pruned) != 1 || pruned[0].Name != "s-dead" {
		t.Fatalf("pruned = %+v, want [s-dead]", pruned)
	}

	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Sessions["s-dead"]; ok {
		t.Fatalf("s-dead should have been pruned")
	}
	if _, ok := st.Sessions["s-busy"]; !ok {
		t.Fatalf("active s-busy should NOT have been pruned")
	}
}

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	run := func(args ...string) {
		t.Helper()
		cmd := gitCmd(dir, args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.ignored\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".gitignore", "README.md")
	run("commit", "-m", "initial")
	return dir
}

func TestCheckRelayDepth(t *testing.T) {
	t.Setenv("RELAY_MAX_DEPTH", "3")
	t.Setenv("RELAY_DEPTH", "2")
	if err := CheckRelayDepth(); err != nil {
		t.Fatalf("expected spawn below the limit to be allowed: %v", err)
	}
	t.Setenv("RELAY_DEPTH", "3")
	if err := CheckRelayDepth(); err == nil {
		t.Fatal("expected spawn at the depth limit to fail")
	}
}

func TestHeadlessTimeoutWrapsDeadlineExceeded(t *testing.T) {
	dir := isolateBackendTestEnv(t)
	bin := filepath.Join(dir, "fake-pi")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 10\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.BrandConfig{Command: bin}
	_, _, _, _, err := runHeadlessTurn(cfg, "pi", "test-model", "", dir, "", "test", 1, 1, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

func TestSetupWorktreePinnedBase(t *testing.T) {
	repo := initTempGitRepo(t)
	head := func(dir string) string {
		t.Helper()
		out, err := gitCmd(dir, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatalf("resolve HEAD in %s: %v", dir, err)
		}
		return strings.TrimSpace(string(out))
	}
	commit1 := head(repo)
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("second\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := gitCmd(repo, "commit", "-am", "second").CombinedOutput(); err != nil {
		t.Fatalf("second commit failed: %v\n%s", err, out)
	}

	wt, branch, root, base, err := setupWorktree(repo, "pinned-wt", commit1)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackWorktree(root, wt, branch)
	if base != commit1 {
		t.Fatalf("resolved base = %q, want %q", base, commit1)
	}
	if got := head(wt); got != commit1 {
		t.Fatalf("worktree HEAD = %q, want %q", got, commit1)
	}
	data, err := os.ReadFile(filepath.Join(wt, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "init\n" {
		t.Fatalf("worktree README.md = %q, want initial contents", data)
	}
}

func TestSetupWorktreeInvalidBase(t *testing.T) {
	repo := initTempGitRepo(t)
	if _, _, _, _, err := setupWorktree(repo, "invalid-wt", "missing-ref"); err == nil {
		t.Fatal("expected invalid worktree base to fail")
	}
}

func TestWorktreeSetupAndKillWithInfo(t *testing.T) {
	isolateBackendTestEnv(t)

	// Non-git dir should fail clearly.
	nonGit := t.TempDir()
	if _, _, _, _, err := setupWorktree(nonGit, "bad", ""); err == nil {
		t.Fatalf("expected error for non-git directory")
	}

	repo := initTempGitRepo(t)
	otherRepo := initTempGitRepo(t)
	// Inherited GIT_DIR/GIT_WORK_TREE pointing to another repo must NOT hijack setupWorktree!
	t.Setenv("GIT_DIR", filepath.Join(otherRepo, ".git"))
	t.Setenv("GIT_WORK_TREE", otherRepo)

	// 1. Clean worktree with 0 commits ahead -> removed.
	wt1, br1, root1, base1, err := setupWorktree(repo, "clean-wt", "")
	if err != nil {
		t.Fatalf("setupWorktree failed: %v", err)
	}
	if root1 != repo {
		t.Fatalf("worktree created in wrong repo %q, want %q", root1, repo)
	}
	if err := state.Put(&state.Session{
		Name:               "clean-wt",
		Backend:            "headless",
		CWD:                wt1,
		WorktreePath:       wt1,
		WorktreeBranch:     br1,
		WorktreeRepo:       root1,
		WorktreeBaseCommit: base1,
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

	// 2. Worktree with an ignored file -> MUST be kept (not silently wiped!).
	wt2, br2, root2, base2, err := setupWorktree(repo, "ignored-wt", "")
	if err != nil {
		t.Fatalf("setupWorktree ignored failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wt2, "secret.ignored"), []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := state.Put(&state.Session{
		Name:               "ignored-wt",
		Backend:            "headless",
		CWD:                wt2,
		WorktreePath:       wt2,
		WorktreeBranch:     br2,
		WorktreeRepo:       root2,
		WorktreeBaseCommit: base2,
	}); err != nil {
		t.Fatal(err)
	}
	res2, err := KillWithInfo("ignored-wt")
	if err != nil {
		t.Fatalf("KillWithInfo(ignored-wt) failed: %v", err)
	}
	if !res2.WorktreeKept || res2.WorktreeRemoved {
		t.Fatalf("expected ignored-file worktree to be kept, got %+v", res2)
	}

	// 3. Detached HEAD commit in worktree -> MUST be kept!
	wt3, br3, root3, base3, err := setupWorktree(repo, "detached-wt", "")
	if err != nil {
		t.Fatalf("setupWorktree detached failed: %v", err)
	}
	if out, err := gitCmd(wt3, "checkout", "--detach", "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("detach failed: %v\n%s", err, string(out))
	}
	if err := os.WriteFile(filepath.Join(wt3, "detached.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "detached.txt"}, {"commit", "-m", "detached commit"}} {
		if out, err := gitCmd(wt3, args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	if err := state.Put(&state.Session{
		Name:               "detached-wt",
		Backend:            "headless",
		CWD:                wt3,
		WorktreePath:       wt3,
		WorktreeBranch:     br3,
		WorktreeRepo:       root3,
		WorktreeBaseCommit: base3,
	}); err != nil {
		t.Fatal(err)
	}
	res3, err := KillWithInfo("detached-wt")
	if err != nil {
		t.Fatalf("KillWithInfo(detached-wt) failed: %v", err)
	}
	if !res3.WorktreeKept || res3.WorktreeRemoved || !strings.Contains(res3.Note, "detached") {
		t.Fatalf("expected detached worktree kept, got %+v", res3)
	}

	// 4. Failed first turn after writing a file MUST preserve the worktree (P0 #01 regression test!).
	fakeBinDir := t.TempDir()
	fakePi := filepath.Join(fakeBinDir, "fake-pi")
	fakeScript := `#!/bin/sh
echo "agent wrote this" > created_before_crash.txt
exit 9
`
	if err := os.WriteFile(fakePi, []byte(fakeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	piCfg := cfg.Brands["pi"]
	piCfg.Command = fakePi
	cfg.Brands["pi"] = piCfg

	_, spawnErr := Spawn(cfg, SpawnOpts{
		Brand:    "pi",
		Model:    "test-model",
		Name:     "crash-wt",
		CWD:      repo,
		Prompt:   "write file and fail",
		Backend:  "headless",
		Worktree: true,
		Timeout:  15,
	})
	if spawnErr == nil {
		t.Fatalf("expected spawn to fail when fake-pi exits 9")
	}
	expectedWT := filepath.Join(filepath.Dir(repo), filepath.Base(repo)+"-relay-crash-wt")
	if _, err := os.Stat(filepath.Join(expectedWT, "created_before_crash.txt")); err != nil {
		t.Fatalf("P0 regression: worktree file was lost after failed first turn: %v", err)
	}
	// Clean up crash-wt cleanly via KillAll test.
	killed, err := KillAll()
	if err != nil {
		t.Fatalf("KillAll failed: %v", err)
	}
	if len(killed) != 1 || killed[0].Name != "crash-wt" || !killed[0].WorktreeKept {
		t.Fatalf("expected crash-wt kept by KillAll, got %+v", killed)
	}
}

func TestSanitizeDisplayText(t *testing.T) {
	in := "\x1b[2J\x1b[Hhello\x1b]0;title\x07\tworld\nline2"
	got := SanitizeDisplayText(in)
	want := "hello\tworld\nline2"
	if got != want {
		t.Fatalf("SanitizeDisplayText = %q, want %q", got, want)
	}
}

func TestReconcileHeadlessDeadWorkerPID(t *testing.T) {
	// Spawn and immediately reap a short-lived process to guarantee a dead PID.
	deadCmd := exec.Command("sh", "-c", "exit 0")
	if err := deadCmd.Run(); err != nil {
		t.Fatal(err)
	}
	deadPID := deadCmd.Process.Pid

	st := &state.Store{
		Sessions: map[string]*state.Session{
			"crashed-turn1": {
				Name:      "crashed-turn1",
				Brand:     "codex",
				Backend:   "headless",
				Status:    "alive",
				Activity:  "busy",
				WorkerPID: deadPID,
				Turns:     0,
			},
			"crashed-turn2": {
				Name:      "crashed-turn2",
				Brand:     "codex",
				Backend:   "headless",
				Status:    "alive",
				Activity:  "busy",
				WorkerPID: deadPID,
				Turns:     1,
				SessionID: "thread-1",
			},
			"live-worker": {
				Name:      "live-worker",
				Brand:     "codex",
				Backend:   "headless",
				Status:    "alive",
				Activity:  "busy",
				WorkerPID: os.Getpid(),
				Turns:     1,
				SessionID: "thread-2",
			},
		},
	}

	reconcileStore(st, nil, false)

	s1 := st.Sessions["crashed-turn1"]
	if s1.WorkerPID != 0 || s1.Activity != "idle" || s1.Status != "exited" {
		t.Fatalf("crashed-turn1: got pid=%d activity=%q status=%q", s1.WorkerPID, s1.Activity, s1.Status)
	}
	s2 := st.Sessions["crashed-turn2"]
	if s2.WorkerPID != 0 || s2.Activity != "idle" || s2.Status != "alive" {
		t.Fatalf("crashed-turn2: got pid=%d activity=%q status=%q", s2.WorkerPID, s2.Activity, s2.Status)
	}
	s3 := st.Sessions["live-worker"]
	if s3.WorkerPID != os.Getpid() || s3.Activity != "busy" || s3.Status != "alive" {
		t.Fatalf("live-worker should remain untouched: got pid=%d activity=%q status=%q", s3.WorkerPID, s3.Activity, s3.Status)
	}
}

func TestPruneOlderThanProtectsActiveTeamSessions(t *testing.T) {
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)

	writeRunPhase := func(id, phase string) {
		dir := filepath.Join(stateHome, "relay", "teams", id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte(`{"id":"`+id+`","phase":"`+phase+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeRunPhase("t111", "review")
	writeRunPhase("t222", "done")

	old := time.Now().Add(-3 * time.Hour)
	for _, s := range []*state.Session{
		{Name: "t111-lead", Generation: "g1", Brand: "pi", Backend: "headless", Status: "alive", Activity: "idle", TeamRunID: "t111", CreatedAt: old, LastTurnAt: old},
		{Name: "t222-lead", Generation: "g2", Brand: "pi", Backend: "headless", Status: "alive", Activity: "idle", TeamRunID: "t222", CreatedAt: old, LastTurnAt: old},
		{Name: "standalone", Generation: "g3", Brand: "pi", Backend: "headless", Status: "alive", Activity: "idle", CreatedAt: old, LastTurnAt: old},
	} {
		if err := state.PutNew(s); err != nil {
			t.Fatal(err)
		}
	}

	killed, err := PruneOlderThan(time.Hour)
	if err != nil {
		t.Fatalf("PruneOlderThan: %v", err)
	}
	if len(killed) != 2 {
		t.Fatalf("expected 2 pruned sessions, got %d: %+v", len(killed), killed)
	}
	if _, err := state.Get("t111-lead"); err != nil {
		t.Fatalf("active team session t111-lead must be protected from stale prune: %v", err)
	}
	if _, err := state.Get("t222-lead"); err == nil {
		t.Fatalf("finished team session t222-lead should have been pruned")
	}
	if _, err := state.Get("standalone"); err == nil {
		t.Fatalf("stale standalone session should have been pruned")
	}
}
