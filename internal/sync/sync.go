package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/atakanttl/relay/internal/config"
)

// BrandResult describes what sync discovered for a single agent.
type BrandResult struct {
	Brand  string `json:"agent"`
	Source string `json:"source"`
	Count  int    `json:"count"`
	Added  int    `json:"added"`
	ErrMsg string `json:"error,omitempty"`
	Err    error  `json:"-"`
}

type fetchedBrand struct {
	brand       string
	source      string
	models      []string
	modelLevels map[string][]string
	err         error
}

// All fetches models from installed CLIs outside the config lock, then merges them
// atomically into config.json via config.Update so concurrent edits are never lost.
func All(cfg *config.Config) ([]BrandResult, *config.Config, error) {
	// 1. Fetch from CLIs/caches outside the lock.
	var fetched []fetchedBrand
	for _, brand := range cfg.OrderedBrands() {
		b := cfg.Brands[brand]
		var models []string
		var modelLevels map[string][]string
		var source string
		var err error

		switch brand {
		case "pi":
			source = "pi --mode rpc"
			models, modelLevels, err = fetchPiModelsRPC(b.Command)
			if err != nil {
				// Fall back to the plain listing (no per-model thinking levels).
				source = "pi --list-models"
				modelLevels = nil
				models, err = fetchPiModels(b.Command)
			}
		case "codex":
			source = "codex models_cache.json"
			models, modelLevels, err = fetchCodexModels()
		case "claude":
			source = "claude model-catalog"
			models, modelLevels, err = fetchClaudeModels()
		case "opencode":
			source = "opencode models"
			models, err = fetchOpenCodeModels(b.Command)
		case "agy":
			source = "agy models"
			models, err = fetchAgyModels(b.Command)
			if err == nil {
				modelLevels = agyModelLevels(models)
			}
		default:
			continue
		}

		fetched = append(fetched, fetchedBrand{
			brand:       brand,
			source:      source,
			models:      models,
			modelLevels: modelLevels,
			err:         err,
		})
	}

	// 2. Atomically reload, merge only discovered models/levels, and persist.
	var results []BrandResult
	committed, saveErr := config.Update(func(live *config.Config) error {
		for _, f := range fetched {
			res := BrandResult{Brand: f.brand, Source: f.source, Err: f.err}
			if f.err != nil {
				res.ErrMsg = f.err.Error()
				results = append(results, res)
				continue
			}
			b, ok := live.Brands[f.brand]
			if !ok || len(f.models) == 0 {
				results = append(results, res)
				continue
			}

			existing := make(map[string]bool, len(b.Models))
			for _, m := range b.Models {
				existing[m] = true
			}
			discoveredSet := make(map[string]bool, len(f.models))
			added := 0
			for _, m := range f.models {
				discoveredSet[m] = true
				if !existing[m] {
					added++
				}
			}

			// Preserve manually added models that aren't in the synced catalog at the end.
			merged := append([]string(nil), f.models...)
			for _, m := range b.Models {
				if !discoveredSet[m] {
					merged = append(merged, m)
				}
			}
			if strings.TrimSpace(b.Default) == "" && len(merged) > 0 {
				b.Default = merged[0]
			}
			b.Models = merged

			// Replace authoritative capability snapshot when the source provides per-model levels.
			if f.modelLevels != nil {
				b.ModelLevels = f.modelLevels
			}
			live.Brands[f.brand] = b
			res.Count = len(f.models)
			res.Added = added
			results = append(results, res)
		}
		return nil
	})
	if saveErr != nil {
		return results, cfg, saveErr
	}
	return results, committed, nil
}

func runSyncCommand(timeout time.Duration, bin string, args ...string) ([]byte, error) {
	return runSyncCommandStdin(timeout, "", bin, args...)
}

func runSyncCommandStdin(timeout time.Duration, stdin, bin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}

	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("%s timed out after %s", bin, timeout)
		}
		errMsg := strings.TrimSpace(stderrBuf.String())
		if errMsg == "" {
			errMsg = strings.TrimSpace(stdoutBuf.String())
		}
		if errMsg != "" {
			return nil, fmt.Errorf("%w: %s", err, errMsg)
		}
		return nil, err
	}
	return stdoutBuf.Bytes(), nil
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

		// Distinguish missing capability metadata (nil) from explicit list.
		if m.SupportedReasoningLevels != nil {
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
	if len(payload.Catalog.Config.Models) == 0 {
		return nil, nil, fmt.Errorf("no models in %s", bestPath)
	}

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
			if len(m.Runtime.EffortLevels) == 0 {
				// Explicit empty slice distinguishes "unsupported" from "unknown".
				levels[id] = []string{}
			} else {
				levels[id] = m.Runtime.EffortLevels
			}
		}
	}
	return out, levels, nil
}

func fetchOpenCodeModels(bin string) ([]string, error) {
	if bin == "" {
		bin = "opencode"
	}
	raw, err := runSyncCommand(15*time.Second, bin, "models")
	if err != nil {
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
	raw, err := runSyncCommand(15*time.Second, bin, "models")
	if err != nil {
		return nil, err
	}
	outStr := strings.TrimSpace(string(raw))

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
	raw, err := runSyncCommand(15*time.Second, bin, "--list-models")
	if err != nil {
		return nil, err
	}

	seen := map[string]bool{}
	var out []string
	sawHeader := false
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "provider" && fields[1] == "model" {
			sawHeader = true
			continue
		}
		if !sawHeader || len(fields) < 4 {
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

// piThinkingOrder is pi's canonical thinking-level order.
var piThinkingOrder = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

type piRPCModel struct {
	ID               string             `json:"id"`
	Provider         string             `json:"provider"`
	Reasoning        bool               `json:"reasoning"`
	ThinkingLevelMap map[string]*string `json:"thinkingLevelMap"`
}

// piModelLevels mirrors pi's level availability rules: off..high are offered
// unless mapped to null; xhigh/max are opt-in and only offered when mapped to a string.
// Models without reasoning support get an explicit empty slice (no effort).
func piModelLevels(m piRPCModel) []string {
	if !m.Reasoning {
		return []string{}
	}
	out := []string{}
	for _, lvl := range piThinkingOrder {
		v, present := m.ThinkingLevelMap[lvl]
		switch lvl {
		case "xhigh", "max":
			if present && v != nil {
				out = append(out, lvl)
			}
		default:
			if !present || v != nil {
				out = append(out, lvl)
			}
		}
	}
	return out
}

// fetchPiModelsRPC queries pi's RPC mode for full model metadata, including
// per-model thinking levels. pi exits once stdin is closed.
func fetchPiModelsRPC(bin string) ([]string, map[string][]string, error) {
	if bin == "" {
		bin = "pi"
	}
	raw, err := runSyncCommandStdin(20*time.Second, `{"type":"get_available_models"}`+"\n", bin, "--mode", "rpc", "--no-session")
	if err != nil {
		return nil, nil, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var resp struct {
			Type    string `json:"type"`
			Command string `json:"command"`
			Success bool   `json:"success"`
			Error   string `json:"error"`
			Data    struct {
				Models []piRPCModel `json:"models"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			continue
		}
		if resp.Type != "response" || resp.Command != "get_available_models" {
			continue
		}
		if !resp.Success {
			return nil, nil, fmt.Errorf("pi rpc get_available_models failed: %s", resp.Error)
		}
		seen := map[string]bool{}
		var out []string
		levels := map[string][]string{}
		for _, m := range resp.Data.Models {
			if strings.TrimSpace(m.ID) == "" || strings.TrimSpace(m.Provider) == "" {
				continue
			}
			id := m.Provider + "/" + m.ID
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
			levels[id] = piModelLevels(m)
		}
		if len(out) == 0 {
			return nil, nil, fmt.Errorf("no models returned by %s rpc", bin)
		}
		return out, levels, nil
	}
	return nil, nil, fmt.Errorf("no get_available_models response from %s rpc", bin)
}

// agyEffortOrder lists the effort suffixes agy encodes in model IDs, in ascending order.
var agyEffortOrder = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// agyModelLevels derives per-model effort levels from agy's variant naming
// (e.g. gemini-4-neon-{low,medium,high,xhigh}): every variant of a family gets
// the set of effort suffixes that family actually offers. Models without an
// effort suffix are left out so they fall back to the brand-wide levels.
func agyModelLevels(models []string) map[string][]string {
	split := func(m string) (string, string) {
		for _, e := range agyEffortOrder {
			if strings.HasSuffix(m, "-"+e) {
				return strings.TrimSuffix(m, "-"+e), e
			}
		}
		return "", ""
	}
	families := map[string]map[string]bool{}
	for _, m := range models {
		base, eff := split(m)
		if base == "" {
			continue
		}
		if families[base] == nil {
			families[base] = map[string]bool{}
		}
		families[base][eff] = true
	}
	levels := map[string][]string{}
	for _, m := range models {
		base, _ := split(m)
		if base == "" {
			continue
		}
		var lvls []string
		for _, e := range agyEffortOrder {
			if families[base][e] {
				lvls = append(lvls, e)
			}
		}
		levels[m] = lvls
	}
	return levels
}
