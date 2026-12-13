package race

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

// MaxEntries is the maximum number of agents in one race.
const MaxEntries = 6

// maxSessionLen is the session-name length limit enforced by state.ValidateName.
const maxSessionLen = 32

// AgentSpec is one validated race participant.
type AgentSpec struct {
	Entry   string // display name: brand[:modelPart]
	Session string // relay session name: <raceID>-<brand>[-<model slug>]
	Brand   string // canonical brand key
	Model   string // resolved concrete model ID
	Effort  string // resolved effort level ("" = CLI default / unsupported)
}

var slugUnsafeRe = regexp.MustCompile(`[^a-z0-9_-]`)

// slug lowercases s, replaces unsafe runes with '-', collapses repeated '-'
// and trims leading/trailing '-' and '_'.
func slug(s string) string {
	s = slugUnsafeRe.ReplaceAllString(strings.ToLower(s), "-")
	s = multiDashRe.ReplaceAllString(s, "-")
	return strings.Trim(s, "-_")
}

// truncateClean cuts s to at most n bytes (ASCII only) without leaving a
// trailing separator.
func truncateClean(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.TrimRight(s, "-_")
}

// ParseAgents parses a comma-separated "brand[:model]" list into validated specs.
func ParseAgents(cfg *config.Config, raceID, raw, effortOverride string) ([]AgentSpec, error) {
	if cfg == nil {
		return nil, fmt.Errorf("nil config")
	}
	if err := ValidateID(raceID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("--agents is empty (e.g. --agents claude:sonnet,codex:astra)")
	}
	items := strings.Split(raw, ",")
	if len(items) > MaxEntries {
		return nil, fmt.Errorf("too many agents: %d (maximum is %d)", len(items), MaxEntries)
	}

	effortOverride = strings.TrimSpace(effortOverride)
	specs := make([]AgentSpec, 0, len(items))
	seenPair := map[string]bool{}
	usedSessions := map[string]bool{}

	for i, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			return nil, fmt.Errorf("--agents item %d is empty", i+1)
		}
		brandPart, modelPart := item, ""
		if idx := strings.Index(item, ":"); idx >= 0 {
			brandPart, modelPart = strings.TrimSpace(item[:idx]), strings.TrimSpace(item[idx+1:])
			if modelPart == "" {
				return nil, fmt.Errorf("agent %q has an empty model after ':'", item)
			}
		}
		brand, err := config.NormalizeBrand(brandPart)
		if err != nil {
			return nil, err
		}
		bc, ok := cfg.Brands[brand]
		if !ok {
			return nil, fmt.Errorf("agent %q is not configured", brand)
		}
		if strings.TrimSpace(bc.Command) == "" {
			return nil, fmt.Errorf("agent %q has no command configured", brand)
		}
		model, err := cfg.ResolveModel(brand, modelPart)
		if err != nil {
			return nil, err
		}
		pair := brand + "\x00" + model
		if seenPair[pair] {
			return nil, fmt.Errorf("duplicate agent %s with model %s", brand, model)
		}
		seenPair[pair] = true

		var effort string
		if effortOverride != "" {
			if len(cfg.SupportedEfforts(brand, model)) > 0 {
				effort, err = cfg.ValidateEffort(brand, model, effortOverride)
				if err != nil {
					return nil, err
				}
			}
		} else {
			effort = cfg.ResolveEffort(brand, model, "")
		}

		entry := brand
		if modelPart != "" {
			entry = brand + ":" + modelPart
		}
		session, err := uniqueSession(raceID, brand, modelPart, usedSessions)
		if err != nil {
			return nil, err
		}
		usedSessions[session] = true

		specs = append(specs, AgentSpec{Entry: entry, Session: session, Brand: brand, Model: model, Effort: effort})
	}
	return specs, nil
}

// uniqueSession builds a valid (<= 32 chars) session name for an entry that
// does not collide with any name in used.
func uniqueSession(raceID, brand, modelPart string, used map[string]bool) (string, error) {
	prefix := raceID + "-" + brand
	if len(prefix) > maxSessionLen {
		return "", fmt.Errorf("race id %q is too long to build session names for %s (max %d chars in total)", raceID, brand, maxSessionLen)
	}
	base := prefix
	if s := slug(modelPart); s != "" {
		base = truncateClean(prefix+"-"+s, maxSessionLen)
	}
	if !used[base] {
		return validSession(base)
	}
	// Collision (e.g. long model names that truncate identically): add a numeric suffix.
	for n := 2; n < 1000; n++ {
		suffix := "-" + strconv.Itoa(n)
		room := maxSessionLen - len(suffix)
		if room < len(raceID)+1 {
			break
		}
		cand := truncateClean(base, room) + suffix
		if !used[cand] {
			return validSession(cand)
		}
	}
	return "", fmt.Errorf("could not derive a unique session name for %s", brand)
}

func validSession(name string) (string, error) {
	if err := state.ValidateName(name); err != nil {
		return "", err
	}
	return name, nil
}
