package team

import (
	"strings"
	"testing"

	"github.com/atakanttl/relay/internal/config"
)

func TestGlobMatchAndIntersect(t *testing.T) {
	if !MatchGlob("internal/provider/{agy,claude}/**", "internal/provider/claude/foo.go") {
		t.Fatal("expected brace+doublestar match")
	}
	if MatchGlob("internal/provider/claude/**", "internal/provider/codex/foo.go") {
		t.Fatal("unexpected cross-dir match")
	}
	if !GlobsIntersect("internal/a/**", "internal/a/x.go") {
		t.Fatal("expected overlap between dir/** and file")
	}
	if !GlobsIntersect("internal/provider/*/stub.go", "internal/provider/claude/**") {
		t.Fatal("expected wildcard overlap")
	}
	if GlobsIntersect("internal/a/**", "internal/b/**") {
		t.Fatal("disjoint dirs should not overlap")
	}
	if GlobsIntersect("internal/*.go", "internal/sub/a.go") {
		t.Fatal("single-segment * should not overlap nested file")
	}
}

func TestParseWorkerSpecAndPool(t *testing.T) {
	cfg := config.DefaultConfig()
	m, err := ParseWorkerSpec(cfg, "pi:hydrogen@high")
	if err != nil {
		t.Fatalf("ParseWorkerSpec: %v", err)
	}
	if m.Brand != "pi" || m.Model != "google-ai-ultra/gemini-4-hydrogen" || m.Effort != "high" || m.PlanKey != "google-ultra" {
		t.Fatalf("unexpected model: %+v", m)
	}
	if m.Spec != "pi:hydrogen@high" {
		t.Fatalf("unexpected spec: %q", m.Spec)
	}

	// Bare alias resolves via BrandOrder (pi first).
	bare, err := ParseWorkerSpec(cfg, "neon")
	if err != nil || bare.Brand != "pi" || bare.PlanKey != "google-ultra" {
		t.Fatalf("bare neon: %+v, %v", bare, err)
	}

	pool, err := ParseWorkerPool(cfg, []string{"pi:hydrogen,codex:luna", "opencode:glm"})
	if err != nil || len(pool) != 3 {
		t.Fatalf("ParseWorkerPool: %+v, %v", pool, err)
	}
	if pool[1].PlanKey != "chatgpt" || pool[2].PlanKey != "opencode-go" {
		t.Fatalf("unexpected plan keys: %+v", pool)
	}
}

func TestValidatePlan(t *testing.T) {
	cfg := config.DefaultConfig()
	valid := &Plan{
		Frozen: []string{"internal/shared/**"},
		Tasks: []TaskSpec{
			{ID: "a", Description: "build a", Owns: []string{"internal/a/**"}},
			{ID: "b", Description: "build b", Owns: []string{"internal/b/**"}},
			{ID: "c", Description: "wire", Owns: []string{"cmd/**"}, DependsOn: []string{"a", "b"}},
		},
	}
	if err := ValidatePlan(valid, cfg); err != nil {
		t.Fatalf("valid plan rejected: %v", err)
	}
	if valid.Tasks[0].Wave != 1 || valid.Tasks[1].Wave != 1 || valid.Tasks[2].Wave != 2 {
		t.Fatalf("unexpected waves: %+v", valid.Tasks)
	}

	// Overlapping owns rejected.
	overlap := &Plan{
		Tasks: []TaskSpec{
			{ID: "a", Description: "a", Owns: []string{"pkg/**"}},
			{ID: "b", Description: "b", Owns: []string{"pkg/sub/x.go"}},
		},
	}
	if err := ValidatePlan(overlap, cfg); err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Fatalf("expected overlap error, got %v", err)
	}

	// Frozen overlap rejected.
	frozenHit := &Plan{
		Frozen: []string{"go.mod"},
		Tasks:  []TaskSpec{{ID: "a", Description: "a", Owns: []string{"go.mod"}}},
	}
	if err := ValidatePlan(frozenHit, cfg); err == nil || !strings.Contains(err.Error(), "frozen") {
		t.Fatalf("expected frozen overlap error, got %v", err)
	}

	// Cycle rejected.
	cycle := &Plan{
		Tasks: []TaskSpec{
			{ID: "a", Description: "a", Owns: []string{"a/**"}, DependsOn: []string{"b"}},
			{ID: "b", Description: "b", Owns: []string{"b/**"}, DependsOn: []string{"a"}},
		},
	}
	if err := ValidatePlan(cycle, cfg); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle error, got %v", err)
	}
}

func TestBuildWorkerBrief(t *testing.T) {
	p := &Plan{Frozen: []string{"internal/shared/**"}}
	task := TaskSpec{
		ID: "api", Title: "API", Description: "Implement handler",
		Owns: []string{"internal/api/**"}, Check: "go test ./internal/api/...", Wave: 1,
	}
	brief := BuildWorkerBrief("t4k2", p, task)
	for _, want := range []string{"# Task: api", "You own ONLY: internal/api/**", "internal/shared/**", "RELAY_REQUESTS.md", "go test ./internal/api/..."} {
		if !strings.Contains(brief, want) {
			t.Errorf("brief missing %q:\n%s", want, brief)
		}
	}
}
