package backend

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/state"
)

const maxTranscriptLineBytes = 16 * 1024 * 1024

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// piTranscriptPath allocates a unique generation-scoped transcript path for a Pi hc session.
func piTranscriptPath(name, gen string) (string, error) {
	dir, err := state.TranscriptsDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create transcripts dir %s: %w", dir, err)
	}
	filename := name + ".jsonl"
	if gen != "" {
		filename = name + "-" + gen + ".jsonl"
	}
	p := filepath.Join(dir, filename)
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("clear stale transcript %s: %w", p, err)
	}
	return p, nil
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

// scanJSONLLines streams lines from r without stopping on lines > 8 MiB:
// oversized lines (such as huge base64 tool outputs) are cleanly skipped rather than aborting the scan.
func scanJSONLLines(r io.Reader, fn func(line string)) error {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		var buf []byte
		oversized := false
		for {
			frag, isPrefix, err := br.ReadLine()
			if err != nil {
				if errors.Is(err, io.EOF) {
					if !oversized && len(buf) > 0 {
						fn(strings.TrimSpace(string(buf)))
					}
					return nil
				}
				return err
			}
			if !oversized {
				if len(buf)+len(frag) > maxTranscriptLineBytes {
					oversized = true
					buf = nil
				} else {
					buf = append(buf, frag...)
				}
			}
			if !isPrefix {
				break
			}
		}
		if !oversized && len(buf) > 0 {
			fn(strings.TrimSpace(string(buf)))
		}
	}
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
			if p, sid := claimCodexTranscript(sess); p != "" {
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

// claimCodexTranscript atomically claims an unclaimed Codex rollout file matching this session's
// cwd and spawn time so concurrent Codex sessions in the same directory never share one transcript.
func claimCodexTranscript(sess *state.Session) (string, string) {
	var chosenPath, chosenSID string
	_ = state.Update(func(st *state.Store) error {
		cur, ok := st.Sessions[sess.Name]
		if !ok || (sess.Generation != "" && cur.Generation != sess.Generation) {
			return nil
		}
		if cur.TranscriptPath != "" {
			chosenPath = cur.TranscriptPath
			chosenSID = cur.SessionID
			return nil
		}
		claimed := map[string]bool{}
		for _, other := range st.Sessions {
			if other != nil && other.Name != sess.Name && other.TranscriptPath != "" {
				claimed[other.TranscriptPath] = true
			}
		}
		p, sid := findCodexTranscriptWithClaims(sess.CWD, sess.CreatedAt, claimed)
		if p == "" {
			return nil
		}
		cur.TranscriptPath = p
		if sid != "" {
			cur.SessionID = sid
		}
		chosenPath = p
		chosenSID = sid
		return nil
	})
	return chosenPath, chosenSID
}

func findCodexTranscript(cwd string, createdAt time.Time, selfName string) (string, string) {
	claimed := map[string]bool{}
	if st, err := state.Load(); err == nil {
		for _, s := range st.Sessions {
			if s.Name != selfName && s.TranscriptPath != "" {
				claimed[s.TranscriptPath] = true
			}
		}
	}
	return findCodexTranscriptWithClaims(cwd, createdAt, claimed)
}

// findCodexTranscriptByID locates the Codex JSONL rollout file for an exact
// thread/session ID (used by headless codex spawns and quota detection).
func findCodexTranscriptByID(sessionID string, ref time.Time) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || strings.ContainsAny(sessionID, `/\*?[]`) {
		return ""
	}
	codexDir, err := codexHomeDir()
	if err != nil {
		return ""
	}
	sessionsRoot := filepath.Join(codexDir, "sessions")
	if ref.IsZero() {
		ref = time.Now()
	}
	dateDirs := map[string]bool{}
	for _, t := range []time.Time{ref, ref.UTC(), time.Now(), time.Now().UTC(), ref.Add(-24 * time.Hour), ref.Add(24 * time.Hour)} {
		d := filepath.Join(sessionsRoot, t.Format("2006"), t.Format("01"), t.Format("02"))
		dateDirs[d] = true
	}
	dirs := make([]string, 0, len(dateDirs))
	for dir := range dateDirs {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)

	// Fast path: Codex rollout filenames normally end with -<session_id>.jsonl.
	for _, dir := range dirs {
		matches, err := filepath.Glob(filepath.Join(dir, "rollout-*-"+sessionID+".jsonl"))
		if err == nil && len(matches) > 0 {
			sort.Strings(matches)
			return matches[len(matches)-1]
		}
	}
	// Fallback: inspect session_meta in rollout files from those date directories.
	for _, dir := range dirs {
		matches, err := filepath.Glob(filepath.Join(dir, "rollout-*.jsonl"))
		if err != nil {
			continue
		}
		sort.Strings(matches)
		for _, p := range matches {
			_, sid, _ := readCodexSessionMeta(p)
			if sid == sessionID {
				return p
			}
		}
	}
	return ""
}

func findCodexTranscriptWithClaims(cwd string, createdAt time.Time, claimed map[string]bool) (string, string) {
	codexDir, err := codexHomeDir()
	if err != nil {
		return "", ""
	}
	sessionsRoot := filepath.Join(codexDir, "sessions")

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
	// Require explicit session_meta timestamp within [createdAt-2s, createdAt+90s] and exact cwd match
	// so we never attach to an older parent Codex session or an unrelated later session.
	minCreated := ref.Add(-2 * time.Second)
	maxCreated := ref.Add(90 * time.Second)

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
			// Require verified metadata (non-empty cwd and timestamp) to avoid misattribution.
			if wantCWD != "" && (metaCWD == "" || normalizePath(metaCWD) != wantCWD) {
				continue
			}
			if metaCreated.IsZero() || metaCreated.Before(minCreated) || metaCreated.After(maxCreated) {
				continue
			}
			cands = append(cands, candidate{path: p, sessionID: sid, created: metaCreated})
		}
	}
	if len(cands) == 0 {
		return "", ""
	}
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

	linesRead := 0
	_ = scanJSONLLines(f, func(line string) {
		if linesRead >= 5 || cwd != "" {
			return
		}
		linesRead++
		if !strings.HasPrefix(line, "{") {
			return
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
			return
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
			cwd = entry.Payload.CWD
			sessionID = sid
		}
	})
	return cwd, sessionID, created
}

func parseCodexTranscriptFile(path string) (string, turnUsage, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", turnUsage{}, false
	}
	defer func() { _ = f.Close() }()

	var lastMsg string
	var fallbackMsg string
	var turnCompleted bool
	var sawTurnStart bool
	var totalUsage turnUsage

	scanErr := scanJSONLLines(f, func(line string) {
		if !strings.HasPrefix(line, "{") {
			return
		}
		var entry struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return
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
				return
			}
			switch ev.Type {
			case "task_started", "user_message":
				sawTurnStart = true
				turnCompleted = false
				lastMsg = ""
				fallbackMsg = ""
			case "task_complete":
				turnCompleted = true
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
				return
			}
			if item.Type == "message" && item.Role == "user" {
				sawTurnStart = true
				turnCompleted = false
				lastMsg = ""
				fallbackMsg = ""
				return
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
	})
	if scanErr != nil {
		return "", totalUsage, false
	}

	// If a turn started and has NOT emitted task_complete yet, do not mistake progress text for a final answer.
	if sawTurnStart && !turnCompleted {
		return "", totalUsage, false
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
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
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
	scanErr := scanJSONLLines(f, func(line string) {
		if !strings.HasPrefix(line, "{") {
			return
		}
		var entry piLine
		if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Type != "message" || entry.Message == nil {
			return
		}
		switch entry.Message.Role {
		case "user":
			// Handle both string and block-array user content.
			turnTexts = nil
		case "assistant":
			if u := entry.Message.Usage; u != nil {
				totalUsage.InputTokens += u.Input
				totalUsage.OutputTokens += u.Output
				if u.Cost != nil {
					totalUsage.CostUSD += u.Cost.Total
				}
			}
			if txt := extractTextBlocks(entry.Message.Content); txt != "" {
				turnTexts = append(turnTexts, txt)
			}
		}
	})
	if scanErr != nil || len(turnTexts) == 0 {
		return "", totalUsage, false
	}
	return turnTexts[len(turnTexts)-1], totalUsage, true
}

func extractTextBlocks(raw json.RawMessage) string {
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

	usageByMsgID := map[string]turnUsage{}
	var anonUsage turnUsage
	// Group text fragments belonging to the same assistant message.id so multi-chunk messages aren't truncated.
	type msgGroup struct {
		id    string
		parts []string
	}
	var turnGroups []msgGroup

	scanErr := scanJSONLLines(f, func(line string) {
		if !strings.HasPrefix(line, "{") {
			return
		}
		var entry claudeLine
		if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Message == nil {
			return
		}
		if entry.Type == "user" || entry.Message.Role == "user" {
			if isClaudeTextUserMessage(entry.Message.Content) {
				turnGroups = nil
			}
			return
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
			if txt := extractTextBlocks(entry.Message.Content); txt != "" {
				id := entry.Message.ID
				if id != "" && len(turnGroups) > 0 && turnGroups[len(turnGroups)-1].id == id {
					turnGroups[len(turnGroups)-1].parts = append(turnGroups[len(turnGroups)-1].parts, txt)
				} else {
					turnGroups = append(turnGroups, msgGroup{id: id, parts: []string{txt}})
				}
			}
		}
	})
	if scanErr != nil {
		return "", turnUsage{}, false
	}

	totalUsage := anonUsage
	for _, u := range usageByMsgID {
		totalUsage.InputTokens += u.InputTokens
		totalUsage.OutputTokens += u.OutputTokens
	}

	if len(turnGroups) == 0 {
		return "", totalUsage, false
	}
	last := turnGroups[len(turnGroups)-1]
	return strings.Join(last.parts, "\n\n"), totalUsage, true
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
