package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/race"
	"github.com/atakanttl/relay/internal/team"
)

func testTeamModel(runs []*team.RunState, events []team.Event) (Model, *[]team.ControlCmd) {
	var sent []team.ControlCmd
	m := Model{
		cfg:    config.DefaultConfig(),
		brands: config.DefaultConfig().OrderedBrands(),
		teams: teamTab{
			runs:   runs,
			events: events,
			loadRunsFn: func() ([]*team.RunState, error) {
				return runs, nil
			},
			loadEventsFn: func(string) ([]team.Event, error) {
				return events, nil
			},
			sendControlFn: func(_ string, cmd team.ControlCmd) (string, error) {
				sent = append(sent, cmd)
				return "cmd-1", nil
			},
		},
	}
	return m, &sent
}

func sampleRun(id, phase string) *team.RunState {
	now := time.Now().Add(-5 * time.Minute)
	return &team.RunState{
		ID:                id,
		Repo:              "/tmp/tokleft",
		BaseBranch:        "main",
		BaseCommit:        "3dd1876abcdef",
		IntegrationBranch: "relay/team-" + id,
		Phase:             phase,
		CurrentWave:       2,
		TotalWaves:        3,
		LeadModel:         team.ModelRef{Spec: "pi:neon", Brand: "pi", Model: "gemini-4-neon", PlanKey: "google-ultra"},
		LeadSession:       id + "-lead",
		LeadInputTokens:   100000,
		LeadOutputTokens:  25000,
		ContractMerged:    true,
		ContractDiff:      &race.DiffStat{Files: 2, Insertions: 210},
		CreatedAt:         now,
		UpdatedAt:         now,
		Config: team.RunConfig{
			WorkerPool: []string{"pi:hydrogen", "codex:luna"},
			OnLimit:    team.OnLimitSwitch,
		},
		Tasks: map[string]*team.TaskState{
			"agy-go": {
				ID:     "agy-go",
				Wave:   1,
				Size:   "small",
				Status: team.TaskMerged,
				Model:  team.ModelRef{Spec: "pi:hydrogen"},
				Diff:   &race.DiffStat{Insertions: 480},
				Check:  &race.CheckResult{ExitCode: 0},
			},
			"claude": {
				ID:           "claude",
				Wave:         1,
				Size:         "small",
				Status:       team.TaskRunning,
				Model:        team.ModelRef{Spec: "pi:hydrogen"},
				SwitchedFrom: "codex:luna",
				Session:      id + "-claude",
				Diff:         &race.DiffStat{Insertions: 390},
			},
		},
	}
}

func TestTeamsTabSwitchAndAttentionDot(t *testing.T) {
	for _, phase := range []string{team.PhaseReview, team.PhaseContractReview, team.PhaseWaitingQuota, team.PhaseNeedsYou} {
		runs := []*team.RunState{sampleRun("t4k2", phase)}
		m, _ := testTeamModel(runs, nil)

		// Press '3' to switch to Teams tab
		next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
		nm := next.(Model)
		if nm.activeTab != tabTeams {
			t.Fatalf("phase %s: expected tabTeams after '3', got %v", phase, nm.activeTab)
		}
		if cmd == nil {
			t.Fatalf("phase %s: expected load+tick cmd on switching to tabTeams", phase)
		}

		view := nm.View()
		if !strings.Contains(view, "3 Teams •") {
			t.Fatalf("phase %s: expected attention dot '3 Teams •' in header, view:\n%s", phase, view)
		}
	}

	// Non-attention phase -> no dot
	m, _ := testTeamModel([]*team.RunState{sampleRun("t4k2", team.PhaseBuilding)}, nil)
	if strings.Contains(m.View(), "3 Teams •") {
		t.Fatalf("did not expect attention dot for PhaseBuilding")
	}

	// Tab cycling: 1 -> 2 -> 3 -> 1
	n1, _ := m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if n1.(Model).activeTab != tabSessions {
		t.Fatalf("expected tabSessions after first tab")
	}
	n2, _ := n1.(Model).Update(tea.KeyMsg{Type: tea.KeyTab})
	if n2.(Model).activeTab != tabTeams {
		t.Fatalf("expected tabTeams after second tab")
	}
	n3, _ := n2.(Model).Update(tea.KeyMsg{Type: tea.KeyTab})
	if n3.(Model).activeTab != tabModels {
		t.Fatalf("expected tabModels after third tab")
	}
}

func TestTeamsTabRenderRunsTasksSwapMarkerAndEvents(t *testing.T) {
	runs := []*team.RunState{
		sampleRun("t4k2", team.PhaseBuilding),
		sampleRun("r9a1", team.PhaseWaitingQuota),
	}
	events := []team.Event{
		{
			Timestamp: time.Now(),
			Kind:      "switch",
			TaskID:    "claude",
			Message:   "codex:luna hit 5h limit -> continued on pi:hydrogen",
		},
	}
	m, _ := testTeamModel(runs, events)
	m.activeTab = tabTeams
	m.width = 120
	m.height = 30

	view := m.View()
	for _, want := range []string{
		"t4k2",
		"r9a1",
		"⏸ quota",
		"tokleft @ 3dd1876 → relay/team-t4k2",
		"wave 2/3",
		"contract",
		"agy-go",
		"claude",
		"⇄ pi:hydrogen",
		"codex:luna hit 5h limit",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("expected view to contain %q\nview:\n%s", want, view)
		}
	}
}

func TestTeamsTabControlActions(t *testing.T) {
	runs := []*team.RunState{sampleRun("t4k2", team.PhaseBuilding)}
	m, sent := testTeamModel(runs, nil)
	m.activeTab = tabTeams

	// 'a' -> CmdApprove
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	m = next.(Model)
	if len(*sent) != 1 || (*sent)[0].Action != team.CmdApprove {
		t.Fatalf("expected CmdApprove, got %+v", *sent)
	}

	// 'p' on PhaseBuilding -> CmdPause
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	m = next.(Model)
	if len(*sent) != 2 || (*sent)[1].Action != team.CmdPause {
		t.Fatalf("expected CmdPause, got %+v", *sent)
	}

	// 'p' on PhasePaused -> CmdResume
	runs[0].Phase = team.PhasePaused
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	m = next.(Model)
	if len(*sent) != 3 || (*sent)[2].Action != team.CmdResume {
		t.Fatalf("expected CmdResume, got %+v", *sent)
	}
	runs[0].Phase = team.PhaseBuilding

	// Focus tasks ('l'), move down to 'agy-go' (row 0 is contract, row 1 is agy-go), press 's' -> picker -> enter -> CmdSwap
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}})
	m = next.(Model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m = next.(Model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	m = next.(Model)
	if m.teams.picker == nil {
		t.Fatal("expected modelPicker to open on 's'")
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if len(*sent) != 4 || (*sent)[3].Action != team.CmdSwap || (*sent)[3].Target != "agy-go" {
		t.Fatalf("expected CmdSwap for agy-go, got %+v", *sent)
	}

	// 'w' -> multi-select picker -> toggle 'a' (all) -> enter -> CmdWorkers
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	m = next.(Model)
	if m.teams.picker == nil || !m.teams.picker.multi {
		t.Fatal("expected multi-select modelPicker on 'w'")
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	m = next.(Model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if len(*sent) != 5 || (*sent)[4].Action != team.CmdWorkers || len((*sent)[4].Workers) == 0 {
		t.Fatalf("expected CmdWorkers, got %+v", *sent)
	}

	// 'x' -> stop confirmation -> 'y' -> CmdStop
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	m = next.(Model)
	if m.teams.promptMode != teamPromptStop {
		t.Fatal("expected teamPromptStop after 'x'")
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = next.(Model)
	if len(*sent) != 6 || (*sent)[5].Action != team.CmdStop {
		t.Fatalf("expected CmdStop, got %+v", *sent)
	}
}

func TestPlanReviewValidationBlockingParallelAndBrief(t *testing.T) {
	run := sampleRun("t4k2", team.PhaseReview)
	validPlan := &team.Plan{
		Version:  1,
		Summary:  "Build providers",
		Parallel: team.ParallelSpec{Workers: 2, Reason: "2 independent tasks"},
		Check:    "go test ./...",
		Tasks: []team.TaskSpec{
			{
				ID:          "agy-go",
				Title:       "AGY provider",
				Description: "Implement agy",
				Owns:        []string{"internal/agy/**"},
				Size:        "small",
				Model:       "pi:hydrogen",
			},
			{
				ID:          "cli",
				Title:       "CLI",
				Description: "Wire CLI",
				Owns:        []string{"cmd/**"},
				DependsOn:   []string{"agy-go"},
				Size:        "large",
				Model:       "pi:neon",
			},
		},
	}

	m, sent := testTeamModel([]*team.RunState{run}, nil)
	m.activeTab = tabTeams
	m.width = 120
	m.height = 30
	m.teams.loadPlanFn = func(string) (*team.Plan, error) { return validPlan, nil }
	m.teams.savePlanFn = func(string, *team.Plan) error { return nil }
	m.teams.loadSpecFn = func(string) (string, error) { return "Build providers spec", nil }

	// Press enter on PhaseReview -> opens plan review
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if m.teams.planView == nil {
		t.Fatal("expected planView to open on enter in PhaseReview")
	}

	pvView := m.View()
	for _, want := range []string{
		"plan t4k2 · 2 tasks · 2 waves · 2 parallel workers",
		"✓ ownership disjoint",
		"✓ scaffolds covered",
		"✓ dependencies acyclic",
		"✓ all models resolve",
		"✓ spec sections found",
	} {
		if !strings.Contains(pvView, want) {
			t.Errorf("expected plan view to contain %q\nview:\n%s", want, pvView)
		}
	}

	// '+' adjusts parallel workers -> dispatches CmdParallel
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'+'}})
	m = next.(Model)
	if len(*sent) != 1 || (*sent)[0].Action != team.CmdParallel || (*sent)[0].Parallel != 3 {
		t.Fatalf("expected CmdParallel=3, got %+v", *sent)
	}

	// 'v' opens worker brief overlay
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'v'}})
	m = next.(Model)
	if m.teams.planView.briefOverlay == "" {
		t.Fatal("expected briefOverlay after 'v'")
	}
	if !strings.Contains(m.View(), "WORKER BRIEF") || !strings.Contains(m.View(), "You own ONLY: internal/agy/**") {
		t.Fatalf("expected brief content in view:\n%s", m.View())
	}
	// Close brief overlay
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.teams.planView.briefOverlay != "" {
		t.Fatal("expected briefOverlay to close on esc")
	}

	// Introduce overlapping ownership -> approval 'a' must be blocked
	validPlan.Tasks[1].Owns = []string{"internal/agy/**"}
	m.teams.planView.revalidate()
	if len(m.teams.planView.validationErrs) == 0 {
		t.Fatal("expected validation errors for overlapping ownership")
	}
	if !strings.Contains(m.View(), "✗ ownership disjoint") {
		t.Fatalf("expected '✗ ownership disjoint' in view:\n%s", m.View())
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	m = next.(Model)
	if m.teams.planView == nil || !m.statusErr {
		t.Fatalf("expected approval to be blocked with error, planView=%v statusErr=%v", m.teams.planView, m.statusErr)
	}
	if len(*sent) != 1 {
		t.Fatalf("expected no CmdApprove when plan is invalid, got %+v", *sent)
	}
}

func TestWizardInlinePromptAndDesignMD(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/test\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "DESIGN.md"), []byte("# Design\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var launched []team.StartOpts
	m, _ := testTeamModel(nil, nil)
	m.activeTab = tabTeams
	m.teams.cwdFn = func() string { return dir }
	m.teams.launchRunFn = func(_ *config.Config, opts team.StartOpts) (*team.RunState, error) {
		launched = append(launched, opts)
		return sampleRun("w1z1", team.PhasePlanning), nil
	}

	// Case 1: Inline prompt only (no DESIGN.md)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	m = next.(Model)
	if m.teams.wizard == nil {
		t.Fatal("expected wizard to open on 'n'")
	}
	for _, r := range "Add OAuth2 device flow" {
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = next.(Model)
	}
	// Step 1 (Enter -> Preset) -> Step 2 (Enter -> Adjust) -> Step 3 ('n' -> Check) -> Step 4 (Enter -> Start) -> Step 5 (Enter -> Launch)
	for i := range 5 {
		key := tea.KeyMsg{Type: tea.KeyEnter}
		if i == 2 {
			key = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}}
		}
		next, _ = m.Update(key)
		m = next.(Model)
	}
	if m.teams.wizard != nil {
		t.Fatal("expected wizard to close after final enter")
	}
	if len(launched) != 1 {
		t.Fatalf("expected 1 launched run, got %d", len(launched))
	}
	if launched[0].Prompt != "Add OAuth2 device flow" || launched[0].SpecFile != "" {
		t.Fatalf("unexpected inline opts: %+v", launched[0])
	}
	if launched[0].Check != "go build ./... && go vet ./... && go test ./..." {
		t.Fatalf("expected detected go check, got %q", launched[0].Check)
	}

	// Case 2: Selected DESIGN.md
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	m = next.(Model)
	// Tab to file list, space to select DESIGN.md (sorted first), 'n' to advance to Preset
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = next.(Model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	m = next.(Model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	m = next.(Model)
	// Step 2 (Enter -> Adjust) -> Step 3 ('n' -> Check) -> Step 4 (Enter -> Start) -> Step 5 (Enter -> Launch)
	for i := range 4 {
		key := tea.KeyMsg{Type: tea.KeyEnter}
		if i == 1 {
			key = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}}
		}
		next, _ = m.Update(key)
		m = next.(Model)
	}
	if len(launched) != 2 || launched[1].SpecFile != "DESIGN.md" {
		t.Fatalf("expected DESIGN.md in second launch, got %+v", launched)
	}
}

func TestPresetsEditorAndDiffOverlay(t *testing.T) {
	runs := []*team.RunState{sampleRun("t4k2", team.PhaseBuilding)}
	m, _ := testTeamModel(runs, nil)
	m.activeTab = tabTeams
	m.teams.runDiffFn = func(_ *team.RunState, taskID string) (string, error) {
		return "+func Hello() {}\n-func Old() {}", nil
	}

	// 'P' opens presetsEditor
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'P'}})
	m = next.(Model)
	if m.teams.presets == nil {
		t.Fatal("expected presetsEditor to open on 'P'")
	}
	if !strings.Contains(m.View(), "PRESETS") || !strings.Contains(m.View(), "ROSTER (all)") {
		t.Fatalf("expected presets editor view, got:\n%s", m.View())
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.teams.presets != nil {
		t.Fatal("expected presetsEditor to close on esc")
	}

	// 'd' opens diff overlay
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	m = next.(Model)
	if m.teams.diff == nil {
		t.Fatal("expected diff overlay to open on 'd'")
	}
	if !strings.Contains(m.View(), "+func Hello() {}") {
		t.Fatalf("expected diff content in view:\n%s", m.View())
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.teams.diff != nil {
		t.Fatal("expected diff overlay to close on esc")
	}
}

func TestTeamsTabFinishMergeToggleAndContractReview(t *testing.T) {
	var finishCalls []bool
	runs := []*team.RunState{sampleRun("t4k2", team.PhaseContractReview)}
	m, sent := testTeamModel(runs, nil)
	m.activeTab = tabTeams
	m.teams.finishRunFn = func(_ *team.RunState, merge bool) error {
		finishCalls = append(finishCalls, merge)
		return nil
	}
	m.teams.runDiffFn = func(_ *team.RunState, taskID string) (string, error) {
		return "+type Shared struct{}", nil
	}

	// 'f' -> 'y' (merge=true)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	m = next.(Model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = next.(Model)

	// 'f' -> 'b' (merge=false)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	m = next.(Model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'b'}})
	m = next.(Model)

	if len(finishCalls) != 2 || !finishCalls[0] || finishCalls[1] {
		t.Fatalf("expected finish calls [true, false], got %+v", finishCalls)
	}

	// 'enter' on PhaseContractReview opens contract review view
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if m.teams.planView == nil || !m.teams.planView.isContract {
		t.Fatal("expected contract review view on enter in PhaseContractReview")
	}
	if !strings.Contains(m.View(), "+type Shared struct{}") {
		t.Fatalf("expected contract diff in view:\n%s", m.View())
	}

	// 'c' -> notes -> enter -> CmdSendLead
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	m = next.(Model)
	for _, r := range "add FieldX" {
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = next.(Model)
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if len(*sent) != 1 || (*sent)[0].Action != team.CmdSendLead || (*sent)[0].Message != "add FieldX" {
		t.Fatalf("expected CmdSendLead with notes, got %+v", *sent)
	}
}

func TestTeamPresetsPickerFitsWithinTerminalHeight(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Team.Presets = map[string]config.TeamPreset{
		"small": {Lead: config.StringList{"neon"}, Workers: config.StringList{"hydrogen"}},
		"full":  {Lead: config.StringList{"opus"}, Workers: config.StringList{"all"}},
	}
	cfg.Team.Default = "small"

	for _, sz := range []struct{ w, h int }{{80, 20}, {100, 24}, {120, 30}} {
		m := newModel(cfg)
		m.activeTab = tabTeams
		m.width = sz.w
		m.height = sz.h
		m.teams.loadRunsFn = func() ([]*team.RunState, error) { return nil, nil }

		// Open Presets editor ('P')
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'P'}})
		m = next.(Model)
		if m.teams.presets == nil {
			t.Fatalf("%dx%d: expected presets editor open", sz.w, sz.h)
		}
		presetsView := m.View()
		presetsLines := strings.Split(presetsView, "\n")
		if len(presetsLines) > sz.h {
			t.Fatalf("%dx%d: presets view overflowed terminal height (%d > %d)", sz.w, sz.h, len(presetsLines), sz.h)
		}
		if !strings.Contains(presetsLines[0], "relay") {
			t.Fatalf("%dx%d: presets view top bar missing on line 0: %q", sz.w, sz.h, presetsLines[0])
		}

		// Press Enter on preset -> opens modelPicker (single)
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = next.(Model)
		if m.teams.presets.picker == nil {
			t.Fatalf("%dx%d: expected model picker open on enter", sz.w, sz.h)
		}
		pickerView := m.View()
		pickerLines := strings.Split(pickerView, "\n")
		if len(pickerLines) > sz.h {
			t.Fatalf("%dx%d: preset model picker overflowed terminal height (%d > %d)", sz.w, sz.h, len(pickerLines), sz.h)
		}
		if !strings.Contains(pickerLines[0], "relay") {
			t.Fatalf("%dx%d: picker view top bar missing on line 0: %q", sz.w, sz.h, pickerLines[0])
		}

		// Cancel picker and press '2' -> opens multi-select modelPicker (workers)
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
		m = next.(Model)
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
		m = next.(Model)
		if m.teams.presets.picker == nil || !m.teams.presets.picker.multi {
			t.Fatalf("%dx%d: expected multi model picker open on '2'", sz.w, sz.h)
		}
		multiLines := strings.Split(m.View(), "\n")
		if len(multiLines) > sz.h {
			t.Fatalf("%dx%d: multi model picker overflowed terminal height (%d > %d)", sz.w, sz.h, len(multiLines), sz.h)
		}
		if !strings.Contains(multiLines[0], "relay") {
			t.Fatalf("%dx%d: multi picker view top bar missing on line 0: %q", sz.w, sz.h, multiLines[0])
		}
	}
}
