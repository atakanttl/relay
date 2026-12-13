package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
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
	Theme          string                 `json:"theme,omitempty"`
	Brands         map[string]BrandConfig `json:"brands"`
	Team           TeamConfig             `json:"team,omitempty,omitzero"`
}

// Path returns $XDG_CONFIG_HOME/relay/config.json or ~/.config/relay/config.json.
func Path() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "relay", "config.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "relay", "config.json"), nil
}

// Clone returns a deep copy of Config safe for concurrent mutation (e.g. TUI async sync).
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	out := &Config{
		DefaultTimeout: c.DefaultTimeout,
		Theme:          c.Theme,
		Brands:         make(map[string]BrandConfig, len(c.Brands)),
		Team:           c.Team.clone(),
	}
	for k, b := range c.Brands {
		bc := b
		bc.EffortLevels = append([]string(nil), b.EffortLevels...)
		bc.Models = append([]string(nil), b.Models...)
		bc.Aliases = make(map[string]string, len(b.Aliases))
		for ak, av := range b.Aliases {
			bc.Aliases[ak] = av
		}
		bc.ModelEfforts = make(map[string]string, len(b.ModelEfforts))
		for mk, mv := range b.ModelEfforts {
			bc.ModelEfforts[mk] = mv
		}
		bc.ModelLevels = make(map[string][]string, len(b.ModelLevels))
		for lk, lv := range b.ModelLevels {
			bc.ModelLevels[lk] = append([]string(nil), lv...)
		}
		out.Brands[k] = bc
	}
	return out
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
				DisplayName:  "OpenCode",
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

// Load reads config from disk, returning DefaultConfig() without side-effect writes if missing.
func Load() (*Config, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return DefaultConfig(), nil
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
		if b.Command == "" {
			if def, ok := defaults.Brands[k]; ok {
				b.Command = def.Command
			}
		}
		if b.Aliases == nil {
			b.Aliases = map[string]string{}
		} else {
			// Normalize alias keys to lowercase for deterministic lookups.
			norm := make(map[string]string, len(b.Aliases))
			keys := make([]string, 0, len(b.Aliases))
			for ak := range b.Aliases {
				keys = append(keys, ak)
			}
			sort.Strings(keys)
			for _, ak := range keys {
				lk := strings.ToLower(strings.TrimSpace(ak))
				if lk != "" {
					norm[lk] = b.Aliases[ak]
				}
			}
			b.Aliases = norm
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

func saveUnlocked(p string, cfg *Config) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, "config-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func withConfigLock(fn func(p string) error) error {
	p, err := Path()
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lockPath := filepath.Join(dir, "config.lock")
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lf.Close() }()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) }()
	return fn(p)
}

// Save writes config atomically under an exclusive flock with 0700/0600 permissions.
func Save(cfg *Config) error {
	return withConfigLock(func(p string) error {
		return saveUnlocked(p, cfg)
	})
}

// Update performs an atomic locked load-modify-save transaction on config.json
// so concurrent edits (e.g. `relay sync` + `relay effort`) never overwrite each other.
func Update(fn func(cfg *Config) error) (*Config, error) {
	var committed *Config
	err := withConfigLock(func(p string) error {
		cfg, err := Load()
		if err != nil {
			return err
		}
		if err := fn(cfg); err != nil {
			return err
		}
		if err := saveUnlocked(p, cfg); err != nil {
			return err
		}
		committed = cfg
		return nil
	})
	return committed, err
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
		return "", fmt.Errorf("unknown agent %q (supported: pi, codex, claude, agy/gemini, opencode)", raw)
	}
}

// ResolveModel returns the concrete model ID for an agent given an optional alias or model string.
func (c *Config) ResolveModel(brand, requested string) (string, error) {
	b, ok := c.Brands[brand]
	if !ok {
		return "", fmt.Errorf("agent %q not configured", brand)
	}
	req := strings.TrimSpace(requested)
	if req == "" {
		if strings.TrimSpace(b.Default) == "" {
			return "", fmt.Errorf("agent %q has no default model configured (pass -m <model> or set a default in `relay`)", brand)
		}
		return b.Default, nil
	}
	low := strings.ToLower(req)
	if target, ok := b.Aliases[low]; ok {
		return target, nil
	}
	return req, nil
}

// SupportedEfforts returns the supported effort levels for a given agent and model.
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

// ValidateEffort checks whether an explicit effort level is valid for brand+model.
func (c *Config) ValidateEffort(brand, model, effort string) (string, error) {
	req := strings.TrimSpace(effort)
	if req == "" {
		return "", nil
	}
	supported := c.SupportedEfforts(brand, model)
	if len(supported) == 0 {
		return "", fmt.Errorf("%s/%s does not support effort levels", brand, model)
	}
	for _, s := range supported {
		if strings.EqualFold(s, req) {
			return s, nil
		}
	}
	return "", fmt.Errorf("invalid effort %q for %s/%s (supported: %s)", effort, brand, model, strings.Join(supported, ", "))
}

// ResolveEffort returns the effective effort level for a brand+model given an optional explicit override.
// Saved efforts that are no longer supported after a sync are ignored; invalid explicit overrides are rejected by ValidateEffort.
func (c *Config) ResolveEffort(brand, model, requested string) string {
	if req := strings.TrimSpace(requested); req != "" {
		if valid, err := c.ValidateEffort(brand, model, req); err == nil {
			return valid
		}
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
	if eff, ok := b.ModelEfforts[model]; ok && eff != "" {
		for _, s := range supported {
			if strings.EqualFold(s, eff) {
				return s
			}
		}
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
