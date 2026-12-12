package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"relay/internal/config"
	"relay/internal/state"
)

func spawnHeadless(brandCfg config.BrandConfig, opts SpawnOpts) (*TurnResult, error) {
	sessionID, text, err := runHeadlessTurn(brandCfg, opts.Brand, opts.Model, opts.Effort, opts.CWD, "", opts.Prompt, opts.Timeout)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	sess := &state.Session{
		Name:       opts.Name,
		Brand:      opts.Brand,
		Model:      opts.Model,
		Effort:     opts.Effort,
		Backend:    "headless",
		CWD:        opts.CWD,
		SessionID:  sessionID,
		Turns:      1,
		CreatedAt:  now,
		LastTurnAt: now,
		LastOutput: text,
	}
	if err := state.Put(sess); err != nil {
		return nil, err
	}

	return &TurnResult{
		Session: sess,
		Output:  text,
	}, nil
}

func sendHeadless(brandCfg config.BrandConfig, sess *state.Session, opts SendOpts) (*TurnResult, error) {
	if sess.SessionID == "" {
		return nil, fmt.Errorf("session %q has no stored headless session ID to resume", sess.Name)
	}
	sessionID, text, err := runHeadlessTurn(brandCfg, sess.Brand, sess.Model, sess.Effort, sess.CWD, sess.SessionID, opts.Prompt, opts.Timeout)
	if err != nil {
		return nil, err
	}
	if sessionID != "" {
		sess.SessionID = sessionID
	}
	sess.Turns++
	sess.LastTurnAt = time.Now()
	sess.LastOutput = text
	if err := state.Put(sess); err != nil {
		return nil, err
	}

	return &TurnResult{
		Session: sess,
		Output:  text,
	}, nil
}

func runHeadlessTurn(brandCfg config.BrandConfig, brand, model, effort, cwd, resumeID, prompt string, timeoutSec int) (sessionID string, text string, err error) {
	ctx := context.Background()
	var cancel context.CancelFunc
	if timeoutSec > 0 {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
		defer cancel()
	}

	bin := brandCfg.Command
	var args []string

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
		args = append(args, prompt)
		sessionID = sid

	case "codex":
		if resumeID == "" {
			args = []string{"exec", "--json", "-m", model}
			if effort != "" {
				args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", effort))
			}
			args = append(args, "--approve-for-me", "--skip-git-repo-check", "-C", cwd, prompt)
		} else {
			args = []string{"exec", "resume", "--json", "-m", model}
			if effort != "" {
				args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", effort))
			}
			args = append(args, "--approve-for-me", "--skip-git-repo-check", resumeID, prompt)
		}

	case "claude":
		args = []string{"-p", "--output-format", "json", "--model", model}
		if effort != "" {
			args = append(args, "--effort", effort)
		}
		if resumeID != "" {
			args = append(args, "--resume", resumeID)
		}
		args = append(args, prompt)

	case "agy":
		args = []string{"-p", "--output-format", "json", "--model", model}
		if effort != "" {
			args = append(args, "--effort", effort)
		}
		if resumeID != "" {
			args = append(args, "--conversation", resumeID)
		}
		args = append(args, prompt)

	case "opencode":
		modelSpec := model
		if effort != "" && !strings.Contains(modelSpec, "#") {
			modelSpec = modelSpec + "#" + effort
		}
		args = []string{"run", "--format", "json", "--model", modelSpec, "--auto"}
		if resumeID != "" {
			args = append(args, "--session", resumeID)
		}
		args = append(args, prompt)

	default:
		return "", "", fmt.Errorf("unsupported headless brand %q", brand)
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = cwd
	rawOut, runErr := cmd.CombinedOutput()
	outStr := strings.TrimSpace(string(rawOut))
	if runErr != nil {
		return "", "", fmt.Errorf("%s headless turn failed: %w\n%s", brand, runErr, outStr)
	}

	switch brand {
	case "pi":
		text = outStr
	case "codex":
		sessionID, text = parseCodexJSONL(outStr)
	case "claude":
		sessionID, text = parseGenericJSON(outStr)
	case "agy":
		sessionID, text = parseGenericJSON(outStr)
	case "opencode":
		sessionID, text = parseOpenCodeJSONL(outStr)
	}

	if sessionID == "" {
		sessionID = resumeID
	}
	if text == "" {
		text = outStr
	}
	return sessionID, strings.TrimSpace(text), nil
}

func parseCodexJSONL(raw string) (string, string) {
	var threadID string
	var messages []string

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
	}
	return threadID, strings.Join(messages, "\n\n")
}

func parseGenericJSON(raw string) (string, string) {
	// Try parsing the whole payload as a single JSON object first.
	if id, txt, ok := extractJSONSessionAndText(raw); ok {
		return id, txt
	}
	// Otherwise scan lines from bottom to top for a JSON object.
	lines := strings.Split(raw, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "{") {
			if id, txt, ok := extractJSONSessionAndText(line); ok {
				return id, txt
			}
		}
	}
	return "", raw
}

func extractJSONSessionAndText(s string) (string, string, bool) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(s), &obj); err != nil {
		return "", "", false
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
	return id, txt, id != "" || txt != ""
}

func parseOpenCodeJSONL(raw string) (string, string) {
	var sessionID string
	var parts []string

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
		}
		if txt, ok := evt["text"].(string); ok && txt != "" {
			parts = append(parts, txt)
		}
	}
	return sessionID, strings.Join(parts, "")
}
