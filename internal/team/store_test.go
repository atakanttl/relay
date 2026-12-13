package team

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// testStateHome points relay's state directory at a fresh temp dir (via
// XDG_STATE_HOME) and returns the XDG root.
func testStateHome(t *testing.T) string {
	t.Helper()
	base := filepath.Join(t.TempDir(), "xdgstate")
	t.Setenv("XDG_STATE_HOME", base)
	return base
}

// teamsDir returns <xdg>/relay/teams.
func teamsDir(base string) string {
	return filepath.Join(base, "relay", "teams")
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(data)
}

func TestSaveLoadRun(t *testing.T) {
	base := testStateHome(t)
	run := &RunState{
		ID:                  "t4k2",
		Repo:                "/Users/x/code/proj",
		BaseBranch:          "main",
		BaseCommit:          "3dd1876",
		IntegrationBranch:   "relay/team-t4k2",
		IntegrationWorktree: "/Users/x/code/proj-relay-team-t4k2",
		Backend:             "hc",
		Phase:               PhaseBuilding,
		LeadSession:         "t4k2-lead",
		LeadModel:           ModelRef{Spec: "pi:neon", Brand: "pi", Model: "google-ai-ultra/gemini-4-neon", PlanKey: "google-ultra"},
		Tasks: map[string]*TaskState{
			"cli": {
				ID:       "cli",
				Title:    "CLI",
				Wave:     2,
				Status:   TaskRunning,
				Session:  "t4k2-cli",
				Model:    ModelRef{Spec: "codex:luna", Brand: "codex", PlanKey: "chatgpt"},
				Worktree: "/Users/x/code/proj-relay-t4k2-cli",
				Branch:   "relay/t4k2-cli",
			},
		},
		Holds: map[string]Hold{
			"chatgpt": {PlanKey: "chatgpt", Until: time.Now().UTC().Add(time.Hour), Reason: "5h limit", Source: "codex:luna"},
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := SaveRun(run); err != nil {
		t.Fatalf("SaveRun: %v", err)
	}

	p := filepath.Join(teamsDir(base), "t4k2", "run.json")
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatalf("run.json not written: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("run.json mode = %o, want 0600", got)
	}
	di, err := os.Stat(filepath.Dir(p))
	if err != nil {
		t.Fatalf("run dir not created: %v", err)
	}
	if got := di.Mode().Perm(); got != 0o700 {
		t.Errorf("run dir mode = %o, want 0700", got)
	}

	loaded, err := LoadRun("t4k2")
	if err != nil {
		t.Fatalf("LoadRun: %v", err)
	}
	if got, want := mustJSON(t, loaded), mustJSON(t, run); got != want {
		t.Errorf("roundtrip mismatch:\n got: %s\nwant: %s", got, want)
	}

	// Atomic write: no temp files left behind.
	ents, err := os.ReadDir(filepath.Dir(p))
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 || ents[0].Name() != "run.json" {
		names := make([]string, len(ents))
		for i, e := range ents {
			names[i] = e.Name()
		}
		t.Errorf("run dir contains leftover temp files: %v", names)
	}
}

func TestLoadRunMissing(t *testing.T) {
	testStateHome(t)
	_, err := LoadRun("tzz9")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist, got %v", err)
	}
}

func TestLoadRunInvalidID(t *testing.T) {
	testStateHome(t)
	_, err := LoadRun("BAD")
	if err == nil {
		t.Fatal("expected error for invalid run id")
	}
	if errors.Is(err, os.ErrNotExist) {
		t.Errorf("invalid id should fail validation, not lookup: %v", err)
	}
}

func TestSaveLoadPlan(t *testing.T) {
	base := testStateHome(t)
	plan := &Plan{
		Version: 1,
		Spec:    "DESIGN.md",
		Summary: "Go CLI that reports remaining agent quota",
		Parallel: ParallelSpec{
			Workers: 3,
			Reason:  "3 independent providers; the CLI depends on them",
		},
		Check: "go build ./... && go vet ./... && go test ./...",
		Contract: &ContractSpec{
			Description: "report types, Provider interface, stub packages",
			Owns:        []string{"go.mod", "internal/report/**"},
			Scaffolds:   []string{"internal/provider/*/stub.go"},
			Check:       "go build ./...",
		},
		Tasks: []TaskSpec{
			{
				ID:           "claude",
				Title:        "Claude Code provider",
				Description:  "Implement the provider per §7.2",
				Owns:         []string{"internal/provider/claude/**", "testdata/claude/**"},
				Reads:        []string{"internal/report/**"},
				SpecSections: []string{"S7.2", "S8"},
				DependsOn:    []string{},
				Size:         "small",
				Check:        "go test ./internal/provider/claude/...",
				Model:        "codex:luna",
				Wave:         1,
			},
		},
	}
	if err := SavePlan("t4k2", plan); err != nil {
		t.Fatalf("SavePlan: %v", err)
	}
	p := filepath.Join(teamsDir(base), "t4k2", "plan.json")
	if fi, err := os.Stat(p); err != nil {
		t.Fatalf("plan.json not written: %v", err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Errorf("plan.json mode = %o, want 0600", fi.Mode().Perm())
	}
	loaded, err := LoadPlan("t4k2")
	if err != nil {
		t.Fatalf("LoadPlan: %v", err)
	}
	if got, want := mustJSON(t, loaded), mustJSON(t, plan); got != want {
		t.Errorf("roundtrip mismatch:\n got: %s\nwant: %s", got, want)
	}
}

func TestLoadPlanMissing(t *testing.T) {
	testStateHome(t)
	_, err := LoadPlan("tzz9")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist, got %v", err)
	}
	if err := SavePlan("tzz9", nil); err == nil {
		t.Error("SavePlan(nil) should error")
	}
}

func TestSpecRoundTrip(t *testing.T) {
	base := testStateHome(t)
	content := "# Goal\n\nAdd OAuth2 device flow.\n"
	p, err := SaveSpec("t4k2", content)
	if err != nil {
		t.Fatalf("SaveSpec: %v", err)
	}
	if want := filepath.Join(teamsDir(base), "t4k2", "spec.md"); p != want {
		t.Errorf("SaveSpec path = %q, want %q", p, want)
	}
	got, err := LoadSpecContent("t4k2")
	if err != nil {
		t.Fatalf("LoadSpecContent: %v", err)
	}
	if got != content {
		t.Errorf("spec content = %q, want %q", got, content)
	}
	if _, err := LoadSpecContent("tzz9"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing spec should wrap os.ErrNotExist, got %v", err)
	}
}

func TestSaveBrief(t *testing.T) {
	base := testStateHome(t)
	content := "# Task: cli — build the CLI (team t4k2, wave 1)\n"
	p, err := SaveBrief("t4k2", "cli", content)
	if err != nil {
		t.Fatalf("SaveBrief: %v", err)
	}
	if want := filepath.Join(teamsDir(base), "t4k2", "briefs", "cli.md"); p != want {
		t.Errorf("brief path = %q, want %q", p, want)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read brief: %v", err)
	}
	if string(data) != content {
		t.Errorf("brief content = %q, want %q", string(data), content)
	}
	if _, err := SaveBrief("t4k2", "Bad ID", content); err == nil {
		t.Error("invalid task id should be rejected")
	}
}

func TestCheckLogPath(t *testing.T) {
	base := testStateHome(t)
	p, err := CheckLogPath("t4k2", "cli")
	if err != nil {
		t.Fatalf("CheckLogPath: %v", err)
	}
	if want := filepath.Join(teamsDir(base), "t4k2", "logs", "cli.check.log"); p != want {
		t.Errorf("check log path = %q, want %q", p, want)
	}
	if _, err := CheckLogPath("t4k2", "../evil"); err == nil {
		t.Error("unsafe log name should be rejected")
	}
}

func TestListRuns(t *testing.T) {
	base := testStateHome(t)
	mk := func(id string, at time.Time) {
		t.Helper()
		if err := SaveRun(&RunState{ID: id, CreatedAt: at}); err != nil {
			t.Fatalf("SaveRun %s: %v", id, err)
		}
	}
	now := time.Now().UTC()
	mk("t001", now.Add(-2*time.Hour))
	mk("t002", now.Add(-1*time.Hour))
	mk("t003", now)

	// Corrupt run dir: skipped, not fatal.
	badDir := filepath.Join(teamsDir(base), "tbad")
	if err := os.MkdirAll(badDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "run.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Dir without run.json: skipped.
	if err := os.MkdirAll(filepath.Join(teamsDir(base), "tnone"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Stray non-dir entry: ignored.
	if err := os.WriteFile(filepath.Join(teamsDir(base), "stray.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	runs, err := ListRuns()
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 3 {
		t.Fatalf("ListRuns returned %d runs, want 3: %+v", len(runs), runs)
	}
	wantOrder := []string{"t003", "t002", "t001"}
	for i, want := range wantOrder {
		if runs[i].ID != want {
			t.Errorf("runs[%d].ID = %q, want %q", i, runs[i].ID, want)
		}
	}
}

func TestListRunsEmpty(t *testing.T) {
	testStateHome(t)
	runs, err := ListRuns()
	if err != nil {
		t.Fatalf("ListRuns on empty state: %v", err)
	}
	if runs == nil || len(runs) != 0 {
		t.Errorf("ListRuns = %v, want empty non-nil slice", runs)
	}
}

func TestLatestRunForRepo(t *testing.T) {
	testStateHome(t)
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "realrepo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tmp, "linkrepo")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(tmp, "otherrepo")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	mk := func(id, repoPath string, at time.Time) {
		t.Helper()
		if err := SaveRun(&RunState{ID: id, Repo: repoPath, CreatedAt: at}); err != nil {
			t.Fatalf("SaveRun %s: %v", id, err)
		}
	}
	mk("t001", repo, now.Add(-2*time.Hour))
	mk("t002", link, now.Add(-1*time.Hour)) // recorded via the symlink
	mk("t003", other, now)

	// Both t001 and t002 point at repo (t002 via a symlink); newest wins.
	got, err := LatestRunForRepo(repo)
	if err != nil {
		t.Fatalf("LatestRunForRepo: %v", err)
	}
	if got.ID != "t002" {
		t.Errorf("latest = %q, want t002 (symlink-resolved match, newest first)", got.ID)
	}
	if _, err := LatestRunForRepo(filepath.Join(tmp, "nowhere")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no match should wrap os.ErrNotExist, got %v", err)
	}
}

func TestRunnerLock(t *testing.T) {
	testStateHome(t)
	id := "t4k2"

	if IsRunnerAlive(id) {
		t.Fatal("no lock held yet, runner should not be alive")
	}
	lock, err := AcquireRunnerLock(id)
	if err != nil {
		t.Fatalf("AcquireRunnerLock: %v", err)
	}
	if !IsRunnerAlive(id) {
		t.Fatal("lock held, runner should be alive")
	}

	// A second acquire in the same process must conflict (flock is per
	// open-file-description, not per process).
	_, err = AcquireRunnerLock(id)
	if !errors.Is(err, ErrRunnerAlreadyActive) {
		t.Fatalf("second AcquireRunnerLock = %v, want ErrRunnerAlreadyActive", err)
	}

	if err := lock.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if IsRunnerAlive(id) {
		t.Fatal("lock released, runner should not be alive")
	}

	lock2, err := AcquireRunnerLock(id)
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	if err := lock2.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	// Idempotent Release.
	if err := lock2.Release(); err != nil {
		t.Errorf("second Release = %v, want nil", err)
	}

	if _, err := AcquireRunnerLock("BAD"); err == nil {
		t.Error("invalid run id should be rejected")
	}
}
