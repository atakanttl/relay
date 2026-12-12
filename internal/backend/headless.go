package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

type turnUsage struct {
	InputTokens  int
	OutputTokens int
	CostUSD      float64
}

func spawnHeadless(brandCfg config.BrandConfig, opts SpawnOpts) (*TurnResult, error) {
	start := time.Now()
	sessionID, text, usage, err := runHeadlessTurn(brandCfg, opts.Brand, opts.Model, opts.Effort, opts.CWD, "", opts.Prompt, opts.Timeout, opts.nextDepth)
	if err != nil {
		return nil, err
	}
	dur := time.Since(start).Milliseconds()

	updated, uerr := state.UpdateExisting(opts.Name, func(s *state.Session) {
		s.SessionID = sessionID
		s.LastTurnAt = time.Now()
		s.LastOutput = text
		s.LastDurationMs = dur
		s.TotalDurationMs = dur
		s.InputTokens = usage.InputTokens
		s.OutputTokens = usage.OutputTokens
		s.CostUSD = usage.CostUSD
	})
	if uerr != nil {
		return nil, uerr
	}

	return &TurnResult{
		Session: updated,
		Output:  text,
	}, nil
}

func sendHeadless(brandCfg config.BrandConfig, sess *state.Session, opts SendOpts) (*TurnResult, error) {
	if sess.SessionID == "" {
		return nil, fmt.Errorf("session %q has no stored headless session ID to resume", sess.Name)
	}
	nextDepth, _ := checkAndNextRelayDepth()
	if nextDepth <= 0 {
		nextDepth = 1
	}
	start := time.Now()
	sessionID, text, usage, err := runHeadlessTurn(brandCfg, sess.Brand, sess.Model, sess.Effort, sess.CWD, sess.SessionID, opts.Prompt, opts.Timeout, nextDepth)
	if err != nil {
		return nil, err
	}
	dur := time.Since(start).Milliseconds()

	updated, uerr := state.UpdateExisting(sess.Name, func(s *state.Session) {
		if sessionID != "" {
			s.SessionID = sessionID
		}
		s.Turns++
		s.Status = "alive"
		s.LastTurnAt = time.Now()
		s.LastPrompt = opts.Prompt
		s.LastOutput = text
		s.LastDurationMs = dur
		s.TotalDurationMs += dur
		s.InputTokens += usage.InputTokens
		s.OutputTokens += usage.OutputTokens
		s.CostUSD += usage.CostUSD
	})
	if uerr != nil {
		return &TurnResult{Session: sess, Output: text}, uerr
	}

	return &TurnResult{
		Session: updated,
		Output:  text,
	}, nil
}

func runHeadlessTurn(brandCfg config.BrandConfig, brand, model, effort, cwd, resumeID, prompt string, timeoutSec, nextDepth int) (sessionID string, text string, usage turnUsage, err error) {
	ctx := context.Background()
	var cancel context.CancelFunc
	if timeoutSec > 0 {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
		defer cancel()
	}

	bin := brandCfg.Command
	var args []string
	var stdinData string

	switch brand {
	case "pi":
		sid := resumeID
		if sid == "" {
			sid = fmt.Sprintf("relay-%d", time.Now().UnixNano())
		}
		args = []string{"-p", "--session-id", sid, "--model", model}
		if effort != "" {
			args = append(args, "--thinking", effort)
		}
		args = append(args, "--", prompt)
		sessionID = sid

	case "codex":
		if resumeID == "" {
			args = []string{"exec", "--json", "-m", model}
			if effort != "" {
				args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", effort))
			}
			args = append(args, "--approve-for-me", "--skip-git-repo-check", "-C", cwd, "-")
			stdinData = prompt
		} else {
			// Note: `codex exec resume` rejects --approve-for-me on the CLI; it inherits
			// approval/sandbox policy from the resumed thread.
			args = []string{"exec", "resume", "--json", "-m", model}
			if effort != "" {
				args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", effort))
			}
			args = append(args, "--skip-git-repo-check", resumeID, "-")
			stdinData = prompt
		}

	case "claude":
		args = []string{"-p", "--output-format", "json", "--permission-mode", "acceptEdits", "--model", model}
		if effort != "" {
			args = append(args, "--effort", effort)
		}
		if resumeID != "" {
			args = append(args, "--resume", resumeID)
		}
		stdinData = prompt

	case "agy":
		args = []string{"-p", "--output-format", "json", "--mode", "accept-edits", "--model", model}
		if effort != "" {
			args = append(args, "--effort", effort)
		}
		if resumeID != "" {
			args = append(args, "--conversation", resumeID)
		}
		args = append(args, "--", prompt)

	case "opencode":
		modelSpec := model
		if effort != "" && !strings.Contains(modelSpec, "#") {
			modelSpec = modelSpec + "#" + effort
		}
		args = []string{"run", "--format", "json", "--model", modelSpec, "--auto"}
		if resumeID != "" {
			args = append(args, "--session", resumeID)
		}
		args = append(args, "--", prompt)

	default:
		return "", "", turnUsage{}, fmt.Errorf("unsupported headless agent %q", brand)
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = cwd
	// Run in its own process group so timeouts kill grandchild processes (node/MCP servers) cleanly.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 3 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if stdinData != "" {
		cmd.Stdin = strings.NewReader(stdinData)
	}
	if nextDepth > 0 {
		cmd.Env = append(os.Environ(), fmt.Sprintf("RELAY_DEPTH=%d", nextDepth))
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	runErr := cmd.Run()
	outStr := strings.TrimSpace(stdoutBuf.String())
	errStr := strings.TrimSpace(stderrBuf.String())
	if runErr != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", "", turnUsage{}, fmt.Errorf("%s headless turn timed out after %ds", brand, timeoutSec)
		}
		detail := errStr
		if detail == "" {
			detail = outStr
		}
		return "", "", turnUsage{}, fmt.Errorf("%s headless turn failed: %w\n%s", brand, runErr, detail)
	}

	switch brand {
	case "pi":
		text = outStr
	case "codex":
		sessionID, text, usage = parseCodexJSONLWithUsage(outStr)
	case "claude":
		sessionID, text, usage = parseGenericJSONWithUsage(outStr)
	case "agy":
		sessionID, text, usage = parseGenericJSONWithUsage(outStr)
	case "opencode":
		sessionID, text, usage = parseOpenCodeJSONLWithUsage(outStr)
	}

	if sessionID == "" {
		sessionID = resumeID
	}
	if text == "" {
		text = outStr
	}
	return sessionID, strings.TrimSpace(text), usage, nil
}

func asInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	default:
		return 0
	}
}

func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		return 0
	}
}

func parseCodexJSONL(raw string) (string, string) {
	id, txt, _ := parseCodexJSONLWithUsage(raw)
	return id, txt
}

func parseCodexJSONLWithUsage(raw string) (string, string, turnUsage) {
	var threadID string
	var messages []string
	var usage turnUsage

	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var evt map[string]any
		if err := json.Unmarshal([]byte(line), &evt); err != nil {
			continue
		}
		if tid, ok := evt["thread_id"].(string); ok && tid != "" {
			threadID = tid
		}
		if item, ok := evt["item"].(map[string]any); ok {
			if item["type"] == "agent_message" {
				if txt, ok := item["text"].(string); ok && txt != "" {
					messages = append(messages, txt)
				}
			}
		}
		if evt["type"] == "turn.completed" {
			if u, ok := evt["usage"].(map[string]any); ok {
				usage.InputTokens += asInt(u["input_tokens"])
				usage.OutputTokens += asInt(u["output_tokens"])
			}
		}
	}
	return threadID, strings.Join(messages, "\n\n"), usage
}

func parseGenericJSON(raw string) (string, string) {
	id, txt, _ := parseGenericJSONWithUsage(raw)
	return id, txt
}

func parseGenericJSONWithUsage(raw string) (string, string, turnUsage) {
	// Try parsing the whole payload as a single JSON object first.
	if id, txt, usage, ok := extractJSONSessionAndText(raw); ok {
		return id, txt, usage
	}
	// Otherwise scan lines from bottom to top for a JSON object.
	lines := strings.Split(raw, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "{") {
			if id, txt, usage, ok := extractJSONSessionAndText(line); ok {
				return id, txt, usage
			}
		}
	}
	return "", raw, turnUsage{}
}

func extractJSONSessionAndText(s string) (string, string, turnUsage, bool) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(s), &obj); err != nil {
		return "", "", turnUsage{}, false
	}
	var id string
	for _, k := range []string{"session_id", "conversation_id", "sessionID", "conversationId", "thread_id"} {
		if v, ok := obj[k].(string); ok && v != "" {
			id = v
			break
		}
	}
	var txt string
	for _, k := range []string{"result", "response", "text", "output", "content", "message"} {
		if v, ok := obj[k].(string); ok && v != "" {
			txt = v
			break
		}
	}
	var usage turnUsage
	if u, ok := obj["usage"].(map[string]any); ok {
		usage.InputTokens = asInt(u["input_tokens"])
		usage.OutputTokens = asInt(u["output_tokens"])
	}
	if c := asFloat(obj["total_cost_usd"]); c > 0 {
		usage.CostUSD = c
	} else if c := asFloat(obj["cost_usd"]); c > 0 {
		usage.CostUSD = c
	}
	return id, txt, usage, id != "" || txt != ""
}

func parseOpenCodeJSONL(raw string) (string, string) {
	id, txt, _ := parseOpenCodeJSONLWithUsage(raw)
	return id, txt
}

func parseOpenCodeJSONLWithUsage(raw string) (string, string, turnUsage) {
	var sessionID string
	var parts []string
	var usage turnUsage

	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var evt map[string]any
		if err := json.Unmarshal([]byte(line), &evt); err != nil {
			continue
		}
		for _, k := range []string{"sessionID", "session_id"} {
			if v, ok := evt[k].(string); ok && v != "" {
				sessionID = v
			}
		}
		if part, ok := evt["part"].(map[string]any); ok {
			if part["type"] == "text" {
				if txt, ok := part["text"].(string); ok && txt != "" {
					parts = append(parts, txt)
				}
			}
			if tok, ok := part["tokens"].(map[string]any); ok {
				usage.InputTokens += asInt(tok["input"])
				usage.OutputTokens += asInt(tok["output"])
			}
			if c := asFloat(part["cost"]); c > 0 {
				usage.CostUSD += c
			}
		}
		if tok, ok := evt["tokens"].(map[string]any); ok {
			usage.InputTokens += asInt(tok["input"])
			usage.OutputTokens += asInt(tok["output"])
		}
		if c := asFloat(evt["cost"]); c > 0 {
			usage.CostUSD += c
		}
		if txt, ok := evt["text"].(string); ok && txt != "" {
			parts = append(parts, txt)
		}
	}
	return sessionID, strings.Join(parts, ""), usage
}
