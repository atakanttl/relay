package backend

import (
	"bytes"
	"encoding/json"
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
	Address string `json:"address"`
	Name    string `json:"name"`
	State   string `json:"state"`
	Status  string `json:"status"`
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
	var wrapper struct {
		Terminals []hcTerminal `json:"terminals"`
	}
	if err := json.Unmarshal(trimmed, &wrapper); err != nil {
		return nil, err
	}
	return wrapper.Terminals, nil
}

func reconcileStore(st *state.Store, terminals []hcTerminal, hcOK bool) {
	liveSet := make(map[string]bool)
	if hcOK {
		for _, t := range terminals {
			if strings.EqualFold(t.State, "live") {
				if t.Address != "" {
					liveSet[t.Address] = true
				}
				if t.Name != "" {
					liveSet[t.Name] = true
				}
			}
		}
	}

	for _, sess := range st.Sessions {
		if sess.Backend == "hc" {
			if !hcOK {
				if sess.Status == "" {
					sess.Status = "alive"
				}
				continue
			}
			if (sess.TerminalID != "" && liveSet[sess.TerminalID]) || (sess.Name != "" && liveSet[sess.Name]) {
				sess.Status = "alive"
			} else {
				sess.Status = "exited"
			}
		} else {
			sess.Status = "alive"
		}
	}
}

// Reconcile checks live hc terminals and updates each session's Status ("alive" or "exited").
func Reconcile() ([]*state.Session, error) {
	var terminals []hcTerminal
	var hcOK bool
	if _, lookErr := exec.LookPath("hc"); lookErr == nil {
		if out, err := exec.Command("hc", "ls", "--json").CombinedOutput(); err == nil {
			if parsed, parseErr := parseHCLsJSON(out); parseErr == nil {
				terminals = parsed
				hcOK = true
			}
		}
	}

	var list []*state.Session
	err := state.Update(func(st *state.Store) error {
		reconcileStore(st, terminals, hcOK)
		list = st.List()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return list, nil
}

// Prune reconciles sessions and removes all exited sessions from state, returning their names.
func Prune() ([]string, error) {
	return PruneOlderThan(0)
}

// PruneOlderThan removes all exited sessions, plus (if maxIdle > 0) any live sessions
// idle longer than maxIdle, running full KillWithInfo cleanup (worktrees + private transcripts) on every pruned session.
func PruneOlderThan(maxIdle time.Duration) ([]string, error) {
	if _, err := Reconcile(); err != nil {
		return nil, err
	}
	st, err := state.Load()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var toRemove []string
	for _, sess := range st.List() {
		if sess.Status == "exited" {
			toRemove = append(toRemove, sess.Name)
			continue
		}
		if maxIdle > 0 {
			last := sess.LastTurnAt
			if last.IsZero() {
				last = sess.CreatedAt
			}
			if !last.IsZero() && now.Sub(last) >= maxIdle {
				toRemove = append(toRemove, sess.Name)
			}
		}
	}
	var pruned []string
	for _, name := range toRemove {
		if _, err := KillWithInfo(name); err == nil {
			pruned = append(pruned, name)
		}
	}
	return pruned, nil
}

func matchesCallerScope(sess *state.Session, callerID string) bool {
	if callerID == "" || sess.ParentTerminalID == "" {
		return true
	}
	return sess.ParentTerminalID == callerID
}

// WaitAll waits for all active hc sessions spawned by this caller to finish their current turns
// and returns their latest replies (capturing outside the state lock).
func WaitAll(cfg *config.Config, timeout int) ([]*TurnResult, error) {
	if _, err := exec.LookPath("hc"); err != nil {
		return nil, fmt.Errorf("`relay wait --all` requires Herdr (`hc` binary not found in PATH)")
	}
	if timeout <= 0 && cfg != nil {
		timeout = cfg.DefaultTimeout
	}
	args := []string{"wait", "--children", "all", "--json"}
	if timeout > 0 {
		args = append(args, "--timeout", strconv.Itoa(timeout))
	}
	out, err := exec.Command("hc", args...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("hc wait --children all failed: %w\n%s", err, strings.TrimSpace(string(out)))
	}

	st, err := state.Load()
	if err != nil {
		return nil, err
	}
	callerID := os.Getenv("HC_TERMINAL_ID")

	type captured struct {
		sess  *state.Session
		reply string
	}
	var caps []captured
	for _, sess := range st.List() {
		if sess.Backend != "hc" || sess.Status == "exited" || sess.TerminalID == "" {
			continue
		}
		if !matchesCallerScope(sess, callerID) {
			continue
		}
		cp := *sess
		reply, capErr := captureHCReply(&cp)
		if capErr != nil {
			continue
		}
		caps = append(caps, captured{sess: &cp, reply: reply})
	}

	var results []*TurnResult
	now := time.Now()
	err = state.Update(func(st *state.Store) error {
		for _, c := range caps {
			cur, ok := st.Sessions[c.sess.Name]
			if !ok {
				continue
			}
			if c.reply != cur.LastOutput {
				cur.LastTurnAt = now
			}
			cur.LastOutput = c.reply
			cur.Status = "alive"
			applyCapturedMeta(cur, c.sess)
			cp := *cur
			results = append(results, &TurnResult{Session: &cp, Output: c.reply})
		}
		return nil
	})
	return results, err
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
		if s == "" || (parentID != "" && s == parentID) || seen[s] {
			return
		}
		seen[s] = true
		targets = append(targets, s)
	}

	extractFromMap := func(m map[string]any, isChild bool) {
		if isChild {
			if endedVal, hasEnded := m["ended"]; hasEnded {
				if ended, ok := endedVal.(bool); !ok || !ended {
					return
				}
			}
			if reason, ok := m["reason"].(string); ok && strings.EqualFold(reason, "exit") {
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
	if timeout <= 0 && cfg != nil {
		timeout = cfg.DefaultTimeout
	}
	args := []string{"wait", "--children", "any", "--json"}
	if timeout > 0 {
		args = append(args, "--timeout", strconv.Itoa(timeout))
	}
	out, err := exec.Command("hc", args...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("hc wait --children any failed: %w\n%s", err, strings.TrimSpace(string(out)))
	}

	targets := parseHCWaitAnyTargets(out)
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
	callerID := os.Getenv("HC_TERMINAL_ID")

	type captured struct {
		sess  *state.Session
		reply string
	}
	var caps []captured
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
			continue
		}
		caps = append(caps, captured{sess: &cp, reply: reply})
	}

	var results []*TurnResult
	now := time.Now()
	err = state.Update(func(st *state.Store) error {
		for _, c := range caps {
			cur, ok := st.Sessions[c.sess.Name]
			if !ok {
				continue
			}
			if c.reply != cur.LastOutput {
				cur.LastTurnAt = now
			}
			cur.LastOutput = c.reply
			cur.Status = "alive"
			applyCapturedMeta(cur, c.sess)
			cp := *cur
			results = append(results, &TurnResult{Session: &cp, Output: c.reply})
		}
		return nil
	})
	return results, err
}

func rollbackWorktree(repoRoot, wtPath, branch string) {
	if repoRoot == "" {
		return
	}
	if wtPath != "" {
		_ = exec.Command("git", "-C", repoRoot, "worktree", "remove", "--force", wtPath).Run()
	}
	if branch != "" {
		_ = exec.Command("git", "-C", repoRoot, "branch", "-D", branch).Run()
	}
}

func setupWorktree(cwd, name string) (wtPath, wtBranch, repoRoot string, err error) {
	rootOut, err := exec.Command("git", "-C", cwd, "rev-parse", "--show-toplevel").CombinedOutput()
	if err != nil {
		return "", "", "", fmt.Errorf("--worktree requires a git repository (cwd %s is not in a git repo): %w\n%s", cwd, err, strings.TrimSpace(string(rootOut)))
	}
	repoRoot = strings.TrimSpace(string(rootOut))
	if repoRoot == "" {
		return "", "", "", fmt.Errorf("--worktree could not determine git repo root for %s", cwd)
	}
	if headOut, headErr := exec.Command("git", "-C", repoRoot, "rev-parse", "--verify", "HEAD").CombinedOutput(); headErr != nil {
		return "", "", "", fmt.Errorf("--worktree requires at least one commit in %s (make an initial git commit first): %s", repoRoot, strings.TrimSpace(string(headOut)))
	}

	wtPath = filepath.Join(filepath.Dir(repoRoot), filepath.Base(repoRoot)+"-relay-"+name)
	wtBranch = "relay/" + name

	addOut, err := exec.Command("git", "-C", repoRoot, "worktree", "add", "-b", wtBranch, wtPath).CombinedOutput()
	if err != nil {
		return "", "", "", fmt.Errorf("git worktree add failed: %w\n%s", err, strings.TrimSpace(string(addOut)))
	}

	preTrustPath(wtPath)
	return wtPath, wtBranch, repoRoot, nil
}

// KillWithInfo terminates a session, handles any associated git worktree, and returns details.
func KillWithInfo(name string) (*KillResult, error) {
	sess, err := state.Get(name)
	if err != nil {
		return nil, err
	}
	if sess.Backend == "hc" && sess.TerminalID != "" {
		if err := killHC(sess.TerminalID); err != nil {
			return nil, err
		}
	}
	if sess.TranscriptPath != "" {
		// Only remove relay-managed private transcripts (e.g. pi); never delete CLI-owned histories (e.g. codex).
		if tdir, err := state.TranscriptsDir(); err == nil && strings.HasPrefix(sess.TranscriptPath, tdir+string(os.PathSeparator)) {
			_ = os.Remove(sess.TranscriptPath)
		}
	}
	if err := state.Delete(name); err != nil {
		return nil, err
	}
	state.RemoveSessionLock(name)

	res := &KillResult{Name: name}
	if sess.WorktreePath == "" {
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
			_ = exec.Command("git", "-C", repoRoot, "worktree", "prune").Run()
			if err := exec.Command("git", "-C", repoRoot, "branch", "-d", branch).Run(); err == nil {
				res.WorktreeRemoved = true
				return res, nil
			}
		}
		res.WorktreeKept = true
		res.Note = "worktree directory already missing"
		return res, nil
	}

	statusOut, statusErr := exec.Command("git", "-C", wtPath, "status", "--porcelain").CombinedOutput()
	dirty := statusErr != nil || strings.TrimSpace(string(statusOut)) != ""

	var commitsAhead int
	var revErr error
	if repoRoot != "" {
		// Check if HEAD exists (handles legacy unborn worktrees gracefully).
		if err := exec.Command("git", "-C", repoRoot, "rev-parse", "--verify", "HEAD").Run(); err != nil {
			// Unborn repo: if the worktree branch also has no commits, 0 commits ahead.
			if bErr := exec.Command("git", "-C", repoRoot, "rev-parse", "--verify", branch).Run(); bErr != nil {
				commitsAhead = 0
			} else {
				commitsAhead = 1
			}
		} else {
			revOut, err := exec.Command("git", "-C", repoRoot, "rev-list", "--count", "HEAD.."+branch).CombinedOutput()
			if err != nil {
				revErr = err
			} else {
				n, parseErr := strconv.Atoi(strings.TrimSpace(string(revOut)))
				if parseErr != nil {
					revErr = parseErr
				} else {
					commitsAhead = n
				}
			}
		}
	}

	if !dirty && revErr == nil && commitsAhead == 0 && repoRoot != "" {
		if rmOut, err := exec.Command("git", "-C", repoRoot, "worktree", "remove", wtPath).CombinedOutput(); err != nil {
			res.WorktreeKept = true
			res.Note = fmt.Sprintf("failed to remove worktree: %s", strings.TrimSpace(string(rmOut)))
			return res, nil
		}
		_ = exec.Command("git", "-C", repoRoot, "branch", "-d", branch).Run()
		res.WorktreeRemoved = true
		return res, nil
	}

	res.WorktreeKept = true
	var reasons []string
	if dirty {
		reasons = append(reasons, "uncommitted changes")
	}
	if revErr != nil {
		reasons = append(reasons, "unable to verify commit count")
	} else if commitsAhead > 0 {
		reasons = append(reasons, fmt.Sprintf("%d commit(s) ahead of HEAD", commitsAhead))
	}
	if repoRoot == "" {
		reasons = append(reasons, "missing repository root")
	}
	res.Note = "worktree kept: " + strings.Join(reasons, ", ")
	return res, nil
}
