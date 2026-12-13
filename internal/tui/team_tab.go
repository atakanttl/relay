package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/team"
)

type teamFocus int

const (
	teamFocusRuns teamFocus = iota
	teamFocusTasks
)

type teamPromptMode int

const (
	teamPromptNone teamPromptMode = iota
	teamPromptSendLead
	teamPromptFinish
	teamPromptStop
)

type teamTaskRow struct {
	id           string
	wave         int
	model        string
	switchedFrom string
	status       string
	fix          string
	diff         string
	check        string
	session      string
	isContract   bool
}

type diffModal struct {
	title   string
	content string
	scroll  int
}

type teamRunsLoadedMsg struct {
	runs   []*team.RunState
	events []team.Event
	err    error
}

type teamTickMsg struct{}

type teamTab struct {
	runs          []*team.RunState
	runIdx        int
	selectedRunID string
	focus         teamFocus
	taskIdx       int
	events        []team.Event

	// Overlays / subviews
	picker       *modelPicker
	pickerAction string // "swap-task", "swap-lead", "swap-reviewer", "workers"
	pickerTarget string
	presets      *presetsEditor
	wizard       *teamWizard
	planView     *teamPlanView
	diff         *diffModal

	// Inline prompts
	promptMode teamPromptMode
	promptBuf  string

	// Injectable callbacks for testing (default to real internal/team functions)
	loadRunsFn    func() ([]*team.RunState, error)
	loadPlanFn    func(string) (*team.Plan, error)
	savePlanFn    func(string, *team.Plan) error
	loadSpecFn    func(string) (string, error)
	loadEventsFn  func(string) ([]team.Event, error)
	sendControlFn func(string, team.ControlCmd) (string, error)
	launchRunFn   func(*config.Config, team.StartOpts) (*team.RunState, error)
	finishRunFn   func(*team.RunState, bool) error
	cleanRunFn    func(*team.RunState) []string
	runDiffFn     func(*team.RunState, string) (string, error)
	savePresetsFn func(func(*config.Config) error) (*config.Config, error)
	cwdFn         func() string
}

func newTeamTab() teamTab {
	return teamTab{}
}

func (t *teamTab) loadRuns() ([]*team.RunState, error) {
	if t.loadRunsFn != nil {
		return t.loadRunsFn()
	}
	return team.ListRuns()
}

func (t *teamTab) loadEvents(id string) ([]team.Event, error) {
	if t.loadEventsFn != nil {
		return t.loadEventsFn(id)
	}
	return team.ReadEvents(id)
}

const tuiControlAckTimeout = 10 * time.Second

func defaultSendTeamControl(id string, cmd team.ControlCmd) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tuiControlAckTimeout)
	defer cancel()
	ack, err := team.DeliverControl(ctx, id, cmd)
	return ack.CmdID, err
}

func (t *teamTab) sendControl(id string, cmd team.ControlCmd) (string, error) {
	if t.sendControlFn != nil {
		return t.sendControlFn(id, cmd)
	}
	return defaultSendTeamControl(id, cmd)
}

func (t *teamTab) launchRun(cfg *config.Config, opts team.StartOpts) (*team.RunState, error) {
	if t.launchRunFn != nil {
		return t.launchRunFn(cfg, opts)
	}
	run, _, err := team.InitRun(cfg, opts)
	if err != nil {
		return nil, err
	}
	if err := team.LaunchRunnerProcess(run.ID); err != nil {
		return run, err
	}
	return run, nil
}

func (t *teamTab) finishRun(run *team.RunState, merge bool) error {
	if t.finishRunFn != nil {
		return t.finishRunFn(run, merge)
	}
	return team.FinishRun(run, merge, nil)
}

func (t *teamTab) cleanRun(run *team.RunState) []string {
	if t.cleanRunFn != nil {
		return t.cleanRunFn(run)
	}
	return team.CleanRun(run, nil)
}

func (t *teamTab) runDiff(run *team.RunState, taskID string) (string, error) {
	if t.runDiffFn != nil {
		return t.runDiffFn(run, taskID)
	}
	return team.RunDiff(run, taskID)
}

func (t *teamTab) cwd() string {
	if t.cwdFn != nil {
		return t.cwdFn()
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

func teamTickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg {
		return teamTickMsg{}
	})
}

func (t teamTab) loadRunsCmd() tea.Cmd {
	loadRunsFn := t.loadRunsFn
	loadEventsFn := t.loadEventsFn
	selectedID := t.selectedRunID
	if selectedID == "" && t.runIdx >= 0 && t.runIdx < len(t.runs) {
		selectedID = t.runs[t.runIdx].ID
	}
	return func() tea.Msg {
		var runs []*team.RunState
		var err error
		if loadRunsFn != nil {
			runs, err = loadRunsFn()
		} else {
			runs, err = team.ListRuns()
		}
		if err != nil {
			return teamRunsLoadedMsg{err: err}
		}
		var evID string
		for _, r := range runs {
			if r.ID == selectedID {
				evID = r.ID
				break
			}
		}
		if evID == "" && len(runs) > 0 {
			evID = runs[0].ID
		}
		var events []team.Event
		if evID != "" {
			if loadEventsFn != nil {
				events, _ = loadEventsFn(evID)
			} else {
				events, _ = team.ReadEvents(evID)
			}
		}
		return teamRunsLoadedMsg{runs: runs, events: events}
	}
}

func (t *teamTab) applyLoaded(msg teamRunsLoadedMsg) {
	t.runs = msg.runs
	t.events = msg.events
	if t.selectedRunID != "" {
		for i, r := range t.runs {
			if r.ID == t.selectedRunID {
				t.runIdx = i
				break
			}
		}
	}
	t.clampIndices()
	if r := t.selectedRun(); r != nil {
		t.selectedRunID = r.ID
		if t.planView != nil && t.planView.run != nil && t.planView.run.ID == r.ID {
			t.planView.run = r
		}
	}
}

func (t *teamTab) clampIndices() {
	if len(t.runs) == 0 {
		t.runIdx = 0
		t.taskIdx = 0
		return
	}
	if t.runIdx >= len(t.runs) {
		t.runIdx = len(t.runs) - 1
	}
	if t.runIdx < 0 {
		t.runIdx = 0
	}
	rows := t.selectedTaskRows()
	if len(rows) == 0 {
		t.taskIdx = 0
	} else if t.taskIdx >= len(rows) {
		t.taskIdx = len(rows) - 1
	} else if t.taskIdx < 0 {
		t.taskIdx = 0
	}
}

func (t teamTab) selectedRun() *team.RunState {
	if len(t.runs) == 0 || t.runIdx < 0 || t.runIdx >= len(t.runs) {
		return nil
	}
	return t.runs[t.runIdx]
}

func runNeedsAttention(r *team.RunState) bool {
	if r == nil {
		return false
	}
	switch r.Phase {
	case team.PhaseReview, team.PhaseContractReview, team.PhaseWaitingQuota, team.PhaseNeedsYou:
		return true
	}
	return false
}

func (t teamTab) needsAttention() bool {
	for _, r := range t.runs {
		if runNeedsAttention(r) {
			return true
		}
	}
	return false
}

func (t teamTab) capturesGlobalKeys() bool {
	return t.picker != nil ||
		t.presets != nil ||
		t.wizard != nil ||
		t.planView != nil ||
		t.diff != nil ||
		t.promptMode != teamPromptNone
}

func (t teamTab) selectedTaskRows() []teamTaskRow {
	r := t.selectedRun()
	if r == nil {
		return nil
	}
	var rows []teamTaskRow
	if r.ContractMerged || r.ContractDiff != nil || r.Phase == team.PhaseContract || r.Phase == team.PhaseContractReview {
		status := "writing"
		check := "…"
		if r.ContractMerged {
			status = "merged"
			check = "✓"
		} else if r.Phase == team.PhaseContractReview {
			status = "review"
			check = "–"
		}
		diffStr := "–"
		if r.ContractDiff != nil {
			diffStr = fmt.Sprintf("+%d", r.ContractDiff.Insertions)
			if r.ContractDiff.Deletions > 0 {
				diffStr += fmt.Sprintf("/-%d", r.ContractDiff.Deletions)
			}
		}
		rows = append(rows, teamTaskRow{
			id:         "contract",
			wave:       0,
			model:      r.LeadModel.Spec,
			status:     status,
			fix:        "–",
			diff:       diffStr,
			check:      check,
			session:    r.LeadSession,
			isContract: true,
		})
	}

	tasks := make([]*team.TaskState, 0, len(r.Tasks))
	for _, ts := range r.Tasks {
		if ts != nil {
			tasks = append(tasks, ts)
		}
	}
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].Wave != tasks[j].Wave {
			return tasks[i].Wave < tasks[j].Wave
		}
		return tasks[i].ID < tasks[j].ID
	})

	for _, ts := range tasks {
		fixStr := "–"
		if ts.FixRounds > 0 || ts.Status == team.TaskMerged || ts.Status == team.TaskFixing || ts.Status == team.TaskFailed || ts.Status == team.TaskEscalated {
			fixStr = fmt.Sprintf("%d", ts.FixRounds)
		}
		diffStr := "–"
		if ts.Diff != nil {
			diffStr = fmt.Sprintf("+%d", ts.Diff.Insertions)
			if ts.Diff.Deletions > 0 {
				diffStr += fmt.Sprintf("/-%d", ts.Diff.Deletions)
			}
		}
		checkStr := "–"
		if ts.Check != nil {
			if ts.Check.ExitCode == 0 && !ts.Check.TimedOut {
				checkStr = "✓"
			} else {
				checkStr = "✗"
			}
		} else if ts.Status == team.TaskRunning || ts.Status == team.TaskChecking {
			checkStr = "…"
		}
		rows = append(rows, teamTaskRow{
			id:           ts.ID,
			wave:         ts.Wave,
			model:        ts.Model.Spec,
			switchedFrom: ts.SwitchedFrom,
			status:       ts.Status,
			fix:          fixStr,
			diff:         diffStr,
			check:        checkStr,
			session:      ts.Session,
		})
	}
	return rows
}

func (t teamTab) selectedTaskRow() (teamTaskRow, bool) {
	rows := t.selectedTaskRows()
	if len(rows) == 0 || t.taskIdx < 0 || t.taskIdx >= len(rows) {
		return teamTaskRow{}, false
	}
	return rows[t.taskIdx], true
}

func (t *teamTab) refreshSelectedEvents() {
	r := t.selectedRun()
	if r == nil {
		t.events = nil
		return
	}
	t.selectedRunID = r.ID
	if evs, err := t.loadEvents(r.ID); err == nil {
		t.events = evs
	}
}

func (t *teamTab) Update(msg tea.KeyMsg, cfg *config.Config) (statusMsg string, isErr bool, updatedCfg *config.Config, cmd tea.Cmd) {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}

	// 1. Model picker overlay
	if t.picker != nil {
		finished, canceled := t.picker.Update(msg)
		if !finished {
			return "", false, nil, nil
		}
		chosen := t.picker.Chosen()
		action := t.pickerAction
		target := t.pickerTarget
		t.picker = nil
		t.pickerAction = ""
		t.pickerTarget = ""
		if canceled || len(chosen) == 0 {
			return "canceled", false, nil, nil
		}
		r := t.selectedRun()
		if r == nil {
			return "", false, nil, nil
		}
		switch action {
		case "swap-task", "swap-lead", "swap-reviewer":
			if _, err := t.sendControl(r.ID, team.ControlCmd{
				Action: team.CmdSwap,
				Target: target,
				Model:  chosen[0],
			}); err != nil {
				return err.Error(), true, nil, nil
			}
			return fmt.Sprintf("swapped %s → %s", target, chosen[0]), false, nil, t.loadRunsCmd()
		case "workers":
			if _, err := t.sendControl(r.ID, team.ControlCmd{
				Action:  team.CmdWorkers,
				Workers: chosen,
			}); err != nil {
				return err.Error(), true, nil, nil
			}
			return fmt.Sprintf("updated worker pool (%d)", len(chosen)), false, nil, t.loadRunsCmd()
		}
		return "", false, nil, nil
	}

	// 2. Presets editor overlay
	if t.presets != nil {
		closed, msgStr, errFlag := t.presets.Update(msg)
		uCfg := t.presets.cfg
		if closed {
			t.presets = nil
		}
		return msgStr, errFlag, uCfg, nil
	}

	// 3. New-run wizard overlay
	if t.wizard != nil {
		done, canceled, opts, wCmd := t.wizard.Update(msg)
		if !done {
			return "", false, nil, wCmd
		}
		t.wizard = nil
		if canceled || opts == nil {
			return "canceled", false, nil, nil
		}
		run, err := t.launchRun(cfg, *opts)
		if err != nil {
			return "Start team run: " + err.Error(), true, nil, t.loadRunsCmd()
		}
		if run != nil {
			t.selectedRunID = run.ID
		}
		return fmt.Sprintf("started team run %s", run.ID), false, nil, t.loadRunsCmd()
	}

	// 4. Plan / Contract review overlay
	if t.planView != nil {
		closed, msgStr, errFlag, pCmd := t.planView.Update(msg)
		if closed {
			t.planView = nil
			return msgStr, errFlag, nil, tea.Batch(pCmd, t.loadRunsCmd())
		}
		return msgStr, errFlag, nil, pCmd
	}

	// 5. Diff overlay
	if t.diff != nil {
		switch msg.String() {
		case "q", "esc":
			t.diff = nil
		case "up", "k":
			if t.diff.scroll > 0 {
				t.diff.scroll--
			}
		case "down", "j":
			t.diff.scroll++
		case "pgup":
			t.diff.scroll -= 10
			if t.diff.scroll < 0 {
				t.diff.scroll = 0
			}
		case "pgdown":
			t.diff.scroll += 10
		}
		return "", false, nil, nil
	}

	// 6. Inline prompts
	if t.promptMode != teamPromptNone {
		return t.updatePrompt(msg)
	}

	// 7. Main Teams tab keys
	r := t.selectedRun()
	switch msg.String() {
	case "left", "h":
		t.focus = teamFocusRuns
		return "", false, nil, nil
	case "right", "l":
		if r != nil {
			t.focus = teamFocusTasks
			t.clampIndices()
		}
		return "", false, nil, nil
	case "esc":
		if t.focus == teamFocusTasks {
			t.focus = teamFocusRuns
		}
		return "", false, nil, nil
	case "up", "k":
		if t.focus == teamFocusRuns {
			if t.runIdx > 0 {
				t.runIdx--
				t.taskIdx = 0
				t.refreshSelectedEvents()
			}
		} else if t.taskIdx > 0 {
			t.taskIdx--
		}
		return "", false, nil, nil
	case "down", "j":
		if t.focus == teamFocusRuns {
			if t.runIdx < len(t.runs)-1 {
				t.runIdx++
				t.taskIdx = 0
				t.refreshSelectedEvents()
			}
		} else {
			rows := t.selectedTaskRows()
			if t.taskIdx < len(rows)-1 {
				t.taskIdx++
			}
		}
		return "", false, nil, nil
	case "n":
		var holds map[string]team.Hold
		if r != nil {
			holds = r.Holds
		}
		wiz := newTeamWizard(cfg, t.cwd(), holds)
		t.wizard = &wiz
		return "", false, nil, nil
	case "P":
		var holds map[string]team.Hold
		if r != nil {
			holds = r.Holds
		}
		ed := newPresetsEditor(cfg, holds, t.savePresetsFn)
		t.presets = &ed
		return "", false, nil, nil
	case "enter":
		if r == nil {
			return "", false, nil, nil
		}
		if r.Phase == team.PhaseReview || r.Phase == team.PhaseContractReview {
			pv, err := newTeamPlanView(cfg, r, t.loadPlanFn, t.savePlanFn, t.loadSpecFn, t.sendControlFn, t.runDiffFn)
			if err != nil {
				return err.Error(), true, nil, nil
			}
			t.planView = &pv
			return "", false, nil, nil
		}
		if t.focus == teamFocusRuns {
			t.focus = teamFocusTasks
			t.clampIndices()
		}
		return "", false, nil, nil
	case "a":
		if r == nil {
			return "", false, nil, nil
		}
		if _, err := t.sendControl(r.ID, team.ControlCmd{Action: team.CmdApprove}); err != nil {
			return err.Error(), true, nil, nil
		}
		return fmt.Sprintf("approved %s", r.ID), false, nil, t.loadRunsCmd()
	case "c":
		if r == nil {
			return "", false, nil, nil
		}
		if r.Phase != team.PhaseContractReview {
			return "send-lead notes are only available during contract-review", true, nil, nil
		}
		t.promptMode = teamPromptSendLead
		t.promptBuf = ""
		return "", false, nil, nil
	case "s":
		if r == nil {
			return "", false, nil, nil
		}
		row, ok := t.selectedTaskRow()
		if !ok || row.isContract {
			return "select a task row to swap its model (use L for lead)", true, nil, nil
		}
		p := newModelPicker(cfg, fmt.Sprintf("swap model for task %q", row.id), false, []string{row.model}, r.Holds, time.Now())
		t.picker = &p
		t.pickerAction = "swap-task"
		t.pickerTarget = row.id
		return "", false, nil, nil
	case "L":
		if r == nil {
			return "", false, nil, nil
		}
		p := newModelPicker(cfg, "swap lead model", false, []string{r.LeadModel.Spec}, r.Holds, time.Now())
		t.picker = &p
		t.pickerAction = "swap-lead"
		t.pickerTarget = "lead"
		return "", false, nil, nil
	case "R":
		if r == nil {
			return "", false, nil, nil
		}
		var init []string
		if r.ReviewerModel != nil {
			init = []string{r.ReviewerModel.Spec}
		}
		p := newModelPicker(cfg, "swap reviewer model", false, init, r.Holds, time.Now())
		t.picker = &p
		t.pickerAction = "swap-reviewer"
		t.pickerTarget = "reviewer"
		return "", false, nil, nil
	case "w":
		if r == nil {
			return "", false, nil, nil
		}
		p := newModelPicker(cfg, "edit worker pool", true, r.Config.WorkerPool, r.Holds, time.Now())
		t.picker = &p
		t.pickerAction = "workers"
		return "", false, nil, nil
	case "p":
		if r == nil {
			return "", false, nil, nil
		}
		action := team.CmdPause
		verb := "paused"
		if r.Phase == team.PhasePaused || r.Phase == team.PhaseWaitingQuota {
			action = team.CmdResume
			verb = "resumed"
		}
		if _, err := t.sendControl(r.ID, team.ControlCmd{Action: action}); err != nil {
			return err.Error(), true, nil, nil
		}
		return fmt.Sprintf("%s %s", verb, r.ID), false, nil, t.loadRunsCmd()
	case "d":
		if r == nil {
			return "", false, nil, nil
		}
		taskID := ""
		title := fmt.Sprintf("DIFF · %s (integrated)", r.ID)
		if row, ok := t.selectedTaskRow(); ok {
			taskID = row.id
			title = fmt.Sprintf("DIFF · %s · %s", r.ID, taskID)
		}
		diff, err := t.runDiff(r, taskID)
		if err != nil {
			return "diff: " + err.Error(), true, nil, nil
		}
		if strings.TrimSpace(diff) == "" {
			diff = "(no diff)"
		}
		t.diff = &diffModal{title: title, content: diff}
		return "", false, nil, nil
	case "o":
		if r == nil {
			return "", false, nil, nil
		}
		sessName := r.LeadSession
		if row, ok := t.selectedTaskRow(); ok && row.session != "" {
			sessName = row.session
		}
		if sessName == "" {
			return "no active session to attach for selected row", true, nil, nil
		}
		exe, err := os.Executable()
		if err != nil || exe == "" {
			exe = "relay"
		}
		return "", false, nil, tea.ExecProcess(exec.Command(exe, "attach", sessName), func(err error) tea.Msg {
			return attachDoneMsg{name: sessName, err: err}
		})
	case "f":
		if r == nil {
			return "", false, nil, nil
		}
		t.promptMode = teamPromptFinish
		t.promptBuf = ""
		return "", false, nil, nil
	case "x":
		if r == nil {
			return "", false, nil, nil
		}
		t.promptMode = teamPromptStop
		t.promptBuf = ""
		return "", false, nil, nil
	}
	return "", false, nil, nil
}

func (t *teamTab) updatePrompt(msg tea.KeyMsg) (string, bool, *config.Config, tea.Cmd) {
	r := t.selectedRun()
	switch t.promptMode {
	case teamPromptSendLead:
		switch msg.Type {
		case tea.KeyEsc:
			t.promptMode = teamPromptNone
			t.promptBuf = ""
			return "canceled", false, nil, nil
		case tea.KeyEnter:
			notes := strings.TrimSpace(t.promptBuf)
			t.promptMode = teamPromptNone
			t.promptBuf = ""
			if notes == "" {
				return "notes cannot be empty", true, nil, nil
			}
			if r == nil {
				return "", false, nil, nil
			}
			if _, err := t.sendControl(r.ID, team.ControlCmd{Action: team.CmdSendLead, Message: notes}); err != nil {
				return err.Error(), true, nil, nil
			}
			return "sent notes to lead", false, nil, t.loadRunsCmd()
		case tea.KeyBackspace:
			runes := []rune(t.promptBuf)
			if len(runes) > 0 {
				t.promptBuf = string(runes[:len(runes)-1])
			}
		case tea.KeySpace:
			t.promptBuf += " "
		case tea.KeyRunes:
			t.promptBuf += string(msg.Runes)
		}
	case teamPromptFinish:
		switch strings.ToLower(msg.String()) {
		case "esc", "n":
			t.promptMode = teamPromptNone
			return "canceled", false, nil, nil
		case "y", "m":
			t.promptMode = teamPromptNone
			if r == nil {
				return "", false, nil, nil
			}
			if err := t.finishRun(r, true); err != nil {
				return err.Error(), true, nil, nil
			}
			return fmt.Sprintf("finished & merged %s", r.ID), false, nil, t.loadRunsCmd()
		case "b":
			t.promptMode = teamPromptNone
			if r == nil {
				return "", false, nil, nil
			}
			if err := t.finishRun(r, false); err != nil {
				return err.Error(), true, nil, nil
			}
			return fmt.Sprintf("finished %s (branch %s kept)", r.ID, r.IntegrationBranch), false, nil, t.loadRunsCmd()
		}
	case teamPromptStop:
		switch strings.ToLower(msg.String()) {
		case "esc", "n":
			t.promptMode = teamPromptNone
			return "canceled", false, nil, nil
		case "y":
			t.promptMode = teamPromptNone
			if r == nil {
				return "", false, nil, nil
			}
			if r.Phase == team.PhaseDone || r.Phase == team.PhaseStopped {
				warns := t.cleanRun(r)
				if len(warns) > 0 {
					return strings.Join(warns, "; "), true, nil, t.loadRunsCmd()
				}
				return fmt.Sprintf("cleaned %s", r.ID), false, nil, t.loadRunsCmd()
			}
			if _, err := t.sendControl(r.ID, team.ControlCmd{Action: team.CmdStop}); err != nil {
				return err.Error(), true, nil, nil
			}
			return fmt.Sprintf("stopped %s", r.ID), false, nil, t.loadRunsCmd()
		case "c":
			t.promptMode = teamPromptNone
			if r == nil {
				return "", false, nil, nil
			}
			warns := t.cleanRun(r)
			if len(warns) > 0 {
				return strings.Join(warns, "; "), true, nil, t.loadRunsCmd()
			}
			return fmt.Sprintf("cleaned %s", r.ID), false, nil, t.loadRunsCmd()
		}
	}
	return "", false, nil, nil
}

func (t teamTab) View(totalW, innerH int, st themeStyles) string {
	overlayH := innerH + 2
	if t.picker != nil {
		return t.picker.View(totalW, overlayH, st)
	}
	if t.presets != nil {
		return t.presets.View(totalW, overlayH, st)
	}
	if t.wizard != nil {
		return t.wizard.View(totalW, overlayH, st)
	}
	if t.planView != nil {
		return t.planView.View(totalW, overlayH, st)
	}
	if t.diff != nil {
		return t.viewDiffOverlay(totalW, overlayH, st)
	}

	if len(t.runs) == 0 {
		var empty strings.Builder
		empty.WriteString(st.section.Render("TEAM RUNS") + "\n")
		empty.WriteString(st.muted.Render(strings.Repeat("─", totalW-6)) + "\n\n")
		empty.WriteString(st.dim.Render("  No team runs yet.") + "\n\n")
		empty.WriteString("  " + st.muted.Render("Press ") + st.accent.Render("n") + st.muted.Render(" to start a new team run, or ") + st.accent.Render("P") + st.muted.Render(" to configure presets."))
		return st.focusedBox.Width(totalW - 2).Height(innerH).MaxHeight(innerH + 2).Render(empty.String())
	}

	leftW := 28
	if totalW >= 110 {
		leftW = 32
	}
	rightW := totalW - leftW - 5
	if rightW < 42 {
		rightW = 42
	}

	leftPane := t.renderRunsList(leftW, innerH, st)
	rightPane := t.renderRunDetail(rightW, innerH, st)

	lStyle := st.box.Width(leftW).Height(innerH).MaxHeight(innerH + 2)
	rStyle := st.box.Width(rightW).Height(innerH).MaxHeight(innerH + 2)
	if t.focus == teamFocusRuns {
		lStyle = st.focusedBox.Width(leftW).Height(innerH).MaxHeight(innerH + 2)
	} else {
		rStyle = st.focusedBox.Width(rightW).Height(innerH).MaxHeight(innerH + 2)
	}

	body := lipgloss.JoinHorizontal(lipgloss.Top, lStyle.Render(leftPane), " ", rStyle.Render(rightPane))
	if t.promptMode != teamPromptNone {
		body += "\n" + t.renderPromptBox(totalW, st)
	}
	return body
}

func (t teamTab) renderPromptBox(totalW int, st themeStyles) string {
	r := t.selectedRun()
	id := ""
	if r != nil {
		id = r.ID
	}
	var content string
	switch t.promptMode {
	case teamPromptSendLead:
		content = st.accent.Render("notes to lead › ") + lipgloss.NewStyle().Foreground(st.theme.Text).Bold(true).Render(t.promptBuf) + st.warn.Render("█") + "  " + st.muted.Render("enter send · esc cancel")
	case teamPromptFinish:
		content = st.warn.Render(fmt.Sprintf("Finish run %s? ", id)) +
			st.renderKeyHint("y", "merge (--merge)") + "  " +
			st.renderKeyHint("b", "keep branch") + "  " +
			st.renderKeyHint("n/esc", "cancel")
	case teamPromptStop:
		if r != nil && (r.Phase == team.PhaseDone || r.Phase == team.PhaseStopped) {
			content = st.warn.Render(fmt.Sprintf("Clean worktrees & branches for %s? ", id)) +
				st.renderKeyHint("y", "clean") + "  " +
				st.renderKeyHint("n/esc", "cancel")
		} else {
			content = st.warn.Render(fmt.Sprintf("Stop run %s? ", id)) +
				st.renderKeyHint("y", "stop") + "  " +
				st.renderKeyHint("c", "stop & clean") + "  " +
				st.renderKeyHint("n/esc", "cancel")
		}
	}
	return st.focusedBox.Width(totalW - 2).Render(content)
}

func (t teamTab) renderRunsList(paneW, innerH int, st themeStyles) string {
	innerW := paneW - 4
	if innerW < 18 {
		innerW = 18
	}
	var b strings.Builder
	title := st.section.Render("Runs")
	if t.focus == teamFocusRuns {
		title = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("● Runs")
	}
	b.WriteString(title + "\n")
	b.WriteString(st.muted.Render(strings.Repeat("─", innerW)) + "\n")

	maxRows := innerH - 3
	if maxRows < 2 {
		maxRows = 2
	}
	start := 0
	if t.runIdx >= maxRows {
		start = t.runIdx - maxRows + 1
	}
	end := start + maxRows
	if end > len(t.runs) {
		end = len(t.runs)
	}

	for i := start; i < end; i++ {
		r := t.runs[i]
		isSel := i == t.runIdx
		cur := "  "
		if isSel {
			cur = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("▸ ")
		}
		repoBase := filepath.Base(r.Repo)
		if repoBase == "" || repoBase == "." {
			repoBase = "repo"
		}
		badge := formatRunBadge(r, st)
		leftPart := cur + lipgloss.NewStyle().Foreground(st.theme.Text).Bold(isSel).Render(fmt.Sprintf("%-4s %s", r.ID, truncateText(repoBase, innerW-18)))
		gap := innerW - lipgloss.Width(leftPart) - lipgloss.Width(badge)
		if gap < 1 {
			gap = 1
		}
		row := leftPart + strings.Repeat(" ", gap) + badge
		if isSel {
			row = st.activeRowBg.Width(innerW).Render(row)
		}
		b.WriteString(row + "\n")
	}
	return b.String()
}

func formatRunBadge(r *team.RunState, st themeStyles) string {
	switch r.Phase {
	case team.PhaseReview:
		return st.warn.Render("review •")
	case team.PhaseContractReview:
		return st.warn.Render("contract •")
	case team.PhaseWaitingQuota:
		return st.warn.Render("⏸ quota")
	case team.PhaseNeedsYou:
		return st.err.Render("needs you •")
	case team.PhasePaused:
		return st.muted.Render("⏸ paused")
	case team.PhaseDone:
		return st.selectedRow.Render("done ✓")
	case team.PhaseStopped:
		return st.muted.Render("stopped")
	case team.PhasePlanning:
		return st.accent.Render("planning")
	case team.PhaseContract:
		return st.accent.Render("contract")
	case team.PhaseReviewing:
		return st.accent.Render("reviewing")
	case team.PhaseBuilding:
		if r.TotalWaves > 0 {
			return st.dim.Render(fmt.Sprintf("wave %d/%d", r.CurrentWave, r.TotalWaves))
		}
		return st.dim.Render("building")
	default:
		return st.dim.Render(r.Phase)
	}
}

func (t teamTab) renderRunDetail(paneW, innerH int, st themeStyles) string {
	r := t.selectedRun()
	if r == nil {
		return ""
	}
	innerW := paneW - 4
	if innerW < 34 {
		innerW = 34
	}
	var b strings.Builder

	repoBase := filepath.Base(r.Repo)
	shortCommit := r.BaseCommit
	if len(shortCommit) > 7 {
		shortCommit = shortCommit[:7]
	}
	waveStr := ""
	if r.TotalWaves > 0 {
		waveStr = fmt.Sprintf("wave %d/%d", r.CurrentWave, r.TotalWaves)
	}
	headerLeft := st.section.Render(fmt.Sprintf("%s · %s @ %s → %s", r.ID, repoBase, shortCommit, r.IntegrationBranch))
	headerRight := st.dim.Render(waveStr)
	gap := innerW - lipgloss.Width(headerLeft) - lipgloss.Width(headerRight)
	if gap < 1 {
		gap = 1
	}
	b.WriteString(truncateText(headerLeft+strings.Repeat(" ", gap)+headerRight, innerW) + "\n")

	// Lead line
	elapsed := formatElapsed(r)
	inTok, outTok := sumRunTokens(r)
	leadLine := fmt.Sprintf("lead %-14s phase: %-12s %s · %s/%s tok",
		truncateText(r.LeadModel.Spec, 14), r.Phase, elapsed, formatCompactNum(inTok), formatCompactNum(outTok))
	b.WriteString(st.dim.Render(truncateText(leadLine, innerW)) + "\n")
	if r.Phase == team.PhaseNeedsYou && r.NeedsYouReason != "" {
		b.WriteString(st.err.Render("needs you: "+truncateText(r.NeedsYouReason, innerW-12)) + "\n")
	}
	b.WriteString("\n")

	// Task table
	b.WriteString(st.muted.Render(fmt.Sprintf("  %-12s %-4s %-15s %-9s %-3s %-7s %s", "TASK", "WAVE", "MODEL", "STATUS", "FIX", "DIFF", "CHECK")) + "\n")
	rows := t.selectedTaskRows()
	maxTaskRows := innerH - 9
	if maxTaskRows < 3 {
		maxTaskRows = 3
	}
	if len(rows) > maxTaskRows {
		rows = rows[:maxTaskRows]
	}
	for i, row := range rows {
		cur := "  "
		isSel := t.focus == teamFocusTasks && i == t.taskIdx
		if isSel {
			cur = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("▸ ")
		}
		modelStr := row.model
		if row.switchedFrom != "" {
			modelStr = "⇄ " + row.model
		}
		line := fmt.Sprintf("%s%-12s %-4d %-15s %-9s %-3s %-7s %s",
			cur,
			truncateText(row.id, 12),
			row.wave,
			truncateText(modelStr, 15),
			truncateText(row.status, 9),
			row.fix,
			truncateText(row.diff, 7),
			row.check,
		)
		if isSel {
			line = st.activeRowBg.Width(innerW).Render(line)
		}
		b.WriteString(line + "\n")
	}

	// Event log at bottom
	b.WriteString(st.muted.Render(strings.Repeat("─", innerW)) + "\n")
	usedLines := 5 + len(rows)
	evLines := innerH - usedLines - 1
	if evLines < 2 {
		evLines = 2
	}
	if len(t.events) == 0 {
		b.WriteString(st.muted.Render("  (no events yet)") + "\n")
	} else {
		start := 0
		if len(t.events) > evLines {
			start = len(t.events) - evLines
		}
		for _, ev := range t.events[start:] {
			ts := ev.Timestamp.Local().Format("15:04")
			prefix := ts + " "
			if ev.TaskID != "" {
				prefix += ev.TaskID + ": "
			}
			line := prefix + ev.Message
			b.WriteString(st.dim.Render(truncateText(line, innerW)) + "\n")
		}
	}
	return b.String()
}

func (t teamTab) viewDiffOverlay(totalW, height int, st themeStyles) string {
	innerW := totalW - 6
	if innerW < 40 {
		innerW = 40
	}
	var b strings.Builder
	b.WriteString(st.section.Render(t.diff.title) + "\n")
	b.WriteString(st.muted.Render(strings.Repeat("─", innerW)) + "\n")

	lines := strings.Split(t.diff.content, "\n")
	maxLines := height - 6
	if maxLines < 4 {
		maxLines = 4
	}
	start := t.diff.scroll
	if start > len(lines)-1 && len(lines) > 0 {
		start = len(lines) - 1
	}
	if start < 0 {
		start = 0
	}
	end := start + maxLines
	if end > len(lines) {
		end = len(lines)
	}
	for _, line := range lines[start:end] {
		tr := truncateText(line, innerW)
		switch {
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			b.WriteString(st.selectedRow.Render(tr) + "\n")
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			b.WriteString(st.err.Render(tr) + "\n")
		case strings.HasPrefix(line, "@@"):
			b.WriteString(st.accent.Render(tr) + "\n")
		default:
			b.WriteString(lipgloss.NewStyle().Foreground(st.theme.Text).Render(tr) + "\n")
		}
	}
	b.WriteString("\n" + st.renderKeyHint("jk/pgup/pgdn", "scroll") + "  " + st.renderKeyHint("q/esc", "close"))
	return st.focusedBox.Width(totalW - 2).Render(b.String())
}

func (t teamTab) footerHints(st themeStyles) []string {
	return []string{
		st.renderKeyHint("n", "new"),
		st.renderKeyHint("↵", "open"),
		st.renderKeyHint("s", "swap"),
		st.renderKeyHint("L/R", "lead/rev"),
		st.renderKeyHint("w", "workers"),
		st.renderKeyHint("a", "approve"),
		st.renderKeyHint("o", "attach"),
		st.renderKeyHint("d", "diff"),
		st.renderKeyHint("p", "pause"),
		st.renderKeyHint("f", "finish"),
		st.renderKeyHint("x", "stop"),
		st.renderKeyHint("P", "presets"),
		st.renderKeyHint("tab", "models"),
		st.renderKeyHint("q", "quit"),
	}
}

func formatElapsed(r *team.RunState) string {
	end := time.Now()
	if r.FinishedAt != nil {
		end = *r.FinishedAt
	}
	d := end.Sub(r.CreatedAt)
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
}

func sumRunTokens(r *team.RunState) (int, int) {
	in := r.LeadInputTokens
	out := r.LeadOutputTokens
	for _, ts := range r.Tasks {
		if ts != nil {
			in += ts.InputTokens
			out += ts.OutputTokens
		}
	}
	return in, out
}

func formatCompactNum(n int) string {
	if n >= 1000000 {
		return fmt.Sprintf("%.1fm", float64(n)/1000000.0)
	}
	if n >= 1000 {
		return fmt.Sprintf("%dk", n/1000)
	}
	return fmt.Sprintf("%d", n)
}
