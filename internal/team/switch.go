package team

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

func CanSwitchInPlace(backendName, fromBrand, toBrand string) bool {
	return backendName == "headless" && fromBrand == toBrand && (fromBrand == "pi" || fromBrand == "opencode")
}

func TaskSessionName(runID, taskID string, attempt int) string {
	base := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, strings.ToLower(runID+"-"+taskID))
	if base[0] == '-' || base[0] == '_' {
		base = "t" + base
	}
	suffix := ""
	if attempt >= 2 {
		suffix = "-" + strconv.Itoa(attempt)
	}
	return base[:min(len(base), 32-len(suffix))] + suffix
}

type turnFunc func(context.Context) (*backend.TurnResult, error)

func spawnTurn(cfg *config.Config, deps RunnerDeps, run *RunState, model ModelRef, name, cwd, prompt string) turnFunc {
	opts := backend.SpawnOpts{
		Brand: model.Brand, Model: model.Model, Effort: model.Effort, Name: name,
		CWD: cwd, Prompt: prompt, Backend: run.Backend, NoParent: true, TeamRunID: run.ID, Worktree: false,
		Timeout: run.Config.TurnTimeoutSec,
	}
	return func(ctx context.Context) (*backend.TurnResult, error) {
		return deps.Spawn(ctx, cfg, opts)
	}
}

func sendTurn(cfg *config.Config, deps RunnerDeps, run *RunState, name, prompt string, model ModelRef) turnFunc {
	opts := backend.SendOpts{Name: name, Prompt: prompt, Model: model.Model, Effort: model.Effort, Timeout: run.Config.TurnTimeoutSec}
	return func(ctx context.Context) (*backend.TurnResult, error) {
		return deps.Send(ctx, cfg, opts)
	}
}

// SwitchTaskModel continues in the existing worktree, retaining the session
// only for backends with native model switching.
func SwitchTaskModel(ctx context.Context, cfg *config.Config, deps RunnerDeps, run *RunState, plan *Plan, spec *Spec, task *TaskSpec, ts *TaskState, nextModel ModelRef, reason string) (*backend.TurnResult, error) {
	deps.defaults()
	turn, err := prepareSwitch(cfg, deps, run, plan, spec, task, ts, nextModel, reason, false)
	if err != nil {
		return nil, err
	}
	return turn(ctx)
}

// Separate the state change from the blocking turn so the runner can persist
// the replacement session before launching it and poll controls while it runs.
func prepareSwitch(cfg *config.Config, deps RunnerDeps, run *RunState, plan *Plan, spec *Spec, task *TaskSpec, ts *TaskState, next ModelRef, reason string, forceHandover bool) (turnFunc, error) {
	prev := ts.Model.Spec
	var turn turnFunc
	if !forceHandover && ts.Session != "" && CanSwitchInPlace(run.Backend, ts.Model.Brand, next.Brand) {
		turn = sendTurn(cfg, deps, run, ts.Session, "Continue your task from where you left off.", next)
	} else {
		if ts.Session != "" {
			if err := deps.Kill(ts.Session); err != nil && !errors.Is(err, state.ErrNotFound) {
				return nil, fmt.Errorf("kill %s: %w", ts.Session, err)
			}
		}
		if err := snapshotWIP(ts.Worktree, task, fmt.Sprintf("wip: %s by %s (%s)", task.ID, prev, reason)); err != nil {
			return nil, err
		}
		ts.Attempt = max(1, ts.Attempt) + 1
		ts.Session = TaskSessionName(run.ID, task.ID, ts.Attempt)
		brief := BuildHandoverBrief(BuildWorkerBrief(run.ID, spec, plan, *task), ts.BaseCommit, prev, ts.LastMessage)
		turn = spawnTurn(cfg, deps, run, next, ts.Session, ts.Worktree, brief)
	}
	ts.SwitchedFrom, ts.Model = prev, next
	err := AppendEvent(run.ID, Event{Timestamp: deps.Clock(), Kind: "switch", TaskID: task.ID, Message: fmt.Sprintf("%s → %s (%s)", prev, next.Spec, reason)})
	return turn, err
}

// CommitLeftovers stages everything and removes the request file. Leave mixed
// edits for the successor to correct, and keep any pending requests intact.
func snapshotWIP(wt string, task *TaskSpec, message string) error {
	if wt == "" {
		return errors.New("missing handover worktree")
	}
	bad, changed, err := CheckOwnership(wt, "HEAD", task.Owns, MatchGlob)
	if err != nil || len(bad) > 0 || len(changed) == 0 || len(changed) == 1 && changed[0] == RequestsFile {
		return err
	}
	path := filepath.Join(wt, RequestsFile)
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, commitErr := CommitLeftovers(wt, message)
	if err == nil {
		return errors.Join(commitErr, atomicWriteFile(path, data))
	}
	return commitErr
}
