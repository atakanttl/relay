package backend

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
	_ = os.MkdirAll(dir, 0o755)
	return filepath.Join(dir, name+".jsonl")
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
	}
	return "", turnUsage{}, false
}

func findClaudeTranscript(sessionID string) string {
	home, err := os.UserHomeDir()
	if err != nil || sessionID == "" {
		return ""
	}
	matches, err := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", sessionID+".jsonl"))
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
			// New turn started — reset turn texts so we only return the latest turn's reply.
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
	// Return the final assistant text block(s) of the latest turn (skipping earlier narration before tool calls if a final answer exists).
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
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
			Usage   *struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		} `json:"message"`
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
		var entry claudeLine
		if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Message == nil {
			continue
		}
		if entry.Type == "user" || entry.Message.Role == "user" {
			// Only reset on real text user prompts (skip tool_result user entries).
			if isClaudeTextUserMessage(entry.Message.Content) {
				turnTexts = nil
			}
			continue
		}
		if entry.Type == "assistant" || entry.Message.Role == "assistant" {
			if u := entry.Message.Usage; u != nil {
				totalUsage.InputTokens += u.InputTokens
				totalUsage.OutputTokens += u.OutputTokens
			}
			if txt := extractClaudeContentText(entry.Message.Content); txt != "" {
				turnTexts = append(turnTexts, txt)
			}
		}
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
