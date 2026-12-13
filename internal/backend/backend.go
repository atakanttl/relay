package backend

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

const defaultMaxRelayDepth = 2

func relayMaxDepth() int {
	if raw := strings.TrimSpace(os.Getenv("RELAY_MAX_DEPTH")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return defaultMaxRelayDepth
}

func checkAndNextRelayDepth() (int, error) {
	cur := 0
	if raw := strings.TrimSpace(os.Getenv("RELAY_DEPTH")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			cur = n
		}
	}
	maxDepth := relayMaxDepth()
	if cur >= maxDepth {
		return 0, fmt.Errorf("max relay recursion depth (%d) reached (RELAY_DEPTH=%d); refusing to spawn nested subagent (override with RELAY_MAX_DEPTH)", maxDepth, cur)
	}
	return cur + 1, nil
}

// CheckRelayDepth reports whether spawning a child would exceed RELAY_MAX_DEPTH.
func CheckRelayDepth() error {
	_, err := checkAndNextRelayDepth()
	return err
}

// relayDepthEnvArgs returns KEY=VALUE entries to propagate depth limits across backends.
func relayDepthEnvArgs(nextDepth int) []string {
	out := []string{fmt.Sprintf("RELAY_DEPTH=%d", nextDepth)}
	if raw := strings.TrimSpace(os.Getenv("RELAY_MAX_DEPTH")); raw != "" {
		out = append(out, "RELAY_MAX_DEPTH="+raw)
	}
	return out
}

// SpawnOpts configures a new subagent spawn.
type SpawnOpts struct {
	Brand      string // normalized agent: pi, codex, claude, agy, opencode
	Model      string // resolved model ID
	Effort     string // optional effort override
	Name       string // optional session name (auto-generated if empty)
	CWD        string // working directory (defaults to os.Getwd)
	Prompt     string
	Backend    string // "auto", "hc", or "headless"
	BG         bool   // return immediately without waiting for first turn (hc backend)
	Worktree   bool   // create an isolated git worktree for this session
	BaseCommit string // optional commit or ref for the worktree (defaults to HEAD)
	Timeout    int    // seconds
	// NoParent leaves ParentTerminalID empty on hc so team workers don't
	// collide with the caller's `relay wait --all/--any`.
	NoParent bool
	// TeamRunID marks sessions owned by an active relay team run so
	// `relay prune --stale` will not kill idle team sessions mid-run.
	TeamRunID string

	generation         string
	worktreePath       string
	worktreeBranch     string
	worktreeRepo       string
	worktreeBaseCommit string
	nextDepth          int
}

// SendOpts configures a follow-up turn to an existing subagent.
type SendOpts struct {
	Name    string
	Prompt  string
	BG      bool
	Timeout int
	// Model/Effort optionally override the session's model/effort in place
	// (headless pi and opencode only).
	Model  string
	Effort string
}

// TurnResult is returned by Spawn and Send.
type TurnResult struct {
	Session *state.Session `json:"session"`
	Output  string         `json:"output"`
	Running bool           `json:"running,omitempty"`
}

// DetectBackend resolves "auto" to "hc" when running inside Herdr and `hc` is in PATH, else "headless".
func DetectBackend(requested string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(requested)) {
	case "", "auto":
		if os.Getenv("HC_TERMINAL_ID") != "" {
			if _, err := exec.LookPath("hc"); err == nil {
				return "hc", nil
			}
		}
		return "headless", nil
	case "hc", "herdr":
		if _, err := exec.LookPath("hc"); err != nil {
			return "", fmt.Errorf("hc backend requested but `hc` binary not found in PATH")
		}
		return "hc", nil
	case "headless", "cli":
		return "headless", nil
	default:
		return "", fmt.Errorf("unknown backend %q (supported: auto, hc, headless)", requested)
	}
}

func generateName(brand string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s", brand, hex.EncodeToString(b[:]))
}

// Spawn creates a new persistent subagent session and runs its first turn.
func Spawn(cfg *config.Config, opts SpawnOpts) (*TurnResult, error) {
	return SpawnContext(context.Background(), cfg, opts)
}

// SpawnContext is Spawn with per-turn cancellation: cancelling ctx stops only this worker's turn.
func SpawnContext(ctx context.Context, cfg *config.Config, opts SpawnOpts) (*TurnResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	nextDepth, err := checkAndNextRelayDepth()
	if err != nil {
		return nil, err
	}
	opts.nextDepth = nextDepth

	chosenBackend, err := DetectBackend(opts.Backend)
	if err != nil {
		return nil, err
	}

	if opts.CWD == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		opts.CWD = wd
	} else {
		abs, err := filepath.Abs(opts.CWD)
		if err != nil {
			return nil, err
		}
		opts.CWD = abs
	}

	if opts.Timeout <= 0 {
		opts.Timeout = cfg.DefaultTimeout
	}

	brandCfg, ok := cfg.Brands[opts.Brand]
	if !ok {
		return nil, fmt.Errorf("agent %q not configured", opts.Brand)
	}
	if strings.TrimSpace(brandCfg.Command) == "" {
		return nil, fmt.Errorf("agent %q has no command configured", opts.Brand)
	}

	// Validate explicit effort against synced/known model capabilities before launching.
	if strings.TrimSpace(opts.Effort) != "" {
		validEff, err := cfg.ValidateEffort(opts.Brand, opts.Model, opts.Effort)
		if err != nil {
			return nil, err
		}
		opts.Effort = validEff
	} else {
		opts.Effort = cfg.ResolveEffort(opts.Brand, opts.Model, "")
	}

	// Reserve session name atomically BEFORE creating any worktree or spawning any process.
	gen := state.NewGeneration()
	opts.generation = gen
	now := time.Now()
	if strings.TrimSpace(opts.Name) != "" {
		name := strings.TrimSpace(opts.Name)
		if err := state.ValidateName(name); err != nil {
			return nil, err
		}
		opts.Name = name
		reserved := &state.Session{
			Name:          opts.Name,
			Generation:    gen,
			Brand:         opts.Brand,
			Model:         opts.Model,
			Effort:        opts.Effort,
			Backend:       chosenBackend,
			Status:        "alive",
			Activity:      "starting",
			CWD:           opts.CWD,
			TeamRunID:     opts.TeamRunID,
			Turns:         0,
			CreatedAt:     now,
			LastTurnAt:    now,
			TurnStartedAt: now,
			LastPrompt:    opts.Prompt,
		}
		if err := state.PutNew(reserved); err != nil {
			return nil, err
		}
	} else {
		var putErr error
		for i := 0; i < 8; i++ {
			opts.Name = generateName(opts.Brand)
			reserved := &state.Session{
				Name:          opts.Name,
				Generation:    gen,
				Brand:         opts.Brand,
				Model:         opts.Model,
				Effort:        opts.Effort,
				Backend:       chosenBackend,
				Status:        "alive",
				Activity:      "starting",
				CWD:           opts.CWD,
				TeamRunID:     opts.TeamRunID,
				Turns:         0,
				CreatedAt:     now,
				LastTurnAt:    now,
				TurnStartedAt: now,
				LastPrompt:    opts.Prompt,
			}
			putErr = state.PutNew(reserved)
			if putErr == nil {
				break
			}
		}
		if putErr != nil {
			return nil, putErr
		}
	}

	// Pre-launch rollback: ONLY used before any child process has had a chance to write files.
	preLaunchRollback := func() {
		_ = state.DeleteGeneration(opts.Name, gen)
		if opts.worktreePath != "" && opts.worktreeRepo != "" {
			rollbackWorktree(opts.worktreeRepo, opts.worktreePath, opts.worktreeBranch)
		}
	}

	if opts.Worktree {
		wtPath, wtBranch, repoRoot, baseCommit, err := setupWorktree(opts.CWD, opts.Name, opts.BaseCommit)
		if err != nil {
			preLaunchRollback()
			return nil, err
		}
		opts.CWD = wtPath
		opts.worktreePath = wtPath
		opts.worktreeBranch = wtBranch
		opts.worktreeRepo = repoRoot
		opts.worktreeBaseCommit = baseCommit
		// Require confirmed worktree registration before launching any child process.
		if _, err := state.UpdateGeneration(opts.Name, gen, func(s *state.Session) {
			s.CWD = wtPath
			s.WorktreePath = wtPath
			s.WorktreeBranch = wtBranch
			s.WorktreeRepo = repoRoot
			s.WorktreeBaseCommit = baseCommit
		}); err != nil {
			preLaunchRollback()
			return nil, fmt.Errorf("register worktree state: %w", err)
		}
	}

	var res *TurnResult
	var launched bool
	if chosenBackend == "hc" {
		res, launched, err = spawnHC(ctx, brandCfg, opts)
	} else {
		if opts.BG {
			fmt.Fprintln(os.Stderr, "relay: note: --bg is only asynchronous on the Herdr (hc) backend; running synchronously on headless")
		}
		res, launched, err = spawnHeadless(ctx, brandCfg, opts)
	}
	if err != nil {
		if !launched {
			// Safe to roll back: child process never started.
			preLaunchRollback()
			return nil, err
		}
		// Child process WAS started and may have edited files or created commits.
		// NEVER force-delete its worktree! Preserve recovery details clearly.
		if opts.worktreePath != "" {
			return res, fmt.Errorf("%w (worktree preserved at %s on branch %s; inspect or clean up with `relay kill %s`)", err, opts.worktreePath, opts.worktreeBranch, opts.Name)
		}
		return res, err
	}
	return res, nil
}

// Send delivers a follow-up prompt to an existing live/resumable session,
// serialized per session so concurrent sends never race on one CLI session ID.
func Send(cfg *config.Config, opts SendOpts) (*TurnResult, error) {
	return SendContext(context.Background(), cfg, opts)
}

// SendContext is Send with per-turn cancellation: cancelling ctx stops only this worker's turn.
func SendContext(ctx context.Context, cfg *config.Config, opts SendOpts) (*TurnResult, error) {
	if err := state.ValidateName(opts.Name); err != nil {
		return nil, err
	}
	nextDepth, err := checkAndNextRelayDepth()
	if err != nil {
		return nil, err
	}
	if opts.Timeout <= 0 {
		opts.Timeout = cfg.DefaultTimeout
	}

	// Verify existence before touching any per-session lock file.
	if _, err := state.Get(opts.Name); err != nil {
		return nil, err
	}

	lockCtx := ctx
	var cancel context.CancelFunc
	if opts.Timeout > 0 {
		lockCtx, cancel = context.WithTimeout(lockCtx, time.Duration(opts.Timeout)*time.Second)
		defer cancel()
	}

	var res *TurnResult
	err = state.WithSessionLock(lockCtx, opts.Name, func() error {
		sess, err := state.Get(opts.Name)
		if err != nil {
			return err
		}
		if sess.Status == "exited" {
			return fmt.Errorf("session %q has exited (run `relay prune` or spawn a new session)", sess.Name)
		}
		brandCfg, ok := cfg.Brands[sess.Brand]
		if !ok {
			return fmt.Errorf("agent %q not configured", sess.Brand)
		}
		if sess.Backend == "hc" {
			res, err = sendHC(ctx, sess, opts)
		} else {
			if opts.BG {
				fmt.Fprintln(os.Stderr, "relay: note: --bg is only asynchronous on the Herdr (hc) backend; running synchronously on headless")
			}
			if strings.TrimSpace(opts.Model) != "" || strings.TrimSpace(opts.Effort) != "" {
				if sess.Brand != "pi" && sess.Brand != "opencode" {
					return fmt.Errorf("in-place model switch is only supported for headless pi and opencode (session %q is %s)", sess.Name, sess.Brand)
				}
				if m := strings.TrimSpace(opts.Model); m != "" {
					resolved, rerr := cfg.ResolveModel(sess.Brand, m)
					if rerr != nil {
						return rerr
					}
					opts.Model = resolved
				} else {
					opts.Model = sess.Model
				}
				if strings.TrimSpace(opts.Effort) != "" {
					eff, verr := cfg.ValidateEffort(sess.Brand, opts.Model, opts.Effort)
					if verr != nil {
						return verr
					}
					opts.Effort = eff
				} else if opts.Model != sess.Model {
					opts.Effort = cfg.ResolveEffort(sess.Brand, opts.Model, sess.Effort)
				} else {
					opts.Effort = sess.Effort
				}
			}
			res, err = sendHeadless(ctx, brandCfg, sess, opts, nextDepth)
		}
		return err
	})
	return res, err
}

// Read inspects a session's latest output without overwriting the canonical saved reply.
func Read(name string, lines int) (string, *state.Session, error) {
	sess, err := state.Get(name)
	if err != nil {
		return "", nil, err
	}
	if lines <= 0 {
		lines = 100
	}
	if sess.Backend == "hc" {
		out, err := readHC(sess.TerminalID, lines)
		if err != nil {
			if sess.LastOutput != "" {
				return sess.LastOutput, sess, fmt.Errorf("live read failed (%v); showing cached reply", err)
			}
			return "", sess, err
		}
		return out, sess, nil
	}
	return sess.LastOutput, sess, nil
}

// Wait blocks until an hc session finishes its current turn.
// timeout <= 0 blocks until done; on expiry the error wraps ErrStillRunning.
func Wait(cfg *config.Config, name string, timeout int) (string, *state.Session, error) {
	sess, err := state.Get(name)
	if err != nil {
		return "", nil, err
	}
	if sess.Backend == "hc" {
		dl := newWaitDeadline(timeout)
		var turn *int
		var notStarted time.Time
		for {
			secs, ok := dl.next()
			if !ok {
				return "", sess, stillRunningError([]string{name})
			}
			started := time.Now()
			resp, err := waitHC(sess.TerminalID, secs)
			if errors.Is(err, ErrStillRunning) {
				dl.pauseAfterFastReturn(started, true)
				continue
			}
			if err != nil {
				return "", sess, err
			}
			// A just-sent prompt may not have started yet: wait until hc's turn counter advances.
			// Bounded so a prompt that never started can't spin forever.
			if resp != nil && resp.Turn != nil && !hcTurnFinished(sess, resp.Turn) && sess.Activity == "busy" {
				if notStarted.IsZero() {
					notStarted = time.Now()
				}
				if time.Since(notStarted) < 30*time.Second {
					dl.pause(500 * time.Millisecond)
					continue
				}
			}
			if resp != nil {
				turn = resp.Turn
			}
			break
		}
		reply, err := captureHCReply(sess)
		if err != nil {
			return "", sess, err
		}
		updated, uerr := state.UpdateGeneration(name, sess.Generation, func(s *state.Session) {
			applyCapturedReply(s, sess, reply, turn, time.Now())
		})
		if uerr != nil {
			return reply, sess, uerr
		}
		return reply, updated, nil
	}
	return sess.LastOutput, sess, nil
}

// Kill terminates a session and removes it from the store.
func Kill(name string) error {
	_, err := KillWithInfo(name)
	return err
}

// KillAll terminates all tracked sessions, returning full per-session results (including retained worktrees) and any errors.
func KillAll() ([]*KillResult, error) {
	st, err := state.Load()
	if err != nil {
		return nil, err
	}
	return KillGenerations(st.List())
}

// KillGenerations terminates an exact snapshot of sessions (verified by generation).
func KillGenerations(targets []*state.Session) ([]*KillResult, error) {
	var results []*KillResult
	var errs []string
	for _, sess := range targets {
		if sess == nil {
			continue
		}
		res, err := killWithGeneration(sess.Name, sess.Generation)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", sess.Name, err))
			continue
		}
		results = append(results, res)
	}
	if len(errs) > 0 {
		return results, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return results, nil
}
