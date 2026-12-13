package team

import (
	"testing"
	"time"
)

func testStateHome(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
}

func TestStoreSaveLoadAndList(t *testing.T) {
	testStateHome(t)
	t1 := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)

	r1 := &RunState{ID: "t100", Repo: "/tmp/repo-a", Phase: PhaseDone, CreatedAt: t1, UpdatedAt: t1}
	r2 := &RunState{ID: "t200", Repo: "/tmp/repo-b", Phase: PhaseBuilding, CreatedAt: t2, UpdatedAt: t2}
	if err := SaveRun(r1); err != nil {
		t.Fatalf("SaveRun r1: %v", err)
	}
	if err := SaveRun(r2); err != nil {
		t.Fatalf("SaveRun r2: %v", err)
	}

	got, err := LoadRun("t100")
	if err != nil || got.Repo != "/tmp/repo-a" || got.Phase != PhaseDone {
		t.Fatalf("LoadRun: %+v, %v", got, err)
	}

	runs, err := ListRuns()
	if err != nil || len(runs) != 2 || runs[0].ID != "t200" || runs[1].ID != "t100" {
		t.Fatalf("ListRuns = %+v, %v", runs, err)
	}

	latest, err := LatestRunForRepo("/tmp/repo-a")
	if err != nil || latest.ID != "t100" {
		t.Fatalf("LatestRunForRepo = %+v, %v", latest, err)
	}

	plan := &Plan{Summary: "test", Tasks: []TaskSpec{{ID: "a", Description: "do a", Owns: []string{"a.go"}}}}
	if err := SavePlan("t100", plan); err != nil {
		t.Fatalf("SavePlan: %v", err)
	}
	loadedPlan, err := LoadPlan("t100")
	if err != nil || loadedPlan.Summary != "test" || len(loadedPlan.Tasks) != 1 {
		t.Fatalf("LoadPlan: %+v, %v", loadedPlan, err)
	}
}
