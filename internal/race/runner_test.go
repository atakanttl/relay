package race

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

func runnerRepo(t *testing.T) (string, string) {
	t.Helper()
	setupState(t)
	t.Setenv("RELAY_DEPTH", "0")
	return newRepo(t)
}

func runnerSession(t *testing.T, dir, base, name string) *state.Session {
	t.Helper()
	wt := filepath.Join(t.TempDir(), name)
	branch := "relay/" + name
	run(t, dir, "git", "worktree", "add", "-q", "-b", branch, wt, base)
	write(t, wt, "answer", name+"\n")
	return &state.Session{
		Name: name, Backend: "headless", WorktreePath: wt, WorktreeBranch: branch,
		LastDurationMs: 1234, InputTokens: 80, OutputTokens: 21, CostUSD: 0.05,
	}
}

func assertRunnerRecord(t *testing.T, want *RaceRecord) {
	t.Helper()
	got, err := LoadRecord(want.ID)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("saved record = %+v, %v; want %+v", got, err, want)
	}
}

func TestRunConcurrentSpawns(t *testing.T) {
	dir, base := runnerRepo(t)
	t.Chdir(dir)
	cfg := config.DefaultConfig()
	barrier := make(chan struct{})
	progress := map[string][]string{}
	rec, err := Run(t.Context(), cfg, RunOpts{
		ID: "r1", Agents: "claude:sonnet,codex:astra", Task: "fix it", Effort: "high", Backend: "headless",
		OnProgress: func(entry, status string) {
			// Intentionally unsynchronized: Run must serialize callbacks.
			progress[entry] = append(progress[entry], status)
		},
		Spawn: func(c *config.Config, o backend.SpawnOpts) (*backend.TurnResult, error) {
			initial, err := LoadRecord("r1")
			if err != nil || initial.Status != StatusRunning || len(initial.Entries) != 2 {
				return nil, fmt.Errorf("initial record = %+v, %v", initial, err)
			}
			for _, e := range initial.Entries {
				if e.Status != StatusRunning || e.Effort != "high" || e.Session != "r1-"+strings.ReplaceAll(e.Entry, ":", "-") {
					t.Errorf("initial entry = %+v", e)
				}
			}
			_, e, err := FindEntry(initial, o.Name)
			if err != nil || c != cfg || o.CWD != dir || o.BaseCommit != base || o.BG || !o.Worktree ||
				o.Brand != e.Brand || o.Model != e.Model || o.Effort != "high" ||
				o.Prompt != "fix it" || o.Timeout != 1800 || o.Backend != "headless" {
				t.Errorf("spawn = %+v, entry = %+v, err = %v", o, e, err)
			}
			// Neither spawn can return until both are inside the fake.
			select {
			case barrier <- struct{}{}:
			case <-barrier:
			case <-time.After(5 * time.Second):
				t.Error("spawns did not overlap")
			}
			return &backend.TurnResult{Output: o.Brand}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != StatusDone || rec.Repo != dir || rec.BaseCommit != base || rec.BaseBranch != "main" ||
		rec.Task != "fix it" || rec.CreatedAt.IsZero() || rec.MainRepoWarning != "" || len(rec.Entries) != 2 {
		t.Fatalf("record = %+v", rec)
	}
	for _, e := range rec.Entries {
		if e.Status != StatusDone || e.FinalMessage != e.Brand || !slices.Equal(progress[e.Entry], []string{StatusRunning, StatusDone}) {
			t.Errorf("entry = %+v, progress = %v", e, progress)
		}
	}
	assertRunnerRecord(t, rec)
}

func TestRunMixedOutcomes(t *testing.T) {
	dir, base := runnerRepo(t)
	sessions := map[string]*state.Session{}
	for _, brand := range []string{"claude", "codex", "pi", "agy"} {
		sessions[brand] = runnerSession(t, dir, base, "r2-"+brand)
	}
	// The headless timeout and the post-launch failure need state recovery.
	for _, brand := range []string{"pi", "agy"} {
		if err := state.Put(sessions[brand]); err != nil {
			t.Fatal(err)
		}
	}
	progress := map[string][]string{}
	rec, err := Run(t.Context(), config.DefaultConfig(), RunOpts{
		ID: "r2", CWD: dir, Agents: "opencode,agy,pi,codex,claude", Task: "solve", TimeoutSec: 42,
		Check:      "cat answer",
		OnProgress: func(entry, status string) { progress[entry] = append(progress[entry], status) },
		Spawn: func(_ *config.Config, o backend.SpawnOpts) (*backend.TurnResult, error) {
			if o.Timeout != 42 {
				t.Errorf("timeout = %d", o.Timeout)
			}
			switch o.Brand {
			case "claude":
				return &backend.TurnResult{Session: sessions[o.Brand], Output: "fixed"}, nil
			case "codex":
				return &backend.TurnResult{Session: sessions[o.Brand]}, fmt.Errorf("hc: %w", backend.ErrStillRunning)
			case "pi":
				return nil, fmt.Errorf("headless: %w", context.DeadlineExceeded)
			case "agy":
				return nil, errors.New("failed after launch")
			default:
				return nil, errors.New("missing CLI")
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != StatusDone || len(rec.Entries) != 5 || rec.Entries[0].Entry != "claude" || rec.Entries[0].FinalMessage != "fixed" {
		t.Fatalf("record = %+v", rec)
	}
	want := map[string]string{"claude": StatusDone, "pi": StatusTimeout, "codex": StatusTimeout, "agy": StatusError, "opencode": StatusError}
	for _, e := range rec.Entries {
		if e.Status != want[e.Brand] || (e.Error == "") != (e.Status == StatusDone) {
			t.Errorf("outcome = %+v", e)
		}
		if s := sessions[e.Brand]; s != nil {
			if e.Worktree != s.WorktreePath || e.Branch != s.WorktreeBranch || e.DurationMs != s.LastDurationMs ||
				e.InputTokens != s.InputTokens || e.OutputTokens != s.OutputTokens || e.CostUSD != s.CostUSD ||
				e.Diff == nil || *e.Diff != (DiffStat{Files: 1, Insertions: 1}) {
				t.Errorf("measurements = %+v, diff = %+v", e, e.Diff)
			}
		} else if e.Diff != nil || e.Worktree != "" || e.Error != "missing CLI" {
			t.Errorf("pre-launch failure = %+v", e)
		}
		if e.Status == StatusError {
			if e.Check != nil || !slices.Equal(progress[e.Entry], []string{StatusRunning, StatusError}) {
				t.Errorf("checked failed entry: %+v, %v", e, progress)
			}
			continue
		}
		if !slices.Equal(progress[e.Entry], []string{StatusRunning, "checking", e.Status}) ||
			e.Check == nil || e.Check.ExitCode != 0 || e.Check.Log != CheckLogRelPath(rec.ID, e.Entry) {
			t.Fatalf("check for %s = %+v, progress = %v", e.Entry, e.Check, progress)
		}
		path, err := ResolveLogPath(e.Check.Log)
		if err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != e.Session+"\n" {
			t.Errorf("check log = %q, %v", data, err)
		}
	}
	assertRunnerRecord(t, rec)
}

func TestRunCheckConcurrency(t *testing.T) {
	for _, parallel := range []bool{false, true} {
		t.Run(fmt.Sprintf("parallel=%t", parallel), func(t *testing.T) {
			dir, base := runnerRepo(t)
			sessions := map[string]*state.Session{
				"claude": runnerSession(t, dir, base, "r3-claude"),
				"codex":  runnerSession(t, dir, base, "r3-codex"),
			}
			events := filepath.Join(t.TempDir(), "events")
			t.Setenv("CHECK_EVENTS", events)
			// Observe the actual shell processes. In parallel mode the first
			// check cannot finish until the second has started.
			wait, want := "sleep 0.2", "start\nend\nstart\nend\n"
			if parallel {
				wait = `while [ "$(grep -c start "$CHECK_EVENTS")" -lt 2 ]; do sleep 0.02; done`
				want = "start\nstart\nend\nend\n"
			}
			rec, err := Run(t.Context(), config.DefaultConfig(), RunOpts{
				ID: "r3", CWD: dir, Agents: "claude,codex", Task: "task",
				Check:         `echo start >> "$CHECK_EVENTS"; ` + wait + `; echo end >> "$CHECK_EVENTS"`,
				CheckParallel: parallel, CheckTimeout: 5 * time.Second,
				Spawn: func(_ *config.Config, o backend.SpawnOpts) (*backend.TurnResult, error) {
					return &backend.TurnResult{Session: sessions[o.Brand]}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range rec.Entries {
				if e.Check == nil || e.Check.ExitCode != 0 || e.Check.TimedOut {
					t.Fatalf("check = %+v", e.Check)
				}
			}
			if data, err := os.ReadFile(events); err != nil || string(data) != want {
				t.Errorf("events = %q, %v; want %q", data, err, want)
			}
		})
	}
}

func TestRunMainCheckoutChanged(t *testing.T) {
	dir, base := runnerRepo(t)
	info, err := InspectRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := Run(t.Context(), config.DefaultConfig(), RunOpts{
		Repo: info, CWD: t.TempDir(), Agents: "pi", Task: "test",
		Spawn: func(_ *config.Config, o backend.SpawnOpts) (*backend.TurnResult, error) {
			if o.BaseCommit != base || o.CWD != dir {
				t.Errorf("spawn = %+v", o)
			}
			return &backend.TurnResult{}, os.WriteFile(filepath.Join(dir, "junk"), nil, 0o600)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.ID) != 4 || rec.ID[0] != 'r' || !strings.Contains(rec.MainRepoWarning, "changed") {
		t.Fatalf("record = %+v", rec)
	}
	assertRunnerRecord(t, rec)
}

func TestRunCancelSnapshot(t *testing.T) {
	dir, _ := runnerRepo(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	rec, err := Run(ctx, config.DefaultConfig(), RunOpts{
		ID: "r4", CWD: dir, Agents: "pi,codex", Task: "task",
		Spawn: func(_ *config.Config, o backend.SpawnOpts) (*backend.TurnResult, error) {
			if o.Brand == "pi" {
				close(started)
				defer close(returned)
				select {
				case <-release:
				case <-time.After(5 * time.Second):
					t.Error("Run waited for the blocked spawn after cancellation")
				}
			} else {
				<-started
			}
			return &backend.TurnResult{Output: o.Brand}, nil
		},
		OnProgress: func(entry, status string) {
			if entry == "codex" && status == StatusDone {
				checkpoint, err := LoadRecord("r4")
				if err != nil || checkpoint.Status != StatusRunning || checkpoint.Entries[1].FinalMessage != "codex" {
					t.Errorf("checkpoint = %+v, %v", checkpoint, err)
				}
				cancel()
			}
		},
	})
	close(release)
	if err != context.Canceled || rec == nil || rec.Status != StatusRunning ||
		rec.Entries[0].Status != StatusRunning || rec.Entries[0].FinalMessage != "" || rec.Entries[1].Status != StatusDone {
		t.Fatalf("snapshot = %+v, %v", rec, err)
	}
	<-returned
	assertRunnerRecord(t, rec)
}

func TestRunCanceledCheckResumesOnRefresh(t *testing.T) {
	dir, base := runnerRepo(t)
	sess := runnerSession(t, dir, base, "r8-pi")
	sess.LastOutput = "ready"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rec, err := Run(ctx, config.DefaultConfig(), RunOpts{
		ID: "r8", CWD: dir, Agents: "pi", Task: "task", Check: "sleep 3",
		Spawn: func(*config.Config, backend.SpawnOpts) (*backend.TurnResult, error) {
			return &backend.TurnResult{Session: sess, Output: sess.LastOutput}, nil
		},
		OnProgress: func(entry, status string) {
			if status == "checking" {
				cancel()
			}
		},
	})
	if err != context.Canceled || rec.Status != StatusRunning || rec.Entries[0].Status != StatusRunning {
		t.Fatalf("interrupted race = %+v, %v", rec, err)
	}
	assertRunnerRecord(t, rec)
	updated, err := RefreshWithDeps(t.Context(), rec, RefreshDeps{
		Reconcile:     func() ([]*state.Session, error) { return nil, nil },
		LookupSession: func(string) (*state.Session, error) { return sess, nil },
		CheckTimeout:  100 * time.Millisecond,
	})
	if err != nil || !updated || rec.Status != StatusDone {
		t.Fatalf("refresh = %+v, %t, %v", rec, updated, err)
	}
	if e := rec.Entries[0]; e.Status != StatusDone || e.Diff == nil || e.Check == nil || !e.Check.TimedOut {
		t.Fatalf("resumed entry = %+v, check = %+v", e, e.Check)
	}
	assertRunnerRecord(t, rec)
}

func TestRunValidationBeforeSpawn(t *testing.T) {
	dir, _ := runnerRepo(t)
	for _, tc := range []struct{ id, agents, task, depth, want string }{
		{"r1", "pi", "  ", "0", "task"},
		{"bad/id", "pi", "task", "0", "invalid session name"},
		{"r1", "pi,pi", "task", "0", "duplicate"},
		{"r1", "pi", "task", "2", "RELAY_MAX_DEPTH"},
	} {
		t.Setenv("RELAY_DEPTH", tc.depth)
		t.Setenv("RELAY_MAX_DEPTH", "2")
		rec, err := Run(t.Context(), config.DefaultConfig(), RunOpts{
			ID: tc.id, CWD: dir, Agents: tc.agents, Task: tc.task,
			Spawn: func(*config.Config, backend.SpawnOpts) (*backend.TurnResult, error) {
				t.Error("unexpected spawn")
				return nil, nil
			},
		})
		if rec != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: got %+v, %v", tc, rec, err)
		}
	}
	if records, err := ListRecords(); err != nil || len(records) != 0 {
		t.Errorf("records = %v, %v", records, err)
	}
}

func TestRefreshWithDeps(t *testing.T) {
	dir, base := runnerRepo(t)
	pi := runnerSession(t, dir, base, "r5-pi")
	pi.Status, pi.Activity, pi.LastOutput = "exited", "busy", "saved output"
	codex := runnerSession(t, dir, base, "r5-codex")
	codex.Status, codex.Activity = "alive", "starting"
	rec := &RaceRecord{
		ID: "r5", Repo: dir, BaseCommit: base, Status: StatusRunning,
		Check: "cat answer; grep -q codex answer",
		Entries: []EntryRecord{
			{Entry: "claude", Session: "r5-claude", Status: StatusRunning},
			{Entry: "pi", Session: pi.Name, Status: StatusRunning},
			{Entry: "codex", Session: codex.Name, Status: StatusRunning},
		},
	}
	var reconciles, reads int
	lookups := map[string]int{}
	deps := RefreshDeps{
		Reconcile: func() ([]*state.Session, error) {
			reconciles++
			return nil, errors.New("hc unavailable")
		},
		LookupSession: func(name string) (*state.Session, error) {
			lookups[name]++
			switch name {
			case pi.Name:
				return pi, nil
			case codex.Name:
				return codex, nil
			default:
				return nil, fmt.Errorf("%w: %s", state.ErrNotFound, name)
			}
		},
		Read: func(name string, lines int) (string, *state.Session, error) {
			reads++
			if name != codex.Name || lines != 200 {
				t.Errorf("Read(%q, %d)", name, lines)
			}
			return "live output", codex, nil
		},
	}
	updated, err := RefreshWithDeps(t.Context(), rec, deps)
	if err != nil || !updated || rec.Status != StatusRunning || rec.Entries[2].Status != StatusRunning || reads != 0 {
		t.Fatalf("partial refresh = %+v, %t, %v", rec, updated, err)
	}
	if e := rec.Entries[0]; e.Status != StatusError || e.Error != "session not found" {
		t.Errorf("missing session = %+v", e)
	}
	if e := rec.Entries[1]; e.Status != StatusDone || e.FinalMessage != pi.LastOutput ||
		e.Worktree != pi.WorktreePath || e.Branch != pi.WorktreeBranch || e.DurationMs != pi.LastDurationMs ||
		e.InputTokens != pi.InputTokens || e.OutputTokens != pi.OutputTokens || e.CostUSD != pi.CostUSD ||
		e.Diff == nil || e.Diff.Insertions != 1 || e.Check == nil || e.Check.ExitCode != 1 {
		t.Errorf("exited session = %+v", e)
	}
	assertRunnerRecord(t, rec)

	codex.Activity = "busy"
	if updated, err := RefreshWithDeps(t.Context(), rec, deps); updated || err != nil {
		t.Fatalf("still busy: updated = %t, err = %v", updated, err)
	}
	codex.Activity = "idle"
	updated, err = RefreshWithDeps(t.Context(), rec, deps)
	if !updated || err != nil || rec.Status != StatusDone || rec.Entries[0].Entry != "codex" ||
		rec.Entries[1].Entry != "pi" || rec.Entries[2].Entry != "claude" || rec.MainRepoWarning != "" {
		t.Fatalf("final refresh = %+v, %t, %v", rec, updated, err)
	}
	if e := rec.Entries[0]; e.FinalMessage != "live output" || e.Check == nil || e.Check.ExitCode != 0 ||
		e.Check.Log != CheckLogRelPath(rec.ID, e.Entry) || e.Diff == nil || e.Diff.Files != 1 {
		t.Errorf("idle session = %+v", e)
	}
	assertRunnerRecord(t, rec)
	if updated, err := RefreshWithDeps(t.Context(), rec, deps); updated || err != nil {
		t.Errorf("completed race: updated = %t, err = %v", updated, err)
	}
	if reconciles != 3 || reads != 1 || lookups[codex.Name] != 3 || lookups[pi.Name] != 1 || lookups["r5-claude"] != 1 {
		t.Errorf("reconciles = %d, reads = %d, lookups = %v", reconciles, reads, lookups)
	}
}

func TestRefreshPreservesMeasurements(t *testing.T) {
	dir, base := runnerRepo(t)
	sess := runnerSession(t, dir, base, "r6-pi")
	sess.LastOutput = "done"
	if err := state.Put(sess); err != nil {
		t.Fatal(err)
	}
	rec := &RaceRecord{
		ID: "r6", Repo: dir, BaseCommit: base, Status: StatusRunning, Check: "exit 1",
		Entries: []EntryRecord{{
			Entry: "pi", Session: sess.Name, Status: StatusRunning,
			Diff: &DiffStat{Files: 10}, Check: &CheckResult{ExitCode: 3},
		}},
	}
	t.Setenv("PATH", t.TempDir()) // no live hc, git or shell
	updated, err := Refresh(t.Context(), rec, 0)
	if err != nil || !updated || rec.Status != StatusDone {
		t.Fatalf("refresh = %+v, %t, %v", rec, updated, err)
	}
	if e := rec.Entries[0]; e.Diff == nil || e.Diff.Files != 10 || e.Check == nil || e.Check.ExitCode != 3 || e.Error != "" {
		t.Errorf("measurements overwritten: %+v", e)
	}
	assertRunnerRecord(t, rec)
}

func TestRefreshTransientLookupFailure(t *testing.T) {
	setupState(t)
	rec := &RaceRecord{ID: "r7", Status: StatusRunning, Entries: []EntryRecord{
		{Entry: "pi", Session: "r7-pi", Status: StatusRunning},
		{Entry: "claude", Session: "r7-claude", Status: StatusRunning},
	}}
	temporary := errors.New("state unavailable")
	updated, err := RefreshWithDeps(t.Context(), rec, RefreshDeps{
		Reconcile: func() ([]*state.Session, error) { return nil, nil },
		LookupSession: func(name string) (*state.Session, error) {
			if name == "r7-pi" {
				return nil, temporary
			}
			return &state.Session{LastOutput: "ok"}, nil
		},
	})
	if !updated || !errors.Is(err, temporary) || rec.Status != StatusRunning ||
		rec.Entries[0].Status != StatusRunning || rec.Entries[1].Status != StatusDone {
		t.Fatalf("refresh = %+v, %t, %v", rec, updated, err)
	}
	assertRunnerRecord(t, rec)
}
