package backend

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"relay/internal/config"
	"relay/internal/state"
)

type hcRunResponse struct {
	Address string `json:"address"`
	Name    string `json:"name"`
	State   string `json:"state"`
}

func preTrustPath(cwd string) {
	if _, err := exec.LookPath("trust-path"); err != nil {
		return
	}
	_ = exec.Command("trust-path", cwd).Run()
}

func buildHCCommand(brandCfg config.BrandConfig, opts SpawnOpts) []string {
	bin := brandCfg.Command
	switch opts.Brand {
	case "pi":
		argv := []string{bin, "--model", opts.Model}
		if opts.Effort != "" {
			argv = append(argv, "--thinking", opts.Effort)
		}
		return argv

	case "codex":
		argv := []string{bin, "--no-daemon", "-m", opts.Model}
		if opts.Effort != "" {
			argv = append(argv, "-c", fmt.Sprintf("model_reasoning_effort=%q", opts.Effort))
		}
		argv = append(argv, "--approve-for-me")
		return argv

	case "claude":
		argv := []string{bin, "--model", opts.Model}
		if opts.Effort != "" {
			argv = append(argv, "--effort", opts.Effort)
		}
		return argv

	case "agy":
		argv := []string{bin, "--model", opts.Model}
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
			"OPENCODE_CONFIG_CONTENT=" + string(cfgJSON),
			bin,
			"--standalone",
			"--auto",
		}

	default:
		return []string{bin}
	}
}

func spawnHC(brandCfg config.BrandConfig, opts SpawnOpts) (*TurnResult, error) {
	preTrustPath(opts.CWD)

	cmdArgv := buildHCCommand(brandCfg, opts)
	hcArgs := []string{
		"run", "--bg", "--json",
		"--name", opts.Name,
		"--cwd", opts.CWD,
		"--",
	}
	hcArgs = append(hcArgs, cmdArgv...)

	out, err := exec.Command("hc", hcArgs...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("hc run failed: %w\n%s", err, strings.TrimSpace(string(out)))
	}

	var resp hcRunResponse
	_ = json.Unmarshal(out, &resp)
	termID := resp.Address
	if termID == "" {
		termID = opts.Name
	}

	now := time.Now()
	sess := &state.Session{
		Name:       opts.Name,
		Brand:      opts.Brand,
		Model:      opts.Model,
		Effort:     opts.Effort,
		Backend:    "hc",
		CWD:        opts.CWD,
		TerminalID: termID,
		Turns:      1,
		CreatedAt:  now,
		LastTurnAt: now,
	}
	if err := state.Put(sess); err != nil {
		return nil, err
	}

	// Wait for the interactive CLI to finish booting to idle (or trust prompt).
	waitForStartupReady(termID, opts.Brand)

	if opts.BG {
		if err := hcSendText(termID, opts.Prompt, false, 0); err != nil {
			return &TurnResult{Session: sess}, err
		}
		return &TurnResult{Session: sess, Running: true}, nil
	}

	// Send the initial prompt and wait specifically for the turn this send starts.
	if err := hcSendText(termID, opts.Prompt, true, opts.Timeout); err != nil {
		return &TurnResult{Session: sess, Running: true}, err
	}

	screen, err := readHC(termID, 120)
	if err != nil {
		return &TurnResult{Session: sess}, err
	}
	reply := extractLatestReply(opts.Brand, screen, opts.Prompt)
	sess.LastOutput = reply
	sess.LastTurnAt = time.Now()
	_ = state.Put(sess)

	return &TurnResult{
		Session: sess,
		Output:  reply,
	}, nil
}

func sendHC(sess *state.Session, opts SendOpts) (*TurnResult, error) {
	sess.Turns++
	sess.LastTurnAt = time.Now()
	_ = state.Put(sess)

	if opts.BG {
		if err := hcSendText(sess.TerminalID, opts.Prompt, false, 0); err != nil {
			return nil, err
		}
		return &TurnResult{Session: sess, Running: true}, nil
	}

	if err := hcSendText(sess.TerminalID, opts.Prompt, true, opts.Timeout); err != nil {
		return &TurnResult{Session: sess, Running: true}, err
	}

	screen, err := readHC(sess.TerminalID, 120)
	if err != nil {
		return &TurnResult{Session: sess}, err
	}
	reply := extractLatestReply(sess.Brand, screen, opts.Prompt)
	sess.LastOutput = reply
	sess.LastTurnAt = time.Now()
	_ = state.Put(sess)

	return &TurnResult{
		Session: sess,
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
	args = append(args, termID, text)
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
		return fmt.Errorf("hc kill failed: %w\n%s", err, strings.TrimSpace(string(out)))
	}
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
		t := strings.TrimSpace(line)
		if isFooterBoundary(brand, t) {
			break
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
		if strings.Contains(trimmed, "(sub)") && strings.Contains(trimmed, "$0.") {
			return true
		}
	case "claude":
		if strings.HasPrefix(trimmed, "❯") || strings.Contains(low, "? for shortcuts") {
			return true
		}
	case "agy":
		if strings.HasPrefix(trimmed, "❯") || strings.HasPrefix(trimmed, "› ") || strings.Contains(low, "esc to interrupt") {
			return true
		}
	case "opencode":
		if strings.Contains(low, "ctrl+p commands") || strings.Contains(low, "tab switch") {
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
