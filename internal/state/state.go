package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Session represents a live or resumable subagent spawned by relay.
type Session struct {
	Name            string    `json:"name"`
	Brand           string    `json:"brand"`
	Model           string    `json:"model"`
	Effort          string    `json:"effort,omitempty"`
	Backend         string    `json:"backend"` // "hc" or "headless"
	Status          string    `json:"status,omitempty"` // "alive" or "exited"
	CWD             string    `json:"cwd"`
	TerminalID      string    `json:"terminal_id,omitempty"` // hc terminal address/name
	SessionID       string    `json:"session_id,omitempty"`  // CLI session/conversation/thread ID
	WorktreePath    string    `json:"worktree_path,omitempty"`
	WorktreeBranch  string    `json:"worktree_branch,omitempty"`
	WorktreeRepo    string    `json:"worktree_repo,omitempty"`
	Turns           int       `json:"turns"`
	CreatedAt       time.Time `json:"created_at"`
	LastTurnAt      time.Time `json:"last_turn_at"`
	LastPrompt      string    `json:"last_prompt,omitempty"`
	LastOutput      string    `json:"last_output,omitempty"`
	LastDurationMs  int64     `json:"last_duration_ms,omitempty"`
	TotalDurationMs int64     `json:"total_duration_ms,omitempty"`
	InputTokens     int       `json:"input_tokens,omitempty"`
	OutputTokens    int       `json:"output_tokens,omitempty"`
	CostUSD         float64   `json:"cost_usd,omitempty"`
}

// Store holds all tracked sessions on disk.
type Store struct {
	Sessions map[string]*Session `json:"sessions"`
}

// Path returns ~/.local/state/relay/sessions.json.
func Path() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "relay", "sessions.json"), nil
}

// Load reads the session store from disk.
func Load() (*Store, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return &Store{Sessions: map[string]*Session{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var st Store
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p, err)
	}
	if st.Sessions == nil {
		st.Sessions = map[string]*Session{}
	}
	return &st, nil
}

// Save writes the session store atomically.
func Save(st *Store) error {
	p, err := Path()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// List returns sessions sorted by creation time (newest first).
func (s *Store) List() []*Session {
	out := make([]*Session, 0, len(s.Sessions))
	for _, sess := range s.Sessions {
		out = append(out, sess)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

// Put inserts or updates a session and persists the store.
func Put(sess *Session) error {
	st, err := Load()
	if err != nil {
		return err
	}
	st.Sessions[sess.Name] = sess
	return Save(st)
}

// Get retrieves a session by name.
func Get(name string) (*Session, error) {
	st, err := Load()
	if err != nil {
		return nil, err
	}
	sess, ok := st.Sessions[name]
	if !ok {
		return nil, fmt.Errorf("session %q not found (run `relay ls` to see active sessions)", name)
	}
	return sess, nil
}

// Delete removes a session from disk.
func Delete(name string) error {
	st, err := Load()
	if err != nil {
		return err
	}
	delete(st.Sessions, name)
	return Save(st)
}
