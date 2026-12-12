package backend

import (
	"encoding/json"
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

// preTrustPath runs an optional `trust-path` helper ONLY when explicitly opted in via RELAY_TRUST_PATH=1.
func preTrustPath(cwd string) {
	if os.Getenv("RELAY_TRUST_PATH") != "1" {
		return
	}
	if _, err := exec.LookPath("trust-path"); err != nil {
		return
	}
	_ = exec.Command("trust-path", cwd).Run()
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
	depthEnv := fmt.Sprintf("RELAY_DEPTH=%d", opts.nextDepth)
	switch opts.Brand {
	case "pi":
		argv := []string{"env", depthEnv, bin, "--model", opts.Model}
		if transcriptPath != "" {
			argv = append(argv, "--session", transcriptPath)
		}
		if opts.Effort != "" {
			argv = append(argv, "--thinking", opts.Effort)
		}
		return argv

	case "codex":
		argv := []string{"env", depthEnv, bin, "--no-daemon", "-m", opts.Model}
		if opts.Effort != "" {
			argv = append(argv, "-c", fmt.Sprintf("model_reasoning_effort=%q", opts.Effort))
		}
		argv = append(argv, "--approve-for-me")
		return argv

	case "claude":
		argv := []string{"env", depthEnv, bin, "--model", opts.Model, "--permission-mode", "acceptEdits"}
		if claudeSessionID != "" {
			argv = append(argv, "--session-id", claudeSessionID)
		}
		if opts.Effort != "" {
			argv = append(argv, "--effort", opts.Effort)
		}
		return argv

	case "agy":
		argv := []string{"env", depthEnv, bin, "--mode", "accept-edits", "--model", opts.Model}
		if opts.Effort != "" {
			argv = append(argv, "--effort", opts.Effort)
		}
		return argv

	case "opencode":
		// OpenCode uses OPENCODE_CONFIG_CONTENT for model selection in interactive mode.
		modelSpec := opts.Model
		if opts.Effort != "" && !strings.Contains(modelSpec, "#") {
			modelSpec = modelSpec + "#" + opts.Effort
		}
		cfgJSON, _ := json.Marshal(map[string]string{"model": modelSpec})
		return []string{
			"env",
			depthEnv,
			"OPENCODE_CONFIG_CONTENT=" + string(cfgJSON),
			bin,
			"--standalone",
			"--auto",
		}

	default:
		return []string{"env", depthEnv, bin}
	}
}

// captureHCReply prefers structured JSONL transcripts (pi, claude) for full untruncated replies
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

func spawnHC(brandCfg config.BrandConfig, opts SpawnOpts) (*TurnResult, error) {
	start := time.Now()
	preTrustPath(opts.CWD)

	var transcriptPath string
	var claudeSessionID string
	if opts.Brand == "pi" {
		transcriptPath = piTranscriptPath(opts.Name)
		// Ensure we never silently resume a leftover transcript from a previous session.
		if transcriptPath != "" {
			_ = os.Remove(transcriptPath)
		}
	} else if opts.Brand == "claude" {
		claudeSessionID = newUUIDv4()
	}

	parentID := os.Getenv("HC_TERMINAL_ID")
	cmdArgv := buildHCCommand(brandCfg, opts, transcriptPath, claudeSessionID)
	hcArgs := []string{
		"run", "--bg", "--json",
		"--name", opts.Name,
		"--cwd", opts.CWD,
		"--",
	}
	hcArgs = append(hcArgs, cmdArgv...)

	out, err := exec.Command("hc", hcArgs...).CombinedOutput()
	if err != nil {
		if transcriptPath != "" {
			_ = os.Remove(transcriptPath)
		}
		return nil, fmt.Errorf("hc run failed: %w\n%s", err, strings.TrimSpace(string(out)))
	}

	var resp hcRunResponse
	_ = json.Unmarshal(out, &resp)
	termID := resp.Address
	if termID == "" {
		termID = opts.Name
	}

	sess, err := state.UpdateExisting(opts.Name, func(s *state.Session) {
		s.TerminalID = termID
		s.ParentTerminalID = parentID
		s.SessionID = claudeSessionID
		s.TranscriptPath = transcriptPath
		s.Status = "alive"
	})
	if err != nil {
		_ = killHC(termID)
		if transcriptPath != "" {
			_ = os.Remove(transcriptPath)
		}
		return nil, err
	}

	// Wait for the interactive CLI to finish booting to idle (or trust prompt).
	waitForStartupReady(termID, opts.Brand)

	if opts.BG {
		if err := hcSendText(termID, opts.Prompt, false, 0); err != nil {
			return &TurnResult{Session: sess, Running: true}, err
		}
		return &TurnResult{Session: sess, Running: true}, nil
	}

	// Send the initial prompt and wait specifically for the turn this send starts.
	if err := hcSendText(termID, opts.Prompt, true, opts.Timeout); err != nil {
		return &TurnResult{Session: sess, Running: true}, err
	}

	reply, err := captureHCReply(sess)
	if err != nil {
		return &TurnResult{Session: sess, Running: true}, err
	}
	dur := time.Since(start).Milliseconds()
	updated, uerr := state.UpdateExisting(opts.Name, func(s *state.Session) {
		s.LastOutput = reply
		s.LastTurnAt = time.Now()
		s.LastDurationMs = dur
		s.TotalDurationMs += dur
		applyCapturedMeta(s, sess)
	})
	if uerr != nil {
		return &TurnResult{Session: sess, Output: reply}, uerr
	}

	return &TurnResult{
		Session: updated,
		Output:  reply,
	}, nil
}

func sendHC(sess *state.Session, opts SendOpts) (*TurnResult, error) {
	start := time.Now()
	sess, err := state.UpdateExisting(sess.Name, func(s *state.Session) {
		s.Turns++
		s.LastTurnAt = time.Now()
		s.LastPrompt = opts.Prompt
		s.Status = "alive"
	})
	if err != nil {
		return nil, err
	}

	if opts.BG {
		if err := hcSendText(sess.TerminalID, opts.Prompt, false, 0); err != nil {
			return nil, err
		}
		return &TurnResult{Session: sess, Running: true}, nil
	}

	if err := hcSendText(sess.TerminalID, opts.Prompt, true, opts.Timeout); err != nil {
		return &TurnResult{Session: sess, Running: true}, err
	}

	reply, err := captureHCReply(sess)
	if err != nil {
		return &TurnResult{Session: sess}, err
	}
	dur := time.Since(start).Milliseconds()
	updated, uerr := state.UpdateExisting(sess.Name, func(s *state.Session) {
		s.LastOutput = reply
		s.LastTurnAt = time.Now()
		s.LastDurationMs = dur
		s.TotalDurationMs += dur
		applyCapturedMeta(s, sess)
	})
	if uerr != nil {
		return &TurnResult{Session: sess, Output: reply}, uerr
	}

	return &TurnResult{
		Session: updated,
		Output:  reply,
	}, nil
}

// waitForStartupReady waits until an interactive agent has finished booting and accepted any trust prompt.
func waitForStartupReady(termID, brand string) {
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		_ = waitHC(termID, 15)
		if handleTrustPromptIfPresent(termID, brand) {
			time.Sleep(300 * time.Millisecond)
			continue
		}
		screen, err := readHC(termID, 40)
		if err == nil && strings.TrimSpace(screen) != "" {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func hcSendText(termID, text string, wait bool, timeout int) error {
	args := []string{"send"}
	if wait {
		args = append(args, "--wait")
		if timeout > 0 {
			args = append(args, "--timeout", strconv.Itoa(timeout))
		}
	}
	args = append(args, "--", termID, text)
	out, err := exec.Command("hc", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("hc send failed: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func waitHC(termID string, timeout int) error {
	args := []string{"wait", termID}
	if timeout > 0 {
		args = append(args, "--timeout", strconv.Itoa(timeout))
	}
	out, err := exec.Command("hc", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("hc wait failed: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func readHC(termID string, lines int) (string, error) {
	out, err := exec.Command("hc", "read", "--lines", strconv.Itoa(lines), termID).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("hc read failed: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	return cleanScreenOutput(string(out)), nil
}

func killHC(termID string) error {
	out, err := exec.Command("hc", "kill", termID).CombinedOutput()
	if err != nil {
		msg := strings.ToLower(string(out))
		// Treat already-exited / not-found terminals as cleaned up.
		if strings.Contains(msg, "not found") || strings.Contains(msg, "finished") || strings.Contains(msg, "already") {
			_ = exec.Command("hc", "rm", termID).Run()
			return nil
		}
		return fmt.Errorf("hc kill failed: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	_ = exec.Command("hc", "rm", termID).Run()
	return nil
}

// handleTrustPromptIfPresent detects and accepts workspace trust prompts in interactive CLIs.
func handleTrustPromptIfPresent(termID, brand string) bool {
	screen, err := readHC(termID, 40)
	if err != nil {
		return false
	}
	low := strings.ToLower(screen)
	if !strings.Contains(low, "trust this folder") && !strings.Contains(low, "trust and continue") && !strings.Contains(low, "do you trust") {
		return false
	}
	switch brand {
	case "claude":
		// Claude Code often has "Yes, I trust this folder" as option 1 or 2; check text.
		if strings.Contains(low, "1. yes") {
			_ = exec.Command("hc", "keys", termID, "enter").Run()
		} else {
			_ = exec.Command("hc", "keys", termID, "down", "enter").Run()
		}
	default:
		_ = exec.Command("hc", "keys", termID, "enter").Run()
	}
	return true
}

// cleanScreenOutput collapses excessive blank lines from full-height TUI terminal snapshots.
func cleanScreenOutput(raw string) string {
	lines := strings.Split(raw, "\n")
	var out []string
	blankRun := 0
	for _, line := range lines {
		trimmed := strings.TrimRight(line, " \t\r")
		if trimmed == "[hc] incomplete: older output may be missing" {
			continue
		}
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

	// Trim leading/trailing blank lines and collapse multi-blank runs.
	res := cleanScreenOutput(strings.Join(kept, "\n"))
	if res == "" {
		return screen
	}
	return res
}

// stripOpenCodeSidebar removes OpenCode's right-hand sidebar text separated by wide whitespace.
func stripOpenCodeSidebar(line string) string {
	// Lines that are purely far-right sidebar content (40+ leading spaces).
	trimmedLeft := strings.TrimLeft(line, " ")
	if len(line)-len(trimmedLeft) >= 40 {
		return ""
	}
	// Strip right-hand column after 12+ consecutive spaces.
	if idx := strings.Index(line, "            "); idx >= 0 {
		// Only strip if there's non-space content before the gap (avoid nuking indentation).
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
			strings.Contains(low, "tok/s") ||
			strings.Contains(low, "ttft") ||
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
	if len(s) < 20 {
		return false
	}
	runes := []rune(s)
	if len(runes) < 20 {
		return false
	}
	for _, r := range runes {
		switch r {
		case '─', '━', '═', '╌', '┄', '-':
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

func parseCompactTokenCount(numStr, suffix string) int {
	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil {
		return 0
	}
	switch strings.ToLower(suffix) {
	case "k":
		val *= 1000
	case "m":
		val *= 1000000
	}
	return int(val + 0.5)
}

// parsePiFooterStats extracts cumulative input/output tokens and cost from a Pi TUI footer line
// (e.g. "↑8 ↓44 R11k W117 CH99.5% $0.001 (sub) ...").
func parsePiFooterStats(screen string) (inTok, outTok int, costUSD float64, ok bool) {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		mIn := piInTokRe.FindStringSubmatch(line)
		mOut := piOutTokRe.FindStringSubmatch(line)
		if mIn == nil || mOut == nil {
			continue
		}
		inTok = parseCompactTokenCount(mIn[1], mIn[2])
		outTok = parseCompactTokenCount(mOut[1], mOut[2])
		if mCost := piCostRe.FindStringSubmatch(line); mCost != nil {
			if c, err := strconv.ParseFloat(mCost[1], 64); err == nil {
				costUSD = c
			}
		}
		return inTok, outTok, costUSD, true
	}
	return 0, 0, 0, false
}

func updatePiFooterStats(sess *state.Session, screen string) {
	if sess == nil || sess.Brand != "pi" {
		return
	}
	inTok, outTok, costUSD, ok := parsePiFooterStats(screen)
	if !ok {
		return
	}
	if inTok > 0 {
		sess.InputTokens = inTok
	}
	if outTok > 0 {
		sess.OutputTokens = outTok
	}
	if costUSD > 0 {
		sess.CostUSD = costUSD
	}
}
