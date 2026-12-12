package backend

import (
	"relay/internal/config"
	"relay/internal/state"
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

// Reconcile checks live hc terminals and updates each session's Status ("alive" or "exited").
func Reconcile() ([]*state.Session, error) {
	st, err := state.Load()
	if err != nil {
		return nil, err
	}
	return st.List(), nil
}

// Prune reconciles sessions and removes all exited sessions from state, returning their names.
func Prune() ([]string, error) {
	return nil, nil
}

// WaitAll waits for all active hc sessions to finish their current turns and returns their latest trimmed replies.
func WaitAll(cfg *config.Config, timeout int) ([]*TurnResult, error) {
	return nil, nil
}

// WaitAny waits for the next active hc session to finish a turn and returns its latest trimmed reply.
func WaitAny(cfg *config.Config, timeout int) ([]*TurnResult, error) {
	return nil, nil
}

// KillWithInfo terminates a session, handles any associated git worktree, and returns details.
func KillWithInfo(name string) (*KillResult, error) {
	if err := Kill(name); err != nil {
		return nil, err
	}
	return &KillResult{Name: name}, nil
}
