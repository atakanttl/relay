package team

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/race"
	"github.com/atakanttl/relay/internal/state"
)

const (
	defaultParallel  = 3
	defaultFixRounds = 2
	defaultHoldDur   = 5 * time.Hour
	defaultCheckSecs = 600
)

// RunnerDeps holds injectable seams for deterministic testing.
type RunnerDeps struct {
	Spawn       Spawner
	Send        Sender
	Kill        Killer
	DetectQuota func(sess *state.Session, turnErr error, output string, now time.Time) backend.QuotaInfo
	RunCheck    func(ctx context.Context, worktree, cmd string, timeout time.Duration, logPath string) (*race.CheckResult, error)
	Clock       func() time.Time
}

func (d *RunnerDeps) defaults() {
	if d.Spawn == nil {
		d.Spawn = backend.SpawnContext
	}
	if d.Send == nil {
		d.Send = backend.SendContext
	}
	if d.Kill == nil {
		d.Kill = backend.Kill
	}
	if d.DetectQuota == nil {
		d.DetectQuota = backend.DetectQuota
	}
	if d.RunCheck == nil {
		d.RunCheck = race.RunCheck
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
}

// RunOpts configures Start and Resume.
type RunOpts struct {
	CWD             string
	PlanFile        string
	Workers         []string // brand[:model[@effort]], comma-separated or slice
	Check           string   // optional override of plan.Check
	Parallel        int      // optional override of plan.Parallel (default 3)
	FixRounds       int      // fix rounds per task/wave (default 2)
	Backend         string   // auto, hc, or headless
	TurnTimeoutSec  int
	CheckTimeoutSec int
	OnProgress      func(taskID, msg string)
	Deps            RunnerDeps
}

// Start validates plan.json, creates the integration worktree, and runs all
// waves synchronously until completion, needs-you, or ctx cancellation.
func Start(ctx context.Context, cfg *config.Config, opts RunOpts) (*RunState, error) {
	if err := backend.CheckRelayDepth(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.PlanFile) == "" {
		return nil, errors.New("plan.json path is required")
	}
	if opts.CWD == "" {
		opts.CWD = "."
	}
	repo, err := race.InspectRepo(opts.CWD)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(opts.PlanFile)
	if err != nil {
		return nil, fmt.Errorf("read plan %s: %w", opts.PlanFile, err)
	}
	plan, err := ParsePlan(raw)
	if err != nil {
		return nil, err
	}
	if err := ValidatePlan(plan, cfg); err != nil {
		return nil, fmt.Errorf("invalid plan %s: %w", opts.PlanFile, err)
	}

	pool, err := resolveWorkerPool(cfg, opts.Workers, plan)
	if err != nil {
		return nil, err
	}
	chosenBackend, err := backend.DetectBackend(opts.Backend)
	if err != nil {
		return nil, err
	}

	parallel := opts.Parallel
	if parallel <= 0 {
		parallel = plan.Parallel
	}
	if parallel <= 0 {
		parallel = defaultParallel
	}
	fixRounds := opts.FixRounds
	if fixRounds <= 0 {
		fixRounds = defaultFixRounds
	}
	turnTimeout := opts.TurnTimeoutSec
	if turnTimeout <= 0 {
		turnTimeout = cfg.DefaultTimeout
	}
	checkTimeout := opts.CheckTimeoutSec
	if checkTimeout <= 0 {
		checkTimeout = defaultCheckSecs
	}

	id, dir, err := reserveRunDir()
	if err != nil {
		return nil, err
	}
	ready := false
	defer func() {
		if !ready {
			_ = os.RemoveAll(dir)
		}
	}()

	wt, branch, err := CreateIntegrationWorktree(repo.Root, id, repo.Commit)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	if opts.Deps.Clock != nil {
		now = opts.Deps.Clock().UTC()
	}
	poolSpecs := make([]string, len(pool))
	for i, m := range pool {
		poolSpecs[i] = m.Spec
	}

	tasks := make(map[string]*TaskState, len(plan.Tasks))
	totalWaves := 0
	for i := range plan.Tasks {
		t := &plan.Tasks[i]
		ref := pool[i%len(pool)]
		if strings.TrimSpace(t.Model) != "" {
			ref, err = ParseWorkerSpec(cfg, t.Model)
			if err != nil {
				_ = RemoveWorktree(repo.Root, wt, branch, true)
				return nil, err
			}
		} else {
			t.Model = ref.Spec
		}
		if t.Wave > totalWaves {
			totalWaves = t.Wave
		}
		tasks[t.ID] = &TaskState{
			ID: t.ID, Title: t.Title, Wave: t.Wave, Status: TaskQueued, Model: ref,
		}
	}

	run := &RunState{
		ID:                  id,
		Repo:                repo.Root,
		BaseBranch:          repo.Branch,
		BaseCommit:          repo.Commit,
		IntegrationBranch:   branch,
		IntegrationWorktree: wt,
		Backend:             chosenBackend,
		Summary:             plan.Summary,
		Config: RunConfig{
			WorkerPool:      poolSpecs,
			CheckOverride:   opts.Check,
			Parallel:        parallel,
			FixRounds:       fixRounds,
			TurnTimeoutSec:  turnTimeout,
			CheckTimeoutSec: checkTimeout,
		},
		Phase:       PhaseBuilding,
		CurrentWave: 1,
		TotalWaves:  totalWaves,
		Tasks:       tasks,
		Holds:       map[string]Hold{},
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := SavePlan(id, plan); err != nil {
		_ = RemoveWorktree(repo.Root, wt, branch, true)
		return nil, err
	}
	if err := SaveRun(run); err != nil {
		_ = RemoveWorktree(repo.Root, wt, branch, true)
		return nil, err
	}
	ready = true

	return run, executeWaves(ctx, cfg, run, plan, repo.Status, opts)
}

// Resume loads an existing run, commits any caller edits in the integration
// worktree, syncs blocked/failed task worktrees, and continues running waves.
func Resume(ctx context.Context, cfg *config.Config, runID string, opts RunOpts) (*RunState, error) {
	run, err := LoadRun(runID)
	if err != nil {
		return nil, err
	}
	if run.Phase == PhaseDone || run.Phase == PhaseStopped {
		return run, fmt.Errorf("team %s is already %s", run.ID, run.Phase)
	}
	plan, err := LoadPlan(runID)
	if err != nil {
		return nil, err
	}
	if _, err := ComputeWaves(plan); err != nil {
		return nil, err
	}
	if len(opts.Workers) > 0 {
		pool, err := ParseWorkerPool(cfg, opts.Workers)
		if err != nil {
			return nil, err
		}
		specs := make([]string, len(pool))
		for i, m := range pool {
			specs[i] = m.Spec
		}
		run.Config.WorkerPool = specs
	}
	if opts.Parallel > 0 {
		run.Config.Parallel = opts.Parallel
	}
	if opts.FixRounds > 0 {
		run.Config.FixRounds = opts.FixRounds
	}
	if opts.Check != "" {
		run.Config.CheckOverride = opts.Check
	}

	// Commit any edits the calling agent made in the integration worktree before resuming.
	if run.IntegrationWorktree != "" {
		if _, err := CommitLeftovers(run.IntegrationWorktree, "team: caller update"); err != nil {
			return run, err
		}
	}
	integHead, err := resolveBaseCommit(run.IntegrationWorktree, "HEAD")
	if err != nil {
		return run, err
	}

	// Reset blocked/failed tasks and merge caller's integration updates into their worktrees.
	for _, ts := range run.Tasks {
		if ts.Status == TaskMerged {
			continue
		}
		if ts.Status == TaskBlocked || ts.Status == TaskFailed || ts.Status == TaskRunning || ts.Status == TaskChecking {
			if ts.Worktree != "" && dirExists(ts.Worktree) {
				if err := MergeIntegrationIntoTask(ts.Worktree, run.IntegrationBranch); err != nil {
					return run, fmt.Errorf("sync %s: %w", ts.ID, err)
				}
				ts.BaseCommit = integHead
			}
			if ts.Status == TaskBlocked {
				ts.PendingRequest = ""
				ts.BlockedOnce = true
			}
			ts.Status = TaskQueued
			ts.FixRounds = 0
			ts.FinishedAt = nil
		}
	}
	run.Phase = PhaseBuilding
	run.NeedsYouReason = ""
	if run.CurrentWave < 1 {
		run.CurrentWave = 1
	}
	if err := SaveRun(run); err != nil {
		return run, err
	}

	mainStatus, _ := race.GitStatus(run.Repo)
	return run, executeWaves(ctx, cfg, run, plan, mainStatus, opts)
}

func resolveWorkerPool(cfg *config.Config, rawWorkers []string, plan *Plan) ([]ModelRef, error) {
	if len(rawWorkers) > 0 {
		return ParseWorkerPool(cfg, rawWorkers)
	}
	// If every task in plan.json already sets an explicit model, build the pool from those.
	var fromPlan []string
	allExplicit := true
	for _, t := range plan.Tasks {
		if strings.TrimSpace(t.Model) == "" {
			allExplicit = false
			break
		}
		fromPlan = append(fromPlan, t.Model)
	}
	if allExplicit && len(fromPlan) > 0 {
		return ParseWorkerPool(cfg, fromPlan)
	}
	return nil, errors.New("pass --workers brand[:model],... (or set model on every task in plan.json)")
}

func reserveRunDir() (string, string, error) {
	root, err := Dir()
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", "", err
	}
	for range 128 {
		id, err := GenerateID()
		if err != nil {
			return "", "", err
		}
		dir := filepath.Join(root, id)
		if err := os.Mkdir(dir, 0o700); errors.Is(err, os.ErrExist) {
			continue
		} else if err != nil {
			return "", "", err
		}
		return id, dir, nil
	}
	return "", "", errors.New("could not reserve a unique team run ID")
}

// ---- wave execution ----

type waveExec struct {
	cfg        *config.Config
	run        *RunState
	plan       *Plan
	deps       RunnerDeps
	onProgress func(taskID, msg string)
	mu         sync.Mutex // guards run state & SaveRun
	checkMu    sync.Mutex // serializes check commands
}

func (e *waveExec) progress(taskID, msg string) {
	if e.onProgress != nil {
		e.onProgress(taskID, msg)
	}
}

func (e *waveExec) save() error {
	e.run.UpdatedAt = e.deps.Clock().UTC()
	return SaveRun(e.run)
}

func (e *waveExec) pauseNeedsYou(reason string) error {
	e.mu.Lock()
	e.run.Phase = PhaseNeedsYou
	e.run.NeedsYouReason = reason
	err := e.save()
	e.mu.Unlock()
	e.progress("", "needs-you: "+reason)
	return err
}

func executeWaves(ctx context.Context, cfg *config.Config, run *RunState, plan *Plan, mainStatus string, opts RunOpts) error {
	deps := opts.Deps
	deps.defaults()
	ex := &waveExec{cfg: cfg, run: run, plan: plan, deps: deps, onProgress: opts.OnProgress}

	for wave := run.CurrentWave; wave <= run.TotalWaves; wave++ {
		if err := ctx.Err(); err != nil {
			_ = ex.save()
			return err
		}
		ex.mu.Lock()
		run.CurrentWave = wave
		_ = ex.save()
		ex.mu.Unlock()
		ex.progress("", fmt.Sprintf("wave %d/%d", wave, run.TotalWaves))

		if err := ex.runWave(ctx, wave); err != nil {
			return err
		}
		if run.Phase != PhaseBuilding {
			return nil
		}

		// Merge wave & run global check (with bounded failure-routed fix rounds).
		if err := ex.integrateWave(ctx, wave, mainStatus); err != nil {
			return err
		}
		if run.Phase != PhaseBuilding {
			return nil
		}
	}

	now := deps.Clock().UTC()
	run.Phase = PhaseDone
	run.FinishedAt = &now
	run.NeedsYouReason = ""
	if err := ex.save(); err != nil {
		return err
	}
	ex.progress("", "done")
	return nil
}

func (e *waveExec) runWave(ctx context.Context, wave int) error {
	var ready []*TaskSpec
	for i := range e.plan.Tasks {
		t := &e.plan.Tasks[i]
		ts := e.run.Tasks[t.ID]
		if t.Wave != wave || ts.Status == TaskMerged || ts.FinishedAt != nil {
			continue
		}
		ready = append(ready, t)
	}
	if len(ready) == 0 {
		return nil
	}

	sem := make(chan struct{}, max(1, e.run.Config.Parallel))
	var wg sync.WaitGroup
	var firstNeedsYou string
	var firstErr error
	var errMu sync.Mutex

	for _, task := range ready {
		wg.Add(1)
		go func(t *TaskSpec) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			needsYou, err := e.runTask(ctx, t)
			if err != nil || needsYou != "" {
				errMu.Lock()
				if err != nil && firstErr == nil {
					firstErr = err
				}
				if needsYou != "" && firstNeedsYou == "" {
					firstNeedsYou = needsYou
				}
				errMu.Unlock()
			}
		}(task)
	}
	wg.Wait()

	if ctx.Err() != nil {
		_ = e.save()
		return ctx.Err()
	}
	if firstErr != nil {
		return firstErr
	}
	if firstNeedsYou != "" {
		return e.pauseNeedsYou(firstNeedsYou)
	}
	return nil
}

func (e *waveExec) runTask(ctx context.Context, task *TaskSpec) (needsYou string, err error) {
	e.mu.Lock()
	ts := e.run.Tasks[task.ID]
	now := e.deps.Clock().UTC()
	if ts.Worktree == "" {
		base, berr := resolveBaseCommit(e.run.IntegrationWorktree, "HEAD")
		if berr != nil {
			e.mu.Unlock()
			return "", berr
		}
		wt, br, werr := CreateTaskWorktree(e.run.Repo, e.run.ID, task.ID, base)
		if werr != nil {
			e.mu.Unlock()
			return "", werr
		}
		ts.Worktree, ts.Branch, ts.BaseCommit = wt, br, base
	}
	// If the assigned model's plan key is currently held, pick a replacement before spawning.
	if e.isHeldLocked(ts.Model.PlanKey, now) {
		if repl, ok := e.pickReplacementLocked(ts.Model, now); ok {
			ts.SwitchedFrom = ts.Model.Spec
			ts.Model = repl
		} else {
			e.mu.Unlock()
			return fmt.Sprintf("all worker plan keys held for %s (integration worktree: %s)", task.ID, e.run.IntegrationWorktree), nil
		}
	}
	if ts.StartedAt == nil {
		ts.StartedAt = &now
	}
	ts.Status = TaskRunning
	ts.LastError = ""
	_ = e.save()
	e.mu.Unlock()

	brief := BuildWorkerBrief(e.run.ID, e.plan, *task)
	if ts.BlockedOnce && ts.Session != "" {
		brief = "The Lead addressed your blocking request. Inspect the merged changes and continue your task."
	}

	// Execute initial turn (or resume existing session), handling quota handovers and ownership/fix rounds.
	prompt := brief
	isFollowUp := ts.BlockedOnce && ts.Session != ""
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		res, turnErr := e.invokeWorker(ctx, task, ts, prompt, isFollowUp)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}

		// Check quota exhaustion (structured signals run even when turnErr == nil).
		var sess *state.Session
		var output string
		if res != nil {
			sess = res.Session
			output = res.Output
		}
		q := e.deps.DetectQuota(sess, turnErr, output, e.deps.Clock())
		if q.Hit {
			reason := q.Reason
			if reason == "" {
				reason = "quota limit hit"
			}
			resetAt := q.ResetAt
			if resetAt.IsZero() {
				resetAt = e.deps.Clock().Add(defaultHoldDur)
			}
			e.mu.Lock()
			e.run.Holds[ts.Model.PlanKey] = Hold{PlanKey: ts.Model.PlanKey, Until: resetAt, Reason: reason, Source: ts.Model.Spec}
			repl, ok := e.pickReplacementLocked(ts.Model, e.deps.Clock())
			if !ok {
				ts.Status = TaskFailed
				ts.LastError = reason
				_ = e.save()
				e.mu.Unlock()
				return fmt.Sprintf("task %s hit quota on %s (%s) and no unheld worker remains — run `relay team resume %s` after reset", task.ID, ts.Model.Spec, reason, e.run.ID), nil
			}
			prev := ts.Model
			ts.SwitchedFrom = prev.Spec
			ts.Model = repl
			e.mu.Unlock()

			e.progress(task.ID, fmt.Sprintf("%s hit quota → switching to %s", prev.Spec, repl.Spec))
			if e.canSwitchInPlace(prev.Brand, repl.Brand) && ts.Session != "" {
				prompt = "Continue your task from where you left off."
				isFollowUp = true
				continue
			}
			// Worktree handover: kill old session, snapshot WIP, spawn new session in same worktree.
			e.mu.Lock()
			oldSession, wtDir, baseCommit, lastMsg := ts.Session, ts.Worktree, ts.BaseCommit, ts.LastMessage
			e.mu.Unlock()
			if oldSession != "" {
				_ = e.deps.Kill(oldSession)
			}
			_, _ = CommitLeftovers(wtDir, fmt.Sprintf("wip: %s by %s (quota limit)", task.ID, prev.Spec))
			e.mu.Lock()
			ts.Attempt++
			ts.Session = ""
			_ = e.save()
			e.mu.Unlock()
			prompt = BuildHandoverBrief(BuildWorkerBrief(e.run.ID, e.plan, *task), baseCommit, prev.Spec, lastMsg)
			isFollowUp = false
			continue
		}

		if turnErr != nil {
			e.mu.Lock()
			ts.Status = TaskFailed
			ts.LastError = turnErr.Error()
			_ = e.save()
			e.mu.Unlock()
			return fmt.Sprintf("task %s failed: %v (worktree: %s)", task.ID, turnErr, ts.Worktree), nil
		}

		// Ownership check BEFORE committing leftovers (RELAY_REQUESTS.md exempt).
		violations, _, oerr := CheckOwnership(ts.Worktree, ts.BaseCommit, task.Owns, MatchGlob)
		if oerr != nil {
			return "", oerr
		}
		if len(violations) > 0 {
			if ts.FixRounds >= e.run.Config.FixRounds {
				e.mu.Lock()
				ts.Status = TaskFailed
				ts.LastError = "ownership violation: " + strings.Join(violations, ", ")
				_ = e.save()
				e.mu.Unlock()
				return fmt.Sprintf("task %s edited files outside owns (%s) in %s", task.ID, strings.Join(violations, ", "), ts.Worktree), nil
			}
			e.mu.Lock()
			ts.FixRounds++
			ts.Status = TaskFixing
			_ = e.save()
			e.mu.Unlock()
			e.progress(task.ID, fmt.Sprintf("ownership violation (%s) → asking worker to revert", strings.Join(violations, ", ")))
			prompt = BuildOwnershipViolationPrompt(violations)
			isFollowUp = true
			continue
		}

		// Read & remove RELAY_REQUESTS.md, then auto-commit owned leftovers.
		reqText, rerr := ReadAndRemoveRequests(ts.Worktree)
		if rerr != nil {
			return "", rerr
		}
		if reqText != "" {
			e.mu.Lock()
			ts.PendingRequest = reqText
			e.mu.Unlock()
		}
		if _, cerr := CommitLeftovers(ts.Worktree, fmt.Sprintf("team %s: %s", e.run.ID, task.ID)); cerr != nil {
			return "", cerr
		}
		diff, _ := race.MeasureDiff(ts.Worktree, ts.BaseCommit)
		e.mu.Lock()
		ts.Diff = diff
		e.mu.Unlock()

		// Run task check (if configured).
		if strings.TrimSpace(task.Check) != "" {
			e.mu.Lock()
			ts.Status = TaskChecking
			_ = e.save()
			e.mu.Unlock()
			e.progress(task.ID, "checking")

			chkRes, failOut, cerr := e.runCheck(ctx, task.ID, ts.Worktree, task.Check)
			if cerr != nil {
				return "", cerr
			}
			e.mu.Lock()
			ts.Check = chkRes
			e.mu.Unlock()
			if failOut != "" {
				// Blocking request: worker filed RELAY_REQUESTS.md and cannot pass check without it.
				if ts.PendingRequest != "" && !ts.BlockedOnce {
					e.mu.Lock()
					ts.Status = TaskBlocked
					ts.LastError = failOut
					_ = e.save()
					e.mu.Unlock()
					return fmt.Sprintf("blocking request from %s in %s (%s):\n%s\nFix in integration worktree and run `relay team resume %s`",
						task.ID, e.run.IntegrationWorktree, e.run.IntegrationBranch, ts.PendingRequest, e.run.ID), nil
				}
				if ts.FixRounds < e.run.Config.FixRounds {
					e.mu.Lock()
					ts.FixRounds++
					ts.Status = TaskFixing
					ts.LastError = failOut
					_ = e.save()
					e.mu.Unlock()
					e.progress(task.ID, fmt.Sprintf("check failed → fix round %d/%d", ts.FixRounds, e.run.Config.FixRounds))
					prompt = BuildFixBrief(*task, task.Check, failOut, ts.FixRounds)
					isFollowUp = true
					continue
				}
				e.mu.Lock()
				ts.Status = TaskFailed
				ts.LastError = failOut
				_ = e.save()
				e.mu.Unlock()
				return fmt.Sprintf("task %s failed check after %d fix rounds (%s)\nWorktree: %s", task.ID, e.run.Config.FixRounds, failOut, ts.Worktree), nil
			}
		}

		// Task succeeded!
		doneAt := e.deps.Clock().UTC()
		e.mu.Lock()
		ts.FinishedAt = &doneAt
		ts.LastError = ""
		_ = e.save()
		e.mu.Unlock()
		e.progress(task.ID, "ready to merge")
		return "", nil
	}
}

func (e *waveExec) invokeWorker(ctx context.Context, task *TaskSpec, ts *TaskState, prompt string, followUp bool) (*backend.TurnResult, error) {
	var res *backend.TurnResult
	var err error
	e.mu.Lock()
	sessName := ts.Session
	model := ts.Model
	wt := ts.Worktree
	turnTimeout := e.run.Config.TurnTimeoutSec
	useSend := followUp && sessName != ""
	if !useSend {
		if ts.Attempt == 0 {
			ts.Attempt = 1
		}
		sessName = taskSessionName(e.run.ID, task.ID, ts.Attempt)
		ts.Session = sessName
	}
	e.mu.Unlock()

	if useSend {
		e.progress(task.ID, fmt.Sprintf("sending follow-up (%s)", model.Spec))
		res, err = e.deps.Send(ctx, e.cfg, backend.SendOpts{
			Name:    sessName,
			Prompt:  prompt,
			Model:   model.Model,
			Effort:  model.Effort,
			Timeout: turnTimeout,
		})
	} else {
		e.progress(task.ID, fmt.Sprintf("running on %s", model.Spec))
		res, err = e.deps.Spawn(ctx, e.cfg, backend.SpawnOpts{
			Brand:    model.Brand,
			Model:    model.Model,
			Effort:   model.Effort,
			Name:     sessName,
			CWD:      wt,
			Prompt:   prompt,
			Backend:  e.run.Backend,
			Worktree: false,
			NoParent: true,
			Timeout:  turnTimeout,
		})
	}
	if res != nil {
		e.mu.Lock()
		ts.LastMessage = res.Output
		if res.Session != nil {
			ts.InputTokens = res.Session.InputTokens
			ts.OutputTokens = res.Session.OutputTokens
			ts.CostUSD = res.Session.CostUSD
		}
		_ = e.save()
		e.mu.Unlock()
	}
	return res, err
}

func (e *waveExec) integrateWave(ctx context.Context, wave int, mainStatus string) error {
	var branches []string
	var deferred []string
	var deferredTasks []*TaskState
	for _, t := range e.plan.Tasks {
		ts := e.run.Tasks[t.ID]
		if t.Wave > wave || ts.Status == TaskMerged {
			continue
		}
		branches = append(branches, ts.Branch)
		if ts.PendingRequest != "" {
			deferred = append(deferred, t.ID+": "+ts.PendingRequest)
			deferredTasks = append(deferredTasks, ts)
		}
	}
	if err := MergeBranches(e.run.IntegrationWorktree, branches); err != nil {
		return e.pauseNeedsYou(fmt.Sprintf("wave %d merge failed in %s: %v", wave, e.run.IntegrationWorktree, err))
	}
	if len(deferred) > 0 {
		for _, ts := range deferredTasks {
			ts.PendingRequest = ""
		}
		return e.pauseNeedsYou(fmt.Sprintf("deferred requests after wave %d in %s (%s):\n%s\nApply in integration worktree and run `relay team resume %s`",
			wave, e.run.IntegrationWorktree, e.run.IntegrationBranch, strings.Join(deferred, "\n"), e.run.ID))
	}

	globalCheck := e.run.Config.CheckOverride
	if globalCheck == "" {
		globalCheck = e.plan.Check
	}
	for round := 0; strings.TrimSpace(globalCheck) != ""; round++ {
		e.progress("integration", fmt.Sprintf("running global check (wave %d)", wave))
		_, failOut, err := e.runCheck(ctx, fmt.Sprintf("wave-%d", wave), e.run.IntegrationWorktree, globalCheck)
		if err != nil {
			return err
		}
		if failOut == "" {
			break
		}
		if round >= e.run.Config.FixRounds {
			return e.pauseNeedsYou(fmt.Sprintf("wave %d global check failed in %s (%s):\n%s\nFix in integration worktree and run `relay team resume %s`",
				wave, e.run.IntegrationWorktree, e.run.IntegrationBranch, failOut, e.run.ID))
		}
		owners := AttributeFailure(failOut, e.plan.Tasks, MatchGlob)
		var toFix []*TaskSpec
		for i := range e.plan.Tasks {
			t := &e.plan.Tasks[i]
			if t.Wave <= wave && slices.Contains(owners, t.ID) {
				toFix = append(toFix, t)
			}
		}
		if len(toFix) == 0 {
			return e.pauseNeedsYou(fmt.Sprintf("unattributable wave %d check failure in %s (%s):\n%s\nFix in integration worktree and run `relay team resume %s`",
				wave, e.run.IntegrationWorktree, e.run.IntegrationBranch, failOut, e.run.ID))
		}
		integHead, err := resolveBaseCommit(e.run.IntegrationWorktree, "HEAD")
		if err != nil {
			return err
		}
		var fixBranches []string
		for _, t := range toFix {
			ts := e.run.Tasks[t.ID]
			if err := MergeIntegrationIntoTask(ts.Worktree, e.run.IntegrationBranch); err != nil {
				return err
			}
			ts.BaseCommit = integHead
			ts.Status = TaskFixing
			e.progress(t.ID, fmt.Sprintf("global check attributed → fix round %d", round+1))
			prompt := BuildFixBrief(*t, globalCheck, failOut, round+1)
			if _, ferr := e.invokeWorker(ctx, t, ts, prompt, ts.Session != ""); ferr != nil {
				return e.pauseNeedsYou(fmt.Sprintf("fix for %s failed: %v", t.ID, ferr))
			}
			if _, cerr := CommitLeftovers(ts.Worktree, fmt.Sprintf("team %s: fix %s", e.run.ID, t.ID)); cerr != nil {
				return cerr
			}
			fixBranches = append(fixBranches, ts.Branch)
		}
		if err := MergeBranches(e.run.IntegrationWorktree, fixBranches); err != nil {
			return e.pauseNeedsYou(fmt.Sprintf("merge fix branches failed: %v", err))
		}
	}

	e.mu.Lock()
	for _, ts := range e.run.Tasks {
		if ts.Wave <= wave {
			ts.Status = TaskMerged
		}
	}
	if status, err := race.GitStatus(e.run.Repo); err == nil && status != mainStatus {
		e.run.MainRepoWarning = "main checkout status changed during the team run"
	}
	err := e.save()
	e.mu.Unlock()
	return err
}

func (e *waveExec) runCheck(ctx context.Context, name, wt, cmd string) (*race.CheckResult, string, error) {
	logPath, err := CheckLogPath(e.run.ID, name)
	if err != nil {
		return nil, "", err
	}
	e.checkMu.Lock()
	res, err := e.deps.RunCheck(ctx, wt, cmd, time.Duration(e.run.Config.CheckTimeoutSec)*time.Second, logPath)
	e.checkMu.Unlock()
	if err != nil {
		return nil, "", err
	}
	if res == nil {
		return nil, "", nil
	}
	res.Log = logPath
	if res.ExitCode == 0 && !res.TimedOut {
		return res, "", nil
	}
	tail, _ := race.TailFile(logPath, 80)
	if strings.TrimSpace(tail) == "" {
		if res.TimedOut {
			tail = "check timed out"
		} else {
			tail = fmt.Sprintf("exit %d", res.ExitCode)
		}
	}
	return res, tail, nil
}

func (e *waveExec) isHeldLocked(planKey string, now time.Time) bool {
	h, ok := e.run.Holds[planKey]
	return ok && h.Until.After(now)
}

func (e *waveExec) pickReplacementLocked(current ModelRef, now time.Time) (ModelRef, bool) {
	for _, spec := range e.run.Config.WorkerPool {
		ref, err := ParseWorkerSpec(e.cfg, spec)
		if err != nil {
			continue
		}
		if e.isHeldLocked(ref.PlanKey, now) {
			continue
		}
		if ref.PlanKey == current.PlanKey {
			continue
		}
		if current.Brand == "agy" && ref.Brand == "agy" {
			continue
		}
		return ref, true
	}
	return ModelRef{}, false
}

func (e *waveExec) canSwitchInPlace(fromBrand, toBrand string) bool {
	return e.run.Backend == "headless" && fromBrand == toBrand && (fromBrand == "pi" || fromBrand == "opencode")
}

func taskSessionName(runID, taskID string, attempt int) string {
	base := runID + "-" + taskID
	if attempt <= 1 {
		return base
	}
	s := fmt.Sprintf("%s-%d", base, attempt)
	if len(s) > 32 {
		suf := fmt.Sprintf("-%d", attempt)
		s = base[:32-len(suf)] + suf
	}
	return s
}
