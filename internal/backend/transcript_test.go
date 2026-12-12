package backend

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParsePiTranscriptFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "pi.jsonl")
	content := `{"type":"session","version":3,"id":"s1"}
{"type":"message","message":{"role":"user","content":[{"type":"text","text":"First question"}]}}
{"type":"message","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"First answer"}],"usage":{"input":100,"output":20,"cost":{"total":0.002}}}}
{"type":"message","message":{"role":"user","content":[{"type":"text","text":"Review everything"}]}}
{"type":"message","message":{"role":"assistant","content":[{"type":"thinking","thinking":"reading files"},{"type":"toolCall","name":"bash"}],"usage":{"input":200,"output":30,"cost":{"total":0.003}}}}
{"type":"message","message":{"role":"assistant","content":[{"type":"thinking","thinking":"done"},{"type":"text","text":"Final long review\n\nVerdict: ship it."}],"usage":{"input":300,"output":50,"cost":{"total":0.005}}}}
`
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	reply, u, ok := parsePiTranscriptFile(p)
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if reply != "Final long review\n\nVerdict: ship it." {
		t.Fatalf("unexpected reply: %q", reply)
	}
	if u.InputTokens != 600 || u.OutputTokens != 100 || u.CostUSD < 0.0099 || u.CostUSD > 0.0101 {
		t.Fatalf("unexpected usage: %+v", u)
	}
}

func TestParseClaudeTranscriptFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "claude.jsonl")
	content := `{"type":"user","message":{"role":"user","content":"Turn 1"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Answer 1"}],"usage":{"input_tokens":50,"output_tokens":10}}}
{"type":"user","message":{"role":"user","content":"Turn 2"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1"}],"usage":{"input_tokens":60,"output_tokens":15}}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Answer 2 full text"}],"usage":{"input_tokens":70,"output_tokens":25}}}
`
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	reply, u, ok := parseClaudeTranscriptFile(p)
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if reply != "Answer 2 full text" {
		t.Fatalf("unexpected reply: %q", reply)
	}
	if u.InputTokens != 180 || u.OutputTokens != 50 {
		t.Fatalf("unexpected usage: %+v", u)
	}
}
