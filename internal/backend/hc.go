package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

type hcRunResponse struct {
	Address string `json:"address"`
	Name    string `json:"name"`
	State   string `json:"state"`
}

type hcWaitResponse struct {
	Ended    *bool            `json:"ended"`
	Reason   string           `json:"reason"`
	Status   string           `json:"status"`
	ExitCode *int             `json:"exit_code"`
	Terminal string           `json:"terminal"`
	Turn     *int             `json:"turn"`
	Children []hcWaitResponse `json:"children"`
	// `hc send --json` reports the pre-send turn at top level and nests its wait result here.
	Started *bool           `json:"started"`
	Wait    *hcWaitResponse `json:"wait"`
}

// ErrStillRunning reports that a wait ran out of time before the turn finished.
var ErrStillRunning = errors.New("still running")

// ErrInterruptedByMessage reports that a children wait ended because someone messaged the caller.
var ErrInterruptedByMessage = errors.New("wait interrupted by a message to this terminal")

func parseHCWaitResponse(raw []byte) (*hcWaitResponse, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var resp hcWaitResponse
	if err := json.Unmarshal(trimmed, &resp); err != nil {
		return nil, false
	}
	return &resp, true
}

// preTrustPath runs an optional `trust-path` helper ONLY when explicitly opted in via RELAY_TRUST_PATH=1.
func preTrustPath(cwd string) {
	if os.Getenv("RELAY_TRUST_PATH") != "1" {
		return
	}
	if _, err := exec.LookPath("trust-path"); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "trust-path", cwd).Run()
}

func applyCapturedMeta(dst, src *state.Session) {
	if src.TranscriptPath != "" && dst.TranscriptPath == "" {
		dst.TranscriptPath = src.TranscriptPath
	}
	if src.SessionID != "" && dst.SessionID == "" {
		dst.SessionID = src.SessionID
	}
	if src.InputTokens > 0 || src.OutputTokens > 0 {
		dst.InputTokens = src.InputTokens
		dst.OutputTokens = src.OutputTokens
	}
	if src.CostUSD > 0 {
		dst.CostUSD = src.CostUSD
	}
}

const defaultHCReadLines = 500

func buildHCCommand(brandCfg config.BrandConfig, opts SpawnOpts, transcriptPath, claudeSessionID string) []string {
	bin := brandCfg.Command
	envPrefix := append([]string{"env"}, relayDepthEnvArgs(opts.nextDepth)...)
	switch opts.Brand {
	case "pi":
		argv := append(envPrefix, bin, "--model", opts.Model)
		if transcriptPath != "" {
			argv = append(argv, "--session", transcriptPath)
		}
		if opts.Effort != "" {
			argv = append(argv, "--thinking", opts.Effort)
		}
		return argv

	case "codex":
		argv := append(envPrefix, bin, "--no-daemon", "-m", opts.Model)
		if opts.Effort != "" {
			argv = append(argv, "-c", fmt.Sprintf("model_reasoning_effort=%q", opts.Effort))
		}
		argv = append(argv, "--approve-for-me")
		return argv

	case "claude":
		argv := append(envPrefix, bin, "--model", opts.Model, "--permission-mode", "acceptEdits")
		if claudeSessionID != "" {
			argv = append(argv, "--session-id", claudeSessionID)
		}
		if opts.Effort != "" {
			argv = append(argv, "--effort", opts.Effort)
		}
		return argv

	case "agy":
		argv := append(envPrefix, bin, "--mode", "accept-edits", "--model", opts.Model)
		if opts.Effort != "" {
			argv = append(argv, "--effort", opts.Effort)
		}
		return argv

	case "opencode":
		modelSpec := opts.Model
		if opts.Effort != "" && !strings.Contains(modelSpec, "#") {
			modelSpec = modelSpec + "#" + opts.Effort
		}
		cfgJSON, _ := json.Marshal(map[string]string{"model": modelSpec})
		argv := append(envPrefix, "OPENCODE_CONFIG_CONTENT="+string(cfgJSON), bin, "--standalone")
		if os.Getenv("RELAY_OPENCODE_AUTO") != "0" {
			argv = append(argv, "--auto")
		}
		return argv

	default:
		return append(envPrefix, bin)
	}
}

// captureHCReply prefers structured JSONL transcripts (pi, claude, codex) for full untruncated replies
// and exact usage stats, falling back to cleaned 500-line terminal screen extraction.
func captureHCReply(sess *state.Session) (string, error) {
	if reply, u, ok := readStructuredReply(sess); ok && strings.TrimSpace(reply) != "" {
		if u.InputTokens > 0 || u.OutputTokens > 0 {
			sess.InputTokens = u.InputTokens
			sess.OutputTokens = u.OutputTokens
		}
		if u.CostUSD > 0 {
			sess.CostUSD = u.CostUSD
		}
		return reply, nil
	}
	screen, err := readHC(sess.TerminalID, defaultHCReadLines)
	if err != nil {
		return "", err
	}
	reply := extractLatestReply(sess.Brand, screen, sess.LastPrompt)
	updatePiFooterStats(sess, screen)
	return reply, nil
}

func spawnHC(ctx context.Context, brandCfg config.BrandConfig, opts SpawnOpts) (res *TurnResult, launched bool, err error) {
	start := time.Now()
	preTrustPath(opts.CWD)

	var transcriptPath string
	var claudeSessionID string
	if opts.Brand == "pi" {
		tp, tpErr := piTranscriptPath(opts.Name, opts.generation)
		if tpErr != nil {
			return nil, false, tpErr
		}
		transcriptPath = tp
	} else if opts.Brand == "claude" {
		claudeSessionID = newUUIDv4()
	}

	parentID := os.Getenv("HC_TERMINAL_ID")
	if opts.NoParent {
		parentID = ""
	}
	cmdArgv := buildHCCommand(brandCfg, opts, transcriptPath, claudeSessionID)
	hcArgs := []string{
		"run", "--bg", "--json",
		"--name", opts.Name,
		"--cwd", opts.CWD,
		"--label", "relay_gen=" + opts.generation,
		"--",
	}
	hcArgs = append(hcArgs, cmdArgv...)

	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "hc", hcArgs...)
	cmd.Env = cleanGitEnv(os.Environ())
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	if runErr := cmd.Run(); runErr != nil {
		if transcriptPath != "" {
			_ = os.Remove(transcriptPath)
		}
		detail := strings.TrimSpace(stderrBuf.String())
		if detail == "" {
			detail = strings.TrimSpace(stdoutBuf.String())
		}
		return nil, false, fmt.Errorf("hc run failed: %w\n%s", runErr, detail)
	}

	var resp hcRunResponse
	if jerr := json.Unmarshal(bytes.TrimSpace(stdoutBuf.Bytes()), &resp); jerr != nil || strings.TrimSpace(resp.Address) == "" {
		if transcriptPath != "" {
			_ = os.Remove(transcriptPath)
		}
		return nil, false, fmt.Errorf("hc run returned invalid JSON (missing terminal address): %s", strings.TrimSpace(stdoutBuf.String()))
	}
	termID := strings.TrimSpace(resp.Address)

	// Child terminal is now live! From here on, never force-delete its worktree on error.
	sess, uerr := state.UpdateGeneration(opts.Name, opts.generation, func(s *state.Session) {
		s.TerminalID = termID
		s.ParentTerminalID = parentID
		s.SessionID = claudeSessionID
		s.TranscriptPath = transcriptPath
		s.Status = "alive"
		s.Activity = "starting"
	})
	if uerr != nil {
		_ = killHC(termID)
		if transcriptPath != "" {
			_ = os.Remove(transcriptPath)
		}
		return nil, true, uerr
	}

	// Wait for the interactive CLI to finish booting to idle (or detect trust prompt).
	if readyErr := waitForStartupReady(termID, opts.Brand); readyErr != nil {
		_, _ = state.UpdateGeneration(opts.Name, opts.generation, func(s *state.Session) {
			s.Activity = "idle"
		})
		return &TurnResult{Session: sess, Running: true}, true, fmt.Errorf("session %s (%s) startup blocked: %w", opts.Name, termID, readyErr)
	}

	// Deliver initial prompt (only increment Turns once accepted by hc send).
	if opts.BG {
		sendRes, sendErr := hcSendText(ctx, termID, opts.Prompt, false, 0)
		if sendErr != nil {
			return &TurnResult{Session: sess, Running: true}, true, sendErr
		}
		updated, _ := state.UpdateGeneration(opts.Name, opts.generation, func(s *state.Session) {
			s.Turns = 1
			s.Activity = "busy"
			s.TurnStartedAt = start
			s.LastPrompt = opts.Prompt
			setHCTurnBase(s, sendRes)
		})
		if updated != nil {
			sess = updated
		}
		return &TurnResult{Session: sess, Running: true}, true, nil
	}

	_, _ = state.UpdateGeneration(opts.Name, opts.generation, func(s *state.Session) {
		s.Activity = "busy"
		s.TurnStartedAt = start
	})

	sendRes, sendErr := hcSendText(ctx, termID, opts.Prompt, true, opts.Timeout)
	if sendErr != nil {
		delivered := errors.Is(sendErr, ErrStillRunning)
		_, _ = state.UpdateGeneration(opts.Name, opts.generation, func(s *state.Session) {
			if delivered {
				// The prompt was delivered and the turn is still running: keep it busy.
				s.Turns = 1
				s.LastPrompt = opts.Prompt
				setHCTurnBase(s, sendRes)
				return
			}
			s.Activity = "idle"
		})
		return &TurnResult{Session: sess, Running: true}, true, fmt.Errorf("session %s (%s): %w", opts.Name, termID, sendErr)
	}

	reply, capErr := captureHCReply(sess)
	if capErr != nil {
		return &TurnResult{Session: sess, Running: true}, true, capErr
	}
	dur := time.Since(start).Milliseconds()
	updated, saveErr := state.UpdateGeneration(opts.Name, opts.generation, func(s *state.Session) {
		s.Turns = 1
		s.LastOutput = reply
		s.LastTurnAt = time.Now()
		s.TurnStartedAt = time.Time{}
		s.LastDurationMs = dur
		s.TotalDurationMs += dur
		s.Activity = "idle"
		applyCapturedMeta(s, sess)
		setHCTurnBase(s, sendRes)
		markHCTurnConsumed(s, sendRes.DoneTurn)
	})
	if saveErr != nil {
		return &TurnResult{Session: sess, Output: reply, Running: true}, true, saveErr
	}

	return &TurnResult{
		Session: updated,
		Output:  reply,
	}, true, nil
}

func sendHC(ctx context.Context, sess *state.Session, opts SendOpts) (*TurnResult, error) {
	start := time.Now()
	gen := sess.Generation

	if opts.BG {
		sendRes, err := hcSendText(ctx, sess.TerminalID, opts.Prompt, false, 0)
		if err != nil {
			return nil, err
		}
		updated, uerr := state.UpdateGeneration(sess.Name, gen, func(s *state.Session) {
			s.Turns++
			s.Activity = "busy"
			s.TurnStartedAt = start
			s.LastPrompt = opts.Prompt
			s.Status = "alive"
			setHCTurnBase(s, sendRes)
		})
		if uerr != nil {
			return &TurnResult{Session: sess, Running: true}, uerr
		}
		return &TurnResult{Session: updated, Running: true}, nil
	}

	// Mark busy before blocking on wait, without mutating Turns/LastPrompt until send succeeds.
	if _, err := state.UpdateGeneration(sess.Name, gen, func(s *state.Session) {
		s.Activity = "busy"
		s.TurnStartedAt = start
	}); err != nil {
		return nil, err
	}

	sendRes, err := hcSendText(ctx, sess.TerminalID, opts.Prompt, true, opts.Timeout)
	if err != nil {
		delivered := errors.Is(err, ErrStillRunning)
		_, _ = state.UpdateGeneration(sess.Name, gen, func(s *state.Session) {
			if delivered {
				// The prompt was delivered and the turn is still running: keep it busy.
				s.Turns++
				s.LastPrompt = opts.Prompt
				setHCTurnBase(s, sendRes)
				return
			}
			s.Activity = "idle"
		})
		return &TurnResult{Session: sess, Running: true}, err
	}

	// Refresh prompt on local copy before capturing fallback screen reply.
	sess.LastPrompt = opts.Prompt
	reply, err := captureHCReply(sess)
	if err != nil {
		return &TurnResult{Session: sess}, err
	}
	dur := time.Since(start).Milliseconds()
	updated, uerr := state.UpdateGeneration(sess.Name, gen, func(s *state.Session) {
		s.Turns++
		s.LastPrompt = opts.Prompt
		s.LastOutput = reply
		s.LastTurnAt = time.Now()
		s.TurnStartedAt = time.Time{}
		s.LastDurationMs = dur
		s.TotalDurationMs += dur
		s.Status = "alive"
		s.Activity = "idle"
		applyCapturedMeta(s, sess)
		setHCTurnBase(s, sendRes)
		markHCTurnConsumed(s, sendRes.DoneTurn)
	})
	if uerr != nil {
		return &TurnResult{Session: sess, Output: reply}, uerr
	}

	return &TurnResult{
		Session: updated,
		Output:  reply,
	}, nil
}

// waitForStartupReady waits until an interactive agent has finished booting within a single deadline.
// Trust prompts are only auto-accepted when RELAY_AUTO_TRUST=1; otherwise returns a clear error.
func waitForStartupReady(termID, brand string) error {
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		remaining := int(time.Until(deadline).Seconds())
		if remaining < 1 {
			remaining = 1
		}
		if remaining > 10 {
			remaining = 10
		}
		_ = waitHCAllowIdle(termID, remaining)
		hasTrust, accepted := inspectTrustPrompt(termID, brand)
		if hasTrust {
			if !accepted {
				return fmt.Errorf("agent is waiting on a workspace trust prompt; run `relay attach` to approve or set RELAY_AUTO_TRUST=1")
			}
			time.Sleep(300 * time.Millisecond)
			continue
		}
		screen, err := readHC(termID, 40)
		if err == nil && strings.TrimSpace(screen) != "" {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for %s to start", brand)
}

func validateHCWaitJSON(raw []byte) error {
	resp, ok := parseHCWaitResponse(raw)
	if !ok {
		return nil
	}
	return validateHCWait(resp)
}

func validateHCWait(resp *hcWaitResponse) error {
	if resp == nil {
		return nil
	}
	if resp.Wait != nil {
		resp = resp.Wait
	}
	reason := strings.ToLower(strings.TrimSpace(resp.Reason))
	status := strings.ToLower(strings.TrimSpace(resp.Status))
	if reason == "timeout" || (resp.Ended != nil && !*resp.Ended) {
		return fmt.Errorf("turn did not finish (reason=%q, status=%q); %w — inspect with `relay read` or `relay wait`", resp.Reason, resp.Status, ErrStillRunning)
	}
	if status == "blocked" {
		return fmt.Errorf("agent is blocked on a prompt/approval (attach with `relay attach` or inspect with `relay read`)")
	}
	if reason == "error" || status == "error" {
		return fmt.Errorf("agent reported an error status")
	}
	if reason == "exit" && resp.ExitCode != nil && *resp.ExitCode != 0 {
		return fmt.Errorf("agent exited with code %d", *resp.ExitCode)
	}
	return nil
}

// hcSendResult carries the hc turn counters reported by `hc send --json`.
type hcSendResult struct {
	BaseTurn *int // completed turns before this prompt
	DoneTurn *int // completed turns after waiting (only with wait)
}

func hcSendText(parent context.Context, termID, text string, wait bool, timeout int) (*hcSendResult, error) {
	args := []string{"send", "--json"}
	if wait {
		args = append(args, "--wait")
		if timeout > 0 {
			args = append(args, "--timeout", strconv.Itoa(timeout))
		}
	}
	args = append(args, "--", termID, text)

	var ctx context.Context
	var cancel context.CancelFunc
	if wait && timeout > 0 {
		ctx, cancel = context.WithTimeout(parent, time.Duration(timeout+15)*time.Second)
	} else {
		ctx, cancel = context.WithTimeout(parent, 30*time.Second)
	}
	defer cancel()

	cmd := exec.CommandContext(ctx, "hc", args...)
	cmd.WaitDelay = 2 * time.Second
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	if err := cmd.Run(); err != nil {
		if perr := parent.Err(); perr != nil {
			// Cancelled by the caller: best-effort interrupt so the terminal stops its turn cleanly.
			interruptHC(termID)
			return nil, perr
		}
		detail := strings.TrimSpace(stderrBuf.String())
		if detail == "" {
			detail = strings.TrimSpace(stdoutBuf.String())
		}
		return nil, fmt.Errorf("hc send failed: %w\n%s", err, detail)
	}
	res := &hcSendResult{}
	resp, ok := parseHCWaitResponse(stdoutBuf.Bytes())
	if ok {
		res.BaseTurn = resp.Turn
		if resp.Wait != nil {
			res.DoneTurn = resp.Wait.Turn
		}
	}
	if wait && ok {
		if err := validateHCWait(resp); err != nil {
			return res, err
		}
	}
	return res, nil
}

// interruptHC best-effort stops the current turn of a terminal (escape, then ctrl+c).
func interruptHC(termID string) {
	if termID == "" {
		return
	}
	for _, key := range []string{"escape", "ctrl+c"} {
		kctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = exec.CommandContext(kctx, "hc", "keys", termID, key).Run()
		cancel()
	}
}

func waitHCAllowIdle(termID string, timeout int) error {
	args := []string{"wait", "--json", termID}
	if timeout > 0 {
		args = append(args, "--timeout", strconv.Itoa(timeout))
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout+10)*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "hc", args...).Run()
}

// runHCWait runs one bounded `hc wait` call. A timeout is returned as an error wrapping
// ErrStillRunning (with the parsed response) so callers can loop.
func runHCWait(args []string, timeout int) (*hcWaitResponse, error) {
	if timeout <= 0 {
		timeout = hcWaitChunkSecs
	}
	full := append(append([]string{}, args...), "--timeout", strconv.Itoa(timeout))
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout+15)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "hc", full...)
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	runErr := cmd.Run()
	resp, ok := parseHCWaitResponse(stdoutBuf.Bytes())
	if runErr != nil {
		if ok {
			if verr := validateHCWait(resp); errors.Is(verr, ErrStillRunning) {
				return resp, verr
			}
		}
		detail := strings.TrimSpace(stderrBuf.String())
		if detail == "" {
			detail = strings.TrimSpace(stdoutBuf.String())
		}
		return resp, fmt.Errorf("hc %s failed: %w\n%s", strings.Join(args, " "), runErr, detail)
	}
	if !ok {
		return &hcWaitResponse{}, nil
	}
	return resp, validateHCWait(resp)
}

func waitHC(termID string, timeout int) (*hcWaitResponse, error) {
	return runHCWait([]string{"wait", "--json", termID}, timeout)
}

func readHC(termID string, lines int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "hc", "read", "--lines", strconv.Itoa(lines), termID).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("hc read failed: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	return cleanScreenOutput(string(out)), nil
}

func killHC(termID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "hc", "kill", termID).CombinedOutput()
	if err != nil {
		msg := strings.ToLower(string(out))
		// Match only documented not-found / finished states (not arbitrary substrings like "already").
		if strings.Contains(msg, "not found") || strings.Contains(msg, "already finished") || strings.Contains(msg, "no such terminal") {
			_ = exec.CommandContext(ctx, "hc", "rm", termID).Run()
			return nil
		}
		return fmt.Errorf("hc kill failed: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	_ = exec.CommandContext(ctx, "hc", "rm", termID).Run()
	return nil
}

// inspectTrustPrompt checks for a workspace trust dialog. It only sends keys when RELAY_AUTO_TRUST=1.
func inspectTrustPrompt(termID, brand string) (detected bool, accepted bool) {
	screen, err := readHC(termID, 40)
	if err != nil {
		return false, false
	}
	low := strings.ToLower(screen)
	if !strings.Contains(low, "trust this folder") && !strings.Contains(low, "trust and continue") && !strings.Contains(low, "do you trust") {
		return false, false
	}
	if os.Getenv("RELAY_AUTO_TRUST") != "1" {
		return true, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	switch brand {
	case "claude":
		if strings.Contains(low, "1. yes") {
			_ = exec.CommandContext(ctx, "hc", "keys", termID, "enter").Run()
		} else {
			_ = exec.CommandContext(ctx, "hc", "keys", termID, "down", "enter").Run()
		}
	default:
		_ = exec.CommandContext(ctx, "hc", "keys", termID, "enter").Run()
	}
	return true, true
}

// cleanScreenOutput collapses excessive blank lines from full-height TUI terminal snapshots
// while preserving incomplete-history notices.
func cleanScreenOutput(raw string) string {
	lines := strings.Split(raw, "\n")
	var out []string
	blankRun := 0
	for _, line := range lines {
		trimmed := strings.TrimRight(line, " \t\r")
		if trimmed == "" {
			blankRun++
			if blankRun <= 1 {
				out = append(out, "")
			}
			continue
		}
		blankRun = 0
		out = append(out, trimmed)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// extractLatestReply isolates the assistant's reply to the most recent prompt,
// stripping TUI headers, previous turns, input boxes, and status footers.
// Falls back to the cleaned screen if extraction yields nothing.
func extractLatestReply(brand, screen, prompt string) string {
	lines := strings.Split(screen, "\n")

	// 1. Locate the end of the most recent sent prompt.
	startIdx := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], "<hc from=") && strings.Contains(lines[i], "</hc>") {
			startIdx = i + 1
			break
		}
		if strings.Contains(lines[i], "</hc>") {
			startIdx = i + 1
			break
		}
	}
	if startIdx == -1 && prompt != "" {
		needle := strings.TrimSpace(prompt)
		if idx := strings.IndexByte(needle, '\n'); idx >= 0 {
			needle = needle[:idx]
		}
		if len(needle) > 48 {
			needle = needle[:48]
		}
		for i := len(lines) - 1; i >= 0; i-- {
			if strings.Contains(lines[i], needle) {
				startIdx = i + 1
				break
			}
		}
	}
	if startIdx < 0 || startIdx >= len(lines) {
		return screen
	}

	tail := lines[startIdx:]

	// 2. Cut off trailing TUI chrome (composer box, dividers, status footers).
	var kept []string
	for _, line := range tail {
		if brand == "opencode" {
			line = stripOpenCodeSidebar(line)
		}
		t := strings.TrimSpace(line)
		if isFooterBoundary(brand, t) {
			break
		}
		if len(kept) == 0 && (t == "" || (brand == "opencode" && t == "┃")) {
			continue
		}
		if brand == "claude" && len(kept) == 0 && strings.HasPrefix(t, "⏺ ") {
			line = strings.TrimPrefix(t, "⏺ ")
		}
		kept = append(kept, strings.TrimRight(line, " \t\r"))
	}

	res := cleanScreenOutput(strings.Join(kept, "\n"))
	if res == "" {
		return screen
	}
	return res
}

// stripOpenCodeSidebar removes OpenCode's right-hand sidebar text separated by very wide whitespace.
func stripOpenCodeSidebar(line string) string {
	trimmedLeft := strings.TrimLeft(line, " ")
	if len(line)-len(trimmedLeft) >= 40 {
		return ""
	}
	if idx := strings.Index(line, "                    "); idx >= 0 {
		if strings.TrimSpace(line[:idx]) != "" {
			return strings.TrimRight(line[:idx], " \t\r")
		}
	}
	return line
}

func isFooterBoundary(brand, trimmed string) bool {
	if isDividerLine(trimmed) {
		return true
	}
	low := strings.ToLower(trimmed)
	switch brand {
	case "codex":
		if strings.HasPrefix(trimmed, "Worked for ") ||
			strings.HasPrefix(trimmed, "› Ask Codex") ||
			strings.HasPrefix(trimmed, "← for agents") ||
			strings.Contains(low, "5h limit:") {
			return true
		}
	case "pi":
		if strings.Contains(trimmed, "↑") && strings.Contains(trimmed, "↓") && piCostRe.MatchString(trimmed) {
			return true
		}
	case "claude":
		if strings.HasPrefix(trimmed, "❯") ||
			strings.Contains(low, "? for shortcuts") ||
			strings.Contains(low, "· /effort") ||
			isClaudeElapsedLine(trimmed) {
			return true
		}
	case "agy":
		if strings.HasPrefix(trimmed, "❯") || strings.HasPrefix(trimmed, "› ") || strings.Contains(low, "esc to interrupt") {
			return true
		}
	case "opencode":
		if strings.HasPrefix(trimmed, "╹▀") ||
			(strings.Contains(low, "tok/s") && strings.Contains(low, "ttft")) ||
			strings.HasPrefix(trimmed, "Build · ") ||
			strings.HasPrefix(trimmed, "Plan · ") ||
			strings.HasPrefix(trimmed, "┃  Build ") ||
			strings.HasPrefix(trimmed, "┃  Plan ") ||
			strings.Contains(low, "ctrl+p commands") ||
			strings.Contains(low, "tab switch") {
			return true
		}
	}
	return false
}

func isClaudeElapsedLine(trimmed string) bool {
	for _, prefix := range []string{"✻ ", "✶ ", "✳ ", "✽ ", "✢ ", "· "} {
		if strings.HasPrefix(trimmed, prefix) && strings.Contains(trimmed, " for ") {
			return true
		}
	}
	return false
}

func isDividerLine(s string) bool {
	runes := []rune(s)
	if len(runes) < 30 {
		return false
	}
	for _, r := range runes {
		switch r {
		case '─', '━', '═', '╌', '┄':
		default:
			return false
		}
	}
	return true
}

var (
	piInTokRe  = regexp.MustCompile(`↑([0-9]+(?:\.[0-9]+)?)([kKmM]?)`)
	piOutTokRe = regexp.MustCompile(`↓([0-9]+(?:\.[0-9]+)?)([kKmM]?)`)
	piCostRe   = regexp.MustCompile(`\$([0-9]+(?:\.[0-9]+)?)`)
)

func parseCompactInt(numStr, suffix string) int {
	v, err := strconv.ParseFloat(numStr, 64)
	if err != nil {
		return 0
	}
	switch strings.ToLower(suffix) {
	case "k":
		v *= 1000
	case "m":
		v *= 1000000
	}
	return int(v + 0.5)
}

func parsePiFooterStats(screen string) (inTok, outTok int, cost float64, ok bool) {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		inM := piInTokRe.FindStringSubmatch(line)
		outM := piOutTokRe.FindStringSubmatch(line)
		if len(inM) == 3 && len(outM) == 3 {
			inTok = parseCompactInt(inM[1], inM[2])
			outTok = parseCompactInt(outM[1], outM[2])
			if cm := piCostRe.FindStringSubmatch(line); len(cm) == 2 {
				cost, _ = strconv.ParseFloat(cm[1], 64)
			}
			return inTok, outTok, cost, true
		}
	}
	return 0, 0, 0, false
}

func updatePiFooterStats(sess *state.Session, screen string) {
	if sess == nil || sess.Brand != "pi" {
		return
	}
	if inTok, outTok, cost, ok := parsePiFooterStats(screen); ok {
		sess.InputTokens = inTok
		sess.OutputTokens = outTok
		sess.CostUSD = cost
	}
}
