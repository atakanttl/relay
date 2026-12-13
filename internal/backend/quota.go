package backend

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/state"
)

// QuotaInfo describes a detected subscription/API quota exhaustion (or early warning).
type QuotaInfo struct {
	Hit         bool      `json:"hit"`
	ResetAt     time.Time `json:"reset_at,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	EarlyWarn   bool      `json:"early_warn,omitempty"`
	UsedPercent float64   `json:"used_percent,omitempty"`
}

const quotaEarlyWarnPercent = 95.0

// DetectQuota inspects a finished turn for quota exhaustion (§9.2).
//
// Structured transcript signals (codex, claude, pi) are checked on every turn,
// even when turnErr is nil. The screen/stderr fallback runs only when the turn
// ended abnormally (turnErr != nil) or produced no output.
func DetectQuota(sess *state.Session, turnErr error, output string, now time.Time) QuotaInfo {
	if sess == nil {
		return QuotaInfo{}
	}
	var info QuotaInfo
	structuredOK := false
	switch sess.Brand {
	case "codex":
		path := sess.TranscriptPath
		if path == "" && sess.SessionID != "" {
			path = findCodexTranscriptByID(sess.SessionID, sess.CreatedAt)
		}
		if path != "" {
			info, structuredOK = detectCodexQuota(path, now)
		}
	case "claude":
		path := sess.TranscriptPath
		if path == "" {
			path = findClaudeTranscript(sess.SessionID)
		}
		if path != "" {
			info, structuredOK = detectClaudeQuota(path, now)
		}
	case "pi":
		if sess.TranscriptPath != "" {
			info, structuredOK = detectPiQuota(sess.TranscriptPath, now)
		}
	}
	if info.Hit {
		return info
	}
	if structuredOK {
		return info
	}
	// Screen/stderr fallback: only on abnormal or empty turn end.
	if turnErr == nil && strings.TrimSpace(output) != "" {
		return info
	}
	text := output
	if turnErr != nil {
		text += "\n" + turnErr.Error()
	}
	if reason, ok := matchQuotaText(text); ok {
		return QuotaInfo{Hit: true, Reason: reason, ResetAt: parseResetTime(text, now)}
	}
	return info
}

var quotaTextRe = regexp.MustCompile(`(?i)(usage limit reached|hit your [\w\- ]{0,20}limit|rate[ _-]?limit(?:ed| exceeded| reached)|http 429|status(?: code)?:? 429|resource_exhausted|quota exceeded|exceeded your (?:current )?quota|too many requests)`)

func matchQuotaText(text string) (string, bool) {
	m := quotaTextRe.FindStringSubmatchIndex(text)
	if m == nil {
		return "", false
	}
	// Report the line containing the match.
	start := strings.LastIndex(text[:m[0]], "\n") + 1
	end := strings.Index(text[m[1]:], "\n")
	if end < 0 {
		end = len(text)
	} else {
		end += m[1]
	}
	return truncateReason(strings.TrimSpace(text[start:end])), true
}

func truncateReason(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 240 {
		s = s[:240] + "…"
	}
	return s
}

var (
	clockResetRe = regexp.MustCompile(`(?i)resets?\s+(?:at\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)\s*(?:\(([^)]+)\))?`)
	afterResetRe = regexp.MustCompile(`(?i)(?:reset(?:s)?|retry|try again)\s+(?:after|in)\s+((?:\d+(?:\.\d+)?[hms]\s*)+)`)
	isoResetRe   = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:?\d{2})`)
)

// parseResetTime extracts a reset time from error text, relative to now. Zero if none found.
func parseResetTime(text string, now time.Time) time.Time {
	if m := afterResetRe.FindStringSubmatch(text); m != nil {
		if d, err := time.ParseDuration(strings.ReplaceAll(strings.TrimSpace(m[1]), " ", "")); err == nil && d > 0 {
			return now.Add(d)
		}
	}
	if m := clockResetRe.FindStringSubmatch(text); m != nil {
		h, _ := strconv.Atoi(m[1])
		min := 0
		if m[2] != "" {
			min, _ = strconv.Atoi(m[2])
		}
		if h >= 1 && h <= 12 && min < 60 {
			if strings.EqualFold(m[3], "pm") && h != 12 {
				h += 12
			} else if strings.EqualFold(m[3], "am") && h == 12 {
				h = 0
			}
			loc := now.Location()
			if tz := strings.TrimSpace(m[4]); tz != "" {
				if l, err := time.LoadLocation(tz); err == nil {
					loc = l
				} else if strings.EqualFold(tz, "utc") {
					loc = time.UTC
				}
			}
			ln := now.In(loc)
			t := time.Date(ln.Year(), ln.Month(), ln.Day(), h, min, 0, 0, loc)
			if !t.After(now) {
				t = t.AddDate(0, 0, 1)
			}
			return t
		}
	}
	if m := isoResetRe.FindString(text); m != "" {
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05Z07:00", "2006-01-02T15:04Z07:00"} {
			if t, err := time.Parse(layout, m); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

// timeFromAny converts unix seconds (number/numeric string) or RFC3339 to a time.
func timeFromAny(v any) time.Time {
	switch n := v.(type) {
	case float64:
		if n > 1e12 {
			return time.UnixMilli(int64(n))
		}
		if n > 0 {
			return time.Unix(int64(n), 0)
		}
	case string:
		if t, err := time.Parse(time.RFC3339, n); err == nil {
			return t
		}
		if f, err := strconv.ParseFloat(n, 64); err == nil {
			return timeFromAny(f)
		}
	}
	return time.Time{}
}

func detectCodexQuota(path string, now time.Time) (QuotaInfo, bool) {
	f, err := os.Open(path)
	if err != nil {
		return QuotaInfo{}, false
	}
	defer func() { _ = f.Close() }()

	var latest map[string]any
	_ = scanJSONLLines(f, func(line string) {
		if !strings.HasPrefix(line, "{") || !strings.Contains(line, "token_count") {
			return
		}
		var evt map[string]any
		if json.Unmarshal([]byte(line), &evt) != nil {
			return
		}
		p := evt
		if pl, ok := evt["payload"].(map[string]any); ok {
			p = pl
		}
		if p["type"] != "token_count" {
			return
		}
		latest = p
	})
	if latest == nil {
		return QuotaInfo{}, true
	}
	rl, _ := latest["rate_limits"].(map[string]any)
	if rl == nil {
		return QuotaInfo{}, true
	}
	var info QuotaInfo
	windows := map[string]map[string]any{}
	var maxUsed float64
	for _, k := range []string{"primary", "secondary"} {
		w, _ := rl[k].(map[string]any)
		if w == nil {
			continue
		}
		windows[k] = w
		if u := floatFromAny(w["used_percent"]); u > maxUsed {
			maxUsed = u
		}
	}
	resetOf := func(w map[string]any) time.Time {
		if t := timeFromAny(w["resets_at"]); !t.IsZero() {
			return t
		}
		if s := floatFromAny(w["resets_in_seconds"]); s > 0 {
			return now.Add(time.Duration(s) * time.Second)
		}
		return time.Time{}
	}
	if maxUsed >= quotaEarlyWarnPercent {
		info.EarlyWarn = true
		info.UsedPercent = maxUsed
	}
	if reached, _ := rl["rate_limit_reached_type"].(string); strings.TrimSpace(reached) != "" {
		info.Hit = true
		info.Reason = "codex rate limit reached: " + reached
		key := "primary"
		if strings.Contains(strings.ToLower(reached), "secondary") || strings.Contains(strings.ToLower(reached), "week") {
			key = "secondary"
		}
		if w := windows[key]; w != nil {
			info.ResetAt = resetOf(w)
		}
		if info.ResetAt.IsZero() {
			for _, w := range windows {
				if t := resetOf(w); t.After(info.ResetAt) {
					info.ResetAt = t
				}
			}
		}
		if info.UsedPercent == 0 {
			info.UsedPercent = maxUsed
		}
	} else if info.EarlyWarn {
		info.Reason = fmt.Sprintf("codex usage at %.0f%%", maxUsed)
	}
	return info, true
}

func detectClaudeQuota(path string, now time.Time) (QuotaInfo, bool) {
	f, err := os.Open(path)
	if err != nil {
		return QuotaInfo{}, false
	}
	defer func() { _ = f.Close() }()

	type line struct {
		Type              string `json:"type"`
		IsAPIErrorMessage bool   `json:"isApiErrorMessage"`
		Error             string `json:"error"`
		APIError          string `json:"apiError"`
		Message           *struct {
			Role    string          `json:"role"`
			Model   string          `json:"model"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	var info QuotaInfo
	_ = scanJSONLLines(f, func(l string) {
		if !strings.HasPrefix(l, "{") {
			return
		}
		var e line
		if json.Unmarshal([]byte(l), &e) != nil || e.Message == nil {
			return
		}
		if e.Type == "user" || e.Message.Role == "user" {
			if isClaudeTextUserMessage(e.Message.Content) {
				info = QuotaInfo{} // new turn
			}
			return
		}
		if e.Type != "assistant" && e.Message.Role != "assistant" {
			return
		}
		text := extractTextBlocks(e.Message.Content)
		limitText := regexp.MustCompile(`(?i)\blimit\b|usage|quota|rate`).MatchString(text)
		hit := e.IsAPIErrorMessage && (e.Error == "rate_limit" || e.APIError == "usage_limit_reached" ||
			(e.Message.Model == "<synthetic>" && limitText))
		if hit {
			info = QuotaInfo{Hit: true, Reason: truncateReason(text), ResetAt: parseResetTime(text, now)}
			if info.Reason == "" {
				info.Reason = "claude rate limit"
			}
		}
	})
	return info, true
}

func detectPiQuota(path string, now time.Time) (QuotaInfo, bool) {
	f, err := os.Open(path)
	if err != nil {
		return QuotaInfo{}, false
	}
	defer func() { _ = f.Close() }()

	type line struct {
		Type         string `json:"type"`
		ErrorMessage string `json:"errorMessage"`
		Message      *struct {
			Role         string          `json:"role"`
			StopReason   string          `json:"stopReason"`
			ErrorMessage string          `json:"errorMessage"`
			Content      json.RawMessage `json:"content"`
		} `json:"message"`
	}
	piQuotaRe := regexp.MustCompile(`(?i)\b429\b|resource_exhausted|quota|rate[ _-]?limit|usage limit|too many requests`)
	var info QuotaInfo
	_ = scanJSONLLines(f, func(l string) {
		if !strings.HasPrefix(l, "{") {
			return
		}
		var e line
		if json.Unmarshal([]byte(l), &e) != nil {
			return
		}
		errText := e.ErrorMessage
		if e.Message != nil {
			if e.Message.Role == "user" {
				info = QuotaInfo{} // new turn
				return
			}
			if e.Message.Role != "assistant" {
				return
			}
			if errText == "" {
				errText = e.Message.ErrorMessage
			}
			if errText == "" && e.Message.StopReason == "error" {
				errText = extractTextBlocks(e.Message.Content)
			}
		}
		if errText == "" {
			return
		}
		if piQuotaRe.MatchString(errText) {
			info = QuotaInfo{Hit: true, Reason: truncateReason(errText), ResetAt: parseResetTime(errText, now)}
		}
	})
	return info, true
}
