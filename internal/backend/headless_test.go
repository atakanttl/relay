package backend

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/atakanttl/relay/internal/config"
)

func TestParseCodexJSONL(t *testing.T) {
	raw := `{"type":"thread.started","thread_id":"thr_123"}
{"type":"item.completed","item":{"type":"agent_message","text":"Hello from codex"}}`
	id, txt := parseCodexJSONL(raw)
	if id != "thr_123" {
		t.Fatalf("id = %q, want thr_123", id)
	}
	if txt != "Hello from codex" {
		t.Fatalf("txt = %q, want Hello from codex", txt)
	}
}

func TestParseGenericJSON(t *testing.T) {
	raw := `{"session_id":"sess_abc","result":"Hello from claude"}`
	id, txt := parseGenericJSON(raw)
	if id != "sess_abc" || txt != "Hello from claude" {
		t.Fatalf("got (%q, %q)", id, txt)
	}
}

func TestParseOpenCodeJSONL(t *testing.T) {
	raw := `{"type":"text","sessionID":"oc_99","part":{"type":"text","text":"Hello "}}
{"type":"text","sessionID":"oc_99","part":{"type":"text","text":"world"}}`
	id, txt := parseOpenCodeJSONL(raw)
	if id != "oc_99" || txt != "Hello world" {
		t.Fatalf("got (%q, %q)", id, txt)
	}
}

func TestParseClaudeUsage(t *testing.T) {
	raw := `{"session_id":"sess_1","result":"ok","total_cost_usd":0.0125,"usage":{"input_tokens":120,"output_tokens":45}}`
	id, txt, u := parseGenericJSONWithUsage(raw)
	if id != "sess_1" || txt != "ok" {
		t.Fatalf("got (%q, %q)", id, txt)
	}
	if u.InputTokens != 120 || u.OutputTokens != 45 || u.CostUSD != 0.0125 {
		t.Fatalf("unexpected usage: %+v", u)
	}
}

func TestParseCodexUsage(t *testing.T) {
	raw := `{"type":"thread.started","thread_id":"thr_1"}
{"type":"item.completed","item":{"type":"agent_message","text":"done"}}
{"type":"turn.completed","usage":{"input_tokens":200,"cached_input_tokens":50,"output_tokens":30}}`
	id, txt, u := parseCodexJSONLWithUsage(raw)
	if id != "thr_1" || txt != "done" {
		t.Fatalf("got (%q, %q)", id, txt)
	}
	if u.InputTokens != 200 || u.OutputTokens != 30 {
		t.Fatalf("unexpected usage: %+v", u)
	}
}

func TestParseOpenCodeUsage(t *testing.T) {
	raw := `{"type":"text","sessionID":"oc_1","part":{"type":"text","text":"hi","tokens":{"input":80,"output":20},"cost":0.004}}
{"type":"step_finish","sessionID":"oc_1","tokens":{"input":10,"output":5},"cost":0.001}`
	id, txt, u := parseOpenCodeJSONLWithUsage(raw)
	if id != "oc_1" || txt != "hi" {
		t.Fatalf("got (%q, %q)", id, txt)
	}
	if u.InputTokens != 90 || u.OutputTokens != 25 || u.CostUSD < 0.0049 || u.CostUSD > 0.0051 {
		t.Fatalf("unexpected usage: %+v", u)
	}
}

func TestSpawnHeadlessCodexPopulatesTranscriptPath(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)

	now := time.Now().UTC()
	dayDir := filepath.Join(codexHome, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(dayDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sid := "019c8888-1111-2222-3333-abcdefabcdef"
	rollout := filepath.Join(dayDir, "rollout-2026-12-13T10-00-00-"+sid+".jsonl")
	if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"id":"`+sid+`","cwd":"/tmp","timestamp":"`+now.Format(time.RFC3339)+`"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	fakeCodex := filepath.Join(t.TempDir(), "fake-codex")
	script := "#!/bin/sh\n" +
		`echo '{"type":"thread.started","thread_id":"` + sid + `"}'` + "\n" +
		`echo '{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}'` + "\n"
	if err := os.WriteFile(fakeCodex, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	bc := cfg.Brands["codex"]
	bc.Command = fakeCodex
	cfg.Brands["codex"] = bc

	res, err := Spawn(cfg, SpawnOpts{
		Brand:   "codex",
		Model:   "test-model",
		Name:    "cx-headless",
		CWD:     t.TempDir(),
		Prompt:  "hi",
		Backend: "headless",
		Timeout: 10,
	})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if res.Session.TranscriptPath != rollout {
		t.Fatalf("TranscriptPath = %q, want %q", res.Session.TranscriptPath, rollout)
	}
}
