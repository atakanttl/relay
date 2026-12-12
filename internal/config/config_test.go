package config

import "testing"

func TestNormalizeBrand(t *testing.T) {
	cases := map[string]string{
		"codex":       "codex",
		"OpenAI":      "codex",
		"claude":      "claude",
		"claude-code": "claude",
		"agy":         "agy",
		"gemini":      "agy",
		"antigravity": "agy",
		"opencode":    "opencode",
		"opencode-go": "opencode",
	}
	for in, want := range cases {
		got, err := NormalizeBrand(in)
		if err != nil {
			t.Fatalf("NormalizeBrand(%q) unexpected error: %v", in, err)
		}
		if got != want {
			t.Fatalf("NormalizeBrand(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveModel(t *testing.T) {
	cfg := DefaultConfig()
	got, err := cfg.ResolveModel("codex", "luna")
	if err != nil || got != "gpt-6-luna" {
		t.Fatalf("ResolveModel(codex, luna) = (%q, %v), want gpt-6-luna", got, err)
	}
	got, err = cfg.ResolveModel("codex", "")
	if err != nil || got != "gpt-6.2-sol" {
		t.Fatalf("ResolveModel(codex, '') = (%q, %v), want gpt-6.2-sol", got, err)
	}
	got, err = cfg.ResolveModel("agy", "neon")
	if err != nil || got != "gemini-4-neon-high" {
		t.Fatalf("ResolveModel(agy, neon) = (%q, %v), want gemini-4-neon-high", got, err)
	}
	got, err = cfg.ResolveModel("claude", "custom-model-id")
	if err != nil || got != "custom-model-id" {
		t.Fatalf("ResolveModel(claude, custom) = (%q, %v), want custom-model-id", got, err)
	}
}

func TestPerModelEffortIsolation(t *testing.T) {
	cfg := DefaultConfig()
	cfg.SetModelEffort("codex", "gpt-6.2-sol", "ultra")
	if got := cfg.ResolveEffort("codex", "gpt-6.2-sol", ""); got != "ultra" {
		t.Fatalf("gpt-6.2-sol effort = %q, want ultra", got)
	}
	if got := cfg.ResolveEffort("codex", "gpt-6-luna", ""); got != "" {
		t.Fatalf("gpt-6-luna effort bled from default model: got %q, want empty", got)
	}
}
