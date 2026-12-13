package config

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStringListJSON(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  StringList
		json  string
	}{
		{`"neon"`, StringList{"neon"}, `"neon"`},
		{`["hydrogen"]`, StringList{"hydrogen"}, `"hydrogen"`},
		{`["opus", "codex:astra"]`, StringList{"opus", "codex:astra"}, `["opus","codex:astra"]`},
		{`[]`, StringList{}, `[]`},
		{`null`, nil, `null`},
	} {
		var got StringList
		if err := json.Unmarshal([]byte(tc.input), &got); err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("decode %s = %#v, %v, want %#v", tc.input, got, err, tc.want)
		}
		data, err := json.Marshal(got)
		if err != nil || string(data) != tc.json {
			t.Errorf("encode %#v = %s, %v, want %s", got, data, err, tc.json)
		}
	}
	for _, invalid := range []string{`42`, `{}`, `["opus",false]`} {
		var got StringList
		if err := json.Unmarshal([]byte(invalid), &got); err == nil {
			t.Errorf("accepted invalid list %s", invalid)
		}
	}
}

func TestTeamConfigPersistence(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	p, err := Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"team"`) {
		t.Fatal("saving a legacy config added team settings")
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Team, TeamConfig{}) {
		t.Fatalf("legacy config loaded with team settings: %+v", cfg.Team)
	}

	const settings = `{
		"default":"full",
		"presets":{
			"small":{"lead":"neon","workers":["hydrogen","luna"]},
			"full":{"lead":["opus","codex:astra"],"workers":"all","large":["codex:astra"],"reviewer":"glm"}
		},
		"roster":["pi:neon","codex:luna"],"brand_order":["agy","pi"],
		"parallel_default":4,"parallel_max":8,"fix_rounds":1,
		"on_limit":"wait","default_hold":"90m","plan_keys":{"pi:anthropic/*":"claude"}
	}`
	if err := json.Unmarshal([]byte(settings), &cfg.Team); err != nil {
		t.Fatal(err)
	}
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Team, cfg.Team) || got.Team.Default != "full" ||
		!slices.Equal(got.Team.Presets["full"].Workers, StringList{"all"}) ||
		!slices.Equal(got.Team.Presets["small"].Workers, StringList{"hydrogen", "luna"}) {
		t.Errorf("unexpected team settings after save/load: %+v", got.Team)
	}
}

func TestCloneTeam(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Team = TeamConfig{
		Default: "full", Roster: []string{"neon"}, BrandOrder: []string{"pi"},
		PlanKeys: map[string]string{"pi:*": "shared"},
		Presets: map[string]TeamPreset{"full": {
			Lead: StringList{"opus"}, Workers: StringList{"all"},
			Large: StringList{"astra"}, Reviewer: StringList{"glm"},
		}},
	}
	clone := cfg.Clone()
	if !reflect.DeepEqual(clone.Team, cfg.Team) {
		t.Fatalf("clone lost settings: %+v", clone.Team)
	}
	clone.Team.Roster[0] = "glm"
	clone.Team.BrandOrder[0] = "agy"
	clone.Team.PlanKeys["pi:*"] = "other"
	p := clone.Team.Presets["full"]
	p.Lead[0], p.Workers[0], p.Large[0], p.Reviewer[0] = "a", "b", "c", "d"
	delete(clone.Team.Presets, "full")
	original, ok := cfg.Team.Presets["full"]
	if !ok || original.Lead[0] != "opus" || original.Workers[0] != "all" ||
		original.Large[0] != "astra" || original.Reviewer[0] != "glm" ||
		cfg.Team.Roster[0] != "neon" || cfg.Team.BrandOrder[0] != "pi" || cfg.Team.PlanKeys["pi:*"] != "shared" {
		t.Errorf("clone mutated original: %+v", cfg.Team)
	}
}

func TestEffectiveTeamSettings(t *testing.T) {
	cfg := DefaultConfig()
	if !slices.Equal(cfg.EffectiveBrandOrder(), []string{"pi", "codex", "claude", "agy", "opencode"}) ||
		cfg.EffectiveParallelDefault() != 3 || cfg.EffectiveParallelMax() != 6 ||
		cfg.EffectiveFixRounds() != 2 || cfg.EffectiveOnLimit() != "switch" || cfg.EffectiveDefaultHold() != 5*time.Hour {
		t.Fatal("unexpected default team settings")
	}
	cfg.Team = TeamConfig{
		BrandOrder: []string{"gemini", "pi"}, ParallelDefault: 4, ParallelMax: 8,
		FixRounds: 1, OnLimit: "wait", DefaultHold: "1h30m",
	}
	if !slices.Equal(cfg.EffectiveBrandOrder(), []string{"agy", "pi"}) ||
		cfg.EffectiveParallelDefault() != 4 || cfg.EffectiveParallelMax() != 8 ||
		cfg.EffectiveFixRounds() != 1 || cfg.EffectiveOnLimit() != "wait" || cfg.EffectiveDefaultHold() != 90*time.Minute {
		t.Fatal("team overrides not applied")
	}
	for _, invalid := range []string{"later", "-1h", "0s"} {
		cfg.Team.DefaultHold = invalid
		if got := cfg.EffectiveDefaultHold(); got != 5*time.Hour {
			t.Errorf("hold for %q = %v, want 5h", invalid, got)
		}
	}
}

func TestResolveAny(t *testing.T) {
	cfg := DefaultConfig()
	cfg.SetModelEffort("pi", "google-ai-ultra/gemini-4-neon", "medium")
	for _, tc := range []struct {
		spec string
		want ResolvedModel
	}{
		{"neon", ResolvedModel{"pi:neon", "pi", "google-ai-ultra/gemini-4-neon", "medium", "google-ultra"}},
		{"agy:neon", ResolvedModel{"agy:neon", "agy", "gemini-4-neon-high", "", "agy-gemini"}},
		{"codex", ResolvedModel{"codex:gpt-6.2-sol", "codex", "gpt-6.2-sol", "high", "chatgpt"}},
		{"gemini", ResolvedModel{"agy:gemini-4-hydrogen-high", "agy", "gemini-4-hydrogen-high", "high", "agy-gemini"}},
		{"oc", ResolvedModel{"opencode:opencode-go/glm-5.3", "opencode", "opencode-go/glm-5.3", "", "opencode-go"}},
		{"pi:google-ai-ultra/gemini-4-hydrogen", ResolvedModel{"pi:google-ai-ultra/gemini-4-hydrogen", "pi", "google-ai-ultra/gemini-4-hydrogen", "", "google-ultra"}},
		{"gpt-6.3-astra", ResolvedModel{"codex:gpt-6.3-astra", "codex", "gpt-6.3-astra", "", "chatgpt"}},
		{" NEON@HIGH ", ResolvedModel{"pi:neon@high", "pi", "google-ai-ultra/gemini-4-neon", "high", "google-ultra"}},
		{"OpenAI:astra@xhigh", ResolvedModel{"codex:astra@xhigh", "codex", "gpt-6.3-astra", "xhigh", "chatgpt"}},
		{"pi:custom/new", ResolvedModel{"pi:custom/new", "pi", "custom/new", "", "pi:custom"}},
	} {
		got, err := cfg.ResolveAny(tc.spec)
		if err != nil || got != tc.want {
			t.Errorf("ResolveAny(%q) = %+v, %v, want %+v", tc.spec, got, err, tc.want)
		}
	}
	cfg.Team.BrandOrder = []string{"agy", "pi"}
	if got, err := cfg.ResolveAny("neon"); err != nil || got.Spec != "agy:neon" {
		t.Errorf("custom order resolved neon to %+v, %v", got, err)
	}
}

func TestResolveAnyErrors(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Brands["codex"].ModelLevels["gpt-6.3-astra"] = []string{"medium"}
	delete(cfg.Brands, "claude")
	cfg.Brands["agy"] = BrandConfig{}
	for _, spec := range []string{
		"", " ", "pi:", ":neon", "unknown", "unknown:neon", "claude", "agy",
		"neon@", "@high", "neon@high@low", "neon@bogus", "codex:astra@high", "glm@xhigh",
	} {
		if got, err := cfg.ResolveAny(spec); err == nil {
			t.Errorf("ResolveAny(%q) = %+v, want error", spec, got)
		}
	}
}

func TestPlanKey(t *testing.T) {
	cfg := DefaultConfig()
	for _, tc := range []struct{ brand, model, want string }{
		{"claude", "sonnet", "claude"},
		{"codex", "gpt-6-luna", "chatgpt"},
		{"pi", "openai-codex/gpt-6-luna", "chatgpt"},
		{"pi", "google-ai-ultra/gemini-4-neon", "google-ultra"},
		{"pi", "anthropic/claude-sonnet-5-5", "pi:anthropic"},
		{"agy", "gemini-4-neon-high", "agy-gemini"},
		{"agy", "claude-opus-5-5-high", "agy-3p"},
		{"agy", "gpt-6", "agy-3p"},
		{"pi", "opencode-go/glm-5.3", "opencode-go"},
		{"opencode", "opencode-go/glm-5.3", "opencode-go"},
		{"opencode", "other/model", "opencode:other"},
	} {
		if got := cfg.PlanKey(tc.brand, tc.model); got != tc.want {
			t.Errorf("PlanKey(%q, %q) = %q, want %q", tc.brand, tc.model, got, tc.want)
		}
	}
}

func TestPlanKeyOverrides(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Team.PlanKeys = map[string]string{
		"pi:*": "pi-default", "anthropic/*": "shared", "pi:anthropic/*": "claude",
		"pi:anthropic/opus": "specific", "anthropic/opus": "bare",
		"google-ai-ultra/": "google", "gpt-?-luna": "custom", "invalid[": "invalid",
		"": "invalid", "claude:*": "", "gemini-?-*": "one", "gemini-*-?": "two",
	}
	for _, tc := range []struct{ brand, model, want string }{
		{"pi", "anthropic/opus", "specific"},
		{"opencode", "anthropic/opus", "bare"},
		{"pi", "anthropic/sonnet", "claude"},
		{"opencode", "anthropic/sonnet", "shared"},
		{"pi", "google-ai-ultra/neon", "google"},
		{"pi", "other/model", "pi-default"},
		{"codex", "gpt-6-luna", "custom"},
		{"codex", "gpt-6-astra", "chatgpt"},
		{"claude", "sonnet", "claude"},
		{"agy", "gemini-4-a", "two"},
	} {
		if got := cfg.PlanKey(tc.brand, tc.model); got != tc.want {
			t.Errorf("PlanKey(%q, %q) = %q, want %q", tc.brand, tc.model, got, tc.want)
		}
	}
}

func TestResolvePool(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Team.Roster = []string{"pi:hydrogen", "codex:luna", "opencode:glm", "agy:hydrogen", "claude:sonnet"}
	for _, tc := range []struct {
		entries []string
		want    []string
	}{
		{[]string{"all"}, cfg.Team.Roster},
		{[]string{"all,-claude"}, cfg.Team.Roster[:4]},
		{[]string{"all,-pi:hydrogen"}, cfg.Team.Roster[1:]},
		{[]string{"-hydrogen", "all"}, cfg.Team.Roster[1:]},
		{[]string{"all", "-gemini,-glm"}, []string{"pi:hydrogen", "codex:luna", "claude:sonnet"}},
		{[]string{" glm, neon ", "hydrogen,neon"}, []string{"opencode:glm", "pi:neon", "pi:hydrogen"}},
		{[]string{"neon,all,glm,-pi,-agy"}, []string{"codex:luna", "opencode:glm", "claude:sonnet"}},
		{[]string{"codex:sol,codex,codex:sol@high,codex:sol@low"}, []string{"codex:sol", "codex:sol@low"}},
		{[]string{"flash,deepseek,oc:opencode-go/deepseek-v4.1-flash"}, []string{"opencode:flash"}},
		{[]string{"neon@low,neon@high,-neon@low"}, []string{"pi:neon@high"}},
		{[]string{"neon@low,neon@high,glm,-pi:neon"}, []string{"opencode:glm"}},
	} {
		pool, err := cfg.ResolvePool(tc.entries)
		if err != nil {
			t.Errorf("ResolvePool(%q): %v", tc.entries, err)
			continue
		}
		var got []string
		for _, m := range pool {
			got = append(got, m.Spec)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("ResolvePool(%q) = %q, want %q", tc.entries, got, tc.want)
		}
	}
}

func TestResolvePoolErrors(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Team.Roster = []string{"neon", "pi:opus"}
	for _, entries := range [][]string{nil, {" , "}, {"all,-pi"}, {"glm,-glm"}, {"-claude"}, {"neon,unknown"}, {"neon,-unknown"}} {
		if pool, err := cfg.ResolvePool(entries); err == nil {
			t.Errorf("ResolvePool(%q) = %+v, want error", entries, pool)
		}
	}
	cfg.Team.Roster = []string{"all"}
	if _, err := cfg.ResolvePool([]string{"all"}); err == nil {
		t.Error("accepted recursive roster")
	}
}

func TestAutoRoster(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Team.PlanKeys = map[string]string{"pi:anthropic/*": "claude"}
	cfg.Team.BrandOrder = []string{"pi", "codex", "agy", "claude", "opencode"}
	agy := cfg.Brands["agy"]
	agy.Command = "custom-agy"
	cfg.Brands["agy"] = agy
	oc := cfg.Brands["opencode"]
	oc.Default = ""
	cfg.Brands["opencode"] = oc

	saved := lookPath
	t.Cleanup(func() { lookPath = saved })
	lookPath = func(command string) (string, error) {
		switch command {
		case "pi", "claude", "custom-agy":
			return "/bin/" + command, nil
		default:
			return "", os.ErrNotExist
		}
	}
	want := []string{"pi:anthropic/claude-sonnet-5-5", "agy:gemini-4-hydrogen-high"}
	if got := cfg.AutoRoster(); !slices.Equal(got, want) {
		t.Errorf("AutoRoster() = %q, want %q", got, want)
	}
	pool, err := cfg.ResolvePool([]string{"all"})
	if err != nil || len(pool) != 2 || pool[0].PlanKey != "claude" || pool[1].PlanKey != "agy-gemini" {
		t.Fatalf("auto pool = %+v, %v", pool, err)
	}
	cfg.Team.BrandOrder = []string{"claude", "pi"}
	if got := cfg.AutoRoster(); !slices.Equal(got, []string{"claude:sonnet"}) {
		t.Errorf("AutoRoster() did not prefer first brand: %q", got)
	}
	lookPath = func(string) (string, error) { return "", os.ErrNotExist }
	if _, err := cfg.ResolvePool([]string{"all"}); err == nil {
		t.Fatal("expected empty auto pool error with no commands installed")
	}
	cfg.Team.Roster = []string{"claude:sonnet", "pi:sonnet"}
	pool, err = cfg.ResolvePool([]string{"all"})
	if err != nil || len(pool) != 2 {
		t.Fatalf("explicit roster should keep both models on shared plan: %+v, %v", pool, err)
	}
}
