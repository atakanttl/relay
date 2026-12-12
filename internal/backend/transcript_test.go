package backend

import (
	"os"
	"path/filepath"
	"testing"
	"time"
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
{"type":"assistant","message":{"id":"msg_1","role":"assistant","content":[{"type":"text","text":"Answer 1"}],"usage":{"input_tokens":50,"output_tokens":10}}}
{"type":"user","message":{"role":"user","content":"Turn 2"}}
{"type":"assistant","message":{"id":"msg_2","role":"assistant","content":[{"type":"tool_use","id":"t1"}],"usage":{"input_tokens":60,"output_tokens":15}}}
{"type":"assistant","message":{"id":"msg_2","role":"assistant","content":[{"type":"text","text":"interim"}],"usage":{"input_tokens":60,"output_tokens":15}}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}
{"type":"assistant","message":{"id":"msg_3","role":"assistant","content":[{"type":"text","text":"Answer 2 full text"}],"usage":{"input_tokens":70,"output_tokens":25}}}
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

func TestFindAndParseCodexTranscriptFile(t *testing.T) {
	home := isolateBackendTestEnv(t)
	workDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	sessDir := filepath.Join(home, ".codex", "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Older parent Codex rollout in the SAME cwd must NOT be matched, even if modified later.
	parentPath := filepath.Join(sessDir, "rollout-2026-12-12T17-00-00-parent-uuid.jsonl")
	parentMetaTS := now.Add(-10 * time.Minute).UTC().Format(time.RFC3339Nano)
	parentContent := `{"type":"session_meta","payload":{"session_id":"parent-uuid","timestamp":"` + parentMetaTS + `","cwd":"` + workDir + `"}}` + "\n"
	if err := os.WriteFile(parentPath, []byte(parentContent), 0o644); err != nil {
		t.Fatal(err)
	}

	childMetaTS := now.UTC().Format(time.RFC3339Nano)
	rolloutPath := filepath.Join(sessDir, "rollout-2026-12-12T18-00-00-codex-uuid-1.jsonl")
	content := `{"type":"session_meta","payload":{"session_id":"codex-uuid-1","timestamp":"` + childMetaTS + `","cwd":"` + workDir + `"}}
{"type":"event_msg","payload":{"type":"task_started"}}
{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"Turn 1 reply"}}
{"type":"event_msg","payload":{"type":"task_started"}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1200,"output_tokens":45}}}}
{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"Turn 2 final reply"}}
`
	if err := os.WriteFile(rolloutPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	foundPath, foundSID := findCodexTranscript(workDir, now.Add(-1*time.Second), "codex-test")
	if foundPath != rolloutPath || foundSID != "codex-uuid-1" {
		t.Fatalf("findCodexTranscript = (%q, %q), want (%q, %q)", foundPath, foundSID, rolloutPath, "codex-uuid-1")
	}

	reply, u, ok := parseCodexTranscriptFile(foundPath)
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if reply != "Turn 2 final reply" {
		t.Fatalf("reply = %q, want %q", reply, "Turn 2 final reply")
	}
	if u.InputTokens != 1200 || u.OutputTokens != 45 {
		t.Fatalf("unexpected usage: %+v", u)
	}

	// An interrupted turn (task_started with no task_complete yet) must NOT return the earlier turn's answer.
	interruptedPath := filepath.Join(sessDir, "rollout-interrupted.jsonl")
	interrupted := `{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"Old answer"}}
{"type":"event_msg","payload":{"type":"task_started"}}
`
	if err := os.WriteFile(interruptedPath, []byte(interrupted), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _, ok := parseCodexTranscriptFile(interruptedPath); ok || got != "" {
		t.Fatalf("expected interrupted turn to return ok=false, got (%q, %v)", got, ok)
	}
}

func TestParsePiTranscriptSkipsOversizedLine(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "huge.jsonl")
	hugePayload := make([]byte, maxTranscriptLineBytes+1024)
	for i := range hugePayload {
		hugePayload[i] = 'a'
	}
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"message","message":{"role":"user","content":"turn 1"}}` + "\n")
	_, _ = f.WriteString(`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"old answer"}]}}` + "\n")
	_, _ = f.WriteString(`{"type":"message","message":{"role":"toolResult","content":"`)
	_, _ = f.Write(hugePayload)
	_, _ = f.WriteString(`"}}` + "\n")
	_, _ = f.WriteString(`{"type":"message","message":{"role":"user","content":"turn 2"}}` + "\n")
	_, _ = f.WriteString(`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"fresh answer after huge tool"}]}}` + "\n")
	_ = f.Close()

	reply, _, ok := parsePiTranscriptFile(p)
	if !ok || reply != "fresh answer after huge tool" {
		t.Fatalf("got (%q, %v), want fresh answer after oversized line", reply, ok)
	}
}
