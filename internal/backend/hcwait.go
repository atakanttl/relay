package backend

import (
	"context"
	"fmt"
	"math"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/state"
)

// hcWaitChunkSecs bounds each individual `hc wait` call; longer waits loop over chunks.
var hcWaitChunkSecs = 120

// waitDeadline tracks an optional overall deadline for looping waits (timeout <= 0 means no limit).
type waitDeadline struct {
	end       time.Time
	unlimited bool
}

func newWaitDeadline(timeout int) waitDeadline {
	if timeout <= 0 {
		return waitDeadline{unlimited: true}
	}
	return waitDeadline{end: time.Now().Add(time.Duration(timeout) * time.Second)}
}

// next returns the timeout (seconds) for the next hc wait chunk, or false once the deadline passed.
func (d waitDeadline) next() (int, bool) {
	if d.unlimited {
		return hcWaitChunkSecs, true
	}
	rem := time.Until(d.end)
	if rem <= 0 {
		return 0, false
	}
	secs := int(math.Ceil(rem.Seconds()))
	if secs > hcWaitChunkSecs {
		secs = hcWaitChunkSecs
	}
	return secs, true
}

// pause sleeps for dur, capped by the remaining time before the deadline.
func (d waitDeadline) pause(dur time.Duration) {
	if !d.unlimited {
		if rem := time.Until(d.end); rem < dur {
			dur = rem
		}
	}
	if dur > 0 {
		time.Sleep(dur)
	}
}

// pauseAfterFastReturn avoids hot loops when hc wait returns almost immediately.
func (d waitDeadline) pauseAfterFastReturn(started time.Time, timedOut bool) {
	if time.Since(started) >= time.Second {
		return
	}
	if timedOut {
		d.pause(time.Second)
	} else {
		d.pause(250 * time.Millisecond)
	}
}

func stillRunningError(names []string) error {
	sort.Strings(names)
	return fmt.Errorf("timed out; %w: %s — wait again with `relay wait` or inspect with `relay read`", ErrStillRunning, strings.Join(names, ", "))
}

func hcListTerminals() ([]hcTerminal, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "hc", "ls", "--json").Output()
	if err != nil {
		return nil, fmt.Errorf("hc ls failed: %w", err)
	}
	return parseHCLsJSON(out)
}

func liveTerminalsByAddr(terminals []hcTerminal) map[string]hcTerminal {
	m := make(map[string]hcTerminal, len(terminals))
	for _, t := range terminals {
		if strings.EqualFold(t.State, "live") && t.Address != "" {
			m[t.Address] = t
		}
	}
	return m
}

func setHCTurnBase(s *state.Session, res *hcSendResult) {
	if res != nil && res.BaseTurn != nil {
		s.HCTurnBase = *res.BaseTurn
	}
}

func markHCTurnConsumed(s *state.Session, turn *int) {
	if turn != nil && *turn > s.HCTurnConsumed {
		s.HCTurnConsumed = *turn
	}
}

// hcTurnFinished reports whether hc's completed-turn counter shows the latest sent prompt as done.
// Unknown counters (nil) are treated as finished so non-reporting terminals don't stay busy forever.
func hcTurnFinished(sess *state.Session, turn *int) bool {
	return turn == nil || *turn > sess.HCTurnBase
}

// applyHCActivity maps an hc terminal status onto the session's activity.
// Herdr reports a finished agent turn as "done" (not "idle"), so every non-working,
// non-blocked status ends a busy turn once the turn counter advanced past the sent prompt.
func applyHCActivity(sess *state.Session, term hcTerminal) {
	if sess.Activity == "attached" || sess.Activity == "starting" {
		return
	}
	switch status := strings.ToLower(strings.TrimSpace(term.Status)); status {
	case "working":
		sess.Activity = "busy"
	case "blocked":
		sess.Activity = "blocked"
	case "":
		// No status reported yet: keep the current activity.
	default: // "done", "idle", "error", ...
		switch sess.Activity {
		case "blocked":
			sess.Activity = "idle"
		case "busy":
			if hcTurnFinished(sess, term.Turn) {
				sess.Activity = "idle"
			}
		}
	}
}

// applyCapturedReply records a captured reply on the stored session (inside a state update).
func applyCapturedReply(cur, captured *state.Session, reply string, turn *int, now time.Time) {
	if reply != cur.LastOutput {
		cur.LastTurnAt = now
		if !cur.TurnStartedAt.IsZero() {
			if dur := now.Sub(cur.TurnStartedAt).Milliseconds(); dur > 0 {
				cur.LastDurationMs = dur
				cur.TotalDurationMs += dur
			}
			cur.TurnStartedAt = time.Time{}
		}
	}
	cur.LastOutput = reply
	cur.Status = "alive"
	cur.Activity = "idle"
	applyCapturedMeta(cur, captured)
	markHCTurnConsumed(cur, turn)
}

type hcCapture struct {
	sess  *state.Session
	reply string
	turn  *int
}

// captureHCSessions reads replies for the given sessions (outside the state lock).
func captureHCSessions(sessions []*state.Session, terms map[string]hcTerminal) ([]hcCapture, []string) {
	var caps []hcCapture
	var capErrs []string
	for _, sess := range sessions {
		cp := *sess
		reply, err := captureHCReply(&cp)
		if err != nil {
			capErrs = append(capErrs, fmt.Sprintf("%s: %v", sess.Name, err))
			continue
		}
		var turn *int
		if t, ok := terms[sess.TerminalID]; ok {
			turn = t.Turn
		}
		caps = append(caps, hcCapture{sess: &cp, reply: reply, turn: turn})
	}
	return caps, capErrs
}

// recordHCCaptures stores captured replies and returns them as turn results.
func recordHCCaptures(caps []hcCapture, capErrs []string) ([]*TurnResult, error) {
	var results []*TurnResult
	now := time.Now()
	err := state.Update(func(st *state.Store) error {
		for _, c := range caps {
			cur, ok := st.Sessions[c.sess.Name]
			if !ok || (c.sess.Generation != "" && cur.Generation != c.sess.Generation) {
				continue
			}
			applyCapturedReply(cur, c.sess, c.reply, c.turn, now)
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

// childScan classifies the caller's live hc children for `wait --any`.
type childScan struct {
	ready        []*state.Session // finished a turn whose reply relay hasn't consumed yet
	pending      []*state.Session // still working (or prompt sent but not started yet)
	newlyBlocked []*state.Session // blocked on a prompt/approval, not reported yet
}

func scanHCChildren(st *state.Store, terms map[string]hcTerminal, callerID string) childScan {
	var scan childScan
	for _, sess := range st.List() {
		if sess.Backend != "hc" || sess.Status == "exited" || sess.TerminalID == "" || !matchesCallerScope(sess, callerID) {
			continue
		}
		term, live := terms[sess.TerminalID]
		if !live {
			continue
		}
		if gen := term.Labels["relay_gen"]; gen != "" && sess.Generation != "" && gen != sess.Generation {
			continue
		}
		switch status := strings.ToLower(strings.TrimSpace(term.Status)); status {
		case "working", "":
			scan.pending = append(scan.pending, sess)
		case "blocked":
			if sess.Activity != "blocked" {
				scan.newlyBlocked = append(scan.newlyBlocked, sess)
			}
		default: // done, idle, error, ...
			if term.Turn == nil {
				// No turn counter: fall back to relay's own busy marker.
				if sess.Activity == "busy" {
					scan.ready = append(scan.ready, sess)
				}
				continue
			}
			switch {
			case *term.Turn > sess.HCTurnBase && *term.Turn > sess.HCTurnConsumed:
				scan.ready = append(scan.ready, sess)
			case *term.Turn <= sess.HCTurnBase && (sess.Activity == "busy" || sess.Activity == "starting"):
				// Prompt sent but hc hasn't reported it working yet.
				scan.pending = append(scan.pending, sess)
			}
		}
	}
	return scan
}

func sessionNames(sessions []*state.Session) []string {
	names := make([]string, 0, len(sessions))
	for _, s := range sessions {
		names = append(names, s.Name)
	}
	return names
}

func markBlocked(sessions []*state.Session) {
	_ = state.Update(func(st *state.Store) error {
		for _, s := range sessions {
			if cur, ok := st.Sessions[s.Name]; ok && cur.Generation == s.Generation {
				cur.Activity = "blocked"
			}
		}
		return nil
	})
}

func isMessageInterrupt(resp *hcWaitResponse) bool {
	return resp != nil && strings.EqualFold(strings.TrimSpace(resp.Reason), "message")
}
