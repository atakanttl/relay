package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/race"
	"github.com/atakanttl/relay/internal/team"
)

// captureTeam runs `relay team <args>` with stdout/stderr redirected to files
// (so long output can never fill a pipe).
func captureTeam(t *testing.T, args ...string) (string, string, error) {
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
	err := run(append([]string{"team"}, args...))
	read := func(f *os.File) string {
		data, rerr := os.ReadFile(f.Name())
		if rerr != nil {
			t.Fatal(rerr)
		}
		return string(data)
	}
	return read(out), read(stderr), err
}

func runTeamCLI(t *testing.T, args ...string) string {
	t.Helper()
	out, stderr, err := captureTeam(t, args...)
	if err != nil {
		t.Fatalf("team %v: %v\nstdout: %s\nstderr: %s", args, err, out, stderr)
	}
	return out
}

func requireText(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(got, s) {
			t.Errorf("missing %q in:\n%s", s, got)
		}
	}
}

func teamEnv(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("RELAY_DEPTH", "")
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newTeamRepo creates a repository with one commit on `main` and chdirs into it.
func newTeamRepo(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(dir, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-q", "-m", "init")
	t.Chdir(repo)
	return repo
}

func TestTeamSubcommandDetection(t *testing.T) {
	for _, s := range []string{"start", "_runner", "ls", "status", "attach", "approve", "send-lead", "assign",
		"swap", "workers", "pause", "resume", "stop", "finish", "clean", "diff", "help"} {
		if !isTeamSubcommand(s) {
			t.Errorf("%q should be a subcommand", s)
		}
	}
	for _, s := range []string{"Build X", "DESIGN.md", "-", "lists", ""} {
		if isTeamSubcommand(s) {
			t.Errorf("%q should not be a subcommand", s)
		}
	}
}

func TestParseTeamStart(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile("DESIGN.md", []byte("# Design\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("docs", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                    string
		args                    []string
		stdin                   string
		tty                     bool
		file, prompt, stdinData string
		check                   func(t *testing.T, o team.StartOpts, bg, js bool)
		wantErr                 string
	}{
		{name: "inline prompt", args: []string{"Build X"}, tty: true, prompt: "Build X"},
		{name: "existing file", args: []string{"DESIGN.md"}, tty: true, file: "DESIGN.md"},
		{name: "missing file is a prompt", args: []string{"NOPE.md"}, tty: true, prompt: "NOPE.md"},
		{name: "directory is a prompt", args: []string{"docs"}, tty: true, prompt: "docs"},
		{name: "-f plus notes", args: []string{"-f", "DESIGN.md", "extra notes"}, tty: true, file: "DESIGN.md", prompt: "extra notes"},
		{name: "--file= form", args: []string{"--file=DESIGN.md"}, tty: true, file: "DESIGN.md"},
		{name: "-f with a file-named positional is notes", args: []string{"-f", "DESIGN.md", "DESIGN.md"}, tty: true, file: "DESIGN.md", prompt: "DESIGN.md"},
		{name: "stdin dash", args: []string{"-"}, stdin: "from stdin\n", tty: true, stdinData: "from stdin\n"},
		{name: "stdin dash plus file", args: []string{"-f", "DESIGN.md", "-"}, stdin: "more", tty: true, file: "DESIGN.md", stdinData: "more"},
		{name: "piped stdin without args", args: []string{"--yes"}, stdin: "piped brief", tty: false, stdinData: "piped brief"},
		{name: "multi-word prompt never a file", args: []string{"DESIGN.md", "please"}, tty: true, prompt: "DESIGN.md please"},
		{name: "prompt after double dash", args: []string{"--", "-weird prompt"}, tty: true, prompt: "-weird prompt"},
		{name: "empty", args: []string{"--yes"}, tty: true, wantErr: "usage"},
		{name: "unknown flag", args: []string{"Build", "--wokers", "x"}, tty: true, wantErr: "unknown flag"},
		{name: "flag needs value", args: []string{"Build", "--lead"}, tty: true, wantErr: "requires a value"},
		{
			name: "all flags after positional", tty: true, file: "DESIGN.md",
			args: []string{"DESIGN.md", "--lead", "opus,astra", "--workers", "all,-claude", "--large=neon", "--reviewer", "sol",
				"-t", "full", "--check", "go test ./...", "--parallel", "2", "--on-limit", "wait", "--fix-rounds", "3",
				"--review-contract", "--yes", "--bg", "--backend", "headless", "--json"},
			check: func(t *testing.T, o team.StartOpts, bg, js bool) {
				if strings.Join(o.Lead, "|") != "opus|astra" || strings.Join(o.Workers, "|") != "all|-claude" ||
					strings.Join(o.Large, "|") != "neon" || strings.Join(o.Reviewer, "|") != "sol" ||
					o.Preset != "full" || o.Check != "go test ./..." || o.Parallel != 2 || o.OnLimit != "wait" ||
					o.FixRounds != 3 || !o.ReviewContract || !o.AutoApprove || o.Backend != "headless" || !bg || !js {
					t.Errorf("flags not parsed: %+v bg=%v json=%v", o, bg, js)
				}
			},
		},
		{name: "defaults", args: []string{"x"}, tty: true, prompt: "x", check: func(t *testing.T, o team.StartOpts, bg, js bool) {
			if o.Backend != "auto" || o.AutoApprove || bg || js {
				t.Errorf("unexpected defaults: %+v", o)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sf, err := parseTeamStart(tc.args, strings.NewReader(tc.stdin), func() bool { return tc.tty })
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if sf.opts.SpecFile != tc.file || sf.opts.Prompt != tc.prompt || sf.opts.StdinData != tc.stdinData {
				t.Errorf("got file=%q prompt=%q stdin=%q, want file=%q prompt=%q stdin=%q",
					sf.opts.SpecFile, sf.opts.Prompt, sf.opts.StdinData, tc.file, tc.prompt, tc.stdinData)
			}
			if tc.check != nil {
				tc.check(t, sf.opts, sf.bg, sf.json)
			}
		})
	}
}

func TestTeamNoArgsAndHelp(t *testing.T) {
	teamEnv(t)
	out, _, err := captureTeam(t)
	if err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("no args: err = %v", err)
	}
	requireText(t, out, "relay team", "--workers")
	requireText(t, runTeamCLI(t, "help"), "relay team finish", "--review-contract")
}

var raceDiff1 = race.DiffStat{Files: 1, Insertions: 6, Deletions: 2}

func saveTestRun(t *testing.T, run *team.RunState) {
	t.Helper()
	if run.CreatedAt.IsZero() {
		run.CreatedAt = time.Now()
	}
	if err := team.SaveRun(run); err != nil {
		t.Fatal(err)
	}
}

func sampleRun(id, repo, phase string) *team.RunState {
	ok := &team.ModelRef{Spec: "pi:neon", Brand: "pi", Model: "google/neon", Effort: "high", PlanKey: "g"}
	return &team.RunState{
		ID: id, Repo: repo, BaseBranch: "main", BaseCommit: "3dd1876abcdef", IntegrationBranch: "relay/team-" + id,
		Backend: "headless", Phase: phase, CurrentWave: 2, TotalWaves: 2, LeadModel: *ok, LeadInputTokens: 12000, LeadOutputTokens: 800,
		Tasks: map[string]*team.TaskState{
			"api": {ID: "api", Wave: 1, Status: team.TaskMerged, Model: *ok, Diff: &raceDiff1, InputTokens: 140000, OutputTokens: 9000},
			"cli": {ID: "cli", Wave: 2, Status: team.TaskFixing, Model: *ok, FixRounds: 1},
		},
		Holds: map[string]team.Hold{"g": {PlanKey: "g", Until: time.Now().Add(time.Hour), Reason: "limit"}},
	}
}

func TestTeamLsAndStatus(t *testing.T) {
	teamEnv(t)
	out := runTeamCLI(t, "ls")
	requireText(t, out, "No team runs.")

	saveTestRun(t, sampleRun("t001", "/repos/one", team.PhaseReview))
	run2 := sampleRun("t002", "/repos/two", team.PhaseDone)
	run2.CreatedAt = time.Now().Add(time.Minute)
	saveTestRun(t, run2)
	run3 := sampleRun("t003", "/repos/three", team.PhaseBuilding)
	run3.CreatedAt = time.Now().Add(2 * time.Minute)
	saveTestRun(t, run3)

	out = runTeamCLI(t, "ls")
	flat := strings.Join(strings.Fields(out), " ")
	requireText(t, flat, "ID REPO PHASE WAVE TASKS WAITING",
		"t001 /repos/one review 2/2 1/2 plan approval",
		"t002 /repos/two done 2/2 1/2 -",
		"t003 /repos/three building 2/2 1/2 runner down")

	var runs []team.RunState
	if err := json.Unmarshal([]byte(runTeamCLI(t, "ls", "--json")), &runs); err != nil || len(runs) != 3 || runs[0].ID != "t003" {
		t.Fatalf("ls --json: %v %v", err, runs)
	}
	if _, _, err := captureTeam(t, "ls", "extra"); err == nil {
		t.Error("ls with args should fail")
	}

	_ = team.AppendEvent("t001", team.Event{Kind: "phase", Message: "review"})
	out = runTeamCLI(t, "status", "t001")
	flat = strings.Join(strings.Fields(out), " ")
	requireText(t, flat, "team t001 · /repos/one @ 3dd1876 (main)", "phase: review (plan approval) · wave 2/2 · tasks 1/2 merged",
		"integration: relay/team-t001", "lead: pi:neon [high] tokens 12k / 800",
		"TASK WAVE MODEL STATUS FIX DIFF CHECK TOKENS",
		"api 1 pi:neon [high] merged 0 1 file +6 -2 — 140k / 9k",
		"cli 2 pi:neon [high] fixing 1 — — —", "holds:", "recent events:", "phase review")
	if strings.Index(out, "api") > strings.Index(out, "cli") {
		t.Error("tasks should be ordered by wave")
	}

	var st struct {
		Run    team.RunState
		Alive  bool `json:"runner_alive"`
		Events []team.Event
	}
	if err := json.Unmarshal([]byte(runTeamCLI(t, "status", "t001", "--json")), &st); err != nil || st.Run.ID != "t001" || len(st.Events) != 1 || st.Alive {
		t.Fatalf("status --json: %v %+v", err, st)
	}
	if _, _, err := captureTeam(t, "status", "nope"); err == nil {
		t.Error("status of an unknown run should fail")
	}
}

func TestTeamStatusDefaultsToLatestRunInRepo(t *testing.T) {
	teamEnv(t)
	repo := newTeamRepo(t)
	older := sampleRun("t100", repo, team.PhaseDone)
	older.CreatedAt = time.Now().Add(-time.Hour)
	saveTestRun(t, older)
	saveTestRun(t, sampleRun("t101", repo, team.PhaseReview))
	saveTestRun(t, sampleRun("t102", "/somewhere/else", team.PhaseReview))
	requireText(t, runTeamCLI(t, "status"), "team t101")
	// Outside a repo the id is required.
	t.Chdir(t.TempDir())
	if _, _, err := captureTeam(t, "status"); err == nil || !strings.Contains(err.Error(), "run id") {
		t.Errorf("status outside a repo: %v", err)
	}
}

// fakeRunner answers control commands like the real runner would: accepted
// unless reject is set.
func fakeRunner(t *testing.T, id, reject string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		var off int64
		for ctx.Err() == nil {
			cmds, next, _ := team.ReadControlFrom(id, off)
			off = next
			for _, c := range cmds {
				ok, msg := reject == "", c.Action+" accepted"
				if !ok {
					msg = reject
				}
				_ = team.AppendEvent(id, team.Event{Kind: "control_ack", CmdID: c.ID, OK: &ok, Message: msg})
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
}

func TestTeamControlErrorPropagation(t *testing.T) {
	teamEnv(t)
	saveTestRun(t, sampleRun("t200", "/r", team.PhaseBuilding))
	oldEnsure, oldTimeout := ensureRunner, controlAckTimeout
	ensureRunner = func(string) error { return nil }
	t.Cleanup(func() { ensureRunner, controlAckTimeout = oldEnsure, oldTimeout })

	// A rejected command exits non-zero with the runner's message.
	fakeRunner(t, "t200", `cannot approve during building`)
	_, _, err := captureTeam(t, "approve", "t200")
	if err == nil || err.Error() != "cannot approve during building" {
		t.Fatalf("rejected approve: %v", err)
	}
	for _, args := range [][]string{
		{"send-lead", "t200", "notes"}, {"assign", "t200", "--workers", "a,b"},
		{"swap", "t200", "cli", "neon"}, {"workers", "t200", "a,b"}, {"pause", "t200"}, {"resume", "t200"},
	} {
		if _, _, err := captureTeam(t, args...); err == nil || !strings.Contains(err.Error(), "cannot approve") {
			t.Errorf("%v: err = %v, want the runner's rejection", args, err)
		}
	}
}

func TestTeamControlCommandsReachRunner(t *testing.T) {
	teamEnv(t)
	saveTestRun(t, sampleRun("t201", "/r", team.PhaseReview))
	oldEnsure := ensureRunner
	ensureRunner = func(string) error { return nil }
	t.Cleanup(func() { ensureRunner = oldEnsure })
	fakeRunner(t, "t201", "")

	for _, tc := range []struct {
		args []string
		want team.ControlCmd
	}{
		{[]string{"approve", "t201"}, team.ControlCmd{Action: "approve"}},
		{[]string{"send-lead", "t201", " tighten the API "}, team.ControlCmd{Action: "send-lead", Message: "tighten the API"}},
		{[]string{"assign", "t201", "--workers", "hydrogen,luna", "--large", "opus"}, team.ControlCmd{Action: "assign", Workers: []string{"hydrogen", "luna"}, Large: []string{"opus"}}},
		{[]string{"assign", "--workers", "neon", "t201"}, team.ControlCmd{Action: "assign", Workers: []string{"neon"}}},
		{[]string{"swap", "t201", "cli", "pi:neon@high"}, team.ControlCmd{Action: "swap", Target: "cli", Model: "pi:neon@high"}},
		{[]string{"workers", "t201", "all,-claude"}, team.ControlCmd{Action: "workers", Workers: []string{"all", "-claude"}}},
		{[]string{"pause", "t201"}, team.ControlCmd{Action: "pause"}},
		{[]string{"resume", "t201"}, team.ControlCmd{Action: "resume"}},
	} {
		before, _, _ := team.ReadControlFrom("t201", 0)
		out := runTeamCLI(t, tc.args...)
		requireText(t, out, "team t201:", "accepted")
		after, _, _ := team.ReadControlFrom("t201", 0)
		if len(after) != len(before)+1 {
			t.Fatalf("%v: expected exactly one new control command", tc.args)
		}
		got := after[len(after)-1]
		if got.Action != tc.want.Action || got.Target != tc.want.Target || got.Model != tc.want.Model || got.Message != tc.want.Message ||
			strings.Join(got.Workers, ",") != strings.Join(tc.want.Workers, ",") || strings.Join(got.Large, ",") != strings.Join(tc.want.Large, ",") {
			t.Errorf("%v sent %+v, want %+v", tc.args, got, tc.want)
		}
	}
	for _, args := range [][]string{{"swap", "x"}, {"workers"}, {"send-lead"}, {"assign", "t201"}, {"approve", "a", "b"}, {"swap", "a", "b", "c", "d"}} {
		if _, _, err := captureTeam(t, args...); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v: err = %v, want usage", args, err)
		}
	}
}

func TestTeamControlNoRunnerAndTerminalRuns(t *testing.T) {
	teamEnv(t)
	oldEnsure, oldTimeout := ensureRunner, controlAckTimeout
	ensureRunner = func(string) error { return nil }
	controlAckTimeout = 150 * time.Millisecond
	t.Cleanup(func() { ensureRunner, controlAckTimeout = oldEnsure, oldTimeout })

	saveTestRun(t, sampleRun("t300", "/r", team.PhaseBuilding))
	if _, _, err := captureTeam(t, "approve", "t300"); err == nil || !strings.Contains(err.Error(), "did not respond") {
		t.Errorf("silent runner: %v", err)
	}
	failing := func(string) error { return errors.New("boom") }
	ensureRunner = failing
	if _, _, err := captureTeam(t, "pause", "t300"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("runner start failure: %v", err)
	}

	// stop with a dead runner updates the state directly.
	out := runTeamCLI(t, "stop", "t300")
	requireText(t, out, "stopped")
	if r, _ := team.LoadRun("t300"); r.Phase != team.PhaseStopped || r.FinishedAt == nil {
		t.Errorf("run not stopped: %+v", r)
	}
	requireText(t, runTeamCLI(t, "stop", "t300"), "already stopped")
	if _, _, err := captureTeam(t, "approve", "t300"); err == nil || !strings.Contains(err.Error(), "is stopped") {
		t.Errorf("approve on stopped run: %v", err)
	}
}

func TestTeamFinishRequiresEndedRun(t *testing.T) {
	teamEnv(t)
	saveTestRun(t, sampleRun("t400", "/r", team.PhaseBuilding))
	if _, _, err := captureTeam(t, "finish", "t400", "--merge"); err == nil || !strings.Contains(err.Error(), "wait until it is done") {
		t.Errorf("finish while building: %v", err)
	}
	if _, _, err := captureTeam(t, "clean", "t400"); err == nil {
		t.Error("clean without --yes on a non-TTY must refuse")
	}
	if _, _, err := captureTeam(t, "diff", "t400", "ghost"); err == nil {
		t.Error("diff of an unknown task should fail")
	}
}

// ---- end to end ----

const fakePiScript = `#!/bin/bash
# Fake pi: acts as lead (plan, contract) and worker, keyed on the prompt.
prompt="${@: -1}"
first="$(printf '%s' "$prompt" | head -1)"
case "$first" in
  "# Task: "*)
    id="$(printf '%s' "$first" | sed -E 's/^# Task: ([a-z0-9_-]+) .*/\1/')"
    mkdir -p "$id"
    if [ "$id" = c ]; then
      cat a/out.txt b/out.txt > c/out.txt || exit 1
    fi
    echo "built by $id" >> "$id/out.txt"
    echo "built $id"
    exit 0;;
esac
case "$prompt" in
  *"Lead for a"*)
    cp "$FAKE_PLAN" .relay-plan.json
    echo "plan written";;
  *"write the shared contract"*)
    mkdir -p shared
    echo "contract" > shared/contract.txt
    echo "contract written";;
  *) echo "ok";;
esac
`

func e2ePlan(contract bool) string {
	plan := map[string]any{
		"version": 1, "summary": "three tasks in two waves",
		"parallel": map[string]any{"workers": 2, "reason": "a and b are independent"},
		"tasks": []map[string]any{
			{"id": "a", "title": "Part A", "description": "Write a/out.txt", "owns": []string{"a/**"}, "size": "small"},
			{"id": "b", "title": "Part B", "description": "Write b/out.txt", "owns": []string{"b/**"}, "size": "small"},
			{"id": "c", "title": "Part C", "description": "Combine a and b", "owns": []string{"c/**"}, "size": "small", "depends_on": []string{"a", "b"}},
		},
	}
	if contract {
		plan["contract"] = map[string]any{"description": "shared contract", "owns": []string{"shared/**"}}
	}
	data, _ := json.Marshal(plan)
	return string(data)
}

// setupE2E prepares state/config dirs, a fake `pi`, and a git repo (cwd).
func setupE2E(t *testing.T, contract bool) string {
	t.Helper()
	teamEnv(t)
	bin := t.TempDir()
	pi := filepath.Join(bin, "pi")
	if err := os.WriteFile(pi, []byte(fakePiScript), 0o755); err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(bin, "plan.json")
	if err := os.WriteFile(planPath, []byte(e2ePlan(contract)), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_PLAN", planPath)

	cfg := config.DefaultConfig()
	b := cfg.Brands["pi"]
	b.Command = pi
	cfg.Brands["pi"] = b
	cfg.Team.Default = "default"
	cfg.Team.Presets = map[string]config.TeamPreset{"default": {Lead: config.StringList{"pi"}, Workers: config.StringList{"pi"}}}
	cfgPath, err := config.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return newTeamRepo(t)
}

// inProcessRunner replaces the detached runner process with a goroutine so
// tests exercise the real runner and backends without re-executing the test binary.
func inProcessRunner(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var pending []chan error
	oldLaunch, oldEnsure := launchRunner, ensureRunner
	start := func(id string) error {
		if team.IsRunnerAlive(id) {
			return nil
		}
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		done := make(chan error, 1)
		pending = append(pending, done)
		go func() { done <- team.Run(ctx, cfg, id, team.RunnerDeps{}) }()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if team.IsRunnerAlive(id) {
				return nil
			}
			select {
			case err := <-done:
				done <- err
				return err
			default:
			}
		}
		return errors.New("runner did not start")
	}
	launchRunner, ensureRunner = start, start
	t.Cleanup(func() {
		cancel()
		for _, d := range pending {
			<-d
		}
		launchRunner, ensureRunner = oldLaunch, oldEnsure
	})
}

func waitForPhase(t *testing.T, id, phase string) *team.RunState {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if r, err := team.LoadRun(id); err == nil && r.Phase == phase {
			return r
		}
		time.Sleep(50 * time.Millisecond)
	}
	r, _ := team.LoadRun(id)
	evs, _ := team.ReadEvents(id)
	t.Fatalf("run %s never reached %q (now %+v)\nevents: %+v", id, phase, r, evs)
	return nil
}

func onlyRunID(t *testing.T) string {
	t.Helper()
	runs, err := team.ListRuns()
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected exactly one run: %v %v", err, runs)
	}
	return runs[0].ID
}

func gitShow(t *testing.T, repo, ref string) string {
	t.Helper()
	return gitIn(t, repo, "show", ref)
}

func assertBuilt(t *testing.T, repo, ref string, contract bool) {
	t.Helper()
	for _, id := range []string{"a", "b"} {
		if got := gitShow(t, repo, ref+":"+id+"/out.txt"); got != "built by "+id {
			t.Errorf("%s:%s/out.txt = %q", ref, id, got)
		}
	}
	// Task c ran in wave 2 and saw both wave-1 merges.
	if got := gitShow(t, repo, ref+":c/out.txt"); got != "built by a\nbuilt by b\nbuilt by c" {
		t.Errorf("%s:c/out.txt = %q", ref, got)
	}
	if contract {
		if got := gitShow(t, repo, ref+":shared/contract.txt"); got != "contract" {
			t.Errorf("contract file = %q", got)
		}
	}
}

func TestTeamEndToEndHeadless(t *testing.T) {
	t.Run("spec file with contract, --yes", func(t *testing.T) {
		repo := setupE2E(t, true)
		inProcessRunner(t)
		if err := os.WriteFile(filepath.Join(repo, "DESIGN.md"), []byte("# Design\n\nBuild parts A, B and C.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		out := runTeamCLI(t, "DESIGN.md", "--yes", "--backend", "headless")
		id := onlyRunID(t)
		requireText(t, out, "team "+id+" · ", "(main)", "lead", "workers", "pi:", "plan: ",
			"contract", "building", "ready to merge", "Run "+id+" is done", "relay team finish "+id+" --merge")
		run := waitForPhase(t, id, team.PhaseDone)
		if run.Backend != "headless" || len(run.Tasks) != 3 || run.TotalWaves != 2 {
			t.Fatalf("unexpected run: %+v", run)
		}
		for tid, ts := range run.Tasks {
			if ts.Status != team.TaskMerged {
				t.Errorf("task %s is %s", tid, ts.Status)
			}
		}
		assertBuilt(t, repo, run.IntegrationBranch, true)
		if _, err := os.Stat(filepath.Join(repo, "a", "out.txt")); err == nil {
			t.Fatal("main checkout changed before finish")
		}

		status := runTeamCLI(t, "status")
		requireText(t, status, "phase:       done", "3/3 merged")
		requireText(t, runTeamCLI(t, "diff", id), "a/out.txt", "c/out.txt")
		requireText(t, runTeamCLI(t, "diff", id, "a"), "a/out.txt")

		// `finish --merge` needs a clean base checkout (the untracked spec would block it).
		gitIn(t, repo, "add", "DESIGN.md")
		gitIn(t, repo, "commit", "-q", "-m", "add design")
		requireText(t, runTeamCLI(t, "finish", "--merge"), "merged "+run.IntegrationBranch+" into main")
		assertBuilt(t, repo, "main", true)
		if data, err := os.ReadFile(filepath.Join(repo, "c", "out.txt")); err != nil || !strings.Contains(string(data), "built by c") {
			t.Errorf("merged checkout missing c/out.txt: %v %q", err, data)
		}
		if branches := gitIn(t, repo, "branch", "--list", "relay/team-*"); branches != "" {
			t.Errorf("team branches left behind: %s", branches)
		}
		if got := gitIn(t, repo, "status", "--porcelain"); got != "" {
			t.Errorf("checkout not clean after finish: %q", got)
		}
		if r, _ := team.LoadRun(id); r.Phase != team.PhaseDone || r.FinishedAt == nil {
			t.Errorf("run not finished: %+v", r)
		}
	})

	t.Run("inline prompt, no DESIGN.md, no contract, plan checkpoint", func(t *testing.T) {
		repo := setupE2E(t, false)
		inProcessRunner(t)
		out := runTeamCLI(t, "Build parts A, B and C", "--backend", "headless")
		id := onlyRunID(t)
		requireText(t, out, "team "+id+" · ", "Plan ready for review", "relay team approve "+id)
		run := waitForPhase(t, id, team.PhaseReview)
		if run.SpecSource != "inline" || len(run.Tasks) != 3 {
			t.Fatalf("unexpected run at checkpoint: %+v", run)
		}
		if _, err := os.Stat(filepath.Join(repo, "a")); err == nil {
			t.Fatal("workers must not start before approval")
		}

		// Approve with the id omitted: defaults to the latest run of this repo.
		requireText(t, runTeamCLI(t, "approve"), "team "+id+":", "accepted")
		done := waitForPhase(t, id, team.PhaseDone)
		assertBuilt(t, repo, done.IntegrationBranch, false)
		if _, err := gitShowErr(repo, done.IntegrationBranch+":shared/contract.txt"); err == nil {
			t.Error("no contract was planned, but shared/contract.txt exists")
		}
		// An approved, finished run rejects further control commands.
		if _, _, err := captureTeam(t, "approve", id); err == nil || !strings.Contains(err.Error(), "is done") {
			t.Errorf("approve on a done run: %v", err)
		}

		// finish without --merge keeps the branch.
		requireText(t, runTeamCLI(t, "finish", id), "kept")
		if branches := gitIn(t, repo, "branch", "--list", "relay/team-*"); !strings.Contains(branches, done.IntegrationBranch) {
			t.Errorf("integration branch should be kept: %q", branches)
		}
		if _, err := os.Stat(filepath.Join(repo, "a")); err == nil {
			t.Error("main checkout must be untouched without --merge")
		}
		requireText(t, runTeamCLI(t, "finish", id, "--merge"), "merged")
		assertBuilt(t, repo, "main", false)
		if got := gitIn(t, repo, "status", "--porcelain"); got != "" {
			t.Errorf("checkout not clean: %q", got)
		}
	})

	t.Run("caller-as-lead with --plan and --lead self (no spec, no lead spawn)", func(t *testing.T) {
		repo := setupE2E(t, false)
		inProcessRunner(t)
		planJSON := `{
  "version": 1,
  "summary": "caller planned",
  "parallel": { "workers": 2, "reason": "a and b parallel, c depends on both" },
  "check": "test -f a/out.txt && test -f b/out.txt",
  "tasks": [
    { "id": "a", "title": "A", "description": "build a", "owns": ["a/**"], "size": "small", "check": "test -f a/out.txt" },
    { "id": "b", "title": "B", "description": "build b", "owns": ["b/**"], "size": "small", "check": "test -f b/out.txt" },
    { "id": "c", "title": "C", "description": "build c", "owns": ["c/**"], "depends_on": ["a", "b"], "size": "small", "check": "test -f c/out.txt" }
  ]
}`
		planPath := filepath.Join(t.TempDir(), "plan.json")
		if err := os.WriteFile(planPath, []byte(planJSON), 0600); err != nil {
			t.Fatal(err)
		}

		out := runTeamCLI(t, "start", "--plan", planPath, "--lead", "self", "--yes", "--backend", "headless")
		id := onlyRunID(t)
		requireText(t, out, "lead     self", "team "+id+" · ")
		done := waitForPhase(t, id, team.PhaseDone)
		if done.LeadSession != "" {
			t.Errorf("expected no LeadSession in --lead self mode, got %q", done.LeadSession)
		}
		assertBuilt(t, repo, done.IntegrationBranch, false)
		requireText(t, runTeamCLI(t, "finish", id, "--merge"), "merged")
		assertBuilt(t, repo, "main", false)
	})
}

func gitShowErr(repo, ref string) (string, error) {
	cmd := exec.Command("git", "show", ref)
	cmd.Dir = repo
	out, err := cmd.CombinedOutput()
	return string(out), err
}
