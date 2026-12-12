package backend

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"

	"relay/internal/state"
)

const (
	keyCtrlQ         = 0x11 // Detach shortcut that works on every keyboard layout (incl. Turkish Q)
	keyCtrlBackslash = 0x1c // Native hc attach detach byte
)

// Attach connects the current terminal to a live hc session, translating Ctrl+Q
// (as well as Ctrl+\) into hc's detach byte so detaching works on any keyboard layout.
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

// AttachTerminal proxies `hc attach <termID>` through a local PTY so Ctrl+Q detaches cleanly.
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

	// Put local stdin into raw mode (also disables IXON so Ctrl+Q arrives as 0x11).
	fd := os.Stdin.Fd()
	if term.IsTerminal(fd) {
		oldState, err := term.MakeRaw(fd)
		if err != nil {
			return fmt.Errorf("make raw terminal: %w", err)
		}
		defer func() { _ = term.Restore(fd, oldState) }()
	}

	// Copy PTY output to stdout until hc attach exits.
	outDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(os.Stdout, ptmx)
		close(outDone)
	}()

	// Copy stdin to PTY, translating Ctrl+Q into hc's Ctrl+\ detach byte.
	inStop := make(chan struct{})
	go func() {
		buf := make([]byte, 256)
		for {
			n, rerr := os.Stdin.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				detachIdx := -1
				for i, b := range chunk {
					if b == keyCtrlQ || b == keyCtrlBackslash {
						detachIdx = i
						break
					}
				}
				if detachIdx >= 0 {
					if detachIdx > 0 {
						_, _ = ptmx.Write(chunk[:detachIdx])
					}
					_, _ = ptmx.Write([]byte{keyCtrlBackslash})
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
