package backend

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"syscall"

	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

const (
	keyCtrlQ         = 0x11 // Legacy Ctrl+Q
	keyCtrlBackslash = 0x1c // Native hc attach detach byte
)

// Match Kitty keyboard protocol (CSI u) and xterm modifyOtherKeys encodings for Ctrl+Q or Ctrl+\.
// Examples from Ghostty / Kitty / iTerm2:
//   \x1b[113;5u        (Ctrl+q)
//   \x1b[113;5:1u      (Ctrl+q press with event type)
//   \x1b[113:81;5u     (Ctrl+q with shifted/base key)
//   \x1b[81;5u         (Ctrl+Q)
//   \x1b[92;5u         (Ctrl+\)
//   \x1b[27;5;113~     (xterm modifyOtherKeys Ctrl+q)
var detachSeqRe = regexp.MustCompile(
	`\x1b\[(?:113|81|92)(?::[0-9]*)?;5(?::[0-9]*)?u|\x1b\[27;5;(?:113|81|92)~`,
)

// findDetachOffset returns the byte index of the first detach trigger (Ctrl+Q or Ctrl+\,
// in legacy ASCII, Kitty CSI-u, or xterm modifyOtherKeys encoding) in chunk, or -1 if none.
func findDetachOffset(chunk []byte) int {
	best := -1
	if idx := bytes.IndexByte(chunk, keyCtrlQ); idx >= 0 {
		best = idx
	}
	if idx := bytes.IndexByte(chunk, keyCtrlBackslash); idx >= 0 && (best < 0 || idx < best) {
		best = idx
	}
	if loc := detachSeqRe.FindIndex(chunk); loc != nil && (best < 0 || loc[0] < best) {
		best = loc[0]
	}
	return best
}

// Attach connects the current terminal to a live hc session (translating Ctrl+Q/Ctrl+\
// into a clean detach), OR resumes a headless session interactively by its stored SessionID.
func Attach(cfg *config.Config, name string) error {
	sess, err := state.Get(name)
	if err != nil {
		return err
	}
	if sess.Backend == "hc" {
		if sess.TerminalID == "" {
			return fmt.Errorf("%s has no hc terminal ID to attach", sess.Name)
		}
		return AttachTerminal(sess.TerminalID)
	}
	return attachHeadless(cfg, sess)
}

func buildHeadlessAttachArgs(brandCfg config.BrandConfig, sess *state.Session) (bin string, args []string, extraEnv []string, err error) {
	if sess.SessionID == "" {
		return "", nil, nil, fmt.Errorf("%s has no stored session ID to resume interactively", sess.Name)
	}
	bin = brandCfg.Command
	switch sess.Brand {
	case "pi":
		args = []string{"--session-id", sess.SessionID, "--model", sess.Model}
		if sess.Effort != "" {
			args = append(args, "--thinking", sess.Effort)
		}
	case "codex":
		args = []string{"--no-daemon", "resume", sess.SessionID}
	case "claude":
		args = []string{"--resume", sess.SessionID, "--permission-mode", "acceptEdits", "--model", sess.Model}
		if sess.Effort != "" {
			args = append(args, "--effort", sess.Effort)
		}
	case "agy":
		args = []string{"--conversation", sess.SessionID, "--mode", "accept-edits", "--model", sess.Model}
		if sess.Effort != "" {
			args = append(args, "--effort", sess.Effort)
		}
	case "opencode":
		modelSpec := sess.Model
		if sess.Effort != "" && !strings.Contains(modelSpec, "#") {
			modelSpec = modelSpec + "#" + sess.Effort
		}
		cfgJSON, _ := json.Marshal(map[string]string{"model": modelSpec})
		extraEnv = []string{"OPENCODE_CONFIG_CONTENT=" + string(cfgJSON)}
		args = []string{"--standalone", "--auto", "--session", sess.SessionID}
	default:
		return "", nil, nil, fmt.Errorf("interactive headless attach is not supported for agent %q", sess.Brand)
	}
	return bin, args, extraEnv, nil
}

func attachHeadless(cfg *config.Config, sess *state.Session) error {
	if cfg == nil {
		var err error
		cfg, err = config.Load()
		if err != nil {
			return err
		}
	}
	brandCfg, ok := cfg.Brands[sess.Brand]
	if !ok {
		return fmt.Errorf("agent %q not configured", sess.Brand)
	}
	bin, args, extraEnv, err := buildHeadlessAttachArgs(brandCfg, sess)
	if err != nil {
		return err
	}
	cmd := exec.Command(bin, args...)
	if sess.CWD != "" {
		cmd.Dir = sess.CWD
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	env := os.Environ()
	if nextDepth, derr := checkAndNextRelayDepth(); derr == nil && nextDepth > 0 {
		env = append(env, fmt.Sprintf("RELAY_DEPTH=%d", nextDepth))
	}
	env = append(env, extraEnv...)
	cmd.Env = env
	return cmd.Run()
}

// AttachTerminal proxies `hc attach <termID>` through a local PTY so Ctrl+Q detaches cleanly
// on any keyboard layout and terminal protocol (including Ghostty's Kitty keyboard protocol).
func AttachTerminal(termID string) error {
	if _, err := exec.LookPath("hc"); err != nil {
		return fmt.Errorf("hc binary not found in PATH")
	}

	cmd := exec.Command("hc", "attach", termID)
	ptmx, err := pty.Start(cmd)
	if err != nil {
		return fmt.Errorf("start hc attach: %w", err)
	}
	defer func() { _ = ptmx.Close() }()

	// Forward terminal window resizes to the PTY.
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	go func() {
		for range winch {
			_ = pty.InheritSize(os.Stdin, ptmx)
		}
	}()
	winch <- syscall.SIGWINCH
	defer func() {
		signal.Stop(winch)
		close(winch)
	}()

	// Put local stdin into raw mode (also disables IXON so Ctrl+Q arrives cleanly).
	fd := os.Stdin.Fd()
	if term.IsTerminal(fd) {
		oldState, err := term.MakeRaw(fd)
		if err != nil {
			return fmt.Errorf("make raw terminal: %w", err)
		}
		defer func() {
			// Ensure Kitty keyboard mode & bracketed paste are popped cleanly before returning to TUI.
			_, _ = os.Stdout.WriteString("\x1b[<u\x1b[?2004l")
			_ = term.Restore(fd, oldState)
		}()
	}

	// Copy PTY output to stdout until hc attach exits.
	outDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(os.Stdout, ptmx)
		close(outDone)
	}()

	// Copy stdin to PTY, intercepting Ctrl+Q / Ctrl+\ in legacy or Kitty/CSI-u format.
	inStop := make(chan struct{})
	go func() {
		buf := make([]byte, 256)
		for {
			n, rerr := os.Stdin.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				if detachIdx := findDetachOffset(chunk); detachIdx >= 0 {
					if detachIdx > 0 {
						_, _ = ptmx.Write(chunk[:detachIdx])
					}
					// Send both native Ctrl+\ and SIGTERM to hc attach (exits 0 while keeping session live).
					_, _ = ptmx.Write([]byte{keyCtrlBackslash})
					if cmd.Process != nil {
						_ = cmd.Process.Signal(syscall.SIGTERM)
					}
					return
				}
				if _, werr := ptmx.Write(chunk); werr != nil {
					return
				}
			}
			if rerr != nil {
				return
			}
			select {
			case <-inStop:
				return
			default:
			}
		}
	}()

	waitErr := cmd.Wait()
	close(inStop)
	<-outDone
	return waitErr
}
