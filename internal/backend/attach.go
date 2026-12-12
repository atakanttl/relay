package backend

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"syscall"

	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"

	"relay/internal/state"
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

// Attach connects the current terminal to a live hc session, translating Ctrl+Q
// (and Ctrl+\) in both legacy and Kitty/CSI-u keyboard modes into a clean detach.
func Attach(name string) error {
	sess, err := state.Get(name)
	if err != nil {
		return err
	}
	if sess.Backend != "hc" || sess.TerminalID == "" {
		return fmt.Errorf("%s is a %s session (no interactive hc terminal to attach)", sess.Name, sess.Backend)
	}
	return AttachTerminal(sess.TerminalID)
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
