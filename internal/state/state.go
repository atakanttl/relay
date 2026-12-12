package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// ErrNotFound is returned when a session does not exist (or was killed while a turn was running).
var ErrNotFound = errors.New("session not found")

// Session represents a live or resumable subagent spawned by relay.
type Session struct {
	Name             string    `json:"name"`
	Brand            string    `json:"brand"`
	Model            string    `json:"model"`
	Effort           string    `json:"effort,omitempty"`
	Backend          string    `json:"backend"`                    // "hc" or "headless"
	Status           string    `json:"status,omitempty"`           // "alive" or "exited"
	CWD              string    `json:"cwd"`
	TerminalID       string    `json:"terminal_id,omitempty"`      // hc terminal address/name
	ParentTerminalID string    `json:"parent_terminal_id,omitempty"` // hc caller terminal ID
	SessionID        string    `json:"session_id,omitempty"`       // CLI session/conversation/thread ID
	TranscriptPath   string    `json:"transcript_path,omitempty"`  // structured JSONL transcript file
	WorktreePath     string    `json:"worktree_path,omitempty"`
	WorktreeBranch   string    `json:"worktree_branch,omitempty"`
	WorktreeRepo     string    `json:"worktree_repo,omitempty"`
	Turns            int       `json:"turns"`
	CreatedAt        time.Time `json:"created_at"`
	LastTurnAt       time.Time `json:"last_turn_at"`
	LastPrompt       string    `json:"last_prompt,omitempty"`
	LastOutput       string    `json:"last_output,omitempty"`
	LastDurationMs   int64     `json:"last_duration_ms,omitempty"`
	TotalDurationMs  int64     `json:"total_duration_ms,omitempty"`
	InputTokens      int       `json:"input_tokens,omitempty"`
	OutputTokens     int       `json:"output_tokens,omitempty"`
	CostUSD          float64   `json:"cost_usd,omitempty"`
}

// Store holds all tracked sessions on disk.
type Store struct {
	Sessions map[string]*Session `json:"sessions"`
}

// Dir returns $XDG_STATE_HOME/relay or ~/.local/state/relay.
func Dir() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdg != "" {
		return filepath.Join(xdg, "relay"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "relay"), nil
}

// Path returns the path to sessions.json.
func Path() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "sessions.json"), nil
}

// TranscriptsDir returns the directory for relay-managed private transcripts.
func TranscriptsDir() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "transcripts"), nil
}

// WithSessionLock acquires an exclusive per-session flock so concurrent sends to
// the same session serialize cleanly instead of racing on a single CLI session ID.
func WithSessionLock(name string, fn func() error) error {
	dir, err := Dir()
	if err != nil {
		return err
	}
	lockDir := filepath.Join(dir, "locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		return err
	}
	lockPath := filepath.Join(lockDir, name+".lock")
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open session lock %s: %w", lockPath, err)
	}
	defer func() { _ = lf.Close() }()

	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("flock %s: %w", lockPath, err)
	}
	defer func() { _ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) }()

	return fn()
}

// RemoveSessionLock removes the per-session lock file when a session is killed.
func RemoveSessionLock(name string) {
	dir, err := Dir()
	if err != nil {
		return
	}
	_ = os.Remove(filepath.Join(dir, "locks", name+".lock"))
}

func withLock(shared bool, fn func(p string) error) error {
	p, err := Path()
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lockPath := filepath.Join(dir, "sessions.lock")
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open state lock %s: %w", lockPath, err)
	}
	defer func() { _ = lf.Close() }()

	mode := syscall.LOCK_EX
	if shared {
		mode = syscall.LOCK_SH
	}
	if err := syscall.Flock(int(lf.Fd()), mode); err != nil {
		return fmt.Errorf("flock %s: %w", lockPath, err)
	}
	defer func() { _ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) }()

	return fn(p)
}

func loadUnlocked(p string) (*Store, error) {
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

func saveUnlocked(p string, st *Store) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, "sessions-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// Load reads the session store from disk under a shared file lock.
func Load() (*Store, error) {
	var st *Store
	err := withLock(true, func(p string) error {
		var loadErr error
		st, loadErr = loadUnlocked(p)
		return loadErr
	})
	return st, err
}

// Save writes the session store atomically under an exclusive file lock.
func Save(st *Store) error {
	return withLock(false, func(p string) error {
		return saveUnlocked(p, st)
	})
}

// Update performs an atomic locked read-modify-write on the session store.
func Update(fn func(st *Store) error) error {
	return withLock(false, func(p string) error {
		st, err := loadUnlocked(p)
		if err != nil {
			return err
		}
		if err := fn(st); err != nil {
			return err
		}
		return saveUnlocked(p, st)
	})
}

// UpdateExisting atomically updates an existing session under lock, returning ErrNotFound
// if the session was deleted (prevents in-flight turns from resurrecting killed sessions).
func UpdateExisting(name string, fn func(sess *Session)) (*Session, error) {
	var updated *Session
	err := Update(func(st *Store) error {
		sess, ok := st.Sessions[name]
		if !ok {
			return fmt.Errorf("%w: %q", ErrNotFound, name)
		}
		fn(sess)
		cp := *sess
		updated = &cp
		return nil
	})
	return updated, err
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

// Put inserts or updates a session atomically under an exclusive lock.
func Put(sess *Session) error {
	return Update(func(st *Store) error {
		st.Sessions[sess.Name] = sess
		return nil
	})
}

// PutNew atomically verifies the session name is not already taken and inserts it.
func PutNew(sess *Session) error {
	return Update(func(st *Store) error {
		if _, exists := st.Sessions[sess.Name]; exists {
			return fmt.Errorf("session %q already exists (use `relay send %s ...` to continue it, or `relay kill %s` first)", sess.Name, sess.Name, sess.Name)
		}
		st.Sessions[sess.Name] = sess
		return nil
	})
}

// Get retrieves a session by name.
func Get(name string) (*Session, error) {
	st, err := Load()
	if err != nil {
		return nil, err
	}
	sess, ok := st.Sessions[name]
	if !ok {
		return nil, fmt.Errorf("%w: %q (run `relay ls` to see active sessions)", ErrNotFound, name)
	}
	cp := *sess
	return &cp, nil
}

// Delete removes a session from disk atomically.
func Delete(name string) error {
	return Update(func(st *Store) error {
		delete(st.Sessions, name)
		return nil
	})
}
