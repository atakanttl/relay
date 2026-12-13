package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/race"
	"github.com/atakanttl/relay/internal/state"
)

func TestParseRaceTimeout(t *testing.T) {
	for input, want := range map[string]int{
		"30m": 1800, "90s": 90, "300": 300, "1h2m3s": 3723, "1.1s": 2, "25ms": 1,
	} {
		if got, err := parseRaceTimeout(input); err != nil || got != want {
			t.Errorf("parseRaceTimeout(%q) = %d, %v, want %d", input, got, err, want)
		}
	}
	for _, input := range []string{"", "0", "-1", "-2m", "0s", "1.5", "soon", "9999999999999999"} {
		if _, err := parseRaceTimeout(input); err == nil {
			t.Errorf("accepted invalid timeout %q", input)
		}
	}
}

// Use files so even a long diff can't fill a pipe while run is writing.
func captureRace(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	dir := t.TempDir()
	open := func(name string) *os.File {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	in, out, stderr := open("in"), open("out"), open("err")
	oldIn, oldOut, oldErr := os.Stdin, os.Stdout, os.Stderr
	defer func() { os.Stdin, os.Stdout, os.Stderr = oldIn, oldOut, oldErr }()
	os.Stdin, os.Stdout, os.Stderr = in, out, stderr
	err := run(append([]string{"race"}, args...))
	read := func(f *os.File) string {
		data, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	return read(out), read(stderr), err
}

func runRaceCLI(t *testing.T, args ...string) string {
	t.Helper()
	out, stderr, err := captureRace(t, args...)
	if err != nil {
		t.Fatalf("race %v: %v\nstdout: %s\nstderr: %s", args, err, out, stderr)
	}
	return out
}

func requireRaceText(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(got, s) {
			t.Errorf("missing %q in:\n%s", s, got)
		}
	}
}

func TestRaceScoreboard(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	rec := &race.RaceRecord{
		ID: "r123", Repo: "/repo", BaseCommit: "abcdef1234", BaseBranch: "main",
		Status: race.StatusDone, Check: "go test", MainRepoWarning: "checkout changed",
		Entries: []race.EntryRecord{
			{Entry: "codex:astra", Status: race.StatusDone, DurationMs: 125000,
				InputTokens: 140000, OutputTokens: 9000, Diff: &race.DiffStat{Files: 1, Insertions: 6, Deletions: 2},
				Check: &race.CheckResult{DurationMs: 3800}},
			{Entry: "pi", Status: race.StatusDone, InputTokens: 999, OutputTokens: 8,
				Diff: &race.DiffStat{Files: 3, Insertions: 41, Deletions: 12}, Check: &race.CheckResult{ExitCode: 1}},
			{Entry: "agy", Status: race.StatusTimeout, Diff: &race.DiffStat{}, Check: &race.CheckResult{TimedOut: true}},
			{Entry: "claude", Status: race.StatusError},
		},
	}
	if err := race.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	out, stderr, err := captureRace(t, "show", rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	requireRaceText(t, stderr, rec.MainRepoWarning)
	requireRaceText(t, out, "race r123 · /repo @ abcdef1 (main) · 4 agents · check: go test",
		"1 file  +6 -2", "3 files  +41 -12", "Ordered by: check result, then diff size, then time.",
		"Next:  relay race show r123 [entry]   ·   relay race pick r123 codex:astra [--merge]")
	requireRaceText(t, strings.Join(strings.Fields(out), " "),
		"ENTRY STATUS CHECK TIME TOKENS in/out DIFF",
		"codex:astra done ✓ pass 3.8s 2m5s 140k / 9k 1 file +6 -2",
		"pi done ✗ exit 1 — 999 / 8 3 files +41 -12",
		"agy timeout ✗ timeout — — 0 files", "claude error — — — —")
}

func TestRaceCommandErrors(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for _, tc := range []struct{ args, want string }{
		{"", "--agents"}, {"unknown", "unknown"}, {"--agents", "requires a value"},
		{"--agents pi task --chek", "unknown flag"}, {"--agents pi --backend typo task", "unknown backend"},
		{"--agents pi -t bad task", "--timeout"}, {"--agents pi --check-timeout bad task", "check-timeout"},
		{"--agents pi --stdin task", "cannot combine"}, {"--agents pi,pi task", "duplicate"},
		{"ls extra", "usage"}, {"show", "usage"}, {"show id entry extra", "usage"}, {"diff id", "usage"},
		{"pick id", "usage"}, {"pick id entry --bogus", "unknown flag"}, {"clean id --merge", "unknown flag"},
		{"clean", "usage"}, {"show missing", "not found"},
	} {
		_, _, err := captureRace(t, strings.Fields(tc.args)...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("race %s: got %v, want error containing %q", tc.args, err, tc.want)
		}
	}
}

func TestRaceShowRefresh(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // Keep reconciliation independent of any installed hc.
	rec := &race.RaceRecord{
		ID: "resume", Status: race.StatusRunning,
		Entries: []race.EntryRecord{{Entry: "pi", Session: "resume-pi", Status: race.StatusRunning}},
	}
	if err := race.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if err := state.Put(&state.Session{
		Name: "resume-pi", Backend: "headless", Status: "alive", Activity: "idle", LastOutput: "finished while away",
	}); err != nil {
		t.Fatal(err)
	}
	requireRaceText(t, runRaceCLI(t, "show", rec.ID, "pi"), "Status: done", "finished while away")
	saved, err := race.LoadRecord(rec.ID)
	if err != nil || saved.Status != race.StatusDone {
		t.Fatalf("refresh did not persist completion: %+v, %v", saved, err)
	}
}

func raceGit(t *testing.T, args ...string) string {
	t.Helper()
	out, err := backend.GitCmd(".", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func raceTestRepo(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("RELAY_DEPTH", "0")
	t.Setenv("RELAY_MAX_DEPTH", "3")
	t.Setenv("RELAY_AUTO_TRUST", "0")
	t.Setenv("RELAY_TRUST_PATH", "0")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := filepath.Join(home, "repo")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	raceGit(t, "init", "-q", "-b", "main")
	raceGit(t, "config", "user.name", "Race Test")
	raceGit(t, "config", "user.email", "race@example.test")
	if err := os.WriteFile("answer", []byte("original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	raceGit(t, "add", "answer")
	raceGit(t, "commit", "-qm", "base")
	return home
}

func TestRaceNonTTYConfirmation(t *testing.T) {
	home := raceTestRepo(t)
	// Even a regression in the confirmation guard must never launch a real CLI.
	cfg := config.DefaultConfig()
	pi := cfg.Brands["pi"]
	pi.Command = filepath.Join(home, "missing-pi")
	cfg.Brands["pi"] = pi
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("answer", []byte("local edits"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := &race.RaceRecord{ID: "guard", Repo: "repo", BaseCommit: "abc", Status: race.StatusRunning, Entries: []race.EntryRecord{
		{Entry: "pi", Session: "guard-pi", Worktree: "winner-wt", Branch: "relay/guard-pi"},
		{Entry: "codex", Session: "guard-codex", Status: race.StatusRunning},
	}}
	// Unfinished entries only have their worktree recorded in session state.
	if err := state.Put(&state.Session{
		Name: "guard-codex", Backend: "headless", WorktreePath: "loser-wt", WorktreeBranch: "relay/guard-codex",
		WorktreeRepo: rec.Repo, WorktreeBaseCommit: rec.BaseCommit,
	}); err != nil {
		t.Fatal(err)
	}
	if err := race.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args string
		want []string
	}{
		{"--agents pi --backend headless task", []string{"uncommitted changes", "HEAD"}},
		{"pick guard pi", []string{"loser-wt", "relay/guard-codex"}},
		{"clean guard", []string{"winner-wt", "relay/guard-pi", "loser-wt", "relay/guard-codex"}},
	} {
		out, stderr, err := captureRace(t, strings.Fields(tc.args)...)
		if err == nil || !strings.Contains(err.Error(), "--yes") || out != "" {
			t.Fatalf("race %s: expected non-TTY refusal, got %v, stdout %q", tc.args, err, out)
		}
		requireRaceText(t, stderr, tc.want...)
		if strings.HasPrefix(tc.args, "pick") && strings.Contains(stderr, "winner-wt") {
			t.Errorf("winner listed for discard: %s", stderr)
		}
	}
}

func assertRaceRemoved(t *testing.T, e race.EntryRecord) {
	t.Helper()
	if _, err := os.Stat(e.Worktree); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("worktree %s: expected removal, got %v", e.Worktree, err)
	}
	if branches := raceGit(t, "branch", "--list", e.Branch); branches != "" {
		t.Errorf("branches remaining: %s", branches)
	}
	if _, err := state.Get(e.Session); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("session %s: expected removal, got %v", e.Session, err)
	}
}

func TestRaceHeadlessSmoke(t *testing.T) {
	home := raceTestRepo(t)
	cfg := config.DefaultConfig()
	for brand, script := range map[string]string{
		"pi": `echo broken > answer
echo 'Pi changed the answer'`,
		"codex": `cat >/dev/null
echo fixed > answer
echo '{"type":"thread.started","thread_id":"thr_test"}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"\u001b[31mCodex fixed it\u001b[0m"}}'
echo '{"type":"turn.completed","usage":{"input_tokens":123,"output_tokens":45}}'`,
	} {
		b := cfg.Brands[brand]
		b.Command = filepath.Join(home, brand)
		if err := os.WriteFile(b.Command, []byte("#!/bin/sh\nset -eu\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		cfg.Brands[brand] = b
	}
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	check := `echo omitted; i=1; while [ "$i" -le 20 ]; do echo "checked $i"; i=$((i+1)); done; grep -qx fixed answer`
	out := runRaceCLI(t, "--agents", "pi,codex", "--backend", "headless", "--check", check, "--yes", "Fix bug")
	requireRaceText(t, out, "running", "checking", "✓ pass", "✗ exit 1")
	_, board, found := strings.Cut(out, "ENTRY")
	_, rows, _ := strings.Cut(board, "\n")
	if !found || !strings.HasPrefix(strings.TrimSpace(rows), "codex") {
		t.Fatalf("passing agent should rank first:\n%s", out)
	}
	records, err := race.ListRecords()
	if err != nil || len(records) != 1 || len(records[0].Entries) != 2 {
		t.Fatalf("saved records: %+v, %v", records, err)
	}
	rec := records[0]
	id := rec.ID
	winner, loser := rec.Entries[0], rec.Entries[1]
	if rec.Status != race.StatusDone || winner.Entry != "codex" || winner.Check == nil || winner.Check.ExitCode != 0 ||
		loser.Entry != "pi" || loser.Check == nil || loser.Check.ExitCode != 1 {
		t.Fatalf("unexpected result: %+v", rec)
	}
	// Recovery and inspection must still work when the config is broken.
	path, err := config.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	requireRaceText(t, runRaceCLI(t, "help"), "relay race pick", "--agents")
	requireRaceText(t, runRaceCLI(t, "ls"), id, "Fix bug", "codex,pi")
	requireRaceText(t, runRaceCLI(t, "show", id), "race "+id, "✓ pass", "✗ exit 1")
	details := runRaceCLI(t, "show", id, winner.Session)
	requireRaceText(t, details, "Codex fixed it", "checked 1\n", "checked 20", "answer", "123 / 45", winner.Branch)
	if strings.Contains(details, "\x1b") || strings.Contains(details, "omitted") {
		t.Errorf("unexpected escape or log line: %q", details)
	}
	for _, args := range [][]string{{"ls", "--json"}, {"show", id, "--json"}, {"show", id, "pi", "--json"}} {
		if got := runRaceCLI(t, args...); !json.Valid([]byte(got)) {
			t.Errorf("race %v emitted invalid JSON: %s", args, got)
		}
	}
	diff := runRaceCLI(t, "diff", id, winner.Entry)
	requireRaceText(t, diff, "-original", "+fixed")
	pick := runRaceCLI(t, "pick", id, winner.Entry, "--merge", "--yes")
	requireRaceText(t, pick, "Committed", "Discarded losers: pi", "Merged "+winner.Branch+" into main")
	if raceGit(t, "branch", "--show-current") != "main" || raceGit(t, "show", "HEAD:answer") != "fixed" ||
		raceGit(t, "rev-parse", "HEAD^2") != raceGit(t, "rev-parse", winner.Branch) {
		t.Fatal("expected a merge of the winning branch into main")
	}
	assertRaceRemoved(t, loser)
	if _, err := os.Stat(winner.Worktree); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("winner worktree was not removed: %v", err)
	}
	if got := runRaceCLI(t, "diff", id, winner.Entry); got != diff {
		t.Errorf("branch diff %q differs from worktree diff %q", got, diff)
	}
	picked, err := race.LoadRecord(id)
	if err != nil || picked.Winner != winner.Entry || picked.PickedAt == nil {
		t.Fatalf("winner not saved: %+v, %v", picked, err)
	}
	requireRaceText(t, runRaceCLI(t, "show", id), "Winner: codex")
	requireRaceText(t, runRaceCLI(t, "ls"), "codex won 1 of 1")

	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	brief := filepath.Join(home, "brief.md")
	if err := os.WriteFile(brief, []byte("Second task"), 0o600); err != nil {
		t.Fatal(err)
	}
	out = runRaceCLI(t, "--agents", "pi,codex", "-b", "headless", "-t", "30", "-n", "second", "-f", brief, "--json")
	var second race.RaceRecord
	if err := json.Unmarshal([]byte(out), &second); err != nil || second.ID != "second" || len(second.Entries) != 2 {
		t.Fatalf("second race: %s, %v", out, err)
	}
	requireRaceText(t, second.Task, "Second task")
	for _, e := range second.Entries {
		if e.Status != race.StatusDone || e.Worktree == "" || e.Branch == "" {
			t.Fatalf("second race entry: %+v", e)
		}
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	requireRaceText(t, runRaceCLI(t, "clean", second.ID, "--yes"), "Kept race record second")
	for _, e := range second.Entries {
		assertRaceRemoved(t, e)
	}
	if _, err := race.LoadRecord(second.ID); err != nil {
		t.Fatal(err)
	}
}
