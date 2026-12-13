package race

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

type SpawnFunc func(cfg *config.Config, opts backend.SpawnOpts) (*backend.TurnResult, error)
type SessionLookupFunc func(name string) (*state.Session, error)
type ReconcileFunc func() ([]*state.Session, error)
type ReadFunc func(name string, lines int) (string, *state.Session, error)

// RunOpts configures a single race. The CLI can supply the checkout it inspected
// before asking for confirmation, pinning every entry to that same commit.
type RunOpts struct {
	ID            string
	CWD           string
	Agents        string
	Task          string
	Check         string
	CheckTimeout  time.Duration
	CheckParallel bool
	TimeoutSec    int
	Effort        string
	Backend       string
	Repo          *RepoInfo
	OnProgress    func(entry, status string)
	Spawn         SpawnFunc
	LookupSession SessionLookupFunc
}

// Run starts all turns concurrently. Cancellation leaves persistent sessions
// alone and returns a running record that Refresh can resume.
func Run(ctx context.Context, cfg *config.Config, opts RunOpts) (*RaceRecord, error) {
	if strings.TrimSpace(opts.Task) == "" {
		return nil, errors.New("race task is empty")
	}
	if err := backend.CheckRelayDepth(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var err error
	if opts.ID == "" {
		opts.ID, err = GenerateID()
		if err != nil {
			return nil, err
		}
	}
	if err := ValidateID(opts.ID); err != nil {
		return nil, err
	}
	repo := opts.Repo
	if repo == nil {
		if opts.CWD == "" {
			opts.CWD, err = os.Getwd()
			if err != nil {
				return nil, err
			}
		}
		repo, err = InspectRepo(opts.CWD)
		if err != nil {
			return nil, err
		}
	}
	specs, err := ParseAgents(cfg, opts.ID, opts.Agents, opts.Effort)
	if err != nil {
		return nil, err
	}
	rec := &RaceRecord{
		ID: opts.ID, Task: opts.Task, Check: opts.Check, CreatedAt: time.Now().UTC(),
		Repo: repo.Root, BaseBranch: repo.Branch, BaseCommit: repo.Commit, Status: StatusRunning,
	}
	for _, spec := range specs {
		rec.Entries = append(rec.Entries, EntryRecord{
			Entry: spec.Entry, Session: spec.Session, Brand: spec.Brand,
			Model: spec.Model, Effort: spec.Effort, Status: StatusRunning,
		})
	}
	if err := SaveRecord(rec); err != nil {
		return nil, err
	}

	if opts.Spawn == nil {
		opts.Spawn = backend.Spawn
	}
	if opts.LookupSession == nil {
		opts.LookupSession = state.Get
	}
	if opts.TimeoutSec <= 0 {
		opts.TimeoutSec = 1800
	}
	var checkMu *sync.Mutex
	if !opts.CheckParallel {
		checkMu = new(sync.Mutex)
	}
	var mu sync.Mutex // serializes record writes, snapshots and progress callbacks
	progress := func(entry, status string) {
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() == nil && opts.OnProgress != nil {
			opts.OnProgress(entry, status)
		}
	}

	// Workers own their entry copies until scoring is complete. A buffered
	// completion signal lets them exit even after the caller stops waiting.
	done := make(chan struct{}, len(specs))
	for i, entry := range rec.Entries {
		go func() {
			defer func() { done <- struct{}{} }()
			progress(entry.Entry, StatusRunning)
			res, err := opts.Spawn(cfg, backend.SpawnOpts{
				Brand: entry.Brand, Model: entry.Model, Effort: entry.Effort,
				Name: entry.Session, CWD: rec.Repo, Prompt: rec.Task, Backend: opts.Backend,
				BG: false, Worktree: true, BaseCommit: rec.BaseCommit, Timeout: opts.TimeoutSec,
			})
			if ctx.Err() != nil {
				return
			}
			entry.collectTurn(res, err, opts.LookupSession)
			entry.measure(ctx, rec, opts.CheckTimeout, checkMu, progress)

			mu.Lock()
			if ctx.Err() == nil {
				rec.Entries[i] = entry
				// Best effort checkpoint. The final save reports persistent failures.
				_ = SaveRecord(rec)
			}
			mu.Unlock()
			progress(entry.Entry, entry.Status)
		}()
	}
	for range specs {
		select {
		case <-done:
		case <-ctx.Done():
		}
		// Both channels can be ready when a worker observes cancellation.
		if ctx.Err() != nil {
			mu.Lock()
			defer mu.Unlock()
			snapshot := *rec
			snapshot.Entries = slices.Clone(rec.Entries)
			// Published entries (including their diff and check) are immutable.
			if err := SaveRecord(&snapshot); err != nil {
				return &snapshot, errors.Join(ctx.Err(), err)
			}
			return &snapshot, ctx.Err()
		}
	}
	if status, err := GitStatus(rec.Repo); err == nil && status != repo.Status {
		rec.MainRepoWarning = "main checkout status changed during the race"
	}
	SortEntries(rec.Entries)
	rec.Status = StatusDone
	return rec, SaveRecord(rec)
}

func (e *EntryRecord) collectTurn(res *backend.TurnResult, err error, lookup SessionLookupFunc) {
	var sess *state.Session
	if res != nil {
		sess = res.Session
		e.FinalMessage = res.Output
	}
	e.Status = StatusDone
	if err != nil {
		e.Status = StatusError
		if errors.Is(err, backend.ErrStillRunning) || errors.Is(err, context.DeadlineExceeded) {
			e.Status = StatusTimeout
		}
		e.Error = err.Error()
		if sess == nil {
			sess, _ = lookup(e.Session)
		}
	}
	if sess != nil {
		e.copySession(sess)
	}
}

func (e *EntryRecord) copySession(sess *state.Session) {
	e.Worktree, e.Branch = sess.WorktreePath, sess.WorktreeBranch
	e.DurationMs = sess.LastDurationMs
	e.InputTokens, e.OutputTokens, e.CostUSD = sess.InputTokens, sess.OutputTokens, sess.CostUSD
}

// measure fills only missing measurements. A failed measurement shouldn't
// change the turn outcome or prevent other entries from being scored.
func (e *EntryRecord) measure(ctx context.Context, rec *RaceRecord, timeout time.Duration, checkMu *sync.Mutex, progress func(string, string)) {
	if e.Worktree == "" || ctx.Err() != nil {
		return
	}
	if info, err := os.Stat(e.Worktree); err != nil || !info.IsDir() {
		return
	}
	if e.Diff == nil {
		diff, err := MeasureDiff(e.Worktree, rec.BaseCommit)
		if err != nil && e.Error == "" {
			e.Error = err.Error()
		}
		e.Diff = diff
	}
	if rec.Check == "" || e.Check != nil || (e.Status != StatusDone && e.Status != StatusTimeout) {
		return
	}
	if checkMu != nil {
		checkMu.Lock()
		defer checkMu.Unlock()
	}
	if progress != nil {
		progress(e.Entry, "checking")
	}
	if ctx.Err() != nil {
		return
	}
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	rel := CheckLogRelPath(rec.ID, e.Entry)
	path, err := ResolveLogPath(rel)
	if err == nil {
		e.Check, err = RunCheck(ctx, e.Worktree, rec.Check, timeout, path)
	}
	if err != nil {
		if e.Error == "" {
			e.Error = err.Error()
		}
		return
	}
	e.Check.Log = rel
}

// RefreshDeps supplies session operations for recovering an interrupted race.
type RefreshDeps struct {
	Reconcile     ReconcileFunc
	LookupSession SessionLookupFunc
	Read          ReadFunc
	CheckTimeout  time.Duration
}

// Refresh collects any newly finished sessions without waiting for active ones.
func Refresh(ctx context.Context, rec *RaceRecord, checkTimeout time.Duration) (bool, error) {
	return RefreshWithDeps(ctx, rec, RefreshDeps{CheckTimeout: checkTimeout})
}

// RefreshWithDeps updates a running race, saving partial progress for the next
// refresh. No baseline checkout status is available after a restart.
func RefreshWithDeps(ctx context.Context, rec *RaceRecord, deps RefreshDeps) (bool, error) {
	if rec == nil {
		return false, errors.New("nil race record")
	}
	if rec.Status != StatusRunning {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if deps.Reconcile == nil {
		deps.Reconcile = backend.Reconcile
	}
	if deps.LookupSession == nil {
		deps.LookupSession = state.Get
	}
	if deps.Read == nil {
		deps.Read = backend.Read
	}
	_, _ = deps.Reconcile() // cached state is still useful when hc is unavailable
	updated := false
	var refreshErr error
	for i, entry := range rec.Entries {
		if entry.Status != StatusRunning {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		sess, err := deps.LookupSession(entry.Session)
		switch {
		case errors.Is(err, state.ErrNotFound) || (sess == nil && err == nil):
			entry.Status, entry.Error = StatusError, "session not found"
		case err != nil:
			refreshErr = errors.Join(refreshErr, fmt.Errorf("lookup %s: %w", entry.Session, err))
			continue
		case sess.Status != "exited" && (sess.Activity == "starting" || sess.Activity == "busy"):
			continue
		default:
			entry.copySession(sess)
			entry.FinalMessage = sess.LastOutput
			if entry.FinalMessage == "" {
				entry.FinalMessage, _, _ = deps.Read(entry.Session, 200)
			}
			entry.Status = StatusDone
			entry.measure(ctx, rec, deps.CheckTimeout, nil, nil)
		}
		if ctx.Err() != nil {
			break
		}
		rec.Entries[i] = entry
		updated = true
	}
	if !slices.ContainsFunc(rec.Entries, func(e EntryRecord) bool { return e.Status == StatusRunning }) {
		SortEntries(rec.Entries)
		rec.Status = StatusDone
		updated = true
	}
	if updated {
		refreshErr = errors.Join(refreshErr, SaveRecord(rec))
	}
	return updated, errors.Join(refreshErr, ctx.Err())
}
