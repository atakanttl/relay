package team

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

func writePlanFile(t *testing.T, p *Plan) string {
	t.Helper()
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	fp := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(fp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return fp
}

func TestStartTwoWavesAndFinish(t *testing.T) {
	testStateHome(t)
	t.Setenv("RELAY_DEPTH", "0")
	repo, _ := newTestRepo(t)
	cfg := config.DefaultConfig()

	plan := &Plan{
		Summary:  "two waves",
		Parallel: 2,
		Check:    "test -f a/a.txt && test -f b/b.txt",
		Tasks: []TaskSpec{
			{ID: "a", Description: "build a", Owns: []string{"a/**"}, Check: "test -f a/a.txt"},
			{ID: "b", Description: "build b", Owns: []string{"b/**"}, Check: "test -f b/b.txt"},
			{ID: "c", Description: "build c", Owns: []string{"c/**"}, DependsOn: []string{"a", "b"}, Check: "test -f c/c.txt"},
		},
	}

	run, err := Start(t.Context(), cfg, RunOpts{
		CWD:      repo,
		PlanFile: writePlanFile(t, plan),
		Workers:  []string{"pi:hydrogen", "codex:luna"},
		Backend:  "headless",
		Deps: RunnerDeps{
			Kill:        func(string) error { return nil },
			DetectQuota: func(*state.Session, error, string, time.Time) backend.QuotaInfo { return backend.QuotaInfo{} },
			Spawn: func(_ context.Context, _ *config.Config, o backend.SpawnOpts) (*backend.TurnResult, error) {
				if o.Worktree || !o.NoParent {
					t.Errorf("expected team-owned worktree and NoParent: %+v", o)
				}
				switch {
				case strings.HasSuffix(o.Name, "-a"):
					writeFile(t, o.CWD, "a/a.txt", "from a")
				case strings.HasSuffix(o.Name, "-b"):
					writeFile(t, o.CWD, "b/b.txt", "from b")
				case strings.HasSuffix(o.Name, "-c"):
					// Wave 2 must see merged Wave 1 files!
					if _, err := os.Stat(filepath.Join(o.CWD, "a/a.txt")); err != nil {
						t.Errorf("wave 2 missing wave 1 file a/a.txt: %v", err)
					}
					writeFile(t, o.CWD, "c/c.txt", "from c")
				}
				return &backend.TurnResult{Session: &state.Session{Name: o.Name, InputTokens: 100, OutputTokens: 50}, Output: "ok"}, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if run.Phase != PhaseDone {
		t.Fatalf("expected PhaseDone, got %s (%s)", run.Phase, run.NeedsYouReason)
	}
	for _, id := range []string{"a", "b", "c"} {
		if run.Tasks[id].Status != TaskMerged {
			t.Errorf("task %s status = %s, want merged", id, run.Tasks[id].Status)
		}
	}
	if err := FinishRun(run, true, func(string) error { return nil }); err != nil {
		t.Fatalf("FinishRun: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "c/c.txt")); err != nil {
		t.Fatalf("expected c/c.txt merged on main: %v", err)
	}
}

func TestOwnershipViolationAndFixRound(t *testing.T) {
	testStateHome(t)
	t.Setenv("RELAY_DEPTH", "0")
	repo, _ := newTestRepo(t)
	cfg := config.DefaultConfig()

	plan := &Plan{
		Tasks: []TaskSpec{
			{ID: "a", Description: "build a", Owns: []string{"a/**"}, Check: "grep -q fixed a/a.txt"},
		},
	}

	var mu sync.Mutex
	sends := 0
	var worktreeDir string

	run, err := Start(t.Context(), cfg, RunOpts{
		CWD:       repo,
		PlanFile:  writePlanFile(t, plan),
		Workers:   []string{"pi:hydrogen"},
		FixRounds: 2,
		Backend:   "headless",
		Deps: RunnerDeps{
			Kill:        func(string) error { return nil },
			DetectQuota: func(*state.Session, error, string, time.Time) backend.QuotaInfo { return backend.QuotaInfo{} },
			Spawn: func(_ context.Context, _ *config.Config, o backend.SpawnOpts) (*backend.TurnResult, error) {
				worktreeDir = o.CWD
				writeFile(t, o.CWD, "a/a.txt", "broken")
				writeFile(t, o.CWD, "forbidden.txt", "oops")
				return &backend.TurnResult{Session: &state.Session{Name: o.Name}, Output: "done"}, nil
			},
			Send: func(_ context.Context, _ *config.Config, o backend.SendOpts) (*backend.TurnResult, error) {
				mu.Lock()
				sends++
				n := sends
				mu.Unlock()
				if n == 1 {
					if !strings.Contains(o.Prompt, "forbidden.txt") {
						t.Errorf("expected ownership violation prompt, got %q", o.Prompt)
					}
					_ = os.Remove(filepath.Join(worktreeDir, "forbidden.txt"))
				} else {
					if !strings.Contains(o.Prompt, "Check failed") {
						t.Errorf("expected check failure fix prompt, got %q", o.Prompt)
					}
					writeFile(t, worktreeDir, "a/a.txt", "fixed")
				}
				return &backend.TurnResult{Session: &state.Session{Name: o.Name}, Output: "fixed"}, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if run.Phase != PhaseDone || sends != 2 {
		t.Fatalf("phase=%s sends=%d reason=%q", run.Phase, sends, run.NeedsYouReason)
	}
}

func TestBlockingRequestNeedsYouAndResume(t *testing.T) {
	testStateHome(t)
	t.Setenv("RELAY_DEPTH", "0")
	repo, _ := newTestRepo(t)
	cfg := config.DefaultConfig()

	plan := &Plan{
		Tasks: []TaskSpec{
			{ID: "a", Description: "needs shared.dep", Owns: []string{"a/**"}, Check: "test -f shared.dep"},
		},
	}

	deps := RunnerDeps{
		Kill:        func(string) error { return nil },
		DetectQuota: func(*state.Session, error, string, time.Time) backend.QuotaInfo { return backend.QuotaInfo{} },
		Spawn: func(_ context.Context, _ *config.Config, o backend.SpawnOpts) (*backend.TurnResult, error) {
			writeFile(t, o.CWD, "a/a.txt", "work")
			writeFile(t, o.CWD, RequestsFile, "- Please add shared.dep")
			return &backend.TurnResult{Session: &state.Session{Name: o.Name}, Output: "need shared.dep"}, nil
		},
		Send: func(_ context.Context, _ *config.Config, o backend.SendOpts) (*backend.TurnResult, error) {
			return &backend.TurnResult{Session: &state.Session{Name: o.Name}, Output: "verified"}, nil
		},
	}

	run, err := Start(t.Context(), cfg, RunOpts{
		CWD:      repo,
		PlanFile: writePlanFile(t, plan),
		Workers:  []string{"pi:hydrogen"},
		Backend:  "headless",
		Deps:     deps,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if run.Phase != PhaseNeedsYou || !strings.Contains(run.NeedsYouReason, "shared.dep") {
		t.Fatalf("expected PhaseNeedsYou with shared.dep, got %s (%q)", run.Phase, run.NeedsYouReason)
	}

	// Calling agent adds shared.dep in the integration worktree and calls Resume.
	writeFile(t, run.IntegrationWorktree, "shared.dep", "ok")
	resumed, err := Resume(t.Context(), cfg, run.ID, RunOpts{Deps: deps})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.Phase != PhaseDone {
		t.Fatalf("expected PhaseDone after Resume, got %s (%q)", resumed.Phase, resumed.NeedsYouReason)
	}
}

func TestQuotaHandoverAcrossSubscriptions(t *testing.T) {
	testStateHome(t)
	t.Setenv("RELAY_DEPTH", "0")
	repo, _ := newTestRepo(t)
	cfg := config.DefaultConfig()

	plan := &Plan{
		Tasks: []TaskSpec{
			{ID: "a", Description: "build a", Owns: []string{"a/**"}, Check: "test -f a/part1 && test -f a/part2"},
		},
	}

	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	spawns := 0
	run, err := Start(t.Context(), cfg, RunOpts{
		CWD:      repo,
		PlanFile: writePlanFile(t, plan),
		Workers:  []string{"codex:luna", "pi:hydrogen"},
		Backend:  "headless",
		Deps: RunnerDeps{
			Clock: func() time.Time { return now },
			Kill:  func(string) error { return nil },
			DetectQuota: func(s *state.Session, _ error, _ string, _ time.Time) backend.QuotaInfo {
				if s != nil && s.Brand == "codex" {
					return backend.QuotaInfo{Hit: true, ResetAt: now.Add(5 * time.Hour), Reason: "5h limit"}
				}
				return backend.QuotaInfo{}
			},
			Spawn: func(_ context.Context, _ *config.Config, o backend.SpawnOpts) (*backend.TurnResult, error) {
				spawns++
				if o.Brand == "codex" {
					writeFile(t, o.CWD, "a/part1", "wip")
					return &backend.TurnResult{Session: &state.Session{Name: o.Name, Brand: "codex"}, Output: "partial"}, nil
				}
				if !strings.Contains(o.Prompt, "Handover context") {
					t.Errorf("expected handover brief on replacement worker, got %q", o.Prompt)
				}
				writeFile(t, o.CWD, "a/part2", "finished")
				return &backend.TurnResult{Session: &state.Session{Name: o.Name, Brand: "pi"}, Output: "done"}, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if run.Phase != PhaseDone || spawns != 2 {
		t.Fatalf("phase=%s spawns=%d reason=%q", run.Phase, spawns, run.NeedsYouReason)
	}
	if run.Tasks["a"].SwitchedFrom != "codex:luna" || run.Tasks["a"].Model.Spec != "pi:hydrogen" {
		t.Fatalf("unexpected task model switch: %+v", run.Tasks["a"])
	}
	if _, held := run.Holds["chatgpt"]; !held {
		t.Fatalf("expected chatgpt hold recorded, got %+v", run.Holds)
	}
}
