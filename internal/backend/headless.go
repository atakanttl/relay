package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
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

func spawnHeadless(ctx context.Context, brandCfg config.BrandConfig, opts SpawnOpts) (*TurnResult, bool, error) {
	start := time.Now()
	gen := opts.generation

	onStart := func(pid int) {
		_, _ = state.UpdateGeneration(opts.Name, gen, func(s *state.Session) {
			s.WorkerPID = pid
			s.Activity = "busy"
			s.TurnStartedAt = start
		})
	}

	var transcriptPath string
	if opts.Brand == "pi" {
		tp, tpErr := piTranscriptPath(opts.Name, opts.generation)
		if tpErr != nil {
			return nil, false, tpErr
		}
		transcriptPath = tp
		_, _ = state.UpdateGeneration(opts.Name, gen, func(s *state.Session) {
			s.TranscriptPath = tp
		})
	}

	sessionID, text, usage, started, err := runHeadlessTurnCtx(ctx, brandCfg, opts.Brand, opts.Model, opts.Effort, opts.CWD, "", transcriptPath, opts.Prompt, opts.Timeout, opts.nextDepth, onStart)
	if opts.Brand == "codex" && started && transcriptPath == "" {
		if sessionID != "" {
			transcriptPath = findCodexTranscriptByID(sessionID, start)
		}
		if transcriptPath == "" {
			transcriptPath, _ = findCodexTranscript(opts.CWD, start, opts.Name)
		}
	}
	if err != nil {
		if started {
			// Clear busy worker state if the session still exists; preserve record/worktree for recovery.
			_, _ = state.UpdateGeneration(opts.Name, gen, func(s *state.Session) {
				s.WorkerPID = 0
				s.Activity = "idle"
				s.Status = "exited"
				if transcriptPath != "" && s.TranscriptPath == "" {
					s.TranscriptPath = transcriptPath
				}
			})
		}
		return nil, started, err
	}
	if sessionID == "" {
		_, _ = state.UpdateGeneration(opts.Name, gen, func(s *state.Session) {
			s.WorkerPID = 0
			s.Activity = "idle"
			s.Status = "exited"
			s.LastOutput = text
			if transcriptPath != "" && s.TranscriptPath == "" {
				s.TranscriptPath = transcriptPath
			}
		})
		return nil, started, fmt.Errorf("%s headless spawn did not return a resumable session ID", opts.Brand)
	}
	dur := time.Since(start).Milliseconds()

	updated, uerr := state.UpdateGeneration(opts.Name, gen, func(s *state.Session) {
		s.Turns = 1
		s.SessionID = sessionID
		if transcriptPath != "" {
			s.TranscriptPath = transcriptPath
		}
		s.WorkerPID = 0
		s.Activity = "idle"
		s.Status = "alive"
		s.LastTurnAt = time.Now()
		s.TurnStartedAt = time.Time{}
		s.LastOutput = text
		s.LastDurationMs = dur
		s.TotalDurationMs = dur
		s.InputTokens = usage.InputTokens
		s.OutputTokens = usage.OutputTokens
		s.CostUSD = usage.CostUSD
	})
	if uerr != nil {
		return nil, started, uerr
	}

	return &TurnResult{
		Session: updated,
		Output:  text,
	}, started, nil
}

func sendHeadless(ctx context.Context, brandCfg config.BrandConfig, sess *state.Session, opts SendOpts, nextDepth int) (*TurnResult, error) {
	if sess.SessionID == "" {
		return nil, fmt.Errorf("session %q has no stored headless session ID to resume", sess.Name)
	}
	start := time.Now()
	gen := sess.Generation

	onStart := func(pid int) {
		_, _ = state.UpdateGeneration(sess.Name, gen, func(s *state.Session) {
			s.WorkerPID = pid
			s.Activity = "busy"
			s.TurnStartedAt = start
		})
	}

	model, effort := sess.Model, sess.Effort
	if strings.TrimSpace(opts.Model) != "" {
		model = opts.Model
		effort = opts.Effort
	} else if strings.TrimSpace(opts.Effort) != "" {
		effort = opts.Effort
	}

	sessionID, text, usage, _, err := runHeadlessTurnCtx(ctx, brandCfg, sess.Brand, model, effort, sess.CWD, sess.SessionID, sess.TranscriptPath, opts.Prompt, opts.Timeout, nextDepth, onStart)
	codexTP := sess.TranscriptPath
	if sess.Brand == "codex" && codexTP == "" {
		sid := sessionID
		if sid == "" {
			sid = sess.SessionID
		}
		if sid != "" {
			codexTP = findCodexTranscriptByID(sid, sess.CreatedAt)
		}
		if codexTP == "" {
			codexTP, _ = findCodexTranscript(sess.CWD, sess.CreatedAt, sess.Name)
		}
	}
	if err != nil {
		_, _ = state.UpdateGeneration(sess.Name, gen, func(s *state.Session) {
			s.WorkerPID = 0
			s.Activity = "idle"
			if codexTP != "" && s.TranscriptPath == "" {
				s.TranscriptPath = codexTP
			}
		})
		return nil, err
	}
	dur := time.Since(start).Milliseconds()

	updated, uerr := state.UpdateGeneration(sess.Name, gen, func(s *state.Session) {
		if sessionID != "" {
			s.SessionID = sessionID
		}
		if codexTP != "" && s.TranscriptPath == "" {
			s.TranscriptPath = codexTP
		}
		s.Turns++
		s.Model = model
		s.Effort = effort
		s.Status = "alive"
		s.Activity = "idle"
		s.WorkerPID = 0
		s.LastTurnAt = time.Now()
		s.TurnStartedAt = time.Time{}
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

func runHeadlessTurn(brandCfg config.BrandConfig, brand, model, effort, cwd, resumeID, prompt string, timeoutSec, nextDepth int, onStart func(pid int)) (sessionID string, text string, usage turnUsage, started bool, err error) {
	return runHeadlessTurnCtx(context.Background(), brandCfg, brand, model, effort, cwd, resumeID, "", prompt, timeoutSec, nextDepth, onStart)
}

func runHeadlessTurnCtx(parent context.Context, brandCfg config.BrandConfig, brand, model, effort, cwd, resumeID, transcriptPath, prompt string, timeoutSec, nextDepth int, onStart func(pid int)) (sessionID string, text string, usage turnUsage, started bool, err error) {
	ctx := parent
	var cancel context.CancelFunc
	if timeoutSec > 0 {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()

	// Forward SIGINT/SIGTERM only for the top-level (non-cancellable) context; per-worker
	// contexts are cancelled by their owner so siblings are never affected.
	if parent.Done() == nil {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		go func() {
			select {
			case <-sigCh:
				cancel()
			case <-ctx.Done():
			}
		}()
		defer func() {
			signal.Stop(sigCh)
			close(sigCh)
		}()
	}

	var piPrior turnUsage
	if brand == "pi" && transcriptPath != "" {
		_, piPrior, _ = parsePiTranscriptFile(transcriptPath)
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
		if transcriptPath != "" {
			args = []string{"-p", "--session", transcriptPath, "--model", model}
		} else {
			args = []string{"-p", "--session-id", sid, "--model", model}
		}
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
			// `codex exec resume` rejects --approve-for-me on the CLI; it inherits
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
		args = []string{"--output-format", "json", "--mode", "accept-edits", "--model", model}
		if effort != "" {
			args = append(args, "--effort", effort)
		}
		if resumeID != "" {
			args = append(args, "--conversation", resumeID)
		}
		// agy's -p takes the prompt as its string flag value (-p=<prompt>, safe even when prompt starts with '-').
		args = append(args, "-p="+prompt)

	case "opencode":
		modelSpec := model
		if effort != "" && !strings.Contains(modelSpec, "#") {
			modelSpec = modelSpec + "#" + effort
		}
		args = []string{"run", "--format", "json", "--model", modelSpec}
		if os.Getenv("RELAY_OPENCODE_AUTO") != "0" {
			args = append(args, "--auto")
		}
		if resumeID != "" {
			args = append(args, "--session", resumeID)
		}
		args = append(args, "--", prompt)

	default:
		return "", "", turnUsage{}, false, fmt.Errorf("unsupported headless agent %q", brand)
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = cwd
	// Derive environment from cmd.Environ() AFTER setting cmd.Dir so PWD matches cwd,
	// and strip inherited GIT_DIR/GIT_WORK_TREE variables.
	env := cleanGitEnv(cmd.Environ())
	if nextDepth > 0 {
		env = append(env, relayDepthEnvArgs(nextDepth)...)
	}
	cmd.Env = env

	// Run in its own process group so timeouts and kills terminate grandchild processes cleanly.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 3 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		time.AfterFunc(1500*time.Millisecond, func() {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		})
		return nil
	}
	if stdinData != "" {
		cmd.Stdin = strings.NewReader(stdinData)
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	if startErr := cmd.Start(); startErr != nil {
		return "", "", turnUsage{}, false, fmt.Errorf("start %s: %w", brand, startErr)
	}
	started = true
	if onStart != nil && cmd.Process != nil {
		onStart(cmd.Process.Pid)
	}

	runErr := cmd.Wait()
	outStr := strings.TrimSpace(stdoutBuf.String())
	errStr := strings.TrimSpace(stderrBuf.String())
	if runErr != nil {
		if perr := parent.Err(); perr != nil {
			return "", "", turnUsage{}, true, perr
		}
		if ctx.Err() == context.DeadlineExceeded {
			return "", "", turnUsage{}, true, fmt.Errorf("%s headless turn timed out after %ds: %w", brand, timeoutSec, context.DeadlineExceeded)
		}
		if ctx.Err() == context.Canceled {
			return "", "", turnUsage{}, true, fmt.Errorf("%s headless turn interrupted", brand)
		}
		detail := errStr
		if detail == "" {
			detail = outStr
		}
		return "", "", turnUsage{}, true, fmt.Errorf("%s headless turn failed: %w\n%s", brand, runErr, detail)
	}

	var isErr bool
	switch brand {
	case "pi":
		text = outStr
		if transcriptPath != "" {
			if reply, total, ok := parsePiTranscriptFile(transcriptPath); ok || total != (turnUsage{}) {
				usage = turnUsage{
					InputTokens:  max(total.InputTokens-piPrior.InputTokens, 0),
					OutputTokens: max(total.OutputTokens-piPrior.OutputTokens, 0),
					CostUSD:      max(total.CostUSD-piPrior.CostUSD, 0),
				}
				if ok && reply != "" {
					text = reply
				}
			}
		}
	case "codex":
		sessionID, text, usage = parseCodexJSONLWithUsage(outStr)
	case "claude":
		sessionID, text, usage, isErr = parseGenericJSONWithUsageAndError(outStr)
	case "agy":
		sessionID, text, usage, isErr = parseGenericJSONWithUsageAndError(outStr)
	case "opencode":
		sessionID, text, usage = parseOpenCodeJSONLWithUsage(outStr)
	}

	if isErr {
		return "", "", usage, true, fmt.Errorf("%s reported error: %s", brand, text)
	}
	if sessionID == "" {
		sessionID = resumeID
	}
	if text == "" && brand == "pi" {
		text = outStr
	}
	return sessionID, strings.TrimSpace(text), usage, true, nil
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
		if u, ok := evt["usage"].(map[string]any); ok {
			usage.InputTokens += intFromAny(u["input_tokens"])
			usage.OutputTokens += intFromAny(u["output_tokens"])
		}
	}
	return threadID, strings.Join(messages, "\n\n"), usage
}

func parseGenericJSON(raw string) (string, string) {
	id, txt, _ := parseGenericJSONWithUsage(raw)
	return id, txt
}

func parseGenericJSONWithUsage(raw string) (string, string, turnUsage) {
	id, txt, u, _ := parseGenericJSONWithUsageAndError(raw)
	return id, txt, u
}

func parseGenericJSONWithUsageAndError(raw string) (string, string, turnUsage, bool) {
	if id, txt, u, isErr, ok := extractJSONSessionTextUsage(raw); ok {
		return id, txt, u, isErr
	}
	lines := strings.Split(raw, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "{") {
			if id, txt, u, isErr, ok := extractJSONSessionTextUsage(line); ok {
				return id, txt, u, isErr
			}
		}
	}
	return "", raw, turnUsage{}, false
}

func extractJSONSessionTextUsage(s string) (string, string, turnUsage, bool, bool) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(s), &obj); err != nil {
		return "", "", turnUsage{}, false, false
	}
	isErr, _ := obj["is_error"].(bool)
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
	var u turnUsage
	if usageObj, ok := obj["usage"].(map[string]any); ok {
		u.InputTokens = intFromAny(usageObj["input_tokens"])
		if u.InputTokens == 0 {
			u.InputTokens = intFromAny(usageObj["input"])
		}
		u.OutputTokens = intFromAny(usageObj["output_tokens"])
		if u.OutputTokens == 0 {
			u.OutputTokens = intFromAny(usageObj["output"])
		}
	}
	if cost := floatFromAny(obj["total_cost_usd"]); cost > 0 {
		u.CostUSD = cost
	} else if cost := floatFromAny(obj["cost_usd"]); cost > 0 {
		u.CostUSD = cost
	} else if cost := floatFromAny(obj["cost"]); cost > 0 {
		u.CostUSD = cost
	}
	return id, txt, u, isErr, id != "" || txt != "" || isErr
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
				usage.InputTokens += intFromAny(tok["input"])
				usage.OutputTokens += intFromAny(tok["output"])
			}
			usage.CostUSD += floatFromAny(part["cost"])
		}
		if tok, ok := evt["tokens"].(map[string]any); ok {
			usage.InputTokens += intFromAny(tok["input"])
			usage.OutputTokens += intFromAny(tok["output"])
		}
		usage.CostUSD += floatFromAny(evt["cost"])
		if txt, ok := evt["text"].(string); ok && txt != "" {
			parts = append(parts, txt)
		}
	}
	return sessionID, strings.Join(parts, ""), usage
}

func intFromAny(v any) int {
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

func floatFromAny(v any) float64 {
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
