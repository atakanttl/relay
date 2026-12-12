package sync

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFetchCodexModels(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cache := `{
		"models": [
			{"slug": "gpt-6.3-astra", "supported_reasoning_levels": [{"effort":"low"},{"effort":"persistent"}]},
			{"slug": "gpt-6-luna", "supported_reasoning_levels": ["low", "medium"]}
		]
	}`
	if err := os.WriteFile(filepath.Join(codexDir, "models_cache.json"), []byte(cache), 0o644); err != nil {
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
	home := t.TempDir()
	t.Setenv("HOME", home)
	catDir := filepath.Join(home, ".claude", "cache", "model-catalog")
	if err := os.MkdirAll(catDir, 0o755); err != nil {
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
	if err := os.WriteFile(filepath.Join(catDir, "abc-cc.json"), []byte(catalog), 0o644); err != nil {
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
	if len(levels["claude-haiku-4-5-20251001"]) != 0 {
		t.Fatalf("expected no effort levels for legacy haiku, got %v", levels["claude-haiku-4-5-20251001"])
	}
}
