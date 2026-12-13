package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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

type RunnerDeps struct {
	Spawn               Spawner
	Send                Sender
	Kill                Killer
	Reconcile           Reconciler
	LookupSession       func(name string) (*state.Session, error)
	DetectQuota         func(sess *state.Session, turnErr error, output string, now time.Time) backend.QuotaInfo
	RunCheck            func(ctx context.Context, worktree, cmd string, timeout time.Duration, logPath string) (*race.CheckResult, error)
	Clock               func() time.Time
	Sleep               func(ctx context.Context, d time.Duration) error
	ControlPollInterval time.Duration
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
	if d.Reconcile == nil {
		d.Reconcile = backend.Reconcile
	}
	if d.LookupSession == nil {
		d.LookupSession = state.Get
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
	if d.Sleep == nil {
		d.Sleep = func(ctx context.Context, delay time.Duration) error {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		}
	}
	if d.ControlPollInterval <= 0 {
		d.ControlPollInterval = 500 * time.Millisecond
	}
}

// The event loop owns all mutable run and plan data. Backend turns and checks
// receive snapshots, and only report results back through channels.
type runner struct {
	ctx        context.Context
	cfg        *config.Config
	deps       RunnerDeps
	run        *RunState
	spec       *Spec
	plan       *Plan
	active     map[string]context.CancelFunc
	results    chan workerResult
	workers    sync.WaitGroup
	checkMu    sync.Mutex
	pending    map[string]*workerNext
	warnings   map[string]Hold
	notes      string
	mainStatus string
	leadBusy   bool
}

type workerNext struct {
	prompt         string
	reason         string
	handover       bool
	ownershipRetry bool
	blocked        bool
	request        string
}

type workerResult struct {
	id    string
	ctx   context.Context
	turn  *backend.TurnResult
	check *race.CheckResult
	err   error
}

var errInterrupted = errors.New("phase interrupted")

// Run drives one persisted run until it finishes, stops, or loses its context.
func Run(ctx context.Context, cfg *config.Config, runID string, deps RunnerDeps) error {
	lock, err := AcquireRunnerLock(runID)
	if err != nil {
		return err
	}
	defer lock.Release()
	run, err := LoadRun(runID)
	if err != nil {
		return err
	}
	if run.ID != runID {
		return fmt.Errorf("run ID mismatch: %q", run.ID)
	}
	content, err := LoadSpecContent(runID)
	if err != nil {
		return err
	}
	deps.defaults()
	r := &runner{
		ctx: ctx, cfg: cfg, deps: deps, run: run,
		spec:   &Spec{Content: content, Source: run.SpecSource, TOC: run.TOC},
		active: make(map[string]context.CancelFunc), pending: make(map[string]*workerNext),
		results:  make(chan workerResult, len(run.Tasks)+cfg.EffectiveParallelMax()),
		warnings: make(map[string]Hold),
	}
	defer func() { r.cancelWorkers(); r.workers.Wait() }()
	if run.Holds == nil {
		run.Holds = make(map[string]Hold)
	}
	if run.Phase == PhaseDone || run.Phase == PhaseStopped {
		return nil
	}
	r.mainStatus, _ = race.GitStatus(run.Repo)
	phase := run.Phase
	if isWaiting(phase) {
		phase = run.PrevPhase
	}
	// Review always reloads the editable plan on approval, including after
	// restart with an incomplete JSON edit.
	if phase != PhasePlanning && phase != PhaseReview {
		r.plan, err = LoadPlan(runID)
		if err != nil {
			return err
		}
		run.TotalWaves, err = ComputeWaves(r.plan)
		if err != nil {
			return err
		}
		if phase == PhaseBuilding {
			if err := r.recoverWorkers(); err != nil {
				return err
			}
		}
	}
	for run.Phase != PhaseDone && run.Phase != PhaseStopped {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.poll(); err != nil {
			return err
		}
		if isWaiting(run.Phase) || run.Phase == PhaseReview || run.Phase == PhaseContractReview {
			if err := r.wait(); err != nil {
				return err
			}
			continue
		}
		if PruneExpiredHolds(run.Holds, deps.Clock()) {
			if err := r.save(); err != nil {
				return err
			}
		}
		switch run.Phase {
		case PhasePlanning:
			err = r.planRun()
		case PhaseContract:
			err = r.contract()
		case PhaseBuilding:
			err = r.build()
		case PhaseReviewing:
			err = r.review()
		case PhaseStopped, PhaseDone:
			return nil
		default:
			return fmt.Errorf("unknown team phase %q", run.Phase)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && !errors.Is(err, errInterrupted) {
			if err := r.suspend(PhaseNeedsYou, err.Error()); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *runner) save() error {
	r.run.UpdatedAt = r.deps.Clock().UTC()
	return SaveRun(r.run)
}

func (r *runner) event(kind, task, message string) error {
	return AppendEvent(r.run.ID, Event{Timestamp: r.deps.Clock(), Kind: kind, TaskID: task, Message: message})
}

func (r *runner) transition(phase string) error {
	run := r.run
	run.Phase = phase
	if !isWaiting(phase) {
		run.PrevPhase = ""
	}
	if phase == PhaseStopped || phase == PhaseDone {
		now := r.deps.Clock().UTC()
		run.FinishedAt = &now
	}
	if err := r.save(); err != nil {
		return err
	}
	return r.event("phase", "", phase)
}

func isWaiting(phase string) bool {
	return phase == PhaseWaitingQuota || phase == PhasePaused || phase == PhaseNeedsYou
}

func (r *runner) cancelWorkers() {
	for _, cancel := range r.active {
		cancel()
	}
}

func (r *runner) suspend(phase, reason string) error {
	run := r.run
	if !isWaiting(run.Phase) {
		run.PrevPhase = run.Phase
	}
	if phase != PhaseWaitingQuota {
		r.cancelWorkers()
	}
	if phase == PhaseNeedsYou {
		run.NeedsYouReason = reason
		if err := r.event("error", "", reason); err != nil {
			return err
		}
	}
	return r.transition(phase)
}

func (r *runner) resume() error {
	run := r.run
	phase := run.PrevPhase
	wasNeedsYou := run.Phase == PhaseNeedsYou
	if wasNeedsYou {
		run.GlobalFixRound = 0
		if run.Config.LeadSelf && run.IntegrationWorktree != "" {
			if _, err := CommitLeftovers(run.IntegrationWorktree, "team: caller lead update"); err != nil {
				return err
			}
		}
	}
	run.PrevPhase, run.NeedsYouReason = "", ""
	for _, ts := range run.Tasks {
		if wasNeedsYou && run.Config.LeadSelf && ts.Status == TaskBlocked {
			if ts.Worktree != "" {
				if err := r.syncTask(ts); err != nil {
					return err
				}
			}
			if err := r.delivered(ts.ID); err != nil {
				return err
			}
			next := r.next(ts.ID)
			next.blocked = true
			next.prompt = "The Lead addressed your blocking request. Inspect the merged changes and continue your task."
			ts.Status = TaskQueued
			continue
		}
		if ts.Status == TaskFailed || ts.Status == TaskEscalated {
			if wasNeedsYou && run.Config.LeadSelf && ts.Worktree != "" {
				if err := r.syncTask(ts); err != nil {
					return err
				}
			}
			ts.Status = TaskQueued
			ts.FixRounds = 0
		}
	}
	return r.transition(phase)
}

func (r *runner) wait() error {
	delay := r.deps.ControlPollInterval
	if r.run.Phase == PhaseWaitingQuota {
		now := r.deps.Clock()
		if PruneExpiredHolds(r.run.Holds, now) || len(r.run.Holds) == 0 {
			return r.resume()
		}
		for _, h := range r.run.Holds {
			delay = min(delay, h.Until.Sub(now))
		}
	}
	return r.deps.Sleep(r.ctx, delay)
}

func (r *runner) poll() error {
	run := r.run
	cmds, next, err := ReadControlFrom(run.ID, run.ControlOffset)
	if err != nil {
		return err
	}
	for i, cmd := range cmds {
		err := r.command(cmd)
		ok, message := err == nil, cmd.Action+" accepted"
		if err != nil {
			message = err.Error()
		}
		if i == len(cmds)-1 {
			run.ControlOffset = next
		}
		if err := r.save(); err != nil {
			return err
		}
		if err := AppendEvent(run.ID, Event{Timestamp: r.deps.Clock(), Kind: "control_ack", CmdID: cmd.ID, OK: &ok, Message: message}); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) command(c ControlCmd) error {
	run := r.run
	phase := run.Phase
	if phase == PhaseStopped || phase == PhaseDone {
		return fmt.Errorf("run is %s", phase)
	}
	switch c.Action {
	case CmdStop:
		r.cancelWorkers()
		return r.transition(PhaseStopped)
	case CmdPause:
		return r.suspend(PhasePaused, "")
	case CmdResume:
		if isWaiting(phase) {
			return r.resume()
		}
	case CmdApprove:
		if isWaiting(phase) {
			if run.PrevPhase != PhaseReview && run.PrevPhase != PhaseContractReview {
				return r.resume()
			}
			phase = run.PrevPhase
		}
		if phase == PhaseReview {
			if err := r.editPlan(c); err != nil {
				return err
			}
			return r.transition(PhaseContract)
		}
		if phase == PhaseContractReview {
			return r.transition(PhaseBuilding)
		}
	case CmdSendLead:
		if phase == PhaseContractReview && strings.TrimSpace(c.Message) != "" {
			r.notes = c.Message
			return r.transition(PhaseContract)
		}
	case CmdParallel:
		if c.Parallel < 1 || c.Parallel > r.cfg.EffectiveParallelMax() {
			return fmt.Errorf("parallel must be between 1 and %d", r.cfg.EffectiveParallelMax())
		}
		run.Config.ParallelOverride = c.Parallel
		return nil
	case CmdAssign, CmdWorkers:
		if len(c.Workers) == 0 && len(c.Large) == 0 {
			return errors.New("missing worker pool")
		}
		if phase == PhaseReview || isWaiting(phase) && run.PrevPhase == PhaseReview {
			return r.editPlan(c)
		}
		if c.Action == CmdWorkers && r.plan != nil {
			if err := r.changePools(c); err != nil {
				return err
			}
			if phase == PhaseWaitingQuota {
				return r.resume()
			}
			return nil
		}
	case CmdSwap:
		if err := r.swap(c); err != nil {
			return err
		}
		if phase == PhaseWaitingQuota || phase == PhaseNeedsYou {
			return r.resume()
		}
		return nil
	}
	return fmt.Errorf("cannot %s during %s", c.Action, phase)
}

func (r *runner) next(id string) *workerNext {
	if r.pending[id] == nil {
		r.pending[id] = &workerNext{}
	}
	return r.pending[id]
}

func (r *runner) swap(c ControlCmd) error {
	run := r.run
	if c.Target == "lead" && strings.EqualFold(strings.TrimSpace(c.Model), "self") {
		if !r.leadBusy {
			if err := r.dropSession(&run.LeadSession); err != nil {
				return err
			}
		}
		run.Config.LeadSelf = true
		run.Config.LeadPool = []string{"self"}
		run.LeadModel = ModelRef{Spec: "self"}
		return r.event("switch", c.Target, "assigned self")
	}
	m, err := r.cfg.ResolveAny(c.Model)
	if err != nil {
		return err
	}
	ref := ToModelRef(m)
	switch c.Target {
	case "lead":
		if !r.leadBusy {
			if err := r.dropSession(&run.LeadSession); err != nil {
				return err
			}
		}
		run.Config.LeadSelf = false
		run.LeadModel = ref
	case "reviewer":
		run.ReviewerModel = &ref
	default:
		if run.Phase == PhaseReview || isWaiting(run.Phase) && run.PrevPhase == PhaseReview {
			return r.editPlan(c)
		}
		ts := run.Tasks[c.Target]
		if ts == nil || ts.Status == TaskMerged {
			return fmt.Errorf("unknown or merged task %q", c.Target)
		}
		if ts.Model.Brand == "agy" && ref.Brand == "agy" && ts.Session != "" {
			return errors.New("an agy handover requires a different agent")
		}
		if err := r.requestSwitch(ts, ref, "manual swap"); err != nil {
			return err
		}
		return SavePlan(run.ID, r.plan)
	}
	return r.event("switch", c.Target, "assigned "+ref.Spec)
}

func (r *runner) requestSwitch(ts *TaskState, ref ModelRef, reason string) error {
	for i, task := range r.plan.Tasks {
		if task.ID == ts.ID {
			r.plan.Tasks[i].Model = ref.Spec
		}
	}
	if ts.Session == "" {
		ts.SwitchedFrom, ts.Model = ts.Model.Spec, ref
		return r.event("switch", ts.ID, fmt.Sprintf("%s → %s (%s)", ts.SwitchedFrom, ref.Spec, reason))
	}
	if cancel := r.active[ts.ID]; cancel != nil {
		cancel()
	}
	r.next(ts.ID).reason = reason
	ts.Status, ts.FinishedAt = TaskQueued, nil
	return nil
}

func updatePools(rc *RunConfig, c ControlCmd) {
	if len(c.Workers) > 0 {
		if slices.Equal(rc.LargePool, rc.WorkerPool) {
			rc.LargePool = c.Workers
		}
		rc.WorkerPool = c.Workers
	}
	if len(c.Large) > 0 {
		rc.LargePool = c.Large
	}
}

func (r *runner) changePools(c ControlCmd) error {
	rc := r.run.Config
	updatePools(&rc, c)
	var queued Plan
	for _, task := range r.plan.Tasks {
		if ts := r.run.Tasks[task.ID]; ts != nil && ts.Status == TaskQueued && ts.Session == "" {
			queued.Tasks = append(queued.Tasks, task)
		}
	}
	refs, err := AssignPlanModels(r.cfg, &queued, rc.WorkerPool, rc.LargePool, r.assignmentHolds(), r.deps.Clock())
	if err != nil {
		return err
	}
	for i, task := range queued.Tasks {
		ts := r.run.Tasks[task.ID]
		if ts.Model != refs[i] {
			if err := r.requestSwitch(ts, refs[i], "worker pool changed"); err != nil {
				return err
			}
		}
	}
	r.run.Config = rc
	return SavePlan(r.run.ID, r.plan)
}

// await keeps control acknowledgements responsive during a lead or reviewer
// turn and during integration checks. Drain cancelled work before reuse.
func await[T any](r *runner, f func(context.Context) (T, error)) (T, error) {
	var value T
	var err error
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		value, err = f(ctx)
	}()
	tick := time.NewTicker(r.deps.ControlPollInterval)
	defer tick.Stop()
	phase := r.run.Phase
	for {
		var interrupted error
		select {
		case <-done:
			return value, err
		case <-ctx.Done():
			interrupted = ctx.Err()
		case <-tick.C:
			interrupted = r.poll()
			if interrupted == nil && phase == r.run.Phase {
				continue
			}
			if interrupted == nil {
				interrupted = errInterrupted
			}
		}
		cancel()
		<-done
		var zero T
		return zero, interrupted
	}
}

func (r *runner) dropSession(name *string) error {
	if *name != "" {
		if err := r.deps.Kill(*name); err != nil && !errors.Is(err, state.ErrNotFound) {
			return err
		}
		*name = ""
	}
	return nil
}

func (r *runner) turnInfo(name string, model ModelRef, res *backend.TurnResult, err error) (*state.Session, string, backend.QuotaInfo) {
	var sess *state.Session
	var output string
	if res != nil {
		sess, output = res.Session, res.Output
	}
	if sess == nil {
		sess, _ = r.deps.LookupSession(name)
	}
	if sess == nil {
		sess = &state.Session{Name: name, Brand: model.Brand, Model: model.Model}
	}
	if output == "" && err == nil {
		output = sess.LastOutput
	}
	return sess, output, r.deps.DetectQuota(sess, err, output, r.deps.Clock())
}

// Early warnings steer future assignments without blocking an existing session.
func (r *runner) assignmentHolds() map[string]Hold {
	PruneExpiredHolds(r.warnings, r.deps.Clock())
	if len(r.warnings) == 0 {
		return r.run.Holds
	}
	holds := maps.Clone(r.warnings)
	maps.Copy(holds, r.run.Holds)
	return holds
}

func (r *runner) quota(id string, model ModelRef, info backend.QuotaInfo) error {
	if !info.Hit && !info.EarlyWarn {
		return nil
	}
	run, now := r.run, r.deps.Clock()
	if !info.ResetAt.After(now) {
		info.ResetAt = now.Add(r.cfg.EffectiveDefaultHold())
	}
	hold := Hold{PlanKey: model.PlanKey, Until: info.ResetAt, Reason: info.Reason, Source: model.Spec}
	message := fmt.Sprintf("%s: %s (reset %s)", model.Spec, info.Reason, hold.Until.Format(time.RFC3339))
	if info.Hit {
		run.Holds[model.PlanKey] = hold
		delete(r.warnings, model.PlanKey)
	} else {
		r.warnings[model.PlanKey] = hold
		message = fmt.Sprintf("early warning (%.0f%% used): %s", info.UsedPercent, message)
	}
	if err := r.event("quota", id, message); err != nil {
		return err
	}
	holds := r.assignmentHolds()
	if info.Hit && run.Config.OnLimit == OnLimitStop {
		if err := r.suspend(PhaseStopped, info.Reason); err != nil {
			return err
		}
		return errInterrupted
	}
	changed := false
	for _, ts := range run.Tasks {
		if ts.Status == TaskQueued && ts.Session == "" && ts.Model.PlanKey == model.PlanKey {
			if next, ok := PickReplacement(r.cfg, ts.Model, r.pool(ts), holds, now); ok {
				if err := r.requestSwitch(ts, next, "quota"); err != nil {
					return err
				}
				changed = true
			}
		}
	}
	if changed {
		return SavePlan(run.ID, r.plan)
	}
	return nil
}

func (r *runner) waitQuota() error {
	if err := r.suspend(PhaseWaitingQuota, ""); err != nil {
		return err
	}
	return errInterrupted
}

// roleTurn keeps the lead in the integration worktree. A fresh lead needs
// enough context to continue a contract, request or escalation after a swap.
func (r *runner) roleTurn(reviewer bool, prompt string) (string, error) {
	run := r.run
	id, name, model, pool := "lead", &run.LeadSession, run.LeadModel, run.Config.LeadPool
	if reviewer {
		id, name, model, pool = "reviewer", &run.ReviewerSession, *run.ReviewerModel, run.Config.ReviewerPool
	}
	for {
		if _, held := IsPlanKeyHeld(run.Holds, model.PlanKey, r.deps.Clock()); !held {
			var turn turnFunc
			if *name == "" {
				*name = TaskSessionName(run.ID, id, 1)
				brief := prompt
				if !reviewer && r.plan != nil {
					data, _ := json.Marshal(r.plan)
					brief = "Continue as Lead.\nSpec:\n" + r.spec.Content + "\nPlan:\n" + string(data) + "\n" + prompt
				}
				turn = spawnTurn(r.cfg, r.deps, run, model, *name, run.IntegrationWorktree, brief)
			} else {
				turn = sendTurn(r.cfg, r.deps, run, *name, prompt, ModelRef{})
			}
			if err := r.save(); err != nil {
				return "", err
			}
			r.leadBusy = !reviewer
			res, err := await(r, turn)
			r.leadBusy = false
			if errors.Is(err, errInterrupted) || r.ctx.Err() != nil {
				_ = r.dropSession(name)
				return "", err
			}
			sess, output, info := r.turnInfo(*name, model, res, err)
			if !reviewer {
				run.LeadInputTokens, run.LeadOutputTokens, run.LeadCostUSD = sess.InputTokens, sess.OutputTokens, sess.CostUSD
				if model != run.LeadModel {
					if e := r.dropSession(name); e != nil {
						return "", e
					}
				}
			}
			if e := r.quota(id, model, info); e != nil {
				return "", e
			}
			if err != nil && (sess.Status == "exited" || !info.Hit) {
				if e := r.dropSession(name); e != nil {
					return "", errors.Join(err, e)
				}
			}
			if !info.Hit {
				return output, err
			}
		}
		next, ok := PickReplacement(r.cfg, model, pool, run.Holds, r.deps.Clock())
		if !ok || run.Config.OnLimit == OnLimitWait {
			return "", r.waitQuota()
		}
		if err := r.dropSession(name); err != nil {
			return "", err
		}
		if err := r.event("switch", id, model.Spec+" → "+next.Spec+" (quota)"); err != nil {
			return "", err
		}
		model = next
		if reviewer {
			run.ReviewerModel = &next
		} else {
			run.LeadModel = next
		}
	}
}

func (r *runner) planRun() error {
	prompt := BuildPlanningPrompt(r.spec, BuildRepoOverview(r.run.IntegrationWorktree), r.cfg.EffectiveParallelMax())
	path := filepath.Join(r.run.IntegrationWorktree, StagingPlanFile)
	for attempt := 0; ; attempt++ {
		reply, err := r.roleTurn(false, prompt)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			data = []byte(reply)
		} else if err != nil {
			return err
		} else if err := os.Remove(path); err != nil {
			return err
		}
		plan, err := ParsePlan(data)
		if err == nil {
			if plan.Parallel == (ParallelSpec{}) {
				plan.Parallel = ParallelSpec{Workers: min(r.cfg.EffectiveParallelDefault(), r.cfg.EffectiveParallelMax()), Reason: "team default"}
			}
			plan.Spec = r.spec.Source
			err = r.installPlan(plan, ControlCmd{Action: CmdAssign})
		}
		if err == nil {
			break
		}
		if attempt > 0 {
			// Keep the rejected proposal editable at the checkpoint.
			if plan != nil {
				if e := SavePlan(r.run.ID, plan); e != nil {
					return e
				}
				r.run.Phase = PhaseReview
			}
			return err
		}
		prompt = fmt.Sprintf("Invalid plan: %v\nCorrect the plan and return the full JSON or rewrite %s.", err, StagingPlanFile)
	}
	if r.run.Config.AutoApprove {
		return r.transition(PhaseContract)
	}
	return r.transition(PhaseReview)
}

func (r *runner) editPlan(c ControlCmd) error {
	plan, err := LoadPlan(r.run.ID)
	if err != nil {
		return err
	}
	return r.installPlan(plan, c)
}

// Build a complete replacement before publishing an edited plan. An invalid
// edit must leave the previous assignments and checkpoint untouched.
func (r *runner) installPlan(plan *Plan, c ControlCmd) error {
	run, rc := r.run, r.run.Config
	updatePools(&rc, c)
	files, err := git(run.IntegrationWorktree, "ls-files", "-z")
	if err != nil {
		return err
	}
	errs := ValidatePlan(plan, ValidatePlanOpts{
		TOC: r.spec.TOC, RepoFiles: strings.Split(files, "\x00"), ParallelMax: r.cfg.EffectiveParallelMax(),
		ResolveModel: func(spec string) error { _, err := r.cfg.ResolveAny(spec); return err },
	})
	if err := errors.Join(errs...); err != nil {
		return err
	}
	prev := slices.Clone(plan.Tasks)
	refs, err := AssignPlanModels(r.cfg, plan, rc.WorkerPool, rc.LargePool, r.assignmentHolds(), r.deps.Clock())
	if err != nil {
		return err
	}
	tasks := make(map[string]*TaskState, len(plan.Tasks))
	waves := 0
	for i, task := range plan.Tasks {
		if task.ID == "lead" || task.ID == "reviewer" {
			return fmt.Errorf("task %q conflicts with a team session name", task.ID)
		}
		if c.Action == CmdApprove || c.Action == CmdSwap {
			model := prev[i].Model
			if c.Action == CmdSwap && task.ID == c.Target {
				model = c.Model
			}
			if model != "" {
				m, err := r.cfg.ResolveAny(model)
				if err != nil {
					return err
				}
				refs[i], plan.Tasks[i].Model = ToModelRef(m), m.Spec
			}
		}
		waves = max(waves, task.Wave)
		tasks[task.ID] = &TaskState{ID: task.ID, Title: task.Title, Size: task.Size, Wave: task.Wave, Model: refs[i], Status: TaskQueued}
	}
	if c.Action == CmdSwap && tasks[c.Target] == nil {
		return fmt.Errorf("unknown task %q", c.Target)
	}
	if c.Action == CmdSwap {
		if err := r.event("switch", c.Target, "assigned "+tasks[c.Target].Model.Spec); err != nil {
			return err
		}
	}
	if err := SavePlan(run.ID, plan); err != nil {
		return err
	}
	r.plan, run.Tasks, run.TotalWaves, run.Config = plan, tasks, waves, rc
	return nil
}

func (r *runner) checkFunc(id, wt, cmd string) func(context.Context) (*race.CheckResult, error) {
	timeout := time.Duration(r.run.Config.CheckTimeoutSec) * time.Second
	runID := r.run.ID
	return func(ctx context.Context) (*race.CheckResult, error) {
		r.checkMu.Lock()
		defer r.checkMu.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path, err := CheckLogPath(runID, id)
		if err != nil {
			return nil, err
		}
		result, err := r.deps.RunCheck(ctx, wt, cmd, timeout, path)
		if err != nil {
			return nil, err
		}
		if result == nil {
			return nil, fmt.Errorf("check %s returned no result", id)
		}
		if result.Log == "" {
			result.Log = path
		}
		return result, nil
	}
}

func (r *runner) checkFailure(id string, result *race.CheckResult) string {
	if result == nil {
		return ""
	}
	msg := fmt.Sprintf("exit %d", result.ExitCode)
	if result.TimedOut {
		msg = "check timed out"
	}
	_ = r.event("check", id, msg)
	if !result.TimedOut && result.ExitCode == 0 {
		return ""
	}
	output, _ := os.ReadFile(result.Log)
	if len(output) > 16384 {
		output = output[len(output)-16384:]
	}
	return msg + "\n" + string(output)
}

func (r *runner) contract() error {
	run, c := r.run, r.plan.Contract
	if c == nil {
		run.ContractMerged = true
		return r.transition(PhaseBuilding)
	}
	wt := run.IntegrationWorktree
	if run.Config.LeadSelf {
		// Caller-as-lead already committed shared contract files on BaseCommit.
		if strings.TrimSpace(c.Check) != "" {
			result, err := await(r, r.checkFunc("contract", wt, c.Check))
			if err != nil {
				return err
			}
			if failure := r.checkFailure("contract", result); failure != "" {
				return r.leadSelfPause("contract check failed: " + failure)
			}
		}
		run.ContractMerged = true
		return r.transition(PhaseBuilding)
	}
	base, err := resolveBaseCommit(wt, "HEAD")
	if err != nil {
		return err
	}
	owns := slices.Concat(c.Owns, c.Scaffolds)
	prompt := BuildContractPrompt(r.plan)
	if r.notes != "" {
		prompt += "\nContract review notes:\n" + r.notes
	}
	for attempt := 0; ; attempt++ {
		if _, err := r.roleTurn(false, prompt); err != nil {
			return err
		}
		bad, _, err := CheckOwnership(wt, base, owns, MatchGlob)
		if err != nil {
			return err
		}
		failure := ""
		if len(bad) > 0 {
			failure = BuildOwnershipViolationPrompt(bad)
		} else if strings.TrimSpace(c.Check) != "" {
			result, err := await(r, r.checkFunc("contract", wt, c.Check))
			if err != nil {
				return err
			}
			failure = r.checkFailure("contract", result)
		}
		if failure == "" {
			break
		}
		if attempt > 0 {
			return fmt.Errorf("contract failed: %s", failure)
		}
		prompt = "Fix the contract before workers start.\n" + failure
	}
	if _, err := CommitLeftovers(wt, "team: shared contract"); err != nil {
		return err
	}
	run.ContractDiff, err = race.MeasureDiff(wt, run.BaseCommit)
	if err != nil {
		return err
	}
	run.ContractMerged = true
	if run.Config.ReviewContract || r.notes != "" {
		r.notes = ""
		return r.transition(PhaseContractReview)
	}
	return r.transition(PhaseBuilding)
}

func isReviewClean(reply string) bool {
	s := strings.TrimSpace(reply)
	if s == "" {
		return true
	}
	upper := strings.ToUpper(s)
	return upper == "NO FINDINGS" || upper == "NO FINDINGS." ||
		strings.HasPrefix(upper, "NO FINDINGS\n") ||
		strings.HasPrefix(upper, "NO FINDINGS.") ||
		upper == "LGTM" || upper == "LGTM."
}

func (r *runner) review() error {
	if r.run.ReviewerModel != nil && !r.run.ReviewRouted {
		diff, err := RunDiff(r.run, "contract")
		if err != nil {
			return err
		}
		head, err := resolveBaseCommit(r.run.IntegrationWorktree, "HEAD")
		if err != nil {
			return err
		}
		data, _ := json.Marshal(r.plan)
		prompt := "Read-only final review. Do not change any files. Report findings with file paths and lines, or reply 'NO FINDINGS' if there are no issues.\nSpec:\n" + r.spec.Content + "\nPlan:\n" + string(data) + "\nIntegrated diff:\n" + diff
		reply, err := r.roleTurn(true, prompt)
		if err != nil {
			return err
		}
		// The backend has no read-only mode. Refuse to finish if review
		// modified the verified integration tree, including committed edits.
		after, err := resolveBaseCommit(r.run.IntegrationWorktree, "HEAD")
		if err != nil {
			return err
		}
		changes, err := race.GitStatus(r.run.IntegrationWorktree)
		if err != nil {
			return err
		}
		if head != after || changes != "" {
			return errors.New("integration worktree changed during read-only review")
		}
		if err := r.event("review", "reviewer", reply); err != nil {
			return err
		}
		if !isReviewClean(reply) {
			owners := AttributeFailure(reply, r.plan.Tasks, MatchGlob)
			routed := false
			for _, task := range r.plan.Tasks {
				if !slices.Contains(owners, task.ID) {
					continue
				}
				ts := r.run.Tasks[task.ID]
				if ts == nil {
					continue
				}
				if err := r.syncTask(ts); err != nil {
					return err
				}
				ts.Status, ts.FinishedAt = TaskFixing, nil
				r.next(ts.ID).prompt = BuildFixBrief(task, "final review", reply, 1)
				routed = true
			}
			if routed {
				r.run.ReviewRouted = true
				return r.transition(PhaseBuilding)
			}
		}
	}
	return r.transition(PhaseDone)
}

func (r *runner) pool(ts *TaskState) []string {
	if ts.Size == "large" && len(r.run.Config.LargePool) > 0 {
		return r.run.Config.LargePool
	}
	return r.run.Config.WorkerPool
}

func (r *runner) recoverWorkers() error {
	run := r.run
	events, err := ReadEvents(run.ID)
	if err != nil {
		return err
	}
	for _, ev := range events {
		switch ev.Kind {
		case "request":
			r.next(ev.TaskID).request = ev.Message
		case "request_done":
			r.next(ev.TaskID).request = ""
		}
	}
	for _, task := range r.plan.Tasks {
		ts := run.Tasks[task.ID]
		if ts == nil {
			return fmt.Errorf("missing state for task %q", task.ID)
		}
		ts.Wave = task.Wave
		if ts.Status == TaskBlocked && r.next(task.ID).request != "" {
			ts.Status = TaskChecking
		}
		if ts.Status != TaskRunning && ts.Status != TaskFixing {
			continue
		}
		if ts.Worktree == "" || ts.Session == "" || run.Phase == PhasePaused {
			ts.Status = TaskQueued
			continue
		}
		if run.Backend == "hc" {
			r.launch(ts, r.awaitHC(ts.Session), nil)
			continue
		}
		sess, _ := r.deps.LookupSession(ts.Session)
		if sess != nil && sess.WorkerPID == 0 && sess.Status == "alive" && sess.Activity == "idle" && sess.Turns > 0 {
			r.launch(ts, func(context.Context) (*backend.TurnResult, error) {
				return &backend.TurnResult{Session: sess, Output: sess.LastOutput}, nil
			}, nil)
			continue
		}
		// A nonzero PID may still be writing with a broken stdout pipe.
		// Handover calls Kill before inspecting or committing any edits.
		ts.Status = TaskQueued
		next := r.next(ts.ID)
		next.handover, next.reason = true, "runner recovery"
	}
	return r.save()
}

// Reconcile an interrupted hc turn without sending the prompt twice.
func (r *runner) awaitHC(name string) turnFunc {
	return func(ctx context.Context) (*backend.TurnResult, error) {
		for {
			sessions, err := r.deps.Reconcile()
			if err != nil {
				return nil, err
			}
			var sess *state.Session
			for _, s := range sessions {
				if s != nil && s.Name == name {
					sess = s
					break
				}
			}
			if sess == nil || sess.Status == "exited" {
				return nil, state.ErrNotFound
			}
			if sess.Activity == "blocked" {
				return nil, fmt.Errorf("session %s blocked, attach to continue", name)
			}
			if sess.Activity != "busy" && sess.Activity != "starting" {
				if sess.TerminalID != "" {
					reply, updated, err := backend.Wait(r.cfg, name, 1)
					if !errors.Is(err, backend.ErrStillRunning) {
						return &backend.TurnResult{Session: updated, Output: reply}, err
					}
				} else {
					return &backend.TurnResult{Session: sess, Output: sess.LastOutput}, nil
				}
			}
			if err := r.deps.Sleep(ctx, r.deps.ControlPollInterval); err != nil {
				return nil, err
			}
		}
	}
}

// launch runs exactly one turn or check per task at a time. A cancelled
// worker retains its slot until it has actually left the worktree.
func (r *runner) launch(ts *TaskState, turn turnFunc, check func(context.Context) (*race.CheckResult, error)) {
	ctx, cancel := context.WithCancel(r.ctx)
	id := ts.ID
	r.active[id] = cancel
	r.workers.Add(1)
	go func() {
		defer r.workers.Done()
		result := workerResult{id: id, ctx: ctx}
		if turn != nil {
			result.turn, result.err = turn(ctx)
		} else {
			result.check, result.err = check(ctx)
		}
		select {
		case r.results <- result:
		case <-r.ctx.Done():
		}
	}()
}

func (r *runner) build() error {
	run := r.run
	if run.CurrentWave < 1 {
		run.CurrentWave = 1
	}
	limit := run.Config.ParallelOverride
	if limit <= 0 {
		limit = r.plan.Parallel.Workers
	}
	if limit <= 0 {
		limit = r.cfg.EffectiveParallelDefault()
	}
	for i := range r.plan.Tasks {
		task := &r.plan.Tasks[i]
		ts := run.Tasks[task.ID]
		if task.Wave > run.CurrentWave || ts.Status == TaskMerged || ts.FinishedAt != nil || r.active[ts.ID] != nil {
			continue
		}
		if len(r.active) >= limit {
			break
		}
		waitingDep := false
		for _, dep := range task.DependsOn {
			depTS := run.Tasks[dep]
			if depTS.Status != TaskMerged && depTS.FinishedAt == nil {
				if depTS.Wave <= run.CurrentWave && (depTS.Status == TaskQueued || depTS.Status == TaskRunning || depTS.Status == TaskFixing || depTS.Status == TaskChecking || r.active[dep] != nil) {
					waitingDep = true
					break
				}
				return fmt.Errorf("task %s is waiting on unmerged dependency %s", task.ID, dep)
			}
		}
		if waitingDep {
			continue
		}
		if err := r.dispatch(task, ts); err != nil {
			return err
		}
	}
	if len(r.active) == 0 {
		return r.integrate()
	}
	select {
	case <-r.ctx.Done():
		return r.ctx.Err()
	case <-time.After(r.deps.ControlPollInterval):
		return nil
	case res := <-r.results:
		cancelled := res.ctx.Err() != nil
		r.active[res.id]()
		delete(r.active, res.id)
		ts := run.Tasks[res.id]
		if cancelled {
			if ts.Status != TaskChecking {
				ts.Status = TaskQueued
			}
			return r.save()
		}
		for i, task := range r.plan.Tasks {
			if task.ID != ts.ID {
				continue
			}
			if err := r.complete(&r.plan.Tasks[i], ts, res); err != nil {
				if errors.Is(err, errInterrupted) {
					return err
				}
				if ts.Status != TaskBlocked && ts.Status != TaskEscalated {
					ts.Status = TaskFailed
				}
				ts.LastError = err.Error()
				return fmt.Errorf("task %s: %w", ts.ID, err)
			}
			return r.save()
		}
		return fmt.Errorf("unknown worker %q", res.id)
	}
}

func (r *runner) dispatch(task *TaskSpec, ts *TaskState) error {
	run, now := r.run, r.deps.Clock()
	next := r.next(ts.ID)
	if ts.Status == TaskBlocked && next.request != "" && ts.Check != nil {
		return r.afterCheck(task, ts)
	}
	if ts.Status == TaskChecking {
		return r.checkTask(task, ts)
	}
	model := ts.Model
	if task.Model != "" && task.Model != model.Spec {
		m, err := r.cfg.ResolveAny(task.Model)
		if err != nil {
			return err
		}
		model = ToModelRef(m)
	}
	if _, held := IsPlanKeyHeld(run.Holds, model.PlanKey, now); held {
		other, ok := PickReplacement(r.cfg, model, r.pool(ts), run.Holds, now)
		if !ok || run.Config.OnLimit == OnLimitWait {
			return r.waitQuota()
		}
		if err := r.requestSwitch(ts, other, "quota"); err != nil {
			return err
		}
		if err := SavePlan(run.ID, r.plan); err != nil {
			return err
		}
		model = other
	}
	if ts.Worktree == "" {
		base, err := resolveBaseCommit(run.IntegrationWorktree, "HEAD")
		if err != nil {
			return err
		}
		ts.Worktree, ts.Branch, err = CreateTaskWorktree(run.Repo, run.ID, task.ID, base)
		if err != nil {
			return err
		}
		ts.BaseCommit = base
	}
	var turn turnFunc
	ts.Status, ts.LastError = TaskRunning, ""
	if ts.StartedAt == nil {
		ts.StartedAt = &now
	}
	switch {
	case ts.Session == "":
		brief := BuildWorkerBrief(run.ID, r.spec, r.plan, *task)
		if _, err := SaveBrief(run.ID, ts.ID, brief); err != nil {
			return err
		}
		ts.Session, ts.Attempt = TaskSessionName(run.ID, ts.ID, 1), 1
		turn = spawnTurn(r.cfg, r.deps, run, ts.Model, ts.Session, ts.Worktree, brief)
	case next.reason != "" || model != ts.Model:
		var err error
		turn, err = prepareSwitch(r.cfg, r.deps, run, r.plan, r.spec, task, ts, model, next.reason, next.handover)
		if err != nil {
			return err
		}
		next.reason, next.handover = "", false
	default:
		prompt := next.prompt
		if prompt == "" {
			prompt = "Continue your task from where you left off."
		} else {
			ts.Status = TaskFixing
		}
		turn = sendTurn(r.cfg, r.deps, run, ts.Session, prompt, ModelRef{})
	}
	if err := r.save(); err != nil {
		return err
	}
	if err := r.event("task", ts.ID, ts.Status+" on "+ts.Model.Spec); err != nil {
		return err
	}
	r.launch(ts, turn, nil)
	return nil
}

func (r *runner) complete(task *TaskSpec, ts *TaskState, res workerResult) error {
	if ts.Status == TaskChecking {
		if res.err != nil {
			return res.err
		}
		ts.Check = res.check
		return r.afterCheck(task, ts)
	}
	run, next := r.run, r.next(ts.ID)
	sess, output, info := r.turnInfo(ts.Session, ts.Model, res.turn, res.err)
	ts.InputTokens, ts.OutputTokens, ts.CostUSD = sess.InputTokens, sess.OutputTokens, sess.CostUSD
	if output != "" {
		ts.LastMessage = output
	}
	if err := r.quota(ts.ID, ts.Model, info); err != nil {
		return err
	}
	if info.Hit {
		ts.Status, ts.LastError = TaskBlocked, info.Reason
		if sess.Status == "exited" {
			next.handover, next.reason = true, "quota"
		}
		if run.Config.OnLimit != OnLimitWait {
			if ref, ok := PickReplacement(r.cfg, ts.Model, r.pool(ts), run.Holds, r.deps.Clock()); ok {
				if err := r.requestSwitch(ts, ref, "quota"); err != nil {
					return err
				}
				return SavePlan(run.ID, r.plan)
			}
		}
		return r.waitQuota()
	}
	if res.err != nil {
		if errors.Is(res.err, state.ErrNotFound) || sess.Status == "exited" {
			if ts.Attempt >= 2 && next.prompt != "" {
				return res.err
			}
			next.reason, next.handover = "session unavailable", true
			ts.Status = TaskQueued
			if next.prompt == "" {
				next.prompt = res.err.Error()
			}
			ts.LastMessage += "\nOutstanding instructions:\n" + next.prompt
			return nil
		}
		return res.err
	}
	next.prompt = ""
	bad, _, err := CheckOwnership(ts.Worktree, ts.BaseCommit, task.Owns, MatchGlob)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		if next.ownershipRetry {
			return fmt.Errorf("ownership violation: %s", strings.Join(bad, ", "))
		}
		next.ownershipRetry = true
		next.prompt = BuildOwnershipViolationPrompt(bad)
		ts.Status = TaskFixing
		return nil
	}
	request, err := ReadAndRemoveRequests(ts.Worktree)
	if err != nil {
		return err
	}
	if request != "" {
		next.request = request
		if err := r.event("request", ts.ID, request); err != nil {
			return err
		}
	}
	if _, err := CommitLeftovers(ts.Worktree, "team: "+task.ID+" — "+task.Title); err != nil {
		return err
	}
	ts.Diff, err = race.MeasureDiff(ts.Worktree, ts.BaseCommit)
	if err != nil {
		return err
	}
	return r.checkTask(task, ts)
}

func (r *runner) checkTask(task *TaskSpec, ts *TaskState) error {
	ts.Status = TaskChecking
	ts.Check = nil
	if strings.TrimSpace(task.Check) == "" {
		return r.afterCheck(task, ts)
	}
	if err := r.save(); err != nil {
		return err
	}
	r.launch(ts, nil, r.checkFunc(ts.ID, ts.Worktree, task.Check))
	return nil
}

func (r *runner) leadSelfPause(reason string) error {
	return fmt.Errorf("lead=self needs you in %s (%s): %s — fix in the integration worktree and run `relay team resume %s`",
		r.run.IntegrationWorktree, r.run.IntegrationBranch, strings.TrimSpace(reason), r.run.ID)
}

func (r *runner) leadCommit(prompt, message string) error {
	if r.run.Config.LeadSelf {
		return r.leadSelfPause(prompt)
	}
	if _, err := r.roleTurn(false, prompt); err != nil {
		return err
	}
	_, err := CommitLeftovers(r.run.IntegrationWorktree, message)
	return err
}

// Advance the ownership comparison base along with the integration merge.
// Otherwise an accepted request looks like a worker editing a frozen path.
func (r *runner) syncTask(ts *TaskState) error {
	head, err := resolveBaseCommit(r.run.IntegrationWorktree, "HEAD")
	if err != nil {
		return err
	}
	if err := MergeIntegrationIntoTask(ts.Worktree, r.run.IntegrationBranch); err != nil {
		return err
	}
	ts.BaseCommit = head
	return nil
}

func (r *runner) delivered(id string) error {
	r.next(id).request = ""
	return r.event("request_done", id, "sent to lead")
}

func (r *runner) afterCheck(task *TaskSpec, ts *TaskState) error {
	run, next := r.run, r.next(ts.ID)
	failure := r.checkFailure(ts.ID, ts.Check)
	if failure == "" {
		now := r.deps.Clock().UTC()
		ts.FinishedAt = &now
		return r.event("task", ts.ID, "ready to merge")
	}
	ts.LastError = failure
	if next.request != "" {
		if next.blocked {
			return fmt.Errorf("still blocked after lead response: %s", failure)
		}
		ts.Status = TaskBlocked
		prompt := fmt.Sprintf("Blocking request from %s:\n%s\nFailed check:\n%s\nApply the necessary shared changes in the integration worktree.", ts.ID, next.request, failure)
		if err := r.leadCommit(prompt, "team: resolve request from "+ts.ID); err != nil {
			return err
		}
		if err := r.syncTask(ts); err != nil {
			return err
		}
		if err := r.delivered(ts.ID); err != nil {
			return err
		}
		next.blocked = true
		next.prompt = "The Lead addressed your blocking request. Inspect the merged changes and continue your task."
		ts.Status = TaskQueued
		return nil
	}
	if ts.FixRounds < run.Config.FixRounds {
		ts.FixRounds++
		next.prompt = BuildFixBrief(*task, task.Check, failure, ts.FixRounds)
		ts.Status = TaskFixing
		return nil
	}
	ts.Status = TaskEscalated
	if err := r.event("task", ts.ID, "escalated to lead"); err != nil {
		return err
	}
	if err := MergeBranches(run.IntegrationWorktree, []string{ts.Branch}); err != nil {
		return err
	}
	prompt := fmt.Sprintf("Escalation for %s. Fix the failing check %q in the integrated code.\n%s", ts.ID, task.Check, failure)
	if err := r.leadCommit(prompt, "team: resolve escalation for "+ts.ID); err != nil {
		return err
	}
	if err := r.syncTask(ts); err != nil {
		return err
	}
	result, err := await(r, r.checkFunc(ts.ID, ts.Worktree, task.Check))
	if err != nil {
		return err
	}
	ts.Check = result
	if failure := r.checkFailure(ts.ID, result); failure != "" {
		return fmt.Errorf("lead escalation failed: %s", failure)
	}
	now := r.deps.Clock().UTC()
	ts.LastError, ts.FinishedAt = "", &now
	return nil
}

func (r *runner) integrate() error {
	run := r.run
	var branches, requests, ids []string
	for _, task := range r.plan.Tasks {
		ts := run.Tasks[task.ID]
		if task.Wave > run.CurrentWave || ts.Status == TaskMerged {
			continue
		}
		if ts.FinishedAt == nil {
			return fmt.Errorf("task %s is not ready to merge", ts.ID)
		}
		branches = append(branches, ts.Branch)
		if req := r.next(ts.ID).request; req != "" {
			requests = append(requests, ts.ID+": "+req)
			ids = append(ids, ts.ID)
		}
	}
	if err := MergeBranches(run.IntegrationWorktree, branches); err != nil {
		return err
	}
	if len(requests) > 0 {
		if run.Config.LeadSelf {
			for _, id := range ids {
				if err := r.delivered(id); err != nil {
					return err
				}
			}
			return r.leadSelfPause("Deferred requests:\n" + strings.Join(requests, "\n"))
		}
		if err := r.leadCommit("Handle these deferred requests in the integration worktree:\n"+strings.Join(requests, "\n"), "team: apply deferred requests"); err != nil {
			return err
		}
		for _, id := range ids {
			if err := r.delivered(id); err != nil {
				return err
			}
		}
	}
	cmd := run.Config.CheckOverride
	if cmd == "" {
		cmd = r.plan.Check
	}
	if strings.TrimSpace(cmd) != "" {
		result, err := await(r, r.checkFunc(fmt.Sprintf("wave-%d", run.CurrentWave), run.IntegrationWorktree, cmd))
		if err != nil {
			return err
		}
		// A manual swap accepted while the check was running invalidates
		// this result. Rebuild that task before advancing the wave.
		for _, ts := range run.Tasks {
			if ts.Wave <= run.CurrentWave && ts.Status == TaskQueued {
				return nil
			}
		}
		if failure := r.checkFailure("integration", result); failure != "" {
			return r.routeFailure(cmd, failure)
		}
	}
	for _, ts := range run.Tasks {
		if ts.Wave <= run.CurrentWave {
			ts.Status = TaskMerged
		}
	}
	if status, err := race.GitStatus(run.Repo); err == nil && status != r.mainStatus {
		run.MainRepoWarning = "Main checkout changed during the run. Inspect git status before finishing."
	}
	run.GlobalFixRound = 0
	if run.CurrentWave >= run.TotalWaves {
		return r.transition(PhaseReviewing)
	}
	run.CurrentWave++
	if err := r.save(); err != nil {
		return err
	}
	return r.event("phase", "", fmt.Sprintf("wave %d", run.CurrentWave))
}

func (r *runner) routeFailure(cmd, failure string) error {
	run := r.run
	if run.GlobalFixRound >= run.Config.FixRounds {
		return fmt.Errorf("wave %d check failed: %s", run.CurrentWave, failure)
	}
	run.GlobalFixRound++
	owners := AttributeFailure(failure, r.plan.Tasks, MatchGlob)
	routed := false
	for _, task := range r.plan.Tasks {
		if task.Wave > run.CurrentWave || !slices.Contains(owners, task.ID) {
			continue
		}
		ts := run.Tasks[task.ID]
		if err := r.syncTask(ts); err != nil {
			return err
		}
		ts.Status, ts.FinishedAt = TaskFixing, nil
		r.next(ts.ID).prompt = BuildFixBrief(task, cmd, failure, run.GlobalFixRound)
		routed = true
	}
	if err := r.save(); err != nil {
		return err
	}
	if !routed {
		return r.leadCommit(fmt.Sprintf("Fix the integrated check %q (round %d).\n%s", cmd, run.GlobalFixRound, failure), "team: fix integration check")
	}
	return nil
}
