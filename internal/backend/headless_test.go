package backend

import "testing"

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
