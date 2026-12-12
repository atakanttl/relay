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
