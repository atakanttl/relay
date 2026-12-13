package team

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/race"
	"github.com/atakanttl/relay/internal/state"
)

type teamFixture struct {
	*testing.T
	cfg      *config.Config
	run      *RunState
	plan     *Plan
	deps     RunnerDeps
	spawn    func(context.Context, backend.SpawnOpts) (string, error)
	send     func(context.Context, backend.SendOpts) (string, error)
	planFile bool
}

func testTask(id string) TaskSpec {
	return TaskSpec{ID: id, Title: id, Description: "Implement " + id, Size: "small", Owns: []string{id + ".go"}, Check: "test -f " + id + ".go"}
}

func teamRun(t *testing.T, opts StartOpts) *teamFixture {
	t.Helper()
	testStateHome(t)
	t.Setenv("RELAY_DEPTH", "0")
	repo, _ := newTestRepo(t)
	opts.CWD, opts.Backend = repo, "headless"
	if opts.Prompt == "" {
		opts.Prompt = "Build it"
	}
	cfg := config.DefaultConfig()
	cfg.Team.Roster = []string{"codex"}
	run, _, err := InitRun(cfg, opts)
	if err != nil {
		t.Fatal(err)
	}
	f := &teamFixture{T: t, run: run, cfg: cfg, plan: &Plan{Version: 1, Parallel: ParallelSpec{Workers: 2, Reason: "independent"}, Tasks: []TaskSpec{testTask("a")}}}
	f.deps = RunnerDeps{
		ControlPollInterval: 5 * time.Millisecond,
		Kill:                func(string) error { return nil },
		LookupSession:       func(string) (*state.Session, error) { return nil, state.ErrNotFound },
		Spawn: func(ctx context.Context, _ *config.Config, o backend.SpawnOpts) (*backend.TurnResult, error) {
			if o.Worktree || !o.NoParent || o.Backend != run.Backend || o.CWD == repo {
				t.Errorf("spawn isolation: %+v", o)
			}
			var out string
			var err error
			if o.Name == run.ID+"-lead" && strings.Contains(o.Prompt, StagingPlanFile) {
				out = mustJSON(t, f.plan)
				if f.planFile {
					err = os.WriteFile(filepath.Join(o.CWD, StagingPlanFile), []byte(out), 0600)
					out = "plan ready"
				}
			} else if f.spawn != nil {
				out, err = f.spawn(ctx, o)
			} else {
				err = put(o.CWD, "a.go", "result")
			}
			return &backend.TurnResult{Output: out, Session: &state.Session{Name: o.Name, Brand: o.Brand, InputTokens: 42, OutputTokens: 7}}, err
		},
		Send: func(ctx context.Context, _ *config.Config, o backend.SendOpts) (*backend.TurnResult, error) {
			if f.send == nil {
				return nil, fmt.Errorf("unexpected send to %s: %s", o.Name, o.Prompt)
			}
			out, err := f.send(ctx, o)
			return &backend.TurnResult{Output: out, Session: &state.Session{Name: o.Name, InputTokens: 55}}, err
		},
	}
	return f
}

func put(dir, name, data string) error {
	return os.WriteFile(filepath.Join(dir, name), []byte(data), 0600)
}

func (f *teamFixture) wt(id string) string { return f.run.Repo + "-relay-" + f.run.ID + "-" + id }

func (f *teamFixture) load() *RunState {
	f.Helper()
	run, err := LoadRun(f.run.ID)
	if err != nil {
		f.Fatal(err)
	}
	return run
}

func (f *teamFixture) control(c ControlCmd) string {
	f.Helper()
	id, err := SendControl(f.run.ID, c)
	if err != nil {
		f.Fatal(err)
	}
	return id
}

func (f *teamFixture) execute(phase string) *RunState {
	f.Helper()
	ctx, cancel := context.WithTimeout(f.Context(), 15*time.Second)
	defer cancel()
	err := Run(ctx, f.cfg, f.run.ID, f.deps)
	run := f.load()
	if err != nil || run.Phase != phase || IsRunnerAlive(run.ID) {
		events, _ := ReadEvents(run.ID)
		f.Fatalf("Run = %v, phase %s, reason %s, events %+v", err, run.Phase, run.NeedsYouReason, events)
	}
	return run
}

func TestRunnerWaves(t *testing.T) {
	for _, contract := range []bool{true, false} {
		t.Run(fmt.Sprintf("contract=%t", contract), func(t *testing.T) {
			opts := StartOpts{AutoApprove: true, Reviewer: []string{"claude"}}
			if contract {
				opts.Prompt = "# Goal\nBuild it"
			}
			f := teamRun(t, opts)
			f.planFile = contract
			if contract {
				f.plan.Contract = &ContractSpec{Owns: []string{"shared"}, Check: "test -e shared"}
				f.plan.Tasks[0].SpecSections = []string{"S1"}
			}
			f.plan.Tasks = append(f.plan.Tasks, testTask("b"), testTask("c"))
			f.plan.Tasks[2].DependsOn = []string{"a", "b"}
			f.plan.Check = "test -e a.go && test -e b.go && test -e wired"
			var ready atomic.Int32
			both := make(chan struct{})
			f.spawn = func(ctx context.Context, o backend.SpawnOpts) (string, error) {
				id := strings.TrimPrefix(o.Name, f.run.ID+"-")
				switch id {
				case "reviewer":
					if !strings.Contains(o.Prompt, "+created c") || !strings.Contains(o.Prompt, "Build it") || !strings.Contains(o.Prompt, "Read-only") {
						t.Error("missing review context")
					}
					return "reviewed", nil
				case "a", "b":
					if ready.Add(1) == 2 {
						close(both)
					}
					select {
					case <-both:
					case <-ctx.Done():
						return "", ctx.Err()
					}
					if id == "a" && !strings.Contains(o.Prompt, "Build it") {
						t.Error("missing goal")
					}
					if contract {
						if _, err := os.Stat(filepath.Join(o.CWD, "shared")); err != nil {
							return "", err
						}
					}
					if err := put(o.CWD, RequestsFile, "wire "+id); err != nil {
						return "", err
					}
				case "c":
					for _, file := range []string{"a.go", "b.go", "wired"} {
						if _, err := os.Stat(filepath.Join(o.CWD, file)); err != nil {
							return "", err
						}
					}
				}
				return "done", put(o.CWD, id+".go", "created "+id+"\n")
			}
			f.send = func(_ context.Context, o backend.SendOpts) (string, error) {
				if o.Name != f.run.ID+"-lead" {
					t.Errorf("unexpected send %s", o.Name)
				}
				if strings.Contains(o.Prompt, "shared contract") {
					return "", put(f.run.IntegrationWorktree, "shared", "contract")
				}
				if !strings.Contains(o.Prompt, "wire a") || !strings.Contains(o.Prompt, "wire b") {
					t.Errorf("unbatched requests: %s", o.Prompt)
				}
				return "", put(f.run.IntegrationWorktree, "wired", "ok")
			}
			run := f.execute(PhaseDone)
			if !run.ContractMerged || run.CurrentWave != 2 || run.TotalWaves != 2 || run.Tasks["c"].Status != TaskMerged || run.Tasks["c"].InputTokens != 42 || run.FinishedAt == nil || (run.ContractDiff != nil) != contract {
				t.Fatalf("unexpected run: %+v", run)
			}
			if _, err := os.Stat(filepath.Join(run.IntegrationWorktree, StagingPlanFile)); !os.IsNotExist(err) {
				t.Error("staging file left behind")
			}
			if status, err := race.GitStatus(run.Repo); err != nil || status != "" {
				t.Errorf("main checkout: %q %v", status, err)
			}
			diff, err := RunDiff(run, "c")
			if err != nil || !strings.Contains(diff, "+created c") || strings.Contains(diff, "+created a") {
				t.Errorf("task diff %s: %v", diff, err)
			}
			if warns := CleanRun(run, f.deps.Kill); len(warns) != 0 || dirExists(run.IntegrationWorktree) || f.load().Phase != PhaseStopped {
				t.Errorf("cleanup: %v", warns)
			}
		})
	}
}

func TestRunnerCheckpoints(t *testing.T) {
	f := teamRun(t, StartOpts{ReviewContract: true})
	f.plan.Contract = &ContractSpec{Owns: []string{"shared"}, Check: "test -f shared"}
	var ids []string
	step := 0
	f.deps.Sleep = func(ctx context.Context, d time.Duration) error {
		run := f.load()
		switch step {
		case 0:
			if run.Phase != PhaseReview {
				t.Fatalf("phase %s", run.Phase)
			}
			plan, err := LoadPlan(run.ID)
			if err != nil {
				t.Fatal(err)
			}
			plan.Tasks[0].Owns = []string{"shared"}
			if err := SavePlan(run.ID, plan); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, f.control(ControlCmd{Action: CmdApprove}))
		case 1:
			if run.Phase != PhaseReview {
				t.Fatal("invalid plan approved")
			}
			if err := SavePlan(run.ID, f.plan); err != nil {
				t.Fatal(err)
			}
			for _, cmd := range []ControlCmd{{Action: CmdAssign, Workers: []string{"claude"}}, {Action: CmdParallel, Parallel: 1}, {Action: CmdSwap, Target: "a", Model: "pi"}, {Action: CmdApprove}} {
				ids = append(ids, f.control(cmd))
			}
		case 2:
			if run.Phase != PhaseContractReview {
				t.Fatalf("contract checkpoint: %+v", run)
			}
			ids = append(ids, f.control(ControlCmd{Action: CmdSendLead, Message: "revise shared"}))
		case 3:
			if run.Phase != PhaseContractReview {
				t.Fatalf("lost contract checkpoint: %+v", run)
			}
			ids = append(ids, f.control(ControlCmd{Action: CmdApprove}))
		default:
			t.Fatalf("unexpected wait: %+v", run)
		}
		step++
		return nil
	}
	calls := 0
	f.send = func(_ context.Context, o backend.SendOpts) (string, error) {
		calls++
		if calls == 1 {
			return "", put(f.run.IntegrationWorktree, "outside", "oops")
		}
		if calls == 2 {
			if !strings.Contains(o.Prompt, "outside") {
				t.Errorf("missing contract retry prompt")
			}
			if err := os.Remove(filepath.Join(f.run.IntegrationWorktree, "outside")); err != nil {
				return "", err
			}
		}
		if calls == 3 && !strings.Contains(o.Prompt, "revise shared") {
			t.Error("missing contract notes")
		}
		return "", put(f.run.IntegrationWorktree, "shared", fmt.Sprint(calls))
	}
	run := f.execute(PhaseDone)
	if run.Config.ParallelOverride != 1 || run.Tasks["a"].Model.Brand != "pi" || run.Config.WorkerPool[0] != "claude" || calls != 3 {
		t.Fatalf("checkpoint state: %+v, calls %d", run, calls)
	}
	for i, id := range ids {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		ev, err := WaitForControlAck(ctx, run.ID, id, 0)
		cancel()
		if err != nil || ev.Kind != "control_ack" || ev.OK == nil || *ev.OK != (i != 0) || ev.Message == "" {
			t.Fatalf("ack %d: %+v %v", i, ev, err)
		}
	}
}

func TestRunnerWorkerFeedback(t *testing.T) {
	for _, scenario := range []string{"ownership", "blocking", "fix", "escalate", "global", "lead-global"} {
		t.Run(scenario, func(t *testing.T) {
			f := teamRun(t, StartOpts{AutoApprove: true, FixRounds: 1})
			f.plan.Tasks[0].Check = "test -f a.go && grep -q good a.go"
			if scenario == "blocking" {
				f.plan.Tasks[0].Check += " && test -f dep"
			}
			if scenario == "global" {
				f.plan.Check = "grep -q fixed a.go || { echo 'a.go:12: bad'; exit 1; }"
			}
			if scenario == "lead-global" {
				f.plan.Check = "test -f shared"
			}
			f.spawn = func(_ context.Context, o backend.SpawnOpts) (string, error) {
				data := "good"
				switch scenario {
				case "ownership":
					if err := put(o.CWD, "outside", "oops"); err != nil {
						return "", err
					}
				case "blocking":
					if err := put(o.CWD, RequestsFile, "add dep"); err != nil {
						return "", err
					}
				case "fix", "escalate":
					data = "bad"
				}
				return "", put(o.CWD, "a.go", data)
			}
			var sends []string
			f.send = func(_ context.Context, o backend.SendOpts) (string, error) {
				sends = append(sends, o.Name)
				if o.Name == f.run.ID+"-lead" {
					switch scenario {
					case "blocking":
						if !strings.Contains(o.Prompt, "add dep") {
							t.Error("missing request")
						}
						return "", put(f.run.IntegrationWorktree, "dep", "added")
					case "lead-global":
						return "", put(f.run.IntegrationWorktree, "shared", "added")
					case "escalate":
						return "no fix", nil
					}
					return "", errors.New("unexpected lead turn")
				}
				switch scenario {
				case "ownership":
					if !strings.Contains(o.Prompt, "outside") {
						t.Error("missing violation")
					}
					return "", os.Remove(filepath.Join(f.wt("a"), "outside"))
				case "blocking":
					_, err := os.Stat(filepath.Join(f.wt("a"), "dep"))
					return "", err
				case "escalate":
					return "", nil
				default:
					if !strings.Contains(o.Prompt, "Fix round 1") {
						t.Error("missing fix prompt")
					}
					return "", put(f.wt("a"), "a.go", "good fixed")
				}
			}
			want := PhaseDone
			if scenario == "escalate" {
				want = PhaseStopped
				f.deps.Sleep = func(context.Context, time.Duration) error {
					run := f.load()
					if run.Phase != PhaseNeedsYou || !strings.Contains(run.NeedsYouReason, "escalation failed") {
						t.Fatalf("expected escalation, got %+v", run)
					}
					f.control(ControlCmd{Action: CmdStop})
					return nil
				}
			}
			run := f.execute(want)
			count := 1
			if scenario == "escalate" || scenario == "blocking" {
				count = 2
			}
			if len(sends) != count || (scenario == "fix" && run.Tasks["a"].FixRounds != 1) || (scenario == "blocking" && run.Tasks["a"].FixRounds != 0) {
				t.Fatalf("sends %v, task %+v", sends, run.Tasks["a"])
			}
		})
	}
}

func TestRunnerQuota(t *testing.T) {
	for _, scenario := range []string{"handover", "in-place", "all held", "wait", "stop", "early"} {
		t.Run(scenario, func(t *testing.T) {
			opts := StartOpts{AutoApprove: true, Lead: []string{"claude"}, Workers: []string{"codex", "pi:other/b"}, Parallel: 1}
			switch scenario {
			case "in-place":
				opts.Workers[0] = "pi:openai-codex/a"
			case "all held":
				opts.Workers = opts.Workers[:1]
			case "wait":
				opts.OnLimit = OnLimitWait
			case "stop":
				opts.OnLimit = OnLimitStop
			}
			f := teamRun(t, opts)
			if scenario == "handover" || scenario == "early" {
				f.plan.Tasks = append(f.plan.Tasks, testTask("b"), testTask("c"))
			}
			now := time.Unix(555, 0)
			f.deps.Clock = func() time.Time { return now }
			f.deps.DetectQuota = func(s *state.Session, err error, out string, at time.Time) backend.QuotaInfo {
				if out == "limited" {
					return backend.QuotaInfo{Hit: scenario != "early", EarlyWarn: scenario == "early", Reason: "limited", ResetAt: at.Add(12 * time.Millisecond)}
				}
				return backend.QuotaInfo{}
			}
			waits := 0
			f.deps.Sleep = func(ctx context.Context, d time.Duration) error {
				if run := f.load(); run.Phase != PhaseWaitingQuota || run.PrevPhase != PhaseBuilding || len(run.Holds) != 1 {
					t.Fatalf("unexpected wait: %+v", run)
				}
				waits++
				now = now.Add(d)
				return nil
			}
			f.spawn = func(_ context.Context, o backend.SpawnOpts) (string, error) {
				id := strings.TrimPrefix(o.Name, f.run.ID+"-")
				switch id {
				case "a":
					return "limited", put(o.CWD, "a.go", "progress")
				case "a-2":
					if o.Brand != "pi" || !strings.Contains(o.Prompt, "Handover context") {
						t.Errorf("bad handover %+v", o)
					}
					return "continued", nil
				default:
					if o.Brand != "pi" {
						t.Errorf("queued on held plan: %s", o.Name)
					}
					return "ok", put(o.CWD, id+".go", "ok")
				}
			}
			f.send = func(_ context.Context, o backend.SendOpts) (string, error) {
				if o.Name != f.run.ID+"-a" || (scenario == "in-place" && o.Model != "other/b") {
					t.Errorf("bad resume %+v", o)
				}
				return "continued", nil
			}
			want := PhaseDone
			if scenario == "stop" {
				want = PhaseStopped
			}
			run := f.execute(want)
			ts := run.Tasks["a"]
			switch scenario {
			case "wait", "all held":
				if waits != 3 || len(run.Holds) != 0 || ts.Model.Brand != "codex" {
					t.Fatalf("waits=%d, state %+v", waits, run)
				}
			case "early":
				if len(run.Holds) != 0 || ts.Attempt != 1 || run.Tasks["c"].SwitchedFrom == "" {
					t.Fatalf("early warning: %+v", run)
				}
			case "stop":
				if len(run.Holds) != 1 {
					t.Fatal("missing hold")
				}
			default:
				if _, ok := run.Holds["chatgpt"]; !ok || ts.SwitchedFrom == "" || ts.Model.Brand != "pi" || (ts.Attempt == 2) != (scenario == "handover") {
					t.Fatalf("holds %+v task %+v", run.Holds, ts)
				}
			}
		})
	}
}

func TestRunnerLiveControl(t *testing.T) {
	for _, action := range []string{CmdSwap, CmdPause, CmdStop} {
		t.Run(action, func(t *testing.T) {
			f := teamRun(t, StartOpts{AutoApprove: true})
			var cancelled atomic.Bool
			f.spawn = func(ctx context.Context, o backend.SpawnOpts) (string, error) {
				if o.Name == f.run.ID+"-a" {
					if err := put(o.CWD, "a.go", "work in progress"); err != nil {
						return "", err
					}
					if _, err := SendControl(f.run.ID, ControlCmd{Action: action, Target: "a", Model: "claude"}); err != nil {
						return "", err
					}
					<-ctx.Done()
					cancelled.Store(true)
					return "", ctx.Err()
				}
				if !cancelled.Load() || o.Name != f.run.ID+"-a-2" || o.Brand != "claude" {
					t.Errorf("premature or incorrect swap: %+v", o)
				}
				return "done", nil
			}
			f.send = func(_ context.Context, o backend.SendOpts) (string, error) {
				if action != CmdPause || !cancelled.Load() {
					t.Errorf("unexpected resume %+v", o)
				}
				return "resumed", nil
			}
			f.deps.Sleep = func(context.Context, time.Duration) error {
				if f.load().Phase != PhasePaused {
					t.Fatalf("unexpected wait %+v", f.load())
				}
				f.control(ControlCmd{Action: CmdResume})
				return nil
			}
			want := PhaseDone
			if action == CmdStop {
				want = PhaseStopped
			}
			run := f.execute(want)
			if !cancelled.Load() || run.ControlOffset == 0 || action == CmdSwap && run.Tasks["a"].Model.Brand != "claude" {
				t.Fatalf("control %s: %+v", action, run)
			}
		})
	}
}

func TestRunnerCrashRecovery(t *testing.T) {
	for _, b := range []string{"headless", "hc"} {
		t.Run(b, func(t *testing.T) {
			f := teamRun(t, StartOpts{AutoApprove: true})
			run := f.run
			run.Phase, run.Backend, run.TotalWaves, run.CurrentWave = PhaseBuilding, b, 1, 1
			run.ContractMerged = true
			refs, err := AssignPlanModels(f.cfg, f.plan, run.Config.WorkerPool, nil, nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			wt, branch, err := CreateTaskWorktree(run.Repo, run.ID, "a", run.BaseCommit)
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, wt, "a.go", "before crash")
			name := run.ID + "-a"
			run.Tasks["a"] = &TaskState{ID: "a", Wave: 1, Session: name, Status: TaskRunning, Model: refs[0], BaseCommit: run.BaseCommit, Worktree: wt, Branch: branch, Attempt: 1}
			if err := SavePlan(run.ID, f.plan); err != nil {
				t.Fatal(err)
			}
			if err := SaveRun(run); err != nil {
				t.Fatal(err)
			}
			f.deps.LookupSession = func(id string) (*state.Session, error) {
				return &state.Session{Name: id, Status: "alive", WorkerPID: 123}, nil
			}
			polls := 0
			f.deps.Reconcile = func() ([]*state.Session, error) {
				polls++
				activity := "busy"
				if polls > 1 {
					activity = "idle"
				}
				return []*state.Session{{Name: name, Status: "alive", Activity: activity, LastOutput: "done"}}, nil
			}
			f.spawn = func(_ context.Context, o backend.SpawnOpts) (string, error) {
				if b != "headless" || o.CWD != wt || o.Name != name+"-2" || !strings.Contains(o.Prompt, "Handover context") {
					t.Errorf("bad recovery: %+v", o)
				}
				return "continued", nil
			}
			got := f.execute(PhaseDone)
			if (b == "hc" && polls != 2) || (b == "headless" && got.Tasks["a"].Attempt != 2) {
				t.Errorf("recovery: polls %d, task %+v", polls, got.Tasks["a"])
			}
			if data, err := os.ReadFile(filepath.Join(run.IntegrationWorktree, "a.go")); err != nil || string(data) != "before crash" {
				t.Errorf("lost edits: %q %v", data, err)
			}
		})
	}
}

// Exercise the real launcher against this test binary. The child starts from
// review, so no external agent is required for the control round trip.
func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == "team" && os.Args[2] == "_runner" && os.Getenv("RELAY_TEST_TEAM_CHILD") == "1" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := Run(ctx, config.DefaultConfig(), os.Args[3], RunnerDeps{ControlPollInterval: 10 * time.Millisecond})
		cancel()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestDetachedRunner(t *testing.T) {
	f := teamRun(t, StartOpts{})
	t.Setenv("RELAY_TEST_TEAM_CHILD", "1")
	f.run.Phase = PhaseReview
	if err := SaveRun(f.run); err != nil {
		t.Fatal(err)
	}
	id := f.run.ID
	if err := EnsureRunner(id); err != nil {
		t.Fatal(err)
	}
	if !IsRunnerAlive(id) {
		t.Fatal("launcher returned before lock acquisition")
	}
	if err := EnsureRunner(id); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ev, err := WaitForControlAck(ctx, id, f.control(ControlCmd{Action: CmdStop}), 0)
	if err != nil || ev.OK == nil || !*ev.OK {
		t.Fatalf("child ack = %+v, %v", ev, err)
	}
	for IsRunnerAlive(id) && ctx.Err() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	if IsRunnerAlive(id) || f.load().Phase != PhaseStopped {
		t.Fatal("child runner failed to stop")
	}
	dir, err := RunDir(id)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "runner.log"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("runner log: %v, %v", info, err)
	}
}

func TestRunnerRejectsReviewerEdits(t *testing.T) {
	f := teamRun(t, StartOpts{AutoApprove: true, Reviewer: []string{"claude"}})
	f.spawn = func(_ context.Context, o backend.SpawnOpts) (string, error) {
		if o.Name == f.run.ID+"-reviewer" {
			return "", put(o.CWD, "unverified", "edited during review")
		}
		return "", put(o.CWD, "a.go", "worker")
	}
	f.deps.Sleep = func(context.Context, time.Duration) error {
		run := f.load()
		if run.Phase != PhaseNeedsYou || !strings.Contains(run.NeedsYouReason, "read-only review") {
			t.Fatalf("unexpected checkpoint: %+v", run)
		}
		f.control(ControlCmd{Action: CmdStop})
		return nil
	}
	f.execute(PhaseStopped)
}

func TestRunnerPlanRetry(t *testing.T) {
	f := teamRun(t, StartOpts{AutoApprove: true})
	valid := mustJSON(t, f.plan)
	f.plan.Tasks[0].Size = "invalid"
	retried := false
	f.send = func(_ context.Context, o backend.SendOpts) (string, error) {
		retried = true
		if !strings.Contains(o.Prompt, "size") || o.Name != f.run.ID+"-lead" {
			t.Errorf("missing validation feedback: %+v", o)
		}
		return valid, nil
	}
	f.execute(PhaseDone)
	if !retried {
		t.Fatal("expected plan retry")
	}
}

func TestRunnerRoutesReviewerFindings(t *testing.T) {
	f := teamRun(t, StartOpts{AutoApprove: true, Reviewer: []string{"claude"}})
	reviewTurns := 0
	workerFixTurns := 0
	f.spawn = func(_ context.Context, o backend.SpawnOpts) (string, error) {
		switch o.Name {
		case f.run.ID + "-reviewer":
			reviewTurns++
			return "a.go:1: missing doc comment", nil
		default:
			if o.TeamRunID != f.run.ID {
				t.Errorf("spawn %s missing TeamRunID=%q, got %q", o.Name, f.run.ID, o.TeamRunID)
			}
			return "built", put(o.CWD, "a.go", "worker v1\n")
		}
	}
	f.send = func(_ context.Context, o backend.SendOpts) (string, error) {
		if o.Name == f.run.ID+"-a" {
			workerFixTurns++
			if !strings.Contains(o.Prompt, "final review") || !strings.Contains(o.Prompt, "missing doc comment") {
				t.Errorf("expected review fix brief, got: %s", o.Prompt)
			}
			run := f.load()
			return "fixed", put(run.Tasks["a"].Worktree, "a.go", "// doc\nworker v2\n")
		}
		return "ok", nil
	}
	f.execute(PhaseDone)
	if reviewTurns != 1 {
		t.Fatalf("reviewTurns = %d, want 1", reviewTurns)
	}
	if workerFixTurns != 1 {
		t.Fatalf("workerFixTurns = %d, want 1", workerFixTurns)
	}
	run := f.load()
	if !run.ReviewRouted {
		t.Fatal("expected ReviewRouted=true on RunState")
	}
	data, err := os.ReadFile(filepath.Join(run.IntegrationWorktree, "a.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "worker v2") {
		t.Fatalf("expected review fix merged into integration worktree, got %q", string(data))
	}
}

func TestInitRunLeadSelfRequiresPlan(t *testing.T) {
	testStateHome(t)
	t.Setenv("RELAY_DEPTH", "0")
	repo, _ := newTestRepo(t)
	cfg := config.DefaultConfig()
	_, _, err := InitRun(cfg, StartOpts{
		CWD:    repo,
		Prompt: "build something",
		Lead:   []string{"self"},
	})
	if err == nil || !strings.Contains(err.Error(), "--plan") {
		t.Fatalf("expected --lead self without --plan error, got %v", err)
	}
}

func TestRunnerPlanLeadSelfNoLeadSpawns(t *testing.T) {
	testStateHome(t)
	t.Setenv("RELAY_DEPTH", "0")
	repo, _ := newTestRepo(t)
	// Caller-as-lead pre-commits shared contract on base commit.
	writeFile(t, repo, "shared/types.txt", "type Shared struct{}")
	gitRun(t, repo, "add", "shared/types.txt")
	gitRun(t, repo, "commit", "-q", "-m", "contract")

	plan := &Plan{
		Version:  1,
		Summary:  "caller planned work",
		Parallel: ParallelSpec{Workers: 2, Reason: "two independent tasks"},
		Contract: &ContractSpec{
			Description: "shared types",
			Owns:        []string{"shared/**"},
			Check:       "test -f shared/types.txt",
		},
		Tasks: []TaskSpec{
			{ID: "a", Title: "A", Description: "build a", Owns: []string{"a.go"}, Size: "small", Check: "test -f a.go"},
			{ID: "b", Title: "B", Description: "build b", Owns: []string{"b.go"}, Size: "small", DependsOn: []string{"a"}, Check: "test -f b.go"},
		},
	}
	planPath := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planPath, []byte(mustJSON(t, plan)), 0600); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	run, _, err := InitRun(cfg, StartOpts{
		CWD:         repo,
		PlanFile:    planPath,
		Lead:        []string{"self"},
		Workers:     []string{"pi:hydrogen"},
		AutoApprove: true,
		Backend:     "headless",
	})
	if err != nil {
		t.Fatalf("InitRun: %v", err)
	}
	if !run.Config.LeadSelf || run.LeadModel.Spec != "self" {
		t.Fatalf("expected LeadSelf=true, got %+v", run.Config)
	}
	if run.Phase != PhaseContract {
		t.Fatalf("expected PhaseContract with pre-plan + contract, got %s", run.Phase)
	}

	leadSpawns := 0
	deps := RunnerDeps{
		Clock:               func() time.Time { return time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC) },
		ControlPollInterval: 5 * time.Millisecond,
		Kill:                func(string) error { return nil },
		Reconcile:           func() ([]*state.Session, error) { return nil, nil },
		DetectQuota:         func(*state.Session, error, string, time.Time) backend.QuotaInfo { return backend.QuotaInfo{} },
		Spawn: func(_ context.Context, _ *config.Config, o backend.SpawnOpts) (*backend.TurnResult, error) {
			if strings.HasSuffix(o.Name, "-lead") {
				leadSpawns++
				t.Errorf("unexpected lead spawn in --lead self mode: %s", o.Name)
			}
			file := "a.go"
			if strings.Contains(o.Name, "-b") {
				file = "b.go"
			}
			if err := put(o.CWD, file, "built "+file); err != nil {
				return nil, err
			}
			return &backend.TurnResult{Session: &state.Session{Name: o.Name, Status: "alive", Activity: "idle"}, Output: "done"}, nil
		},
	}
	if err := Run(t.Context(), cfg, run.ID, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if leadSpawns != 0 {
		t.Fatalf("expected 0 lead spawns, got %d", leadSpawns)
	}
	final, err := LoadRun(run.ID)
	if err != nil || final.Phase != PhaseDone {
		t.Fatalf("expected PhaseDone, got %+v (%v)", final, err)
	}
}

func TestRunnerLeadSelfBlockingRequestResume(t *testing.T) {
	testStateHome(t)
	t.Setenv("RELAY_DEPTH", "0")
	repo, _ := newTestRepo(t)
	plan := &Plan{
		Version:  1,
		Summary:  "request escalation",
		Parallel: ParallelSpec{Workers: 1, Reason: "one task"},
		Tasks: []TaskSpec{
			{ID: "a", Title: "A", Description: "needs shared dep", Owns: []string{"a.go"}, Size: "small", Check: "test -f shared.dep"},
		},
	}
	planPath := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planPath, []byte(mustJSON(t, plan)), 0600); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	run, _, err := InitRun(cfg, StartOpts{
		CWD:         repo,
		PlanFile:    planPath,
		Lead:        []string{"self"},
		Workers:     []string{"pi:hydrogen"},
		AutoApprove: true,
		Backend:     "headless",
	})
	if err != nil {
		t.Fatalf("InitRun: %v", err)
	}

	handledNeedsYou := false
	deps := RunnerDeps{
		Clock:               func() time.Time { return time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC) },
		ControlPollInterval: 5 * time.Millisecond,
		Kill:                func(string) error { return nil },
		LookupSession:       func(name string) (*state.Session, error) { return &state.Session{Name: name, Status: "alive", Activity: "idle"}, nil },
		Reconcile:           func() ([]*state.Session, error) { return nil, nil },
		DetectQuota:         func(*state.Session, error, string, time.Time) backend.QuotaInfo { return backend.QuotaInfo{} },
		Spawn: func(_ context.Context, _ *config.Config, o backend.SpawnOpts) (*backend.TurnResult, error) {
			if strings.HasSuffix(o.Name, "-lead") {
				t.Errorf("unexpected lead spawn: %s", o.Name)
			}
			_ = put(o.CWD, "a.go", "work")
			_ = put(o.CWD, RequestsFile, "- Please add shared.dep")
			return &backend.TurnResult{Session: &state.Session{Name: o.Name, Status: "alive", Activity: "idle"}, Output: "requested shared.dep"}, nil
		},
		Send: func(_ context.Context, _ *config.Config, o backend.SendOpts) (*backend.TurnResult, error) {
			return &backend.TurnResult{Session: &state.Session{Name: o.Name, Status: "alive", Activity: "idle"}, Output: "continued"}, nil
		},
		Sleep: func(context.Context, time.Duration) error {
			cur, err := LoadRun(run.ID)
			if err != nil {
				return err
			}
			if cur.Phase == PhaseNeedsYou && !handledNeedsYou {
				handledNeedsYou = true
				if !strings.Contains(cur.NeedsYouReason, "shared.dep") || !strings.Contains(cur.NeedsYouReason, cur.IntegrationWorktree) {
					t.Errorf("unexpected NeedsYouReason: %q", cur.NeedsYouReason)
				}
				// Caller edits integration worktree directly and resumes.
				if err := put(cur.IntegrationWorktree, "shared.dep", "ok"); err != nil {
					return err
				}
				if _, err := SendControl(run.ID, ControlCmd{Action: CmdResume}); err != nil {
					return err
				}
			}
			return nil
		},
	}

	if err := Run(t.Context(), cfg, run.ID, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !handledNeedsYou {
		t.Fatal("expected runner to pause in PhaseNeedsYou for caller-as-lead blocking request")
	}
	final, err := LoadRun(run.ID)
	if err != nil || final.Phase != PhaseDone {
		t.Fatalf("expected PhaseDone after caller resolved request and resumed, got %+v (%v)", final, err)
	}
}
