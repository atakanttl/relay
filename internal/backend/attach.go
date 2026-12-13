package backend

import (
	"bytes"
	"context"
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
	maxDetachSeqLen  = 20
)

// Match Kitty keyboard protocol (CSI u) and xterm modifyOtherKeys encodings for Ctrl+Q or Ctrl+\.
var detachSeqRe = regexp.MustCompile(
	`\x1b\[(?:113|81|92)(?::[0-9]*)?;5(?::[0-9]*)?u|\x1b\[27;5;(?:113|81|92)~`,
)

// findDetachOffset returns the byte index of the first detach trigger in chunk, or -1 if none.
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

// detachScanner buffers potential partial ESC/CSI detach sequences across Read() boundaries
// so a split Kitty Ctrl+Q sequence (e.g. "\x1b[11" + "3;5u") is still reliably intercepted.
type detachScanner struct {
	pending []byte
}

// Feed processes incoming stdin bytes. Returns bytes safe to forward immediately and whether detach triggered.
func (d *detachScanner) Feed(chunk []byte) (forward []byte, detach bool) {
	data := append(d.pending, chunk...)
	d.pending = nil

	if idx := findDetachOffset(data); idx >= 0 {
		return data[:idx], true
	}

	// Check if data ends with a possible incomplete ESC/CSI prefix of a detach sequence.
	if hold := trailingPartialEscapeLen(data); hold > 0 {
		split := len(data) - hold
		d.pending = append([]byte(nil), data[split:]...)
		return data[:split], false
	}
	return data, false
}

// Flush returns any buffered non-detach bytes.
func (d *detachScanner) Flush() []byte {
	out := d.pending
	d.pending = nil
	return out
}

func trailingPartialEscapeLen(data []byte) int {
	n := len(data)
	if n == 0 {
		return 0
	}
	// Find the last ESC within the tail window.
	start := n - maxDetachSeqLen
	if start < 0 {
		start = 0
	}
	escIdx := bytes.LastIndexByte(data[start:], 0x1b)
	if escIdx < 0 {
		return 0
	}
	tail := data[start+escIdx:]
	if len(tail) == 1 {
		return 1 // bare ESC
	}
	if tail[1] != '[' {
		return 0
	}
	// Inside CSI: parameter bytes are digits, ';', ':'. A final byte (0x40..0x7e) ends the sequence.
	for i := 2; i < len(tail); i++ {
		b := tail[i]
		if (b >= '0' && b <= '9') || b == ';' || b == ':' {
			continue
		}
		// Sequence already terminated or contains unexpected bytes.
		return 0
	}
	return len(tail)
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
		_, _ = state.UpdateGeneration(sess.Name, sess.Generation, func(s *state.Session) {
			s.Activity = "attached"
		})
		defer func() {
			_, _ = state.UpdateGeneration(sess.Name, sess.Generation, func(s *state.Session) {
				if s.Activity == "attached" {
					s.Activity = "idle"
				}
			})
		}()
		return AttachTerminal(sess.TerminalID)
	}
	return attachHeadless(cfg, sess)
}

func buildHeadlessAttachArgs(brandCfg config.BrandConfig, sess *state.Session) (bin string, args []string, extraEnv []string, err error) {
	if sess.SessionID == "" && !(sess.Brand == "pi" && sess.TranscriptPath != "") {
		return "", nil, nil, fmt.Errorf("%s has no stored session ID to resume interactively", sess.Name)
	}
	bin = brandCfg.Command
	switch sess.Brand {
	case "pi":
		if sess.TranscriptPath != "" {
			args = []string{"--session", sess.TranscriptPath, "--model", sess.Model}
		} else {
			args = []string{"--session-id", sess.SessionID, "--model", sess.Model}
		}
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
		args = []string{"--standalone", "--session", sess.SessionID}
		if os.Getenv("RELAY_OPENCODE_AUTO") != "0" {
			args = append(args, "--auto")
		}
	default:
		return "", nil, nil, fmt.Errorf("interactive headless attach is not supported for agent %q", sess.Brand)
	}
	return bin, args, extraEnv, nil
}

func attachHeadless(cfg *config.Config, sess *state.Session) error {
	nextDepth, err := checkAndNextRelayDepth()
	if err != nil {
		return err
	}
	if cfg == nil {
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

	return state.WithSessionLock(context.Background(), sess.Name, func() error {
		_, _ = state.UpdateGeneration(sess.Name, sess.Generation, func(s *state.Session) {
			s.Activity = "attached"
		})
		defer func() {
			_, _ = state.UpdateGeneration(sess.Name, sess.Generation, func(s *state.Session) {
				if s.Activity == "attached" {
					s.Activity = "idle"
				}
			})
		}()

		cmd := exec.Command(bin, args...)
		if sess.CWD != "" {
			cmd.Dir = sess.CWD
		}
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		// Derive env after cmd.Dir so PWD matches cwd, and strip inherited git overrides.
		env := cleanGitEnv(cmd.Environ())
		env = append(env, relayDepthEnvArgs(nextDepth)...)
		env = append(env, extraEnv...)
		cmd.Env = env
		return cmd.Run()
	})
}

// AttachTerminal proxies `hc attach <termID>` through a local PTY so Ctrl+Q detaches cleanly
// on any keyboard layout and terminal protocol (including split Kitty keyboard sequences).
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

	fd := os.Stdin.Fd()
	if term.IsTerminal(fd) {
		oldState, err := term.MakeRaw(fd)
		if err != nil {
			return fmt.Errorf("make raw terminal: %w", err)
		}
		defer func() {
			_, _ = os.Stdout.WriteString("\x1b[<u\x1b[?2004l")
			_ = term.Restore(fd, oldState)
		}()
	}

	outDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(os.Stdout, ptmx)
		close(outDone)
	}()

	inStop := make(chan struct{})
	go func() {
		var scanner detachScanner
		buf := make([]byte, 256)
		for {
			n, rerr := os.Stdin.Read(buf)
			if n > 0 {
				forward, detach := scanner.Feed(buf[:n])
				if len(forward) > 0 {
					if _, werr := ptmx.Write(forward); werr != nil {
						return
					}
				}
				if detach {
					_, _ = ptmx.Write([]byte{keyCtrlBackslash})
					if cmd.Process != nil {
						_ = cmd.Process.Signal(syscall.SIGTERM)
					}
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
