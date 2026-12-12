package backend

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/state"
)

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func piTranscriptPath(name string) string {
	dir, err := state.TranscriptsDir()
	if err != nil {
		return ""
	}
	_ = os.MkdirAll(dir, 0o700)
	return filepath.Join(dir, name+".jsonl")
}

func codexHomeDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv("CODEX_HOME")); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

func claudeConfigDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude"), nil
}

// readStructuredReply tries to extract the final assistant reply + usage directly from the
// CLI's structured JSONL transcript (zero screen scraping, zero 120-line truncation).
func readStructuredReply(sess *state.Session) (string, turnUsage, bool) {
	if sess == nil {
		return "", turnUsage{}, false
	}
	switch sess.Brand {
	case "pi":
		if sess.TranscriptPath != "" {
			return parsePiTranscriptFile(sess.TranscriptPath)
		}
	case "claude":
		if sess.SessionID != "" {
			if p := findClaudeTranscript(sess.SessionID); p != "" {
				return parseClaudeTranscriptFile(p)
			}
		}
	case "codex":
		if sess.TranscriptPath == "" {
			if p, sid := findCodexTranscript(sess.CWD, sess.CreatedAt, sess.Name); p != "" {
				sess.TranscriptPath = p
				if sid != "" {
					sess.SessionID = sid
				}
			}
		}
		if sess.TranscriptPath != "" {
			return parseCodexTranscriptFile(sess.TranscriptPath)
		}
	}
	return "", turnUsage{}, false
}

func findCodexTranscript(cwd string, createdAt time.Time, selfName string) (string, string) {
	codexDir, err := codexHomeDir()
	if err != nil {
		return "", ""
	}
	sessionsRoot := filepath.Join(codexDir, "sessions")

	// Collect transcript paths already claimed by other active relay sessions.
	claimed := map[string]bool{}
	if st, err := state.Load(); err == nil {
		for _, s := range st.Sessions {
			if s.Name != selfName && s.TranscriptPath != "" {
				claimed[s.TranscriptPath] = true
			}
		}
	}

	wantCWD := normalizePath(cwd)
	ref := createdAt
	if ref.IsZero() {
		ref = time.Now()
	}
	dateDirs := map[string]bool{}
	for _, t := range []time.Time{ref, ref.UTC(), time.Now(), time.Now().UTC(), ref.Add(-24 * time.Hour)} {
		d := filepath.Join(sessionsRoot, t.Format("2006"), t.Format("01"), t.Format("02"))
		dateDirs[d] = true
	}

	type candidate struct {
		path      string
		sessionID string
		created   time.Time
	}
	var cands []candidate
	// Only accept sessions created at or after spawn (2s tolerance for clock/startup skew).
	// This prevents grabbing an older parent Codex session running in the same cwd.
	minCreated := ref.Add(-2 * time.Second)

	for dir := range dateDirs {
		matches, err := filepath.Glob(filepath.Join(dir, "rollout-*.jsonl"))
		if err != nil {
			continue
		}
		for _, p := range matches {
			if claimed[p] {
				continue
			}
			info, err := os.Stat(p)
			if err != nil || info.ModTime().Before(minCreated) {
				continue
			}
			metaCWD, sid, metaCreated := readCodexSessionMeta(p)
			if wantCWD != "" && metaCWD != "" && normalizePath(metaCWD) != wantCWD {
				continue
			}
			// Prefer explicit session_meta creation timestamp; fall back to file mtime only if absent.
			if !metaCreated.IsZero() {
				if metaCreated.Before(minCreated) {
					continue
				}
			} else {
				metaCreated = info.ModTime()
			}
			cands = append(cands, candidate{path: p, sessionID: sid, created: metaCreated})
		}
	}
	if len(cands) == 0 {
		return "", ""
	}
	// Pick the earliest session created after spawn (closest match to this spawn, not a later sibling).
	sort.Slice(cands, func(i, j int) bool {
		return cands[i].created.Before(cands[j].created)
	})
	return cands[0].path, cands[0].sessionID
}

func normalizePath(p string) string {
	if p == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(real)
	}
	return filepath.Clean(p)
}

func readCodexSessionMeta(path string) (cwd, sessionID string, created time.Time) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", time.Time{}
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for i := 0; i < 5 && scanner.Scan(); i++ {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var entry struct {
			Timestamp string `json:"timestamp"`
			Type      string `json:"type"`
			Payload   struct {
				CWD       string `json:"cwd"`
				SessionID string `json:"session_id"`
				ID        string `json:"id"`
				Timestamp string `json:"timestamp"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		if entry.Type == "session_meta" {
			sid := entry.Payload.SessionID
			if sid == "" {
				sid = entry.Payload.ID
			}
			ts := entry.Payload.Timestamp
			if ts == "" {
				ts = entry.Timestamp
			}
			if ts != "" {
				if parsed, perr := time.Parse(time.RFC3339Nano, ts); perr == nil {
					created = parsed
				}
			}
			return entry.Payload.CWD, sid, created
		}
	}
	return "", "", time.Time{}
}

func parseCodexTranscriptFile(path string) (string, turnUsage, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", turnUsage{}, false
	}
	defer func() { _ = f.Close() }()

	var lastMsg string
	var fallbackMsg string
	var totalUsage turnUsage

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var entry struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}

		switch entry.Type {
		case "event_msg":
			var ev struct {
				Type             string `json:"type"`
				LastAgentMessage string `json:"last_agent_message"`
				Info             *struct {
					TotalTokenUsage *struct {
						InputTokens  int `json:"input_tokens"`
						OutputTokens int `json:"output_tokens"`
					} `json:"total_token_usage"`
				} `json:"info"`
			}
			if err := json.Unmarshal(entry.Payload, &ev); err != nil {
				continue
			}
			switch ev.Type {
			case "task_started", "user_message":
				// New turn began — reset previous turn's answer so an interrupted or unflushed
				// turn never returns a stale reply from an earlier turn.
				lastMsg = ""
				fallbackMsg = ""
			case "task_complete":
				if msg := strings.TrimSpace(ev.LastAgentMessage); msg != "" {
					lastMsg = msg
				}
			case "token_count":
				if ev.Info != nil && ev.Info.TotalTokenUsage != nil {
					totalUsage.InputTokens = ev.Info.TotalTokenUsage.InputTokens
					totalUsage.OutputTokens = ev.Info.TotalTokenUsage.OutputTokens
				}
			}
		case "response_item":
			var item struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			if err := json.Unmarshal(entry.Payload, &item); err != nil {
				continue
			}
			if item.Type == "message" && item.Role == "user" {
				lastMsg = ""
				fallbackMsg = ""
				continue
			}
			if item.Type == "message" && item.Role == "assistant" {
				var parts []string
				for _, c := range item.Content {
					if c.Type == "output_text" || c.Type == "text" {
						if txt := strings.TrimSpace(c.Text); txt != "" {
							parts = append(parts, txt)
						}
					}
				}
				if len(parts) > 0 {
					fallbackMsg = strings.Join(parts, "\n\n")
				}
			}
		}
	}

	reply := lastMsg
	if reply == "" {
		reply = fallbackMsg
	}
	if reply == "" {
		return "", totalUsage, false
	}
	return reply, totalUsage, true
}

func findClaudeTranscript(sessionID string) string {
	claudeDir, err := claudeConfigDir()
	if err != nil || sessionID == "" {
		return ""
	}
	matches, err := filepath.Glob(filepath.Join(claudeDir, "projects", "*", sessionID+".jsonl"))
	if err != nil || len(matches) == 0 {
		return ""
	}
	return matches[0]
}

func parsePiTranscriptFile(path string) (string, turnUsage, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", turnUsage{}, false
	}
	defer func() { _ = f.Close() }()

	type piMsg struct {
		Role    string `json:"role"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage *struct {
			Input  int `json:"input"`
			Output int `json:"output"`
			Cost   *struct {
				Total float64 `json:"total"`
			} `json:"cost"`
		} `json:"usage"`
	}
	type piLine struct {
		Type    string `json:"type"`
		Message *piMsg `json:"message"`
	}

	var totalUsage turnUsage
	var turnTexts []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var entry piLine
		if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Type != "message" || entry.Message == nil {
			continue
		}
		switch entry.Message.Role {
		case "user":
			turnTexts = nil
		case "assistant":
			if u := entry.Message.Usage; u != nil {
				totalUsage.InputTokens += u.Input
				totalUsage.OutputTokens += u.Output
				if u.Cost != nil {
					totalUsage.CostUSD += u.Cost.Total
				}
			}
			var parts []string
			for _, block := range entry.Message.Content {
				if block.Type == "text" {
					if txt := strings.TrimSpace(block.Text); txt != "" {
						parts = append(parts, txt)
					}
				}
			}
			if len(parts) > 0 {
				turnTexts = append(turnTexts, strings.Join(parts, "\n\n"))
			}
		}
	}

	if len(turnTexts) == 0 {
		return "", totalUsage, false
	}
	return turnTexts[len(turnTexts)-1], totalUsage, true
}

func parseClaudeTranscriptFile(path string) (string, turnUsage, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", turnUsage{}, false
	}
	defer func() { _ = f.Close() }()

	type claudeLine struct {
		Type    string `json:"type"`
		Message *struct {
			ID      string          `json:"id"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
			Usage   *struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		} `json:"message"`
	}

	// Deduplicate assistant usage by message.id (Claude Code writes multiple JSONL lines
	// per assistant message, each repeating the same message.id and usage).
	usageByMsgID := map[string]turnUsage{}
	var anonUsage turnUsage
	var turnTexts []string

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var entry claudeLine
		if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Message == nil {
			continue
		}
		if entry.Type == "user" || entry.Message.Role == "user" {
			if isClaudeTextUserMessage(entry.Message.Content) {
				turnTexts = nil
			}
			continue
		}
		if entry.Type == "assistant" || entry.Message.Role == "assistant" {
			if u := entry.Message.Usage; u != nil {
				tu := turnUsage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens}
				if entry.Message.ID != "" {
					usageByMsgID[entry.Message.ID] = tu
				} else {
					anonUsage.InputTokens += tu.InputTokens
					anonUsage.OutputTokens += tu.OutputTokens
				}
			}
			if txt := extractClaudeContentText(entry.Message.Content); txt != "" {
				turnTexts = append(turnTexts, txt)
			}
		}
	}

	totalUsage := anonUsage
	for _, u := range usageByMsgID {
		totalUsage.InputTokens += u.InputTokens
		totalUsage.OutputTokens += u.OutputTokens
	}

	if len(turnTexts) == 0 {
		return "", totalUsage, false
	}
	return turnTexts[len(turnTexts)-1], totalUsage, true
}

func isClaudeTextUserMessage(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s) != ""
	}
	var blocks []struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &blocks); err == nil {
		for _, b := range blocks {
			if b.Type == "text" {
				return true
			}
		}
	}
	return false
}

func extractClaudeContentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err == nil {
		var parts []string
		for _, b := range blocks {
			if b.Type == "text" {
				if txt := strings.TrimSpace(b.Text); txt != "" {
					parts = append(parts, txt)
				}
			}
		}
		return strings.Join(parts, "\n\n")
	}
	return ""
}
