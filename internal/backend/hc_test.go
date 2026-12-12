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
