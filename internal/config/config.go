package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// BrandOrder defines the canonical display order of supported brands.
var BrandOrder = []string{"pi", "codex", "claude", "agy", "opencode"}

// BrandConfig stores configuration for one agent CLI brand.
type BrandConfig struct {
	DisplayName  string              `json:"display_name"`
	Command      string              `json:"command"`
	Default      string              `json:"default"`
	Effort       string              `json:"effort,omitempty"`
	EffortLevels []string            `json:"effort_levels,omitempty"`
	ModelEfforts map[string]string   `json:"model_efforts,omitempty"`
	ModelLevels  map[string][]string `json:"model_levels,omitempty"`
	Aliases      map[string]string   `json:"aliases,omitempty"`
	Models       []string            `json:"models,omitempty"`
}

// Config is the top-level relay configuration persisted at ~/.config/relay/config.json.
type Config struct {
	DefaultTimeout int                    `json:"default_timeout"`
	Brands         map[string]BrandConfig `json:"brands"`
}

// Path returns ~/.config/relay/config.json.
func Path() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "relay", "config.json"), nil
}

// DefaultConfig returns sensible defaults matched to the local machine's installed CLIs.
func DefaultConfig() *Config {
	home, _ := os.UserHomeDir()
	opencodeBin := "opencode"
	if home != "" {
		candidate := filepath.Join(home, ".opencode", "bin", "opencode")
		if _, err := os.Stat(candidate); err == nil {
			opencodeBin = candidate
		}
	}

	return &Config{
		DefaultTimeout: 300,
		Brands: map[string]BrandConfig{
			"pi": {
				DisplayName:  "Pi (Multi-Provider)",
				Command:      "pi",
				Default:      "anthropic/claude-sonnet-5-5",
				EffortLevels: []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"},
				ModelEfforts: map[string]string{
					"anthropic/claude-sonnet-5-5": "high",
				},
				ModelLevels: map[string][]string{},
				Aliases: map[string]string{
					"sonnet":   "anthropic/claude-sonnet-5-5",
					"opus":     "anthropic/claude-opus-5-5",
					"haiku":    "anthropic/claude-haiku-5-5",
					"fable":    "anthropic/claude-fable-5-2",
					"hydrogen": "google-ai-ultra/gemini-4-hydrogen",
					"neon":     "google-ai-ultra/gemini-4-neon",
					"carbon":   "google-ai-ultra/gemini-4-carbon",
					"sol":      "openai-codex/gpt-6.2-sol",
					"astra":    "openai-codex/gpt-6.3-astra",
					"luna":     "openai-codex/gpt-6-luna",
				},
				Models: []string{
					"anthropic/claude-sonnet-5-5",
					"anthropic/claude-opus-5-5",
					"google-ai-ultra/gemini-4-hydrogen",
					"google-ai-ultra/gemini-4-neon",
					"openai-codex/gpt-6.2-sol",
					"openai-codex/gpt-6.3-astra",
					"openai-codex/gpt-6-luna",
				},
			},
			"codex": {
				DisplayName:  "Codex (OpenAI)",
				Command:      "codex",
				Default:      "gpt-6.2-sol",
				EffortLevels: []string{"low", "medium", "high", "xhigh", "max", "ultra"},
				ModelEfforts: map[string]string{
					"gpt-6.2-sol": "high",
				},
				ModelLevels: map[string][]string{},
				Aliases: map[string]string{
					"sol":   "gpt-6.2-sol",
					"astra": "gpt-6.3-astra",
					"luna":  "gpt-6-luna",
					"terra": "gpt-6.1-terra",
				},
				Models: []string{
					"gpt-6.3-astra",
					"gpt-6.2-sol",
					"gpt-6.2-astra",
					"gpt-6-luna",
					"gpt-6.1-terra",
					"gpt-6.1-sol",
					"gpt-6-astra",
					"gpt-6-sol",
				},
			},
			"claude": {
				DisplayName:  "Claude Code (Anthropic)",
				Command:      "claude",
				Default:      "sonnet",
				EffortLevels: []string{"low", "medium", "high", "xhigh", "max"},
				ModelEfforts: map[string]string{
					"sonnet": "medium",
				},
				ModelLevels: map[string][]string{},
				Aliases: map[string]string{
					"opus":   "opus",
					"sonnet": "sonnet",
					"haiku":  "haiku",
				},
				Models: []string{
					"sonnet",
					"opus",
					"haiku",
				},
			},
			"agy": {
				DisplayName:  "Antigravity (Gemini)",
				Command:      "agy",
				Default:      "gemini-4-hydrogen-high",
				EffortLevels: []string{"low", "medium", "high", "xhigh", "max"},
				ModelEfforts: map[string]string{
					"gemini-4-hydrogen-high": "high",
				},
				ModelLevels: map[string][]string{},
				Aliases: map[string]string{
					"hydrogen": "gemini-4-hydrogen-high",
					"neon":     "gemini-4-neon-high",
					"argon":    "gemini-4-argon-high",
					"sonnet":   "claude-sonnet-5-5-high",
					"opus":     "claude-opus-5-5-high",
				},
				Models: []string{
					"gemini-4-hydrogen-high",
					"gemini-4-neon-high",
					"gemini-4-argon-high",
					"claude-sonnet-5-5-high",
					"claude-opus-5-5-high",
				},
			},
			"opencode": {
				DisplayName:  "OpenCode Go",
				Command:      opencodeBin,
				Default:      "opencode-go/glm-5.3",
				EffortLevels: []string{"low", "medium", "high"},
				ModelEfforts: map[string]string{},
				ModelLevels:  map[string][]string{},
				Aliases: map[string]string{
					"glm":      "opencode-go/glm-5.3",
					"deepseek": "opencode-go/deepseek-v4.1-flash",
					"flash":    "opencode-go/deepseek-v4.1-flash",
				},
				Models: []string{
					"opencode-go/glm-5.3",
					"opencode-go/deepseek-v4.1-flash",
				},
			},
		},
	}
}

// Load reads config from ~/.config/relay/config.json, creating it with defaults if missing.
func Load() (*Config, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		cfg := DefaultConfig()
		if saveErr := Save(cfg); saveErr != nil {
			return cfg, nil
		}
		return cfg, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p, err)
	}
	if cfg.DefaultTimeout <= 0 {
		cfg.DefaultTimeout = 300
	}
	if cfg.Brands == nil {
		cfg.Brands = DefaultConfig().Brands
	}
	// Ensure maps, default brands, and default effort levels are initialized.
	defaults := DefaultConfig()
	for k, def := range defaults.Brands {
		if _, exists := cfg.Brands[k]; !exists {
			cfg.Brands[k] = def
		}
	}
	for k, b := range cfg.Brands {
		if b.Aliases == nil {
			b.Aliases = map[string]string{}
		}
		if b.ModelEfforts == nil {
			b.ModelEfforts = map[string]string{}
		}
		if b.ModelLevels == nil {
			b.ModelLevels = map[string][]string{}
		}
		if len(b.EffortLevels) == 0 {
			if def, ok := defaults.Brands[k]; ok {
				b.EffortLevels = def.EffortLevels
			}
		}
		// Migrate legacy brand-wide Effort into ModelEfforts[b.Default] only.
		if b.Effort != "" {
			if b.Default != "" && b.ModelEfforts[b.Default] == "" {
				b.ModelEfforts[b.Default] = b.Effort
			}
			b.Effort = ""
		}
		cfg.Brands[k] = b
	}
	return &cfg, nil
}

// Save writes config atomically to ~/.config/relay/config.json.
func Save(cfg *Config) error {
	p, err := Path()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// NormalizeBrand maps user-facing brand names to canonical keys.
func NormalizeBrand(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "pi":
		return "pi", nil
	case "codex", "openai":
		return "codex", nil
	case "claude", "claude-code", "claudecode", "cc", "anthropic":
		return "claude", nil
	case "agy", "gemini", "antigravity":
		return "agy", nil
	case "opencode", "opencode-go", "oc":
		return "opencode", nil
	default:
		return "", fmt.Errorf("unknown brand %q (supported: pi, codex, claude, agy/gemini, opencode)", raw)
	}
}

// ResolveModel returns the concrete model ID for a brand given an optional alias or model string.
func (c *Config) ResolveModel(brand, requested string) (string, error) {
	b, ok := c.Brands[brand]
	if !ok {
		return "", fmt.Errorf("brand %q not configured", brand)
	}
	req := strings.TrimSpace(requested)
	if req == "" {
		return b.Default, nil
	}
	low := strings.ToLower(req)
	for alias, target := range b.Aliases {
		if strings.ToLower(alias) == low {
			return target, nil
		}
	}
	return req, nil
}

// SupportedEfforts returns the supported effort levels for a given brand and model.
// If the model was explicitly synced with an empty slice, it returns nil (no effort supported).
func (c *Config) SupportedEfforts(brand, model string) []string {
	b, ok := c.Brands[brand]
	if !ok {
		return nil
	}
	if lvls, exists := b.ModelLevels[model]; exists {
		return lvls
	}
	return b.EffortLevels
}

// ResolveEffort returns the effective effort level for a brand+model given an optional explicit override.
// Efforts are strictly per-model (no brand-wide bleed across models).
func (c *Config) ResolveEffort(brand, model, requested string) string {
	if req := strings.TrimSpace(requested); req != "" {
		return req
	}
	b, ok := c.Brands[brand]
	if !ok {
		return ""
	}
	supported := c.SupportedEfforts(brand, model)
	if len(supported) == 0 {
		return ""
	}
	if eff, ok := b.ModelEfforts[model]; ok {
		return eff
	}
	return ""
}

// SetModelEffort saves a per-model effort choice without affecting any other model.
// Passing "" clears the effort for that model (falls back to CLI default).
func (c *Config) SetModelEffort(brand, model, effort string) {
	b, ok := c.Brands[brand]
	if !ok {
		return
	}
	if b.ModelEfforts == nil {
		b.ModelEfforts = map[string]string{}
	}
	if effort == "" {
		delete(b.ModelEfforts, model)
	} else {
		b.ModelEfforts[model] = effort
	}
	b.Effort = ""
	c.Brands[brand] = b
}

// HasModelEffort reports whether a model has an explicit per-model effort saved.
func (c *Config) HasModelEffort(brand, model string) (string, bool) {
	b, ok := c.Brands[brand]
	if !ok {
		return "", false
	}
	eff, exists := b.ModelEfforts[model]
	return eff, exists && eff != ""
}

// OrderedBrands returns brand keys in canonical order plus any custom brands sorted alphabetically.
func (c *Config) OrderedBrands() []string {
	seen := map[string]bool{}
	var out []string
	for _, b := range BrandOrder {
		if _, ok := c.Brands[b]; ok {
			out = append(out, b)
			seen[b] = true
		}
	}
	var extra []string
	for k := range c.Brands {
		if !seen[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	return append(out, extra...)
}
