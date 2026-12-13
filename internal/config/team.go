package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"os/exec"
	"path"
	"slices"
	"strings"
	"time"
)

// TeamConfig stores team presets, model selection and quota settings.
type TeamConfig struct {
	Default         string                `json:"default,omitempty"`
	Presets         map[string]TeamPreset `json:"presets,omitempty"`
	Roster          []string              `json:"roster,omitempty"`
	BrandOrder      []string              `json:"brand_order,omitempty"`
	ParallelDefault int                   `json:"parallel_default,omitempty"`
	ParallelMax     int                   `json:"parallel_max,omitempty"`
	FixRounds       int                   `json:"fix_rounds,omitempty"`
	OnLimit         string                `json:"on_limit,omitempty"`
	DefaultHold     string                `json:"default_hold,omitempty"`
	PlanKeys        map[string]string     `json:"plan_keys,omitempty"`
}

// TeamPreset lists models in preference order for each team role.
type TeamPreset struct {
	Lead     StringList `json:"lead,omitempty"`
	Workers  StringList `json:"workers,omitempty"`
	Large    StringList `json:"large,omitempty"`
	Reviewer StringList `json:"reviewer,omitempty"`
}

func (t TeamConfig) clone() TeamConfig {
	t.Roster = slices.Clone(t.Roster)
	t.BrandOrder = slices.Clone(t.BrandOrder)
	t.PlanKeys = maps.Clone(t.PlanKeys)
	t.Presets = maps.Clone(t.Presets)
	for name, p := range t.Presets {
		p.Lead = slices.Clone(p.Lead)
		p.Workers = slices.Clone(p.Workers)
		p.Large = slices.Clone(p.Large)
		p.Reviewer = slices.Clone(p.Reviewer)
		t.Presets[name] = p
	}
	return t
}

// StringList accepts either a JSON string or an array of strings.
type StringList []string

func (s *StringList) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var value string
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		*s = StringList{value}
		return nil
	}
	var values []string
	if err := json.Unmarshal(data, &values); err != nil {
		return err
	}
	*s = values
	return nil
}

func (s StringList) MarshalJSON() ([]byte, error) {
	if len(s) == 1 {
		return json.Marshal(s[0])
	}
	return json.Marshal([]string(s))
}

// ResolvedModel pairs a display spec with the concrete CLI and quota settings.
type ResolvedModel struct {
	Spec    string `json:"spec"`
	Brand   string `json:"brand"`
	Model   string `json:"model"`
	Effort  string `json:"effort,omitempty"`
	PlanKey string `json:"plan_key"`
}

func (c *Config) EffectiveBrandOrder() []string {
	if len(c.Team.BrandOrder) == 0 {
		return slices.Clone(BrandOrder)
	}
	order := slices.Clone(c.Team.BrandOrder)
	for i, name := range order {
		if brand, err := NormalizeBrand(name); err == nil {
			order[i] = brand
		}
	}
	return order
}

func (c *Config) EffectiveParallelDefault() int {
	if c.Team.ParallelDefault > 0 {
		return c.Team.ParallelDefault
	}
	return 3
}

func (c *Config) EffectiveParallelMax() int {
	if c.Team.ParallelMax > 0 {
		return c.Team.ParallelMax
	}
	return 6
}

func (c *Config) EffectiveFixRounds() int {
	if c.Team.FixRounds > 0 {
		return c.Team.FixRounds
	}
	return 2
}

func (c *Config) EffectiveOnLimit() string {
	switch mode := strings.ToLower(strings.TrimSpace(c.Team.OnLimit)); mode {
	case "wait", "stop":
		return mode
	default:
		return "switch"
	}
}

func (c *Config) EffectiveDefaultHold() time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(c.Team.DefaultHold)); err == nil && d > 0 {
		return d
	}
	return 5 * time.Hour
}

// PlanKey identifies the subscription that supplies a model's quota.
func (c *Config) PlanKey(brand, model string) string {
	if key := c.Team.planOverride(brand+":"+model, model); key != "" {
		return key
	}
	provider, _, _ := strings.Cut(model, "/")
	switch brand {
	case "claude":
		return "claude"
	case "codex":
		return "chatgpt"
	case "pi":
		switch provider {
		case "openai-codex":
			return "chatgpt"
		case "google-ai-ultra":
			return "google-ultra"
		case "opencode-go":
			return "opencode-go"
		}
	case "opencode":
		if provider == "opencode-go" {
			return "opencode-go"
		}
	case "agy":
		switch {
		case strings.HasPrefix(model, "gemini"):
			return "agy-gemini"
		case strings.HasPrefix(model, "claude"), strings.HasPrefix(model, "gpt"):
			return "agy-3p"
		}
	}
	return brand + ":" + provider
}

// Exact matches win (qualified first), then the longest literal prefix.
// Break ties by pattern length and spelling so map iteration cannot affect quota.
func (t TeamConfig) planOverride(qualified, model string) string {
	if key := t.PlanKeys[qualified]; key != "" {
		return key
	}
	if key := t.PlanKeys[model]; key != "" {
		return key
	}
	best, bestPrefix := "", -1
	var result string
	for pattern, key := range t.PlanKeys {
		if pattern == "" || key == "" {
			continue
		}
		if !matchPlanPattern(pattern, qualified) && !matchPlanPattern(pattern, model) {
			continue
		}
		n := strings.IndexAny(pattern, "*?[")
		if n < 0 {
			n = len(pattern)
		}
		winsTie := len(pattern) > len(best) || len(pattern) == len(best) && pattern < best
		if n > bestPrefix || n == bestPrefix && winsTie {
			best, bestPrefix, result = pattern, n, key
		}
	}
	return result
}

func matchPlanPattern(pattern, name string) bool {
	// Plain prefixes and a trailing * can span provider/model separators.
	prefix := strings.TrimSuffix(pattern, "*")
	if !strings.ContainsAny(prefix, "*?[") {
		return strings.HasPrefix(name, prefix)
	}
	matched, _ := path.Match(pattern, name)
	return matched
}

// ResolveAny resolves a brand default, qualified model or bare model name.
// Only qualified names can pass through unsynced model IDs to ResolveModel.
func (c *Config) ResolveAny(spec string) (ResolvedModel, error) {
	name, override, explicit := strings.Cut(spec, "@")
	name = strings.TrimSpace(name)
	if name == "" || explicit && (strings.TrimSpace(override) == "" || strings.Contains(override, "@")) {
		return ResolvedModel{}, fmt.Errorf("invalid model spec %q", spec)
	}
	brand, requested, err := c.modelRequest(name)
	if err != nil {
		return ResolvedModel{}, err
	}
	model, err := c.ResolveModel(brand, requested)
	if err != nil {
		return ResolvedModel{}, err
	}
	if strings.TrimSpace(model) == "" {
		return ResolvedModel{}, fmt.Errorf("empty model for %q", spec)
	}

	display := model
	if alias := strings.ToLower(requested); alias != "" && c.Brands[brand].Aliases[alias] == model {
		display = alias
	}
	var effort string
	if explicit {
		effort, err = c.ValidateEffort(brand, model, override)
		if err != nil {
			return ResolvedModel{}, err
		}
		display += "@" + effort
	} else {
		effort = c.ResolveEffort(brand, model, "")
	}
	return ResolvedModel{
		Spec: brand + ":" + display, Brand: brand, Model: model,
		Effort: effort, PlanKey: c.PlanKey(brand, model),
	}, nil
}

func (c *Config) modelRequest(name string) (brand, requested string, err error) {
	if prefix, id, ok := strings.Cut(name, ":"); ok {
		id = strings.TrimSpace(id)
		if id == "" {
			return "", "", fmt.Errorf("missing model after ':' in %q", name)
		}
		brand, err := NormalizeBrand(prefix)
		return brand, id, err
	}
	if brand, err := NormalizeBrand(name); err == nil {
		return brand, "", nil
	}
	alias := strings.ToLower(name)
	for _, brand := range c.EffectiveBrandOrder() {
		b := c.Brands[brand]
		if _, ok := b.Aliases[alias]; ok || slices.Contains(b.Models, name) {
			return brand, name, nil
		}
	}
	return "", "", fmt.Errorf("unknown model or alias %q (try brand:model)", name)
}

var lookPath = exec.LookPath

// AutoRoster uses the configured roster or the first installed default per plan.
func (c *Config) AutoRoster() []string {
	if len(c.Team.Roster) != 0 {
		return slices.Clone(c.Team.Roster)
	}
	var roster []string
	seen := make(map[string]bool)
	for _, brand := range c.EffectiveBrandOrder() {
		b := c.Brands[brand]
		if b.Command == "" || strings.TrimSpace(b.Default) == "" {
			continue
		}
		if _, err := lookPath(b.Command); err != nil {
			continue
		}
		key := c.PlanKey(brand, b.Default)
		if !seen[key] {
			seen[key] = true
			roster = append(roster, brand+":"+b.Default)
		}
	}
	return roster
}

func splitPool(entries []string) []string {
	var specs []string
	for _, entry := range entries {
		for item := range strings.SplitSeq(entry, ",") {
			if spec := strings.TrimSpace(item); spec != "" {
				specs = append(specs, spec)
			}
		}
	}
	return specs
}

// ResolvePool expands all in place. Exclusions apply to the entire pool,
// regardless of their position, and match all efforts unless one is specified.
func (c *Config) ResolvePool(entries []string) ([]ResolvedModel, error) {
	var specs []string
	for _, entry := range splitPool(entries) {
		if strings.EqualFold(entry, "all") {
			specs = append(specs, splitPool(c.AutoRoster())...)
		} else {
			specs = append(specs, entry)
		}
	}

	type key struct{ brand, model, effort string }
	excluded := make(map[key]bool)
	seen := make(map[key]bool)
	var pool []ResolvedModel
	for _, entry := range specs {
		spec, exclude := strings.CutPrefix(entry, "-")
		if exclude {
			if brand, err := NormalizeBrand(spec); err == nil {
				excluded[key{brand: brand}] = true
				continue
			}
		}
		m, err := c.ResolveAny(spec)
		if err != nil {
			return nil, fmt.Errorf("pool entry %q: %w", entry, err)
		}
		k := key{m.Brand, m.Model, m.Effort}
		if exclude {
			if !strings.Contains(spec, "@") {
				k.effort = ""
			}
			excluded[k] = true
		} else if !seen[k] {
			seen[k] = true
			pool = append(pool, m)
		}
	}
	pool = slices.DeleteFunc(pool, func(m ResolvedModel) bool {
		return excluded[key{brand: m.Brand}] ||
			excluded[key{brand: m.Brand, model: m.Model}] ||
			excluded[key{m.Brand, m.Model, m.Effort}]
	})
	if len(pool) == 0 {
		return nil, fmt.Errorf("model pool is empty")
	}
	return pool, nil
}
