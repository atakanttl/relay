package team

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/race"
	"github.com/atakanttl/relay/internal/state"
)

// StartOpts is shared by CLI entrypoints. Each model list accepts comma
// separated entries as well as individual specs.
type StartOpts struct {
	CWD, SpecFile, Prompt, StdinData string
	PlanFile                         string
	Preset                           string
	Lead, Workers, Large, Reviewer   []string
	Check                            string
	Parallel                         int
	OnLimit                          string
	FixRounds                        int
	ReviewContract, AutoApprove      bool
	Backend                          string
	TurnTimeoutSec, CheckTimeoutSec  int
}

// Reserve the state directory atomically so concurrent starts never overwrite
// an existing spec (the short run IDs have only 4096 possible values).
func reserveRun() (string, string, error) {
	root, err := Dir()
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", "", err
	}
	for range 128 {
		id, err := GenerateID()
		if err != nil {
			return "", "", err
		}
		dir := filepath.Join(root, id)
		if err := os.Mkdir(dir, 0700); errors.Is(err, os.ErrExist) {
			continue
		} else if err != nil {
			return "", "", err
		}
		return id, dir, nil
	}
	return "", "", errors.New("could not reserve a unique team run ID")
}

// InitRun snapshots the input and creates the integration branch before the
// detached runner starts. The main checkout can contain an uncommitted spec.
func InitRun(cfg *config.Config, opts StartOpts) (*RunState, *Spec, error) {
	if err := backend.CheckRelayDepth(); err != nil {
		return nil, nil, err
	}
	if opts.CWD == "" {
		opts.CWD = "."
	}
	repo, err := race.InspectRepo(opts.CWD)
	if err != nil {
		return nil, nil, err
	}
	hasSpec := strings.TrimSpace(opts.SpecFile) != "" || strings.TrimSpace(opts.Prompt) != "" || strings.TrimSpace(opts.StdinData) != ""
	var spec *Spec
	if hasSpec || strings.TrimSpace(opts.PlanFile) == "" {
		spec, err = LoadSpec(opts.SpecFile, opts.Prompt, opts.StdinData)
		if err != nil {
			return nil, nil, err
		}
	} else {
		spec = &Spec{Source: "plan"}
	}
	rc, lead, _, _, reviewers, err := ResolveEffectiveConfig(cfg, opts)
	if err != nil {
		return nil, nil, err
	}
	if rc.LeadSelf && strings.TrimSpace(opts.PlanFile) == "" {
		return nil, nil, errors.New("--lead self requires --plan <plan.json>")
	}

	now := time.Now().UTC()
	var prePlan *Plan
	var preTasks map[string]*TaskState
	preWaves := 0
	if pf := strings.TrimSpace(opts.PlanFile); pf != "" {
		raw, rerr := os.ReadFile(pf)
		if rerr != nil {
			return nil, nil, fmt.Errorf("read plan %s: %w", pf, rerr)
		}
		prePlan, err = ParsePlan(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("parse plan %s: %w", pf, err)
		}
		filesOut, ferr := git(repo.Root, "ls-files", "-z")
		if ferr != nil {
			return nil, nil, ferr
		}
		errs := ValidatePlan(prePlan, ValidatePlanOpts{
			TOC:          spec.TOC,
			RepoFiles:    strings.Split(filesOut, "\x00"),
			ParallelMax:  cfg.EffectiveParallelMax(),
			ResolveModel: func(s string) error { _, err := cfg.ResolveAny(s); return err },
		})
		if err := errors.Join(errs...); err != nil {
			return nil, nil, fmt.Errorf("invalid plan %s: %w", pf, err)
		}
		prev := slices.Clone(prePlan.Tasks)
		refs, aerr := AssignPlanModels(cfg, prePlan, rc.WorkerPool, rc.LargePool, nil, now)
		if aerr != nil {
			return nil, nil, aerr
		}
		preTasks = make(map[string]*TaskState, len(prePlan.Tasks))
		for i, task := range prePlan.Tasks {
			if task.ID == "lead" || task.ID == "reviewer" {
				return nil, nil, fmt.Errorf("task %q conflicts with a team session name", task.ID)
			}
			if prev[i].Model != "" {
				m, merr := cfg.ResolveAny(prev[i].Model)
				if merr != nil {
					return nil, nil, merr
				}
				refs[i], prePlan.Tasks[i].Model = ToModelRef(m), m.Spec
			}
			preWaves = max(preWaves, task.Wave)
			preTasks[task.ID] = &TaskState{
				ID: task.ID, Title: task.Title, Size: task.Size,
				Wave: task.Wave, Model: refs[i], Status: TaskQueued,
			}
		}
	}

	chosen, err := backend.DetectBackend(opts.Backend)
	if err != nil {
		return nil, nil, err
	}
	id, dir, err := reserveRun()
	if err != nil {
		return nil, nil, err
	}
	ready := false
	defer func() {
		if !ready {
			_ = os.RemoveAll(dir)
		}
	}()
	if _, err := SaveSpec(id, spec.Content); err != nil {
		return nil, nil, err
	}
	if prePlan != nil {
		if err := SavePlan(id, prePlan); err != nil {
			return nil, nil, err
		}
	}
	wt, branch, err := CreateIntegrationWorktree(repo.Root, id, repo.Commit)
	if err != nil {
		return nil, nil, err
	}
	phase := PhasePlanning
	contractMerged := false
	currentWave := 0
	tasks := map[string]*TaskState{}
	if prePlan != nil {
		tasks = preTasks
		if !opts.AutoApprove {
			phase = PhaseReview
		} else if prePlan.Contract != nil {
			phase = PhaseContract
		} else {
			contractMerged = true
			currentWave = 1
			phase = PhaseBuilding
		}
	}
	run := &RunState{
		ID: id, Repo: repo.Root, BaseCommit: repo.Commit, BaseBranch: repo.Branch,
		IntegrationWorktree: wt, IntegrationBranch: branch, Backend: chosen,
		SpecSource: spec.Source, TOC: spec.TOC, Config: rc, Phase: phase,
		CurrentWave: currentWave, TotalWaves: preWaves, ContractMerged: contractMerged,
		LeadModel: lead[0], Tasks: tasks, Holds: map[string]Hold{},
		CreatedAt: now, UpdatedAt: now,
	}
	if len(reviewers) > 0 {
		run.ReviewerModel = &reviewers[0]
	}
	if err = SaveRun(run); err == nil {
		err = AppendEvent(id, Event{Timestamp: now, Kind: "phase", Message: run.Phase})
	}
	if err != nil {
		return nil, nil, errors.Join(err, RemoveWorktree(repo.Root, wt, branch, true))
	}
	ready = true
	return run, spec, nil
}

// LaunchRunnerProcess starts a detached runner and waits for its lock or exit.
func LaunchRunnerProcess(runID string) error {
	dir, err := RunDir(runID)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(dir, "runner.log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	if err := log.Chmod(0600); err != nil {
		return err
	}
	cmd := exec.Command(exe, "team", "_runner", runID)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdout, cmd.Stderr = log, log // nil Stdin connects the child to os.DevNull
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case err := <-done:
			if err != nil && !IsRunnerAlive(runID) {
				return fmt.Errorf("team runner exited: %w (see %s)", err, log.Name())
			}
			return nil
		case <-tick.C:
			if IsRunnerAlive(runID) {
				return nil
			}
		case <-deadline.C:
			return fmt.Errorf("team runner did not acquire the lock (see %s)", log.Name())
		}
	}
}

func EnsureRunner(runID string) error {
	if IsRunnerAlive(runID) {
		return nil
	}
	return LaunchRunnerProcess(runID)
}

// CleanRun stops sessions and removes the run's worktrees and branches.
func CleanRun(run *RunState, killSession Killer) []string {
	if run == nil {
		return []string{"cleanup: nil run state"}
	}
	if killSession == nil {
		killSession = backend.Kill
	}
	var warnings []string
	if IsRunnerAlive(run.ID) {
		if _, err := SendControl(run.ID, ControlCmd{Action: CmdStop}); err != nil {
			warnings = append(warnings, err.Error())
		}
		deadline := time.Now().Add(2 * time.Second)
		for IsRunnerAlive(run.ID) && time.Now().Before(deadline) {
			time.Sleep(25 * time.Millisecond)
		}
		if latest, err := LoadRun(run.ID); err == nil {
			*run = *latest
		}
	}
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
	if taskID != "" && taskID != "contract" {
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
