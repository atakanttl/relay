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
	liveByAddr := make(map[string]hcTerminal)
	for _, t := range terminals {
		if strings.EqualFold(t.State, "live") && t.Address != "" {
			liveByAddr[t.Address] = t
		}
	}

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
				if strings.EqualFold(term.Status, "working") {
					sess.Activity = "busy"
				} else if sess.Activity == "busy" && strings.EqualFold(term.Status, "idle") {
					sess.Activity = "idle"
				}
			} else {
				sess.Status = "exited"
			}
		} else {
			if sess.Status == "" {
				sess.Status = "alive"
			}
		}
	}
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
// idle longer than maxIdle. Active ("starting", "busy", "attached") sessions are never pruned.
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
		if sess.Activity == "starting" || sess.Activity == "busy" || sess.Activity == "attached" {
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
func WaitAll(cfg *config.Config, timeout int) ([]*TurnResult, error) {
	if _, err := exec.LookPath("hc"); err != nil {
		return nil, fmt.Errorf("`relay wait --all` requires Herdr (`hc` binary not found in PATH)")
	}
	callerID := os.Getenv("HC_TERMINAL_ID")
	if callerID == "" {
		return nil, fmt.Errorf("`relay wait --all` requires running inside Herdr ($HC_TERMINAL_ID is unset)")
	}
	if timeout <= 0 && cfg != nil {
		timeout = cfg.DefaultTimeout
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

	args := []string{"wait", "--children", "all", "--json"}
	if timeout > 0 {
		args = append(args, "--timeout", fmt.Sprintf("%d", timeout))
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout+15)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "hc", args...)
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("hc wait --children all failed: %w\n%s", err, strings.TrimSpace(stderrBuf.String()))
	}
	if err := validateHCWaitJSON(stdoutBuf.Bytes()); err != nil {
		return nil, err
	}

	type captured struct {
		sess  *state.Session
		reply string
	}
	var caps []captured
	var capErrs []string
	for _, sess := range eligible {
		cp := *sess
		reply, capErr := captureHCReply(&cp)
		if capErr != nil {
			capErrs = append(capErrs, fmt.Sprintf("%s: %v", sess.Name, capErr))
			continue
		}
		caps = append(caps, captured{sess: &cp, reply: reply})
	}

	var results []*TurnResult
	now := time.Now()
	err = state.Update(func(st *state.Store) error {
		for _, c := range caps {
			cur, ok := st.Sessions[c.sess.Name]
			if !ok || (c.sess.Generation != "" && cur.Generation != c.sess.Generation) {
				continue
			}
			if c.reply != cur.LastOutput {
				cur.LastTurnAt = now
				if !cur.TurnStartedAt.IsZero() {
					dur := now.Sub(cur.TurnStartedAt).Milliseconds()
					if dur > 0 {
						cur.LastDurationMs = dur
						cur.TotalDurationMs += dur
					}
					cur.TurnStartedAt = time.Time{}
				}
			}
			cur.LastOutput = c.reply
			cur.Status = "alive"
			cur.Activity = "idle"
			applyCapturedMeta(cur, c.sess)
			cp := *cur
			results = append(results, &TurnResult{Session: &cp, Output: c.reply})
		}
		return nil
	})
	if err != nil {
		return results, err
	}
	if len(capErrs) > 0 {
		return results, fmt.Errorf("failed reading some sessions: %s", strings.Join(capErrs, "; "))
	}
	return results, nil
}

func parseHCWaitAnyTargets(raw []byte) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil
	}

	parentID := strings.TrimSpace(os.Getenv("HC_TERMINAL_ID"))
	seen := make(map[string]bool)
	var targets []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && s != parentID && !seen[s] {
			seen[s] = true
			targets = append(targets, s)
		}
	}

	extractFromMap := func(m map[string]any, isChildEntry bool) {
		if ended, hasEnded := m["ended"]; hasEnded {
			if b, ok := ended.(bool); ok && !b {
				return
			}
		}
		if reason, ok := m["reason"].(string); ok {
			r := strings.ToLower(strings.TrimSpace(reason))
			if r == "timeout" || r == "message" || (isChildEntry && r == "exit") {
				return
			}
		}
		for _, k := range []string{"terminal", "address", "terminal_id", "name", "child", "winner"} {
			switch v := m[k].(type) {
			case string:
				add(v)
			case map[string]any:
				if addr, ok := v["address"].(string); ok {
					add(addr)
				}
				if nm, ok := v["name"].(string); ok {
					add(nm)
				}
			}
		}
	}

	extractFromMap(obj, false)
	for _, listKey := range []string{"children", "terminals", "events"} {
		if arr, ok := obj[listKey].([]any); ok {
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok {
					extractFromMap(m, true)
				}
			}
		}
	}
	return targets
}

// WaitAny waits for the next active hc session spawned by this caller to finish a turn
// and returns its latest reply (capturing outside the state lock).
func WaitAny(cfg *config.Config, timeout int) ([]*TurnResult, error) {
	if _, err := exec.LookPath("hc"); err != nil {
		return nil, fmt.Errorf("`relay wait --any` requires Herdr (`hc` binary not found in PATH)")
	}
	callerID := os.Getenv("HC_TERMINAL_ID")
	if callerID == "" {
		return nil, fmt.Errorf("`relay wait --any` requires running inside Herdr ($HC_TERMINAL_ID is unset)")
	}
	if timeout <= 0 && cfg != nil {
		timeout = cfg.DefaultTimeout
	}
	args := []string{"wait", "--children", "any", "--json"}
	if timeout > 0 {
		args = append(args, "--timeout", fmt.Sprintf("%d", timeout))
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout+15)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "hc", args...)
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("hc wait --children any failed: %w\n%s", err, strings.TrimSpace(stderrBuf.String()))
	}
	if err := validateHCWaitJSON(stdoutBuf.Bytes()); err != nil {
		return nil, err
	}

	targets := parseHCWaitAnyTargets(stdoutBuf.Bytes())
	if len(targets) == 0 {
		return nil, nil
	}
	targetSet := make(map[string]bool, len(targets))
	for _, t := range targets {
		targetSet[t] = true
	}

	st, err := state.Load()
	if err != nil {
		return nil, err
	}

	type captured struct {
		sess  *state.Session
		reply string
	}
	var caps []captured
	var capErrs []string
	for _, sess := range st.List() {
		if sess.Backend != "hc" || sess.Status == "exited" || sess.TerminalID == "" {
			continue
		}
		if !matchesCallerScope(sess, callerID) {
			continue
		}
		if !targetSet[sess.TerminalID] && !targetSet[sess.Name] {
			continue
		}
		cp := *sess
		reply, capErr := captureHCReply(&cp)
		if capErr != nil {
			capErrs = append(capErrs, fmt.Sprintf("%s: %v", sess.Name, capErr))
			continue
		}
		caps = append(caps, captured{sess: &cp, reply: reply})
	}

	var results []*TurnResult
	now := time.Now()
	err = state.Update(func(st *state.Store) error {
		for _, c := range caps {
			cur, ok := st.Sessions[c.sess.Name]
			if !ok || (c.sess.Generation != "" && cur.Generation != c.sess.Generation) {
				continue
			}
			if c.reply != cur.LastOutput {
				cur.LastTurnAt = now
				if !cur.TurnStartedAt.IsZero() {
					dur := now.Sub(cur.TurnStartedAt).Milliseconds()
					if dur > 0 {
						cur.LastDurationMs = dur
						cur.TotalDurationMs += dur
					}
					cur.TurnStartedAt = time.Time{}
				}
			}
			cur.LastOutput = c.reply
			cur.Status = "alive"
			cur.Activity = "idle"
			applyCapturedMeta(cur, c.sess)
			cp := *cur
			results = append(results, &TurnResult{Session: &cp, Output: c.reply})
		}
		return nil
	})
	if err != nil {
		return results, err
	}
	if len(capErrs) > 0 {
		return results, fmt.Errorf("failed reading some sessions: %s", strings.Join(capErrs, "; "))
	}
	return results, nil
}

// gitCmd runs git in dir with repository-override environment variables stripped so
// inherited GIT_DIR/GIT_WORK_TREE can never hijack operations to another repo.
func gitCmd(dir string, args ...string) *exec.Cmd {
	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.Command("git", fullArgs...)
	cmd.Env = cleanGitEnv(os.Environ())
	return cmd
}

func setupWorktree(cwd, name string) (wtPath, wtBranch, repoRoot, baseCommit string, err error) {
	rootOut, err := gitCmd(cwd, "rev-parse", "--show-toplevel").CombinedOutput()
	if err != nil {
		return "", "", "", "", fmt.Errorf("--worktree requires a git repository (cwd %s is not in a git repo): %w\n%s", cwd, err, strings.TrimSpace(string(rootOut)))
	}
	repoRoot = strings.TrimSpace(string(rootOut))
	if repoRoot == "" {
		return "", "", "", "", fmt.Errorf("--worktree could not determine git repo root for %s", cwd)
	}
	headOut, headErr := gitCmd(repoRoot, "rev-parse", "--verify", "HEAD").CombinedOutput()
	if headErr != nil {
		return "", "", "", "", fmt.Errorf("--worktree requires at least one commit in %s (make an initial git commit first): %s", repoRoot, strings.TrimSpace(string(headOut)))
	}
	baseCommit = strings.TrimSpace(string(headOut))

	wtPath = filepath.Join(filepath.Dir(repoRoot), filepath.Base(repoRoot)+"-relay-"+name)
	wtBranch = "relay/" + name

	addOut, err := gitCmd(repoRoot, "worktree", "add", "-b", wtBranch, wtPath, baseCommit).CombinedOutput()
	if err != nil {
		return "", "", "", "", fmt.Errorf("git worktree add failed: %w\n%s", err, strings.TrimSpace(string(addOut)))
	}

	return wtPath, wtBranch, repoRoot, baseCommit, nil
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
