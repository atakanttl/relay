package backend

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

const defaultMaxRelayDepth = 2

func checkAndNextRelayDepth() (int, error) {
	cur := 0
	if raw := strings.TrimSpace(os.Getenv("RELAY_DEPTH")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			cur = n
		}
	}
	maxDepth := defaultMaxRelayDepth
	if raw := strings.TrimSpace(os.Getenv("RELAY_MAX_DEPTH")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			maxDepth = n
		}
	}
	if cur >= maxDepth {
		return 0, fmt.Errorf("max relay recursion depth (%d) reached (RELAY_DEPTH=%d); refusing to spawn nested subagent (override with RELAY_MAX_DEPTH)", maxDepth, cur)
	}
	return cur + 1, nil
}

// SpawnOpts configures a new subagent spawn.
type SpawnOpts struct {
	Brand    string // normalized brand: pi, codex, claude, agy, opencode
	Model    string // resolved model ID
	Effort   string // optional effort override
	Name     string // optional session name (auto-generated if empty)
	CWD      string // working directory (defaults to os.Getwd)
	Prompt   string
	Backend  string // "auto", "hc", or "headless"
	BG       bool   // return immediately without waiting for first turn (hc backend)
	Worktree bool   // create an isolated git worktree for this session
	Timeout  int    // seconds

	worktreePath   string
	worktreeBranch string
	worktreeRepo   string
	nextDepth      int
}

// SendOpts configures a follow-up turn to an existing subagent.
type SendOpts struct {
	Name    string
	Prompt  string
	BG      bool
	Timeout int
}

// TurnResult is returned by Spawn and Send.
type TurnResult struct {
	Session *state.Session `json:"session"`
	Output  string         `json:"output"`
	Running bool           `json:"running,omitempty"`
}

// DetectBackend resolves "auto" to "hc" when running inside Herdr, else "headless".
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

var nonSlugRe = regexp.MustCompile(`[^a-z0-9_-]+`)

func sanitizeName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = nonSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-_")
	if len(s) > 32 {
		s = s[:32]
	}
	return s
}

func generateName(brand string) string {
	var b [2]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s", brand, hex.EncodeToString(b[:]))
}

// Spawn creates a new persistent subagent session and runs its first turn.
func Spawn(cfg *config.Config, opts SpawnOpts) (*TurnResult, error) {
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

	name := sanitizeName(opts.Name)
	if name == "" {
		name = generateName(opts.Brand)
	}
	opts.Name = name

	brandCfg, ok := cfg.Brands[opts.Brand]
	if !ok {
		return nil, fmt.Errorf("agent %q not configured", opts.Brand)
	}
	opts.Effort = cfg.ResolveEffort(opts.Brand, opts.Model, opts.Effort)

	if opts.Worktree {
		wtPath, wtBranch, repoRoot, err := setupWorktree(opts.CWD, opts.Name)
		if err != nil {
			return nil, err
		}
		opts.CWD = wtPath
		opts.worktreePath = wtPath
		opts.worktreeBranch = wtBranch
		opts.worktreeRepo = repoRoot
	}

	if chosenBackend == "hc" {
		return spawnHC(brandCfg, opts)
	}
	if opts.BG {
		fmt.Fprintln(os.Stderr, "relay: note: --bg is only asynchronous on the Herdr (hc) backend; running synchronously on headless")
	}
	return spawnHeadless(brandCfg, opts)
}

// Send delivers a follow-up prompt to an existing live/resumable session.
func Send(cfg *config.Config, opts SendOpts) (*TurnResult, error) {
	sess, err := state.Get(opts.Name)
	if err != nil {
		return nil, err
	}
	if opts.Timeout <= 0 {
		opts.Timeout = cfg.DefaultTimeout
	}
	brandCfg, ok := cfg.Brands[sess.Brand]
	if !ok {
		return nil, fmt.Errorf("agent %q not configured", sess.Brand)
	}

	if sess.Backend == "hc" {
		return sendHC(sess, opts)
	}
	return sendHeadless(brandCfg, sess, opts)
}

// Read inspects a session's latest output.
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
			return sess.LastOutput, sess, err
		}
		sess.LastOutput = out
		_ = state.Put(sess)
		return out, sess, nil
	}
	return sess.LastOutput, sess, nil
}

// Wait blocks until an hc session finishes its current turn.
func Wait(cfg *config.Config, name string, timeout int) (string, *state.Session, error) {
	sess, err := state.Get(name)
	if err != nil {
		return "", nil, err
	}
	if timeout <= 0 {
		timeout = cfg.DefaultTimeout
	}
	if sess.Backend == "hc" {
		if err := waitHC(sess.TerminalID, timeout); err != nil {
			return "", sess, err
		}
		reply, err := captureHCReply(sess)
		if err != nil {
			return "", sess, err
		}
		if reply != sess.LastOutput {
			sess.LastTurnAt = time.Now()
		}
		sess.LastOutput = reply
		sess.Status = "alive"
		_ = state.Put(sess)
		return reply, sess, nil
	}
	return sess.LastOutput, sess, nil
}

// Kill terminates a session and removes it from the store.
func Kill(name string) error {
	_, err := KillWithInfo(name)
	return err
}

// KillAll terminates all tracked sessions.
func KillAll() ([]string, error) {
	st, err := state.Load()
	if err != nil {
		return nil, err
	}
	var killed []string
	var firstErr error
	for _, sess := range st.List() {
		if _, err := KillWithInfo(sess.Name); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		killed = append(killed, sess.Name)
	}
	return killed, firstErr
}
