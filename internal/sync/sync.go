package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/config"
)

// BrandResult describes what sync discovered for a single brand.
type BrandResult struct {
	Brand  string
	Source string
	Count  int
	Added  int
	Err    error
}

// All syncs model lists for all configured brands and saves the config.
func All(cfg *config.Config) []BrandResult {
	var results []BrandResult
	for _, brand := range cfg.OrderedBrands() {
		b := cfg.Brands[brand]
		var models []string
		var modelLevels map[string][]string
		var source string
		var err error

		switch brand {
		case "pi":
			source = "pi --list-models"
			models, err = fetchPiModels(b.Command)
		case "codex":
			source = "~/.codex/models_cache.json"
			models, modelLevels, err = fetchCodexModels()
		case "claude":
			source = "~/.claude/cache/model-catalog"
			models, modelLevels, err = fetchClaudeModels()
		case "opencode":
			source = "opencode models"
			models, err = fetchOpenCodeModels(b.Command)
		case "agy":
			source = "agy models"
			models, err = fetchAgyModels(b.Command)
		default:
			continue
		}

		res := BrandResult{Brand: brand, Source: source, Err: err}
		if err == nil && len(models) > 0 {
			existing := map[string]bool{}
			for _, m := range b.Models {
				existing[m] = true
			}
			added := 0
			for _, m := range models {
				if !existing[m] {
					added++
				}
			}
			// If the current default isn't in the synced models (e.g. fresh user with different subscriptions),
			// switch to the first discovered model so spawn works out of the box.
			hasDefault := false
			for _, m := range models {
				if m == b.Default {
					hasDefault = true
					break
				}
			}
			if !hasDefault {
				b.Default = models[0]
			}
			b.Models = models
			if modelLevels != nil {
				if b.ModelLevels == nil {
					b.ModelLevels = map[string][]string{}
				}
				for m, lvls := range modelLevels {
					b.ModelLevels[m] = lvls
				}
			}
			cfg.Brands[brand] = b
			res.Count = len(models)
			res.Added = added
		}
		results = append(results, res)
	}
	_ = config.Save(cfg)
	return results
}

func codexHomeDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv("CODEX_HOME")); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

func claudeConfigDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude"), nil
}

func fetchCodexModels() ([]string, map[string][]string, error) {
	codexDir, err := codexHomeDir()
	if err != nil {
		return nil, nil, err
	}
	p := filepath.Join(codexDir, "models_cache.json")
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, nil, err
	}
	var payload struct {
		Models []struct {
			Slug                     string            `json:"slug"`
			SupportedReasoningLevels []json.RawMessage `json:"supported_reasoning_levels"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	var out []string
	levels := map[string][]string{}
	for _, m := range payload.Models {
		s := strings.TrimSpace(m.Slug)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)

		var lvls []string
		for _, raw := range m.SupportedReasoningLevels {
			var str string
			if err := json.Unmarshal(raw, &str); err == nil && str != "" {
				lvls = append(lvls, str)
				continue
			}
			var obj struct {
				Effort string `json:"effort"`
			}
			if err := json.Unmarshal(raw, &obj); err == nil && obj.Effort != "" {
				lvls = append(lvls, obj.Effort)
			}
		}
		levels[s] = lvls
	}
	if len(out) == 0 {
		return nil, nil, fmt.Errorf("no models in %s", p)
	}
	return out, levels, nil
}

func fetchClaudeModels() ([]string, map[string][]string, error) {
	claudeDir, err := claudeConfigDir()
	if err != nil {
		return nil, nil, err
	}
	dir := filepath.Join(claudeDir, "cache", "model-catalog")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}

	// Prefer the newest full *-cc.json file (contains runtime.effort_levels); fall back to *-cc.badges.json.
	var bestFull, bestBadges string
	var bestFullMod, bestBadgesMod time.Time
	for _, e := range entries {
		name := e.Name()
		info, err := e.Info()
		if err != nil {
			continue
		}
		if strings.HasSuffix(name, "-cc.json") {
			if info.ModTime().After(bestFullMod) {
				bestFullMod = info.ModTime()
				bestFull = filepath.Join(dir, name)
			}
		} else if strings.HasSuffix(name, "-cc.badges.json") {
			if info.ModTime().After(bestBadgesMod) {
				bestBadgesMod = info.ModTime()
				bestBadges = filepath.Join(dir, name)
			}
		}
	}
	bestPath := bestFull
	if bestPath == "" {
		bestPath = bestBadges
	}
	if bestPath == "" {
		return nil, nil, fmt.Errorf("no cc catalog file found in %s", dir)
	}

	data, err := os.ReadFile(bestPath)
	if err != nil {
		return nil, nil, err
	}
	var payload struct {
		Catalog struct {
			Config struct {
				Models []struct {
					ID      string `json:"id"`
					Section string `json:"section"`
					Runtime struct {
						EffortLevels []string `json:"effort_levels"`
					} `json:"runtime"`
				} `json:"models"`
			} `json:"config"`
		} `json:"catalog"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, nil, err
	}

	// Keep the short built-in Claude Code aliases at the top, followed by concrete catalog IDs.
	out := []string{"sonnet", "opus", "haiku"}
	seen := map[string]bool{"sonnet": true, "opus": true, "haiku": true}
	defaultClaudeLevels := []string{"low", "medium", "high", "xhigh", "max"}
	levels := map[string][]string{
		"sonnet": defaultClaudeLevels,
		"opus":   defaultClaudeLevels,
		"haiku":  defaultClaudeLevels,
	}
	for _, m := range payload.Catalog.Config.Models {
		id := strings.TrimSpace(m.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
		if bestFull != "" {
			levels[id] = m.Runtime.EffortLevels // may be nil/empty if model doesn't support effort
		}
	}
	return out, levels, nil
}

func fetchOpenCodeModels(bin string) ([]string, error) {
	if bin == "" {
		bin = "opencode"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	raw, err := exec.CommandContext(ctx, bin, "models").Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, err
	}

	seen := map[string]bool{}
	var goModels []string
	var otherModels []string
	for _, line := range strings.Split(string(raw), "\n") {
		s := strings.TrimSpace(line)
		if s == "" || !strings.Contains(s, "/") || strings.ContainsAny(s, " \t") {
			continue
		}
		if seen[s] {
			continue
		}
		seen[s] = true
		if strings.HasPrefix(s, "opencode-go/") {
			goModels = append(goModels, s)
		} else {
			otherModels = append(otherModels, s)
		}
	}
	sort.Strings(goModels)
	sort.Strings(otherModels)
	all := append(goModels, otherModels...)
	if len(all) == 0 {
		return nil, fmt.Errorf("no models returned by %s models", bin)
	}
	return all, nil
}

var agyModelRe = regexp.MustCompile(`\b((?:gemini|claude|gpt)-[a-z0-9][a-z0-9._-]*)\b`)

func fetchAgyModels(bin string) ([]string, error) {
	if bin == "" {
		bin = "agy"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	raw, err := exec.CommandContext(ctx, bin, "models").CombinedOutput()
	outStr := strings.TrimSpace(string(raw))
	if err != nil {
		// Return concise error message (e.g., sign-in required) without clobbering existing list.
		lines := strings.Split(outStr, "\n")
		msg := outStr
		if len(lines) > 0 {
			msg = strings.TrimSpace(lines[len(lines)-1])
		}
		return nil, fmt.Errorf("%s", msg)
	}

	seen := map[string]bool{}
	var out []string
	for _, m := range agyModelRe.FindAllString(outStr, -1) {
		if seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no model IDs parsed from `agy models`")
	}
	return out, nil
}

func fetchPiModels(bin string) ([]string, error) {
	if bin == "" {
		bin = "pi"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	raw, err := exec.CommandContext(ctx, bin, "--list-models").Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, err
	}

	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		// `pi --list-models` prints a table with at least 4 columns: provider model context max-out ...
		if len(fields) < 4 {
			continue
		}
		if fields[0] == "provider" && fields[1] == "model" {
			continue
		}
		id := fields[0] + "/" + fields[1]
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no models returned by %s --list-models", bin)
	}
	return out, nil
}
