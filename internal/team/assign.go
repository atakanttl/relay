package team

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/config"
)

// ToModelRef freezes both the display spec and the resolved CLI settings.
func ToModelRef(rm config.ResolvedModel) ModelRef { return ModelRef(rm) }

func resolvePool(cfg *config.Config, specs []string) ([]ModelRef, error) {
	models, err := cfg.ResolvePool(specs)
	if err != nil {
		return nil, err
	}
	refs := make([]ModelRef, len(models))
	for i, m := range models {
		refs[i] = ToModelRef(m)
	}
	return refs, nil
}

// ResolveEffectiveConfig applies overrides per role, then expands aliases,
// roster entries and exclusions once, before any session is created.
func ResolveEffectiveConfig(cfg *config.Config, opts StartOpts) (RunConfig, []ModelRef, []ModelRef, []ModelRef, []ModelRef, error) {
	rc := RunConfig{
		Preset: cfg.Team.Default, CheckOverride: opts.Check, ParallelOverride: opts.Parallel,
		OnLimit: cfg.EffectiveOnLimit(), FixRounds: cfg.EffectiveFixRounds(),
		AutoApprove: opts.AutoApprove, ReviewContract: opts.ReviewContract,
		TurnTimeoutSec: opts.TurnTimeoutSec, CheckTimeoutSec: opts.CheckTimeoutSec,
	}
	if opts.Preset != "" {
		rc.Preset = opts.Preset
	}
	if opts.OnLimit != "" {
		rc.OnLimit = strings.ToLower(strings.TrimSpace(opts.OnLimit))
	}
	if rc.OnLimit != OnLimitSwitch && rc.OnLimit != OnLimitWait && rc.OnLimit != OnLimitStop {
		return rc, nil, nil, nil, nil, fmt.Errorf("invalid on-limit %q (expected switch, wait or stop)", opts.OnLimit)
	}
	if opts.Parallel < 0 || opts.Parallel > cfg.EffectiveParallelMax() {
		return rc, nil, nil, nil, nil, fmt.Errorf("parallel must be between 1 and %d", cfg.EffectiveParallelMax())
	}
	if opts.FixRounds > 0 {
		rc.FixRounds = opts.FixRounds
	}
	if rc.TurnTimeoutSec <= 0 {
		rc.TurnTimeoutSec = cfg.DefaultTimeout
	}

	defaults := cfg.Team.Presets[cfg.Team.Default]
	preset, ok := cfg.Team.Presets[rc.Preset]
	if rc.Preset != "" && !ok {
		return rc, nil, nil, nil, nil, fmt.Errorf("unknown team preset %q", rc.Preset)
	}
	var firstDefault []string
	for _, brand := range cfg.EffectiveBrandOrder() {
		if strings.TrimSpace(cfg.Brands[brand].Default) != "" {
			firstDefault = []string{brand}
			break
		}
	}
	rawLead := firstPool(opts.Lead, preset.Lead, defaults.Lead, firstDefault)
	var lead []ModelRef
	if isLeadSelfPool(rawLead) {
		rc.LeadSelf = true
		lead = []ModelRef{{Spec: "self"}}
	} else {
		for _, s := range rawLead {
			if strings.EqualFold(strings.TrimSpace(s), "self") {
				return rc, nil, nil, nil, nil, fmt.Errorf("lead: %q cannot be combined with other lead models", "self")
			}
		}
		var err error
		lead, err = resolvePool(cfg, rawLead)
		if err != nil {
			return rc, nil, nil, nil, nil, fmt.Errorf("lead: %w", err)
		}
	}
	workers, err := resolvePool(cfg, firstPool(opts.Workers, preset.Workers, defaults.Workers, []string{"all"}))
	if err != nil {
		return rc, nil, nil, nil, nil, fmt.Errorf("workers: %w", err)
	}
	large := slices.Clone(workers)
	if specs := firstPool(opts.Large, preset.Large, defaults.Large); len(specs) > 0 {
		large, err = resolvePool(cfg, specs)
		if err != nil {
			return rc, nil, nil, nil, nil, fmt.Errorf("large: %w", err)
		}
	}
	var reviewer []ModelRef
	if specs := firstPool(opts.Reviewer, preset.Reviewer, defaults.Reviewer); len(specs) > 0 {
		reviewer, err = resolvePool(cfg, specs)
		if err != nil {
			return rc, nil, nil, nil, nil, fmt.Errorf("reviewer: %w", err)
		}
	}
	rc.LeadPool, rc.WorkerPool = modelSpecs(lead), modelSpecs(workers)
	rc.LargePool, rc.ReviewerPool = modelSpecs(large), modelSpecs(reviewer)
	return rc, lead, workers, large, reviewer, nil
}

func isLeadSelfPool(specs []string) bool {
	if len(specs) == 0 {
		return false
	}
	var cleaned []string
	for _, s := range specs {
		for _, part := range strings.Split(s, ",") {
			if t := strings.TrimSpace(part); t != "" {
				cleaned = append(cleaned, t)
			}
		}
	}
	return len(cleaned) == 1 && strings.EqualFold(cleaned[0], "self")
}

func firstPool(pools ...[]string) []string {
	for _, pool := range pools {
		if len(pool) > 0 {
			return pool
		}
	}
	return nil
}

func modelSpecs(refs []ModelRef) []string {
	var specs []string
	for _, ref := range refs {
		specs = append(specs, ref.Spec)
	}
	return specs
}

func PruneExpiredHolds(holds map[string]Hold, now time.Time) bool {
	changed := false
	for key, hold := range holds {
		if !hold.Until.After(now) {
			delete(holds, key)
			changed = true
		}
	}
	return changed
}

func IsPlanKeyHeld(holds map[string]Hold, key string, now time.Time) (Hold, bool) {
	hold, ok := holds[key]
	return hold, ok && hold.Until.After(now)
}

func EarliestHoldReset(holds map[string]Hold, pool []ModelRef, now time.Time) (time.Time, bool) {
	var earliest time.Time
	for _, ref := range pool {
		if h, held := IsPlanKeyHeld(holds, ref.PlanKey, now); held && (earliest.IsZero() || h.Until.Before(earliest)) {
			earliest = h.Until
		}
	}
	return earliest, !earliest.IsZero()
}

func availablePool(cfg *config.Config, specs []string, holds map[string]Hold, now time.Time) ([]ModelRef, error) {
	pool, err := resolvePool(cfg, specs)
	if err != nil {
		return nil, err
	}
	var free []ModelRef
	for _, ref := range pool {
		if _, held := IsPlanKeyHeld(holds, ref.PlanKey, now); !held {
			free = append(free, ref)
		}
	}
	if len(free) == 0 {
		return pool, nil // show tentative assignments even while waiting for quota
	}
	return free, nil
}

// AssignPlanModels rotates independently through distinct pools. When large
// tasks share the worker pool they also share its position in the rotation.
func AssignPlanModels(cfg *config.Config, plan *Plan, workerPool, largePool []string, holds map[string]Hold, now time.Time) ([]ModelRef, error) {
	workers, err := availablePool(cfg, workerPool, holds, now)
	if err != nil {
		return nil, err
	}
	var large []ModelRef
	if len(largePool) > 0 && !slices.Equal(workerPool, largePool) {
		large, err = availablePool(cfg, largePool, holds, now)
		if err != nil {
			return nil, err
		}
	}
	assigned := make([]ModelRef, len(plan.Tasks))
	w, l := 0, 0
	for i, task := range plan.Tasks {
		if task.Size == "large" && len(large) > 0 {
			assigned[i] = large[l%len(large)]
			l++
		} else {
			assigned[i] = workers[w%len(workers)]
			w++
		}
		plan.Tasks[i].Model = assigned[i].Spec
	}
	return assigned, nil
}

// PickReplacement walks the pool cyclically from the current model. Manual
// swaps resolve their explicit target separately and may share a plan key.
func PickReplacement(cfg *config.Config, current ModelRef, pool []string, holds map[string]Hold, now time.Time) (ModelRef, bool) {
	refs, err := resolvePool(cfg, pool)
	if err != nil {
		return ModelRef{}, false
	}
	start := 0
	for i, ref := range refs {
		if ref.Spec == current.Spec || ref.Brand == current.Brand && ref.Model == current.Model && ref.Effort == current.Effort {
			start = i + 1
			break
		}
	}
	for i := range refs {
		ref := refs[(start+i)%len(refs)]
		if current.Brand == "agy" && ref.Brand == "agy" || ref.PlanKey == current.PlanKey {
			continue
		}
		if _, held := IsPlanKeyHeld(holds, ref.PlanKey, now); !held {
			return ref, true
		}
	}
	return ModelRef{}, false
}
