package race

import (
	"strings"
	"testing"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

func TestParseAgentsValid(t *testing.T) {
	cfg := config.DefaultConfig()
	specs, err := ParseAgents(cfg, "r7f3", " claude:sonnet , codex:astra,pi:hydrogen ", "")
	if err != nil {
		t.Fatal(err)
	}
	want := []AgentSpec{
		{"claude:sonnet", "r7f3-claude-sonnet", "claude", "sonnet", "medium"},
		{"codex:astra", "r7f3-codex-astra", "codex", "gpt-6.3-astra", ""},
		{"pi:hydrogen", "r7f3-pi-hydrogen", "pi", "google-ai-ultra/gemini-4-hydrogen", ""},
	}
	if len(specs) != len(want) {
		t.Fatalf("got %d specs", len(specs))
	}
	for i := range want {
		if specs[i] != want[i] {
			t.Errorf("spec %d = %+v, want %+v", i, specs[i], want[i])
		}
	}
}

func TestParseAgentsDefaultsAndAliases(t *testing.T) {
	cfg := config.DefaultConfig()
	specs, err := ParseAgents(cfg, "r1", "CC, openai:sol, gemini", "")
	if err != nil {
		t.Fatal(err)
	}
	if specs[0].Brand != "claude" || specs[0].Entry != "claude" || specs[0].Session != "r1-claude" || specs[0].Model != "sonnet" {
		t.Errorf("spec0 = %+v", specs[0])
	}
	if specs[1].Brand != "codex" || specs[1].Entry != "codex:sol" || specs[1].Model != "gpt-6.2-sol" || specs[1].Effort != "high" {
		t.Errorf("spec1 = %+v", specs[1])
	}
	if specs[2].Brand != "agy" || specs[2].Session != "r1-agy" {
		t.Errorf("spec2 = %+v", specs[2])
	}
}

func TestParseAgentsSameBrandDifferentModels(t *testing.T) {
	cfg := config.DefaultConfig()
	specs, err := ParseAgents(cfg, "r1", "codex:astra,codex:luna,codex", "")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, s := range specs {
		if seen[s.Session] || seen[s.Entry] {
			t.Errorf("collision on %+v", s)
		}
		seen[s.Session], seen[s.Entry] = true, true
	}
	if len(specs) != 3 || specs[2].Session != "r1-codex" {
		t.Errorf("specs = %+v", specs)
	}
}

func TestParseAgentsRejects(t *testing.T) {
	cfg := config.DefaultConfig()
	noCmd := config.DefaultConfig()
	b := noCmd.Brands["pi"]
	b.Command = "  "
	noCmd.Brands["pi"] = b
	missing := config.DefaultConfig()
	delete(missing.Brands, "agy")
	noDefault := config.DefaultConfig()
	b = noDefault.Brands["codex"]
	b.Default = ""
	noDefault.Brands["codex"] = b

	cases := []struct {
		name string
		cfg  *config.Config
		raw  string
		id   string
		want string
	}{
		{"empty", cfg, "  ", "r1", "empty"},
		{"empty item", cfg, "pi,,codex", "r1", "empty"},
		{"trailing comma", cfg, "pi,", "r1", "empty"},
		{"empty model", cfg, "pi:", "r1", "empty model"},
		{"unknown brand", cfg, "nope", "r1", "unknown agent"},
		{"unconfigured", missing, "agy", "r1", "not configured"},
		{"no command", noCmd, "pi", "r1", "no command"},
		{"no default model", noDefault, "codex", "r1", "default model"},
		{"dup brand", cfg, "codex:astra,codex:astra", "r1", "duplicate"},
		{"dup via alias", cfg, "codex:astra,codex:gpt-6.3-astra", "r1", "duplicate"},
		{"dup via default", cfg, "claude,claude:sonnet", "r1", "duplicate"},
		{"dup via alias brand", cfg, "claude:opus,cc:opus", "r1", "duplicate"},
		{"too many", cfg, "pi:sonnet,pi:opus,pi:haiku,pi:fable,pi:sol,pi:astra,pi:luna", "r1", "too many"},
		{"bad race id", cfg, "pi", "Bad ID", "invalid session name"},
		{"race id too long for brand", cfg, "opencode", strings.Repeat("a", 26), "too long"},
		{"nil config", nil, "pi", "r1", "nil config"},
	}
	for _, tc := range cases {
		_, err := ParseAgents(tc.cfg, tc.id, tc.raw, "")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want containing %q", tc.name, err, tc.want)
		}
	}
}

func TestParseAgentsMaxEntriesAccepted(t *testing.T) {
	specs, err := ParseAgents(config.DefaultConfig(), "r1", "pi:sonnet,pi:opus,pi:haiku,pi:fable,pi:sol,pi:astra", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != MaxEntries {
		t.Fatalf("got %d", len(specs))
	}
}

func TestParseAgentsEffortOverride(t *testing.T) {
	cfg := config.DefaultConfig()
	// opencode has levels low/medium/high; make agy model explicitly unsupported.
	b := cfg.Brands["agy"]
	b.ModelLevels = map[string][]string{"gemini-4-neon-high": {}}
	cfg.Brands["agy"] = b

	specs, err := ParseAgents(cfg, "r1", "claude:sonnet,codex:astra,agy:neon,agy:hydrogen", "HIGH")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range specs {
		got[s.Entry] = s.Effort
	}
	want := map[string]string{"claude:sonnet": "high", "codex:astra": "high", "agy:neon": "", "agy:hydrogen": "high"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("effort[%s] = %q, want %q", k, got[k], v)
		}
	}

	// A level valid for some entries but not for others fails.
	if _, err := ParseAgents(cfg, "r1", "claude:sonnet,codex:astra", "ultra"); err == nil || !strings.Contains(err.Error(), "invalid effort") {
		t.Errorf("want invalid effort error, got %v", err)
	}
	if _, err := ParseAgents(cfg, "r1", "pi", "bogus"); err == nil {
		t.Error("bogus effort should fail")
	}
	// Unsupported-only race with an override is fine (effort omitted).
	specs, err = ParseAgents(cfg, "r1", "agy:neon", "bogus")
	if err != nil || specs[0].Effort != "" {
		t.Errorf("unsupported entry: %+v, %v", specs, err)
	}
}

func TestParseAgentsLongModelSessions(t *testing.T) {
	cfg := config.DefaultConfig()
	b := cfg.Brands["opencode"]
	b.Aliases = map[string]string{}
	cfg.Brands["opencode"] = b

	raw := "opencode:opencode-go/deepseek-v4.1-flash,opencode:opencode-go/deepseek-v4.1-pro," +
		"opencode:opencode-go/deepseek-v4.1-max,opencode:opencode-go/deepseek-v4.1-lite,pi:anthropic/claude-sonnet-5-5-extra-long"
	specs, err := ParseAgents(cfg, "r7f3", raw, "")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, s := range specs {
		if len(s.Session) > 32 {
			t.Errorf("session %q too long (%d)", s.Session, len(s.Session))
		}
		if err := state.ValidateName(s.Session); err != nil {
			t.Errorf("session %q invalid: %v", s.Session, err)
		}
		if seen[s.Session] {
			t.Errorf("duplicate session %q", s.Session)
		}
		seen[s.Session] = true
		if strings.HasSuffix(s.Session, "-") || strings.Contains(s.Session, "--") {
			t.Errorf("unclean session %q", s.Session)
		}
		if !strings.HasPrefix(s.Session, "r7f3-") {
			t.Errorf("session %q lost race prefix", s.Session)
		}
	}
	if len(seen) != len(specs) {
		t.Fatal("sessions not unique")
	}
	// The slug path was exercised: names are truncated to exactly 32 or fewer chars.
	if specs[0].Entry != "opencode:opencode-go/deepseek-v4.1-flash" {
		t.Errorf("entry = %q", specs[0].Entry)
	}
}

func TestUniqueSessionCollision(t *testing.T) {
	used := map[string]bool{}
	var names []string
	for i := 0; i < 12; i++ {
		s, err := uniqueSession("r7f3", "opencode", "opencode-go/some-very-long-model-name", used)
		if err != nil {
			t.Fatal(err)
		}
		if len(s) > 32 || used[s] {
			t.Fatalf("bad/duplicate %q", s)
		}
		used[s] = true
		names = append(names, s)
	}
	if names[0] != "r7f3-opencode-opencode-go-some-v" {
		t.Errorf("first = %q", names[0])
	}
	if names[1] != "r7f3-opencode-opencode-go-some-2" {
		t.Errorf("second = %q", names[1])
	}
}

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"Anthropic/Claude-Sonnet-5.5": "anthropic-claude-sonnet-5-5",
		"--a__":                       "a",
		"a//b":                        "a-b",
		"???":                         "",
	}
	for in, want := range cases {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}
