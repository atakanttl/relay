package backend

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/atakanttl/relay/internal/state"
)

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDetectQuotaCodex(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour).Unix()
	hit := writeTranscript(t,
		`{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":10,"resets_at":1}}}}`,
		`{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":100,"resets_at":`+itoa(reset)+`},"secondary":{"used_percent":40},"rate_limit_reached_type":"primary"}}}`)
	got := DetectQuota(&state.Session{Brand: "codex", TranscriptPath: hit}, nil, "all good", now)
	if !got.Hit || !got.ResetAt.Equal(time.Unix(reset, 0)) {
		t.Fatalf("hit: %+v", got)
	}
	warn := writeTranscript(t,
		`{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":96.5},"rate_limit_reached_type":null}}}`)
	got = DetectQuota(&state.Session{Brand: "codex", TranscriptPath: warn}, nil, "ok", now)
	if got.Hit || !got.EarlyWarn || got.UsedPercent != 96.5 {
		t.Fatalf("warn: %+v", got)
	}
	normal := writeTranscript(t,
		`{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":20}}}}`)
	got = DetectQuota(&state.Session{Brand: "codex", TranscriptPath: normal}, nil, "ok", now)
	if got.Hit || got.EarlyWarn {
		t.Fatalf("normal: %+v", got)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func claudeFixture(t *testing.T, text string, errFields string) string {
	return writeTranscript(t,
		`{"type":"user","message":{"role":"user","content":"do it"}}`,
		`{"type":"assistant",`+errFields+`"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"`+text+`"}]}}`)
}

func TestDetectQuotaClaude(t *testing.T) {
	ist, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	now := time.Date(2026, 12, 13, 0, 10, 0, 0, ist)
	p := claudeFixture(t, "You've hit your 5-hour limit · resets 1:30am (Europe/Istanbul)", `"isApiErrorMessage":true,"error":"rate_limit",`)
	got := DetectQuota(&state.Session{Brand: "claude", TranscriptPath: p}, nil, "", now)
	want := time.Date(2026, 12, 13, 1, 30, 0, 0, ist)
	if !got.Hit || !got.ResetAt.Equal(want) {
		t.Fatalf("got %+v want reset %v", got, want)
	}

	// Wraparound: 6pm UTC when it is already 20:00 UTC → next day.
	nowUTC := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
	p = claudeFixture(t, "You've hit your limit · resets 6pm (UTC)", `"isApiErrorMessage":true,"apiError":"usage_limit_reached",`)
	got = DetectQuota(&state.Session{Brand: "claude", TranscriptPath: p}, nil, "x", nowUTC)
	if !got.Hit || !got.ResetAt.Equal(time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)) {
		t.Fatalf("wrap: %+v", got)
	}

	// Normal assistant talking about rate limits: no hit.
	p = writeTranscript(t,
		`{"type":"user","message":{"role":"user","content":"explain"}}`,
		`{"type":"assistant","message":{"role":"assistant","model":"claude-x","content":[{"type":"text","text":"You hit your rate limit when HTTP 429 happens; resets 6pm (UTC)"}]}}`)
	if got = DetectQuota(&state.Session{Brand: "claude", TranscriptPath: p}, nil, "fine", nowUTC); got.Hit {
		t.Fatalf("false positive: %+v", got)
	}

	// An old error followed by a new user turn is not "latest".
	p = writeTranscript(t,
		`{"type":"assistant","isApiErrorMessage":true,"error":"rate_limit","message":{"role":"assistant","content":[{"type":"text","text":"limit"}]}}`,
		`{"type":"user","message":{"role":"user","content":"again"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}`)
	if got = DetectQuota(&state.Session{Brand: "claude", TranscriptPath: p}, nil, "ok", nowUTC); got.Hit {
		t.Fatalf("stale hit: %+v", got)
	}
}

func TestDetectQuotaPi(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	p := writeTranscript(t,
		`{"type":"message","message":{"role":"user","content":"go"}}`,
		`{"type":"message","message":{"role":"assistant","stopReason":"error","errorMessage":"429 RESOURCE_EXHAUSTED: quota exceeded, reset after 1h23m","content":[]}}`)
	got := DetectQuota(&state.Session{Brand: "pi", TranscriptPath: p}, nil, "", now)
	if !got.Hit || !got.ResetAt.Equal(now.Add(83*time.Minute)) {
		t.Fatalf("pi hit: %+v", got)
	}
	p = writeTranscript(t,
		`{"type":"message","message":{"role":"user","content":"go"}}`,
		`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"rate limit exceeded handling code"}]}}`)
	if got = DetectQuota(&state.Session{Brand: "pi", TranscriptPath: p}, nil, "done", now); got.Hit {
		t.Fatalf("pi normal: %+v", got)
	}
}

func TestDetectQuotaScreenFallback(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	for _, brand := range []string{"agy", "opencode"} {
		sess := &state.Session{Brand: brand}
		got := DetectQuota(sess, errors.New("exit 1"), "Error: usage limit reached, resets 6pm (UTC)", now)
		if !got.Hit || !got.ResetAt.Equal(time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)) {
			t.Fatalf("%s failed turn: %+v", brand, got)
		}
		if got = DetectQuota(sess, nil, "", now); got.Hit {
			t.Fatalf("%s empty clean: %+v", brand, got)
		}
		if got = DetectQuota(sess, nil, "I added `if err == rate limit exceeded` handling", now); got.Hit {
			t.Fatalf("%s successful output false positive: %+v", brand, got)
		}
	}
	got := DetectQuota(&state.Session{Brand: "agy"}, errors.New("RESOURCE_EXHAUSTED"), "", now)
	if !got.Hit {
		t.Fatalf("err-only: %+v", got)
	}
}

func TestDetectQuotaCodexResolvesBySessionID(t *testing.T) {
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)

	now := time.Now().UTC()
	dayDir := filepath.Join(codexHome, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(dayDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sid := "019c9999-aaaa-bbbb-cccc-1234567890ab"
	rollout := filepath.Join(dayDir, "rollout-2026-12-13T10-00-00-"+sid+".jsonl")
	content := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"` + sid + `","cwd":"/tmp/repo","timestamp":"` + now.Format(time.RFC3339) + `"}}`,
		`{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":96.5,"resets_at":1797163200}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(rollout, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	// Headless codex session with SessionID set but TranscriptPath empty must resolve rollout & detect early warn.
	got := DetectQuota(&state.Session{
		Brand:     "codex",
		Backend:   "headless",
		SessionID: sid,
		CreatedAt: now,
	}, nil, "all good", now)
	if !got.EarlyWarn || got.UsedPercent != 96.5 {
		t.Fatalf("expected codex early warn via SessionID lookup, got %+v", got)
	}
}
