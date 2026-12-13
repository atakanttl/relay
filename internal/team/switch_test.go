package team

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

func TestSwitchMatrixAndSessionNames(t *testing.T) {
	for _, b := range []string{"headless", "hc", "auto"} {
		for _, from := range config.BrandOrder {
			for _, to := range config.BrandOrder {
				want := b == "headless" && from == to && (from == "opencode" || from == "pi")
				if CanSwitchInPlace(b, from, to) != want {
					t.Errorf("%s %s -> %s", b, from, to)
				}
			}
		}
	}
	for _, attempt := range []int{-1, 0, 1, 2, 100000000} {
		name := TaskSessionName("..BAD", strings.Repeat("x", 50), attempt)
		if err := state.ValidateName(name); err != nil {
			t.Error(err)
		}
	}
	if TaskSessionName("team", "test", 1) != "team-test" || TaskSessionName("team", "test", 2) != "team-test-2" {
		t.Fatal("attempt suffix")
	}
}

func TestSwitchInPlace(t *testing.T) {
	testStateHome(t)
	run := &RunState{ID: "t123", Backend: "headless", Config: RunConfig{TurnTimeoutSec: 42}}
	task := &TaskSpec{ID: "x"}
	ts := &TaskState{Session: "t123-x", Attempt: 1, Model: ModelRef{Spec: "pi:old", Brand: "pi"}}
	ref := ModelRef{Spec: "pi:new", Brand: "pi", Model: "new", Effort: "high"}
	var sent backend.SendOpts
	deps := RunnerDeps{Send: func(_ context.Context, _ *config.Config, o backend.SendOpts) (*backend.TurnResult, error) {
		sent = o
		return &backend.TurnResult{Output: "ok"}, nil
	}}
	res, err := SwitchTaskModel(t.Context(), config.DefaultConfig(), deps, run, nil, nil, task, ts, ref, "limit")
	if err != nil || res.Output != "ok" || ts.Model != ref || ts.SwitchedFrom != "pi:old" || sent.Name != "t123-x" || sent.Model != "new" || sent.Effort != "high" || sent.Timeout != 42 || sent.Prompt != "Continue your task from where you left off." || ts.Attempt != 1 {
		t.Fatalf("switch: %+v %+v %v", ts, sent, err)
	}
}

func TestSwitchPreservesWorktree(t *testing.T) {
	testStateHome(t)
	repo, base := newTestRepo(t)
	wt, branch, err := CreateTaskWorktree(repo, "t123", "x", base)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt, "x/file", "progress")
	writeFile(t, wt, RequestsFile, "pending")
	run := &RunState{ID: "t123", Backend: "hc"}
	task := &TaskSpec{ID: "x", Owns: []string{"x/**"}}
	ts := &TaskState{Session: "t123-x", Attempt: 1, Model: ModelRef{Spec: "pi:old", Brand: "pi"}, Worktree: wt, Branch: branch, BaseCommit: base, LastMessage: "almost ready"}
	ref := ModelRef{Spec: "pi:new", Brand: "pi", Model: "new"}
	var killed string
	var spawned backend.SpawnOpts
	deps := RunnerDeps{
		Kill: func(name string) error { killed = name; return nil },
		Spawn: func(_ context.Context, _ *config.Config, o backend.SpawnOpts) (*backend.TurnResult, error) {
			spawned = o
			if killed != "t123-x" || strings.TrimSpace(gitRun(t, wt, "log", "-1", "--pretty=%s")) != "wip: x by pi:old (limit)" {
				t.Error("expected kill and WIP before spawn")
			}
			return &backend.TurnResult{}, nil
		},
	}
	_, err = SwitchTaskModel(t.Context(), config.DefaultConfig(), deps, run, nil, nil, task, ts, ref, "limit")
	if err != nil || ts.Attempt != 2 || ts.Session != "t123-x-2" || spawned.CWD != wt || spawned.Worktree || !spawned.NoParent || spawned.Name != ts.Session || !strings.Contains(spawned.Prompt, "almost ready") || !strings.Contains(spawned.Prompt, base) {
		t.Fatalf("handover: %+v %+v %v", ts, spawned, err)
	}
	if _, err := os.Stat(filepath.Join(wt, RequestsFile)); err != nil {
		t.Error(err)
	}
	evs, err := ReadEvents(run.ID)
	if err != nil || len(evs) != 1 || evs[0].Kind != "switch" {
		t.Fatalf("events: %+v %v", evs, err)
	}
	writeFile(t, wt, "unowned", "do not commit")
	if err := snapshotWIP(wt, task, "bad"); err != nil || gitOk(t, wt, "cat-file", "-e", "HEAD:unowned") {
		t.Fatalf("unsafe snapshot: %v", err)
	}
}
