package sync

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func isolateSyncEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	return home
}

func TestFetchCodexModels(t *testing.T) {
	home := isolateSyncEnv(t)
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cache := `{
		"models": [
			{"slug": "gpt-6.3-astra", "supported_reasoning_levels": [{"effort":"low"},{"effort":"persistent"}]},
			{"slug": "gpt-6-luna", "supported_reasoning_levels": ["low", "medium"]}
		]
	}`
	if err := os.WriteFile(filepath.Join(codexDir, "models_cache.json"), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}

	models, levels, err := fetchCodexModels()
	if err != nil {
		t.Fatalf("fetchCodexModels: %v", err)
	}
	if len(models) != 2 || models[0] != "gpt-6.3-astra" || models[1] != "gpt-6-luna" {
		t.Fatalf("unexpected models: %v", models)
	}
	if len(levels["gpt-6.3-astra"]) != 2 || levels["gpt-6.3-astra"][1] != "persistent" {
		t.Fatalf("unexpected astra levels: %v", levels["gpt-6.3-astra"])
	}
	if len(levels["gpt-6-luna"]) != 2 || levels["gpt-6-luna"][0] != "low" {
		t.Fatalf("unexpected luna levels: %v", levels["gpt-6-luna"])
	}
}

func TestFetchClaudeModels(t *testing.T) {
	home := isolateSyncEnv(t)
	catDir := filepath.Join(home, ".claude", "cache", "model-catalog")
	if err := os.MkdirAll(catDir, 0o700); err != nil {
		t.Fatal(err)
	}
	catalog := `{
		"catalog": {
			"config": {
				"models": [
					{"id": "claude-opus-5-5", "runtime": {"effort_levels": ["low", "high", "max"]}},
					{"id": "claude-haiku-4-5-20251001", "runtime": {}}
				]
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(catDir, "abc-cc.json"), []byte(catalog), 0o600); err != nil {
		t.Fatal(err)
	}

	models, levels, err := fetchClaudeModels()
	if err != nil {
		t.Fatalf("fetchClaudeModels: %v", err)
	}
	if len(models) < 5 || models[0] != "sonnet" || models[3] != "claude-opus-5-5" {
		t.Fatalf("unexpected models: %v", models)
	}
	if len(levels["claude-opus-5-5"]) != 3 || levels["claude-opus-5-5"][2] != "max" {
		t.Fatalf("unexpected opus levels: %v", levels["claude-opus-5-5"])
	}
	lvls, exists := levels["claude-haiku-4-5-20251001"]
	if !exists || len(lvls) != 0 {
		t.Fatalf("expected explicit empty slice for legacy haiku, got exists=%v lvls=%v", exists, lvls)
	}
}

func TestPiModelLevels(t *testing.T) {
	str := func(s string) *string { return &s }
	cases := []struct {
		name string
		m    piRPCModel
		want []string
	}{
		{"no reasoning", piRPCModel{Reasoning: false}, []string{}},
		{"default map", piRPCModel{Reasoning: true}, []string{"off", "minimal", "low", "medium", "high"}},
		{"neon-like", piRPCModel{Reasoning: true, ThinkingLevelMap: map[string]*string{
			"off": nil, "minimal": nil, "low": str("low"), "medium": str("medium"), "high": str("high"), "xhigh": str("xhigh"), "max": nil,
		}}, []string{"low", "medium", "high", "xhigh"}},
		{"opt-in max", piRPCModel{Reasoning: true, ThinkingLevelMap: map[string]*string{"max": str("max")}},
			[]string{"off", "minimal", "low", "medium", "high", "max"}},
	}
	for _, c := range cases {
		got := piModelLevels(c.m)
		if strings.Join(got, ",") != strings.Join(c.want, ",") || got == nil {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestAgyModelLevels(t *testing.T) {
	levels := agyModelLevels([]string{
		"gemini-4-neon-high", "gemini-4-neon-xhigh", "gemini-4-neon-medium", "gemini-4-neon-low",
		"gemini-4-carbon-medium", "gemini-4-carbon-high", "gemini-4-carbon-low",
		"gemini-pro-orchestrator-neon", "gemini-pro-orchestrator",
	})
	if got := strings.Join(levels["gemini-4-neon-high"], ","); got != "low,medium,high,xhigh" {
		t.Fatalf("neon levels = %q", got)
	}
	if got := strings.Join(levels["gemini-4-carbon-low"], ","); got != "low,medium,high" {
		t.Fatalf("carbon levels = %q", got)
	}
	if _, ok := levels["gemini-pro-orchestrator"]; ok {
		t.Fatalf("unsuffixed model should fall back to brand levels")
	}
}
