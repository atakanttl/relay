package backend

import "testing"

func TestExtractLatestReplyPi(t *testing.T) {
	screen := `[Skills]
  relay

 <hc from="t1c0">Say exactly: hi</hc>

 hi

 <hc from="t1c0">how are you</hc>

 I'm doing well, thanks for asking. How can I help you with the code in /Users/atakantatli/code/rig?

─────────────────────────────────────────────────────────────────────────────────────────

─────────────────────────────────────────────────────────────────────────────────────────
~/code/rig (main)
↑8 ↓44 R11k W117 CH99.5% $0.000 (sub) 0.5%/1.0M (auto) (anthropic) claude-haiku-5-5 • medium`

	got := extractLatestReply("pi", screen, "how are you")
	want := " I'm doing well, thanks for asking. How can I help you with the code in /Users/atakantatli/code/rig?"
	// cleanScreenOutput trims leading/trailing whitespace on the joined block.
	if got != "I'm doing well, thanks for asking. How can I help you with the code in /Users/atakantatli/code/rig?" {
		t.Fatalf("got %q, want trimmed reply (not %q)", got, want)
	}
}

func TestExtractLatestReplyCodex(t *testing.T) {
	screen := `  >_ OpenAI Codex (v0.177.1)
     ~/code/rig

› Remember 42

• Hello! I’ll remember 42.

  Worked for 1s • 15:53

› <hc from="t1bp">What was the secret number?</hc>

• 42

  Worked for <1s • 15:53

⚠ 5h limit: only 2% left

› Ask Codex to do anything`

	got := extractLatestReply("codex", screen, "What was the secret number?")
	if got != "• 42" {
		t.Fatalf("got %q, want %q", got, "• 42")
	}
}

func TestParsePiFooterStats(t *testing.T) {
	screen := `some reply
~/code/rig (main)
↑8 ↓44 R11k W117 CH99.5% $0.001 (sub) 0.5%/1.0M (auto)`
	inTok, outTok, cost, ok := parsePiFooterStats(screen)
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if inTok != 8 || outTok != 44 || cost != 0.001 {
		t.Fatalf("got (%d, %d, %v), want (8, 44, 0.001)", inTok, outTok, cost)
	}

	screenK := `↑1.2k ↓340 $0.015 (sub)`
	inTok, outTok, cost, ok = parsePiFooterStats(screenK)
	if !ok || inTok != 1200 || outTok != 340 || cost != 0.015 {
		t.Fatalf("got (%d, %d, %v, %v)", inTok, outTok, cost, ok)
	}

	if _, _, _, ok := parsePiFooterStats("no footer here"); ok {
		t.Fatalf("expected ok=false when footer absent")
	}
}

func TestExtractLatestReplyClaude(t *testing.T) {
	screen := ` ▐▛███▛█   Claude Code v2.1.346
▝▜██████▀  Haiku 5.5 · Claude Pro

❯ <hc from="t1d1">Say "ok" and nothing else.</hc>

⏺ ok

✻ Sautéed for 1s · done 5:24 PM

                                          ◐ medium · /effort
──────────────────────────────────────────────────────────────────────
❯`

	got := extractLatestReply("claude", screen, `Say "ok" and nothing else.`)
	if got != "ok" {
		t.Fatalf("got %q, want %q", got, "ok")
	}
}

func TestExtractLatestReplyOpenCode(t *testing.T) {
	screen := `  ┃  <hc from="t1d1">Say "ok" and nothing else.</hc>
  ┃                                                                                                                                                             Context
                                                                                                                                                                8,479 tokens
     ok                                                                                                                                                         1% used

     Build · DeepSeek V4.1 Flash 1017 · 2.0s · 30.9 tok/s · 1.9s ttft

  ┃
  ┃  Build auto · DeepSeek V4.1 Flash 1017 OpenCode Go
  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀`

	got := extractLatestReply("opencode", screen, `Say "ok" and nothing else.`)
	if got != "ok" {
		t.Fatalf("got %q, want %q", got, "ok")
	}
}
