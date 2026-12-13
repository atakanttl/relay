package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/team"
)

func captureTeamCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	origOut := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, r)
		close(done)
	}()
	runErr := cmdTeam(args)
	_ = w.Close()
	os.Stdout = origOut
	<-done
	_ = r.Close()
	return buf.String(), runErr
}

func setupTeamCLIRepo(t *testing.T) (repo string) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmp, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, "config"))
	t.Setenv("RELAY_DEPTH", "0")

	// Fake pi CLI that creates the file for the task named in the prompt.
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stub := `#!/bin/sh
prompt=""
for arg in "$@"; do prompt="$arg"; done
case "$prompt" in
  *"# Task: a "*) mkdir -p a && echo "built by a" > a/out.txt ;;
  *"# Task: b "*) mkdir -p b && echo "built by b" > b/out.txt ;;
  *"# Task: c "*)
    test -f a/out.txt || exit 1
    test -f b/out.txt || exit 1
    mkdir -p c && echo "built by c" > c/out.txt
    ;;
esac
echo "done"
`
	stubPath := filepath.Join(binDir, "fake-pi")
	if err := os.WriteFile(stubPath, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	b := cfg.Brands["pi"]
	b.Command = stubPath
	cfg.Brands["pi"] = b
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}

	repo = filepath.Join(tmp, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q", "-b", "main")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-q", "-m", "init")
	t.Chdir(repo)
	return repo
}

func TestTeamCLIEndToEnd(t *testing.T) {
	repo := setupTeamCLIRepo(t)
	planJSON := `{
  "version": 1,
  "summary": "build a, b, c",
  "parallel": 2,
  "check": "test -f a/out.txt && test -f b/out.txt",
  "tasks": [
    { "id": "a", "title": "A", "description": "build a", "owns": ["a/**"], "check": "test -f a/out.txt" },
    { "id": "b", "title": "B", "description": "build b", "owns": ["b/**"], "check": "test -f b/out.txt" },
    { "id": "c", "title": "C", "description": "build c", "owns": ["c/**"], "depends_on": ["a", "b"], "check": "test -f c/out.txt" }
  ]
}`
	planPath := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planPath, []byte(planJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := captureTeamCLI(t, planPath, "--workers", "pi:hydrogen", "--backend", "headless", "--json")
	if err != nil {
		t.Fatalf("team run: %v\n%s", err, out)
	}
	var run team.RunState
	if err := json.Unmarshal([]byte(out), &run); err != nil {
		t.Fatalf("parse run JSON: %v\n%s", err, out)
	}
	if run.Phase != team.PhaseDone {
		t.Fatalf("expected done, got %s (%s)", run.Phase, run.NeedsYouReason)
	}

	// ls, status, diff
	lsOut, err := captureTeamCLI(t, "ls")
	if err != nil || !strings.Contains(lsOut, run.ID) || !strings.Contains(lsOut, "3/3 merged") {
		t.Fatalf("team ls: %v\n%s", err, lsOut)
	}
	stOut, err := captureTeamCLI(t, "status")
	if err != nil || !strings.Contains(stOut, "phase:       done") {
		t.Fatalf("team status: %v\n%s", err, stOut)
	}
	diffOut, err := captureTeamCLI(t, "diff", run.ID)
	if err != nil || !strings.Contains(diffOut, "c/out.txt") {
		t.Fatalf("team diff: %v\n%s", err, diffOut)
	}

	// finish --merge merges into main and cleans up worktrees
	finOut, err := captureTeamCLI(t, "finish", "--merge")
	if err != nil || !strings.Contains(finOut, "merged "+run.IntegrationBranch+" into main") {
		t.Fatalf("team finish: %v\n%s", err, finOut)
	}
	if _, err := os.Stat(filepath.Join(repo, "c/out.txt")); err != nil {
		t.Fatalf("expected c/out.txt on main after finish --merge: %v", err)
	}
}
