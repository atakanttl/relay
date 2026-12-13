package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

// KillResult summarizes terminating a session (including optional worktree disposition).
type KillResult struct {
	Name            string `json:"name"`
	WorktreeRemoved bool   `json:"worktree_removed,omitempty"`
	WorktreeKept    bool   `json:"worktree_kept,omitempty"`
	WorktreePath    string `json:"worktree_path,omitempty"`
	WorktreeBranch  string `json:"worktree_branch,omitempty"`
	Note            string `json:"note,omitempty"`
}

type hcTerminal struct {
	Address string            `json:"address"`
	Name    string            `json:"name"`
	State   string            `json:"state"`
	Status  string            `json:"status"`
	Parent  string            `json:"parent,omitempty"`
	Turn    *int              `json:"turn,omitempty"` // completed agent turns
	Labels  map[string]string `json:"labels,omitempty"`
}

func parseHCLsJSON(raw []byte) ([]hcTerminal, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("empty hc ls output")
	}
	if trimmed[0] == '[' {
		var arr []hcTerminal
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return nil, err
		}
		return arr, nil
	}
	// Require an explicit "terminals" key so malformed objects like {"unknown":[]} don't decode as empty!
	var rawObj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &rawObj); err != nil {
		return nil, err
	}
	termsRaw, hasKey := rawObj["terminals"]
	if !hasKey {
		return nil, fmt.Errorf("unexpected hc ls JSON schema (missing \"terminals\" field)")
	}
	var terminals []hcTerminal
	if err := json.Unmarshal(termsRaw, &terminals); err != nil {
		return nil, err
	}
	return terminals, nil
}

func reconcileStoreAt(st *state.Store, terminals []hcTerminal, hcOK bool, snapshotStart time.Time) {
	liveByAddr := liveTerminalsByAddr(terminals)

	for _, sess := range st.Sessions {
		if sess == nil {
			continue
		}
		if sess.Backend == "hc" {
			if !hcOK {
				if sess.Status == "" {
					sess.Status = "alive"
				}
				continue
			}
			// Never mark sessions created after the listing snapshot started or still reserving a terminal as exited.
			if sess.TerminalID == "" || (!snapshotStart.IsZero() && sess.CreatedAt.After(snapshotStart)) {
				continue
			}
			term, found := liveByAddr[sess.TerminalID]
			if found {
				// If both the session and terminal carry a relay_gen label, verify ownership matches!
				if termGen := term.Labels["relay_gen"]; termGen != "" && sess.Generation != "" && termGen != sess.Generation {
					sess.Status = "exited"
					continue
				}
				sess.Status = "alive"
				applyHCActivity(sess, term)
			} else {
				sess.Status = "exited"
			}
		} else {
			if sess.Status == "" {
				sess.Status = "alive"
			}
			if sess.WorkerPID > 0 && !pidAlive(sess.WorkerPID) {
				sess.WorkerPID = 0
				if sess.Activity == "busy" || sess.Activity == "starting" {
					sess.Activity = "idle"
				}
				if sess.Turns == 0 && sess.SessionID == "" {
					sess.Status = "exited"
				}
			}
		}
	}
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func isActiveTeamRun(teamRunID string) bool {
	if teamRunID == "" || state.ValidateName(teamRunID) != nil {
		return false
	}
	dir, err := state.Dir()
	if err != nil {
		return false
	}
	data, err := os.ReadFile(filepath.Join(dir, "teams", teamRunID, "run.json"))
	if err != nil {
		return false
	}
	var meta struct {
		Phase string `json:"phase"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return false
	}
	return meta.Phase != "" && meta.Phase != "done" && meta.Phase != "stopped"
}

func reconcileStore(st *state.Store, terminals []hcTerminal, hcOK bool) {
	reconcileStoreAt(st, terminals, hcOK, time.Time{})
}

// Reconcile checks live hc terminals (with bounded timeout) and updates each session's Status ("alive" or "exited").
func Reconcile() ([]*state.Session, error) {
	snapshotStart := time.Now()
	var terminals []hcTerminal
	var hcOK bool
	if _, lookErr := exec.LookPath("hc"); lookErr == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		out, err := exec.CommandContext(ctx, "hc", "ls", "--json").Output()
		cancel()
		if err == nil {
			if parsed, parseErr := parseHCLsJSON(out); parseErr == nil {
				terminals = parsed
				hcOK = true
			}
		}
	}

	var list []*state.Session
	err := state.Update(func(st *state.Store) error {
		reconcileStoreAt(st, terminals, hcOK, snapshotStart)
		list = st.List()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return list, nil
}

// Prune reconciles sessions and cleans up all exited sessions (including clean worktrees & private transcripts).
func Prune() ([]*KillResult, error) {
	return PruneOlderThan(0)
}

// PruneOlderThan removes all exited sessions, plus (if maxIdle > 0) any IDLE live sessions
// idle longer than maxIdle. Active ("starting", "busy", "blocked", "attached") sessions are never pruned.
func PruneOlderThan(maxIdle time.Duration) ([]*KillResult, error) {
	if _, err := Reconcile(); err != nil {
		return nil, err
	}
	st, err := state.Load()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var targets []*state.Session
	for _, sess := range st.List() {
		if sess.Status == "exited" {
			targets = append(targets, sess)
			continue
		}
		// Never prune a session that is starting, running a turn, or interactively attached.
		if sess.Activity == "starting" || sess.Activity == "busy" || sess.Activity == "blocked" || sess.Activity == "attached" {
			continue
		}
		// Never prune live sessions owned by an active relay team run.
		if isActiveTeamRun(sess.TeamRunID) {
			continue
		}
		if maxIdle > 0 {
			last := sess.LastTurnAt
			if last.IsZero() {
				last = sess.CreatedAt
			}
			if !last.IsZero() && now.Sub(last) >= maxIdle {
				targets = append(targets, sess)
			}
		}
	}
	return KillGenerations(targets)
}

func matchesCallerScope(sess *state.Session, callerID string) bool {
	if callerID == "" {
		return false
	}
	return sess.ParentTerminalID == callerID
}

// WaitAll waits for all active hc sessions spawned by this caller to finish their current turns
// and returns their latest replies (capturing outside the state lock).
// timeout <= 0 blocks until done; on expiry the error wraps ErrStillRunning.
func WaitAll(cfg *config.Config, timeout int) ([]*TurnResult, error) {
	if _, err := exec.LookPath("hc"); err != nil {
		return nil, fmt.Errorf("`relay wait --all` requires Herdr (`hc` binary not found in PATH)")
	}
	callerID := os.Getenv("HC_TERMINAL_ID")
	if callerID == "" {
		return nil, fmt.Errorf("`relay wait --all` requires running inside Herdr ($HC_TERMINAL_ID is unset)")
	}

	// Snapshot eligible children BEFORE waiting so newly launched sessions aren't mixed in unexpectedly.
	stBefore, err := state.Load()
	if err != nil {
		return nil, err
	}
	var eligible []*state.Session
	for _, s := range stBefore.List() {
		if s.Backend == "hc" && s.Status != "exited" && s.TerminalID != "" && matchesCallerScope(s, callerID) {
			eligible = append(eligible, s)
		}
	}
	if len(eligible) == 0 {
		return nil, nil
	}

	dl := newWaitDeadline(timeout)
	for {
		secs, ok := dl.next()
		if !ok {
			return nil, stillRunningError(sessionNames(eligible))
		}
		started := time.Now()
		resp, err := runHCWait([]string{"wait", "--children", "all", "--json"}, secs)
		if errors.Is(err, ErrStillRunning) {
			dl.pauseAfterFastReturn(started, true)
			continue
		}
		if err != nil {
			return nil, err
		}
		if isMessageInterrupt(resp) {
			return nil, ErrInterruptedByMessage
		}
		break
	}

	var terms map[string]hcTerminal
	if list, lsErr := hcListTerminals(); lsErr == nil {
		terms = liveTerminalsByAddr(list)
	}
	caps, capErrs := captureHCSessions(eligible, terms)
	return recordHCCaptures(caps, capErrs)
}

// WaitAny returns the caller's hc children that finished a turn whose reply hasn't been
// consumed yet; if none have, it blocks until the next one finishes.
// timeout <= 0 blocks until done; on expiry the error wraps ErrStillRunning.
func WaitAny(cfg *config.Config, timeout int) ([]*TurnResult, error) {
	if _, err := exec.LookPath("hc"); err != nil {
		return nil, fmt.Errorf("`relay wait --any` requires Herdr (`hc` binary not found in PATH)")
	}
	callerID := os.Getenv("HC_TERMINAL_ID")
	if callerID == "" {
		return nil, fmt.Errorf("`relay wait --any` requires running inside Herdr ($HC_TERMINAL_ID is unset)")
	}

	dl := newWaitDeadline(timeout)
	for {
		// `hc wait --children any` only reports transitions, so first look for children
		// that already finished but whose reply relay hasn't returned yet.
		list, err := hcListTerminals()
		if err != nil {
			return nil, err
		}
		terms := liveTerminalsByAddr(list)
		st, err := state.Load()
		if err != nil {
			return nil, err
		}
		scan := scanHCChildren(st, terms, callerID)
		if len(scan.ready) > 0 {
			caps, capErrs := captureHCSessions(scan.ready, terms)
			return recordHCCaptures(caps, capErrs)
		}
		if len(scan.newlyBlocked) > 0 {
			markBlocked(scan.newlyBlocked)
			names := sessionNames(scan.newlyBlocked)
			return nil, fmt.Errorf("blocked on a prompt/approval: %s (attach with `relay attach <name>` or inspect with `relay read <name>`)", strings.Join(names, ", "))
		}
		if len(scan.pending) == 0 {
			return nil, nil
		}

		secs, ok := dl.next()
		if !ok {
			return nil, stillRunningError(sessionNames(scan.pending))
		}
		started := time.Now()
		resp, err := runHCWait([]string{"wait", "--children", "any", "--json"}, secs)
		if errors.Is(err, ErrStillRunning) {
			dl.pauseAfterFastReturn(started, true)
			continue
		}
		if err != nil {
			return nil, err
		}
		if isMessageInterrupt(resp) {
			return nil, ErrInterruptedByMessage
		}
		dl.pauseAfterFastReturn(started, false)
	}
}

// gitCmd runs git in dir with repository-override environment variables stripped so
// inherited GIT_DIR/GIT_WORK_TREE can never hijack operations to another repo.
func gitCmd(dir string, args ...string) *exec.Cmd {
	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.Command("git", fullArgs...)
	cmd.Env = cleanGitEnv(os.Environ())
	return cmd
}

// GitCmd builds a Git command for dir without inherited repository overrides.
func GitCmd(dir string, args ...string) *exec.Cmd {
	return gitCmd(dir, args...)
}

func setupWorktree(cwd, name, baseCommit string) (wtPath, wtBranch, repoRoot, resolvedBase string, err error) {
	rootOut, err := gitCmd(cwd, "rev-parse", "--show-toplevel").CombinedOutput()
	if err != nil {
		return "", "", "", "", fmt.Errorf("--worktree requires a git repository (cwd %s is not in a git repo): %w\n%s", cwd, err, strings.TrimSpace(string(rootOut)))
	}
	repoRoot = strings.TrimSpace(string(rootOut))
	if repoRoot == "" {
		return "", "", "", "", fmt.Errorf("--worktree could not determine git repo root for %s", cwd)
	}
	baseCommit = strings.TrimSpace(baseCommit)
	if baseCommit == "" {
		headOut, headErr := gitCmd(repoRoot, "rev-parse", "--verify", "HEAD").CombinedOutput()
		if headErr != nil {
			return "", "", "", "", fmt.Errorf("--worktree requires at least one commit in %s (make an initial git commit first): %s", repoRoot, strings.TrimSpace(string(headOut)))
		}
		resolvedBase = strings.TrimSpace(string(headOut))
	} else {
		baseOut, err := gitCmd(repoRoot, "rev-parse", "--verify", baseCommit+"^{commit}").Output()
		if err != nil {
			return "", "", "", "", fmt.Errorf("--worktree invalid base commit %q in %s: %w", baseCommit, repoRoot, err)
		}
		resolvedBase = strings.TrimSpace(string(baseOut))
	}

	wtPath = filepath.Join(filepath.Dir(repoRoot), filepath.Base(repoRoot)+"-relay-"+name)
	wtBranch = "relay/" + name

	addOut, err := gitCmd(repoRoot, "worktree", "add", "-b", wtBranch, wtPath, resolvedBase).CombinedOutput()
	if err != nil {
		return "", "", "", "", fmt.Errorf("git worktree add failed: %w\n%s", err, strings.TrimSpace(string(addOut)))
	}

	return wtPath, wtBranch, repoRoot, resolvedBase, nil
}

// rollbackWorktree is ONLY called for pre-launch failures before any child process has started.
func rollbackWorktree(repoRoot, wtPath, branch string) {
	if repoRoot == "" {
		return
	}
	if wtPath != "" {
		_ = gitCmd(repoRoot, "worktree", "remove", "--force", wtPath).Run()
	}
	if branch != "" {
		_ = gitCmd(repoRoot, "branch", "-D", branch).Run()
	}
}

func stopHeadlessWorker(pid int) {
	if pid <= 0 {
		return
	}
	// Check if process group is still alive before signaling.
	if err := syscall.Kill(-pid, 0); err != nil {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(-pid, 0); err != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

// KillWithInfo terminates a session, safely handles any associated git worktree, and returns details.
func KillWithInfo(name string) (*KillResult, error) {
	return killWithGeneration(name, "")
}

func killWithGeneration(name, expectedGen string) (*KillResult, error) {
	sess, err := state.Get(name)
	if err != nil {
		return nil, err
	}
	if expectedGen != "" && sess.Generation != expectedGen {
		return nil, fmt.Errorf("%w: %q was replaced", state.ErrGenerationMismatch, name)
	}

	if sess.Backend == "hc" && sess.TerminalID != "" && sess.Status != "exited" {
		if err := killHC(sess.TerminalID); err != nil {
			return nil, err
		}
	} else if sess.Backend == "headless" && sess.WorkerPID > 0 {
		stopHeadlessWorker(sess.WorkerPID)
	}

	var notes []string
	if sess.TranscriptPath != "" {
		if tdir, err := state.TranscriptsDir(); err == nil && strings.HasPrefix(sess.TranscriptPath, tdir+string(os.PathSeparator)) {
			if rmErr := os.Remove(sess.TranscriptPath); rmErr != nil && !os.IsNotExist(rmErr) {
				notes = append(notes, fmt.Sprintf("could not remove private transcript: %v", rmErr))
			}
		}
	}

	if err := state.DeleteGeneration(name, sess.Generation); err != nil && !errors.Is(err, state.ErrNotFound) {
		return nil, err
	}

	res := &KillResult{Name: name}
	if sess.WorktreePath == "" {
		if len(notes) > 0 {
			res.Note = strings.Join(notes, "; ")
		}
		return res, nil
	}

	wtPath := sess.WorktreePath
	branch := sess.WorktreeBranch
	if branch == "" {
		branch = "relay/" + sess.Name
	}
	repoRoot := sess.WorktreeRepo
	res.WorktreePath = wtPath
	res.WorktreeBranch = branch

	if _, statErr := os.Stat(wtPath); os.IsNotExist(statErr) {
		if repoRoot != "" {
			_ = gitCmd(repoRoot, "worktree", "prune").Run()
			if err := gitCmd(repoRoot, "branch", "-d", branch).Run(); err == nil {
				res.WorktreeRemoved = true
				return res, nil
			}
		}
		res.WorktreeKept = true
		res.Note = "worktree directory already missing"
		return res, nil
	}

	// Verify the worktree is completely unchanged:
	// 1) No uncommitted, untracked, or ignored files
	// 2) Still checked out on refs/heads/<branch> (not detached HEAD or another branch)
	// 3) Tip commit still equals the recorded base commit (or has 0 commits ahead of HEAD if legacy)
	statusOut, statusErr := gitCmd(wtPath, "status", "--porcelain", "--ignored=matching").CombinedOutput()
	dirty := statusErr != nil || strings.TrimSpace(string(statusOut)) != ""

	symOut, symErr := gitCmd(wtPath, "symbolic-ref", "-q", "HEAD").CombinedOutput()
	expectedRef := "refs/heads/" + branch
	wrongRef := symErr != nil || strings.TrimSpace(string(symOut)) != expectedRef

	tipChanged := false
	tipErr := false
	if sess.WorktreeBaseCommit != "" {
		tipOut, err := gitCmd(wtPath, "rev-parse", "--verify", "HEAD").CombinedOutput()
		if err != nil {
			tipErr = true
		} else if strings.TrimSpace(string(tipOut)) != sess.WorktreeBaseCommit {
			tipChanged = true
		}
	} else if repoRoot != "" {
		// Legacy session without WorktreeBaseCommit: fall back to comparing against main HEAD.
		if err := gitCmd(repoRoot, "rev-parse", "--verify", "HEAD").Run(); err == nil {
			revOut, rerr := gitCmd(repoRoot, "rev-list", "--count", "HEAD.."+branch).CombinedOutput()
			if rerr != nil {
				tipErr = true
			} else if strings.TrimSpace(string(revOut)) != "0" {
				tipChanged = true
			}
		}
	}

	if !dirty && !wrongRef && !tipChanged && !tipErr && repoRoot != "" {
		if rmOut, err := gitCmd(repoRoot, "worktree", "remove", wtPath).CombinedOutput(); err != nil {
			res.WorktreeKept = true
			res.Note = fmt.Sprintf("failed to remove worktree: %s", strings.TrimSpace(string(rmOut)))
			return res, nil
		}
		if bOut, bErr := gitCmd(repoRoot, "branch", "-d", branch).CombinedOutput(); bErr != nil {
			notes = append(notes, fmt.Sprintf("worktree removed, branch kept: %s", strings.TrimSpace(string(bOut))))
		}
		res.WorktreeRemoved = true
		if len(notes) > 0 {
			res.Note = strings.Join(notes, "; ")
		}
		return res, nil
	}

	res.WorktreeKept = true
	var reasons []string
	if dirty {
		reasons = append(reasons, "uncommitted/ignored files")
	}
	if wrongRef {
		reasons = append(reasons, "detached HEAD or switched branch")
	}
	if tipChanged {
		reasons = append(reasons, "new commit(s) on branch")
	}
	if tipErr {
		reasons = append(reasons, "unable to verify commit tip")
	}
	if repoRoot == "" {
		reasons = append(reasons, "unknown repo root")
	}
	reasons = append(reasons, notes...)
	res.Note = "worktree kept: " + strings.Join(reasons, ", ")
	return res, nil
}
