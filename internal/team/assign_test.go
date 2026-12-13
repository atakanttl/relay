package team

import (
	"slices"
	"testing"
	"time"

	"github.com/atakanttl/relay/internal/config"
)

func TestEffectiveTeamConfig(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Team = config.TeamConfig{
		BrandOrder: []string{"codex", "pi"}, Roster: []string{"codex", "claude"},
		ParallelMax: 4, FixRounds: 3, OnLimit: "wait",
	}
	rc, lead, workers, large, reviewer, err := ResolveEffectiveConfig(cfg, StartOpts{})
	if err != nil || lead[0].Brand != "codex" || len(workers) != 2 || !slices.Equal(large, workers) || reviewer != nil || rc.FixRounds != 3 || rc.OnLimit != "wait" {
		t.Fatalf("built-in team = %+v, %v", rc, err)
	}
	cfg.Team.Default = "small"
	cfg.Team.Presets = map[string]config.TeamPreset{
		"small": {Lead: []string{"pi"}, Workers: []string{"claude"}, Reviewer: []string{"codex"}},
		"full":  {Lead: []string{"claude"}, Workers: []string{"all,-claude"}, Large: []string{"agy"}},
	}
	rc, lead, workers, large, reviewer, err = ResolveEffectiveConfig(cfg, StartOpts{Preset: "full", Lead: []string{"codex,pi"}, FixRounds: 1, OnLimit: "stop", Parallel: 2})
	if err != nil || rc.Preset != "full" || len(lead) != 2 || lead[0].Brand != "codex" || len(workers) != 1 || workers[0].Brand != "codex" || large[0].Brand != "agy" || reviewer[0].Brand != "codex" || rc.OnLimit != "stop" || rc.FixRounds != 1 || rc.ParallelOverride != 2 {
		t.Fatalf("override team = %+v, %v", rc, err)
	}
	for _, opts := range []StartOpts{{Preset: "unknown"}, {Workers: []string{"bogus"}}, {Parallel: 5}, {OnLimit: "invalid"}} {
		if _, _, _, _, _, err := ResolveEffectiveConfig(cfg, opts); err == nil {
			t.Errorf("accepted %+v", opts)
		}
	}
}

func TestPlanRotationAndHolds(t *testing.T) {
	cfg := config.DefaultConfig()
	now := time.Unix(100, 0)
	holds := map[string]Hold{"claude": {Until: now.Add(time.Minute)}, "unused": {Until: now.Add(time.Second)}, "google": {Until: now}}
	if !PruneExpiredHolds(holds, now) || PruneExpiredHolds(holds, now) {
		t.Fatal("incorrect expiry")
	}
	plan := &Plan{Tasks: []TaskSpec{{Size: "small"}, {Size: "large"}, {Size: "small"}, {Size: "large"}, {Size: "small"}}}
	workers := []string{"codex", "claude", "pi:example/model"}
	refs, err := AssignPlanModels(cfg, plan, workers, []string{"agy", "opencode"}, holds, now)
	if err != nil {
		t.Fatal(err)
	}
	for i, brand := range []string{"codex", "agy", "pi", "opencode", "codex"} {
		if refs[i].Brand != brand || plan.Tasks[i].Model != refs[i].Spec {
			t.Fatalf("task %d = %+v / %+v", i, plan.Tasks[i], refs[i])
		}
	}
	holds["chatgpt"] = Hold{Until: now.Add(2 * time.Minute)}
	refs, err = AssignPlanModels(cfg, plan, workers[:2], nil, holds, now)
	if err != nil || refs[0].Brand != "codex" || refs[1].Brand != "claude" {
		t.Fatalf("all held = %v, %v", refs, err)
	}
	if reset, ok := EarliestHoldReset(holds, refs, now); !ok || !reset.Equal(now.Add(time.Minute)) {
		t.Fatalf("earliest reset %v %v", reset, ok)
	}
	if _, held := IsPlanKeyHeld(holds, "claude", now.Add(time.Minute)); held {
		t.Fatal("expired hold")
	}
}

func TestReplacementExcludesAgyAndSharedPlans(t *testing.T) {
	cfg := config.DefaultConfig()
	now := time.Now()
	for _, tc := range []struct{ current, pool, want string }{
		{"agy:gemini-a", "agy:gemini-a,agy:claude-b,pi", "pi"},
		{"agy:claude-b", "agy:gemini-a", ""},
		{"codex", "codex,pi:openai-codex/other", ""},
		{"pi", "claude,pi,codex", "codex"},
	} {
		m, err := cfg.ResolveAny(tc.current)
		if err != nil {
			t.Fatal(err)
		}
		ref, ok := PickReplacement(cfg, ToModelRef(m), []string{tc.pool}, nil, now)
		if ok != (tc.want != "") || ref.Brand != tc.want {
			t.Errorf("%s from %s: %+v %v", tc.current, tc.pool, ref, ok)
		}
	}
}
