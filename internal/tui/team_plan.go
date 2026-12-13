package tui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/team"
)

type planEditDoneMsg struct {
	runID string
	err   error
}

type teamPlanView struct {
	cfg *config.Config
	run *team.RunState

	isContract bool

	// Plan review state
	plan           *team.Plan
	spec           *team.Spec
	taskIdx        int
	validationErrs []error
	waves          int
	briefOverlay   string
	briefScroll    int

	// Contract review state
	contractDiff  string
	diffScroll    int
	notesMode     bool
	notesBuf      string
	picker        *modelPicker
	pickerMode    string // "swap" or "reassign"
	pickerTaskIdx int

	// Callbacks
	loadPlanFn    func(string) (*team.Plan, error)
	savePlanFn    func(string, *team.Plan) error
	sendControlFn func(string, team.ControlCmd) (string, error)
	runDiffFn     func(*team.RunState, string) (string, error)
}

func newTeamPlanView(
	cfg *config.Config,
	run *team.RunState,
	loadPlanFn func(string) (*team.Plan, error),
	savePlanFn func(string, *team.Plan) error,
	loadSpecFn func(string) (string, error),
	sendControlFn func(string, team.ControlCmd) (string, error),
	runDiffFn func(*team.RunState, string) (string, error),
) (teamPlanView, error) {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	if loadPlanFn == nil {
		loadPlanFn = team.LoadPlan
	}
	if savePlanFn == nil {
		savePlanFn = team.SavePlan
	}
	if loadSpecFn == nil {
		loadSpecFn = team.LoadSpecContent
	}
	if sendControlFn == nil {
		sendControlFn = defaultSendTeamControl
	}
	if runDiffFn == nil {
		runDiffFn = team.RunDiff
	}

	pv := teamPlanView{
		cfg:           cfg,
		run:           run,
		loadPlanFn:    loadPlanFn,
		savePlanFn:    savePlanFn,
		sendControlFn: sendControlFn,
		runDiffFn:     runDiffFn,
	}

	if run.Phase == team.PhaseContractReview || (run.PrevPhase == team.PhaseContractReview && run.Phase != team.PhaseReview) {
		pv.isContract = true
		diff, err := runDiffFn(run, "contract")
		if err != nil {
			pv.contractDiff = "(unable to load contract diff: " + err.Error() + ")"
		} else if strings.TrimSpace(diff) == "" {
			pv.contractDiff = "(no contract diff)"
		} else {
			pv.contractDiff = diff
		}
		return pv, nil
	}

	plan, err := loadPlanFn(run.ID)
	if err != nil {
		return pv, err
	}
	pv.plan = plan
	if content, err := loadSpecFn(run.ID); err == nil {
		pv.spec = &team.Spec{
			Source:  run.SpecSource,
			Content: content,
			TOC:     run.TOC,
		}
	}
	pv.revalidate()
	return pv, nil
}

func (pv *teamPlanView) reloadPlan() error {
	if pv.loadPlanFn == nil || pv.run == nil {
		return nil
	}
	plan, err := pv.loadPlanFn(pv.run.ID)
	if err != nil {
		return err
	}
	pv.plan = plan
	if pv.taskIdx >= len(pv.plan.Tasks) && len(pv.plan.Tasks) > 0 {
		pv.taskIdx = len(pv.plan.Tasks) - 1
	}
	pv.revalidate()
	return nil
}

func (pv *teamPlanView) revalidate() {
	if pv.plan == nil {
		return
	}
	if w, err := team.ComputeWaves(pv.plan); err == nil {
		pv.waves = w
	} else {
		pv.waves = 0
	}
	var toc []team.TOCSection
	if pv.run != nil {
		toc = pv.run.TOC
	}
	pv.validationErrs = team.ValidatePlan(pv.plan, team.ValidatePlanOpts{
		TOC:         toc,
		ParallelMax: pv.cfg.EffectiveParallelMax(),
		ResolveModel: func(spec string) error {
			_, err := pv.cfg.ResolveAny(spec)
			return err
		},
	})
}

func (pv *teamPlanView) effectiveParallel() int {
	if pv.run != nil && pv.run.Config.ParallelOverride > 0 {
		return pv.run.Config.ParallelOverride
	}
	if pv.plan != nil && pv.plan.Parallel.Workers > 0 {
		return pv.plan.Parallel.Workers
	}
	return 1
}

func (pv *teamPlanView) Update(msg tea.KeyMsg) (closed bool, statusMsg string, isErr bool, cmd tea.Cmd) {
	if pv.picker != nil {
		finished, canceled := pv.picker.Update(msg)
		if !finished {
			return false, "", false, nil
		}
		chosen := pv.picker.Chosen()
		mode := pv.pickerMode
		tIdx := pv.pickerTaskIdx
		pv.picker = nil
		pv.pickerMode = ""
		if canceled || len(chosen) == 0 {
			return false, "canceled", false, nil
		}
		if mode == "swap" && pv.plan != nil && tIdx >= 0 && tIdx < len(pv.plan.Tasks) {
			pv.plan.Tasks[tIdx].Model = chosen[0]
			if err := pv.savePlanFn(pv.run.ID, pv.plan); err != nil {
				return false, err.Error(), true, nil
			}
			pv.revalidate()
			if _, err := pv.sendControlFn(pv.run.ID, team.ControlCmd{
				Action: team.CmdSwap,
				Target: pv.plan.Tasks[tIdx].ID,
				Model:  chosen[0],
			}); err != nil {
				return false, err.Error(), true, nil
			}
			return false, fmt.Sprintf("set %s model → %s", pv.plan.Tasks[tIdx].ID, chosen[0]), false, nil
		}
		if mode == "reassign" && pv.plan != nil {
			if _, err := team.AssignPlanModels(pv.cfg, pv.plan, chosen, pv.run.Config.LargePool, pv.run.Holds, time.Now()); err != nil {
				return false, err.Error(), true, nil
			}
			if err := pv.savePlanFn(pv.run.ID, pv.plan); err != nil {
				return false, err.Error(), true, nil
			}
			pv.revalidate()
			if _, err := pv.sendControlFn(pv.run.ID, team.ControlCmd{
				Action:  team.CmdAssign,
				Workers: chosen,
			}); err != nil {
				return false, err.Error(), true, nil
			}
			return false, "reassigned plan models", false, nil
		}
		return false, "", false, nil
	}

	if pv.briefOverlay != "" {
		switch msg.String() {
		case "q", "esc":
			pv.briefOverlay = ""
			pv.briefScroll = 0
		case "up", "k":
			if pv.briefScroll > 0 {
				pv.briefScroll--
			}
		case "down", "j":
			pv.briefScroll++
		case "pgup":
			pv.briefScroll -= 10
			if pv.briefScroll < 0 {
				pv.briefScroll = 0
			}
		case "pgdown":
			pv.briefScroll += 10
		}
		return false, "", false, nil
	}

	if pv.notesMode {
		switch msg.Type {
		case tea.KeyEsc:
			pv.notesMode = false
			pv.notesBuf = ""
			return false, "canceled", false, nil
		case tea.KeyEnter:
			notes := strings.TrimSpace(pv.notesBuf)
			pv.notesMode = false
			pv.notesBuf = ""
			if notes == "" {
				return false, "notes cannot be empty", true, nil
			}
			if _, err := pv.sendControlFn(pv.run.ID, team.ControlCmd{
				Action:  team.CmdSendLead,
				Message: notes,
			}); err != nil {
				return false, err.Error(), true, nil
			}
			return true, "sent change notes to lead", false, nil
		case tea.KeyBackspace:
			r := []rune(pv.notesBuf)
			if len(r) > 0 {
				pv.notesBuf = string(r[:len(r)-1])
			}
		case tea.KeySpace:
			pv.notesBuf += " "
		case tea.KeyRunes:
			pv.notesBuf += string(msg.Runes)
		}
		return false, "", false, nil
	}

	if pv.isContract {
		return pv.updateContract(msg)
	}
	return pv.updatePlan(msg)
}

func (pv *teamPlanView) updateContract(msg tea.KeyMsg) (bool, string, bool, tea.Cmd) {
	switch msg.String() {
	case "q", "esc":
		return true, "", false, nil
	case "up", "k":
		if pv.diffScroll > 0 {
			pv.diffScroll--
		}
	case "down", "j":
		pv.diffScroll++
	case "pgup":
		pv.diffScroll -= 10
		if pv.diffScroll < 0 {
			pv.diffScroll = 0
		}
	case "pgdown":
		pv.diffScroll += 10
	case "a":
		if _, err := pv.sendControlFn(pv.run.ID, team.ControlCmd{Action: team.CmdApprove}); err != nil {
			return false, err.Error(), true, nil
		}
		return true, fmt.Sprintf("approved contract for %s", pv.run.ID), false, nil
	case "c":
		pv.notesMode = true
		pv.notesBuf = ""
	}
	return false, "", false, nil
}

func (pv *teamPlanView) updatePlan(msg tea.KeyMsg) (bool, string, bool, tea.Cmd) {
	switch msg.String() {
	case "q", "esc":
		return true, "", false, nil
	case "up", "k":
		if pv.taskIdx > 0 {
			pv.taskIdx--
		}
	case "down", "j":
		if pv.plan != nil && pv.taskIdx < len(pv.plan.Tasks)-1 {
			pv.taskIdx++
		}
	case "a":
		if len(pv.validationErrs) > 0 {
			return false, fmt.Sprintf("cannot approve: %v", pv.validationErrs[0]), true, nil
		}
		if _, err := pv.sendControlFn(pv.run.ID, team.ControlCmd{Action: team.CmdApprove}); err != nil {
			return false, err.Error(), true, nil
		}
		return true, fmt.Sprintf("approved plan for %s", pv.run.ID), false, nil
	case "s":
		if pv.plan == nil || pv.taskIdx < 0 || pv.taskIdx >= len(pv.plan.Tasks) {
			return false, "no task selected", true, nil
		}
		t := pv.plan.Tasks[pv.taskIdx]
		p := newModelPicker(pv.cfg, fmt.Sprintf("pick model for task %q", t.ID), false, []string{t.Model}, pv.run.Holds, time.Now())
		pv.picker = &p
		pv.pickerMode = "swap"
		pv.pickerTaskIdx = pv.taskIdx
	case "r":
		p := newModelPicker(pv.cfg, "reassign worker pool", true, pv.run.Config.WorkerPool, pv.run.Holds, time.Now())
		pv.picker = &p
		pv.pickerMode = "reassign"
	case "+", "=":
		if pv.plan == nil {
			return false, "", false, nil
		}
		cur := pv.effectiveParallel()
		maxP := pv.cfg.EffectiveParallelMax()
		if cur < maxP {
			next := cur + 1
			pv.plan.Parallel.Workers = next
			pv.run.Config.ParallelOverride = next
			_ = pv.savePlanFn(pv.run.ID, pv.plan)
			pv.revalidate()
			if _, err := pv.sendControlFn(pv.run.ID, team.ControlCmd{Action: team.CmdParallel, Parallel: next}); err != nil {
				return false, err.Error(), true, nil
			}
			return false, fmt.Sprintf("parallel workers → %d", next), false, nil
		}
	case "-":
		if pv.plan == nil {
			return false, "", false, nil
		}
		cur := pv.effectiveParallel()
		if cur > 1 {
			next := cur - 1
			pv.plan.Parallel.Workers = next
			pv.run.Config.ParallelOverride = next
			_ = pv.savePlanFn(pv.run.ID, pv.plan)
			pv.revalidate()
			if _, err := pv.sendControlFn(pv.run.ID, team.ControlCmd{Action: team.CmdParallel, Parallel: next}); err != nil {
				return false, err.Error(), true, nil
			}
			return false, fmt.Sprintf("parallel workers → %d", next), false, nil
		}
	case "v":
		if pv.plan == nil || pv.taskIdx < 0 || pv.taskIdx >= len(pv.plan.Tasks) {
			return false, "no task selected", true, nil
		}
		t := pv.plan.Tasks[pv.taskIdx]
		pv.briefOverlay = team.BuildWorkerBrief(pv.run.ID, pv.spec, pv.plan, t)
		pv.briefScroll = 0
	case "e":
		dir, err := team.RunDir(pv.run.ID)
		if err != nil {
			return false, err.Error(), true, nil
		}
		planPath := filepath.Join(dir, "plan.json")
		editor := os.Getenv("VISUAL")
		if editor == "" {
			editor = os.Getenv("EDITOR")
		}
		if editor == "" {
			editor = "vi"
		}
		runID := pv.run.ID
		return false, "", false, tea.ExecProcess(exec.Command(editor, planPath), func(err error) tea.Msg {
			return planEditDoneMsg{runID: runID, err: err}
		})
	}
	return false, "", false, nil
}

func (pv teamPlanView) View(width, height int, st themeStyles) string {
	if width <= 0 {
		width = 100
	}
	if height <= 0 {
		height = 24
	}
	if pv.picker != nil {
		return pv.picker.View(width, height, st)
	}
	if pv.briefOverlay != "" {
		return pv.viewScrollableOverlay("WORKER BRIEF", pv.briefOverlay, pv.briefScroll, width, height, st)
	}
	if pv.isContract {
		return pv.viewContract(width, height, st)
	}
	return pv.viewPlan(width, height, st)
}

func (pv teamPlanView) viewContract(width, height int, st themeStyles) string {
	innerW := width - 6
	if innerW < 40 {
		innerW = 40
	}
	var b strings.Builder
	b.WriteString(st.section.Render(fmt.Sprintf("CONTRACT REVIEW · %s", pv.run.ID)) + "\n")
	b.WriteString(st.muted.Render(strings.Repeat("─", innerW)) + "\n")

	lines := strings.Split(pv.contractDiff, "\n")
	maxLines := height - 8
	if pv.notesMode {
		maxLines -= 3
	}
	if maxLines < 4 {
		maxLines = 4
	}
	start := pv.diffScroll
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
		t := truncateText(line, innerW)
		switch {
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			b.WriteString(st.selectedRow.Render(t) + "\n")
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			b.WriteString(st.err.Render(t) + "\n")
		case strings.HasPrefix(line, "@@"):
			b.WriteString(st.accent.Render(t) + "\n")
		default:
			b.WriteString(lipgloss.NewStyle().Foreground(st.theme.Text).Render(t) + "\n")
		}
	}

	if pv.notesMode {
		b.WriteString("\n" + st.accent.Render("notes to lead › ") + lipgloss.NewStyle().Foreground(st.theme.Text).Bold(true).Render(pv.notesBuf) + st.warn.Render("█") + "\n")
	}

	b.WriteString("\n")
	hints := []string{
		st.renderKeyHint("jk", "scroll"),
		st.renderKeyHint("a", "approve"),
		st.renderKeyHint("c", "send notes to lead"),
		st.renderKeyHint("q/esc", "back"),
	}
	b.WriteString(strings.Join(hints, "  "))
	boxInnerH := height - 2
	if boxInnerH < 5 {
		boxInnerH = 5
	}
	return st.focusedBox.Width(width - 2).Height(boxInnerH).MaxHeight(height).Render(b.String())
}

func (pv teamPlanView) viewPlan(width, height int, st themeStyles) string {
	innerW := width - 6
	if innerW < 40 {
		innerW = 40
	}
	var b strings.Builder
	if pv.plan == nil {
		b.WriteString(st.err.Render("No plan loaded"))
		return st.focusedBox.Width(width - 2).Render(b.String())
	}

	reason := pv.plan.Parallel.Reason
	if reason == "" {
		reason = "no reason given"
	}
	header := fmt.Sprintf("plan %s · %d tasks · %d waves · %d parallel workers (%q)",
		pv.run.ID, len(pv.plan.Tasks), pv.waves, pv.effectiveParallel(), truncateText(reason, 44))
	b.WriteString(st.section.Render(header) + "\n")

	checkCmd := pv.plan.Check
	if pv.run != nil && pv.run.Config.CheckOverride != "" {
		checkCmd = pv.run.Config.CheckOverride
	}
	if checkCmd == "" {
		checkCmd = "(none)"
	}
	b.WriteString(st.dim.Render("check: ") + lipgloss.NewStyle().Foreground(st.theme.Text).Render(checkCmd) + "\n")
	b.WriteString(st.muted.Render(strings.Repeat("─", innerW)) + "\n")

	b.WriteString(st.muted.Render(fmt.Sprintf("  %-12s %-5s %-6s %-16s %s", "TASK", "WAVE", "SIZE", "MODEL", "OWNS")) + "\n")

	if pv.plan.Contract != nil {
		owns := strings.Join(pv.plan.Contract.Owns, ", ")
		if len(pv.plan.Contract.Scaffolds) > 0 {
			owns += " (+scaffolds: " + strings.Join(pv.plan.Contract.Scaffolds, ", ") + ")"
		}
		b.WriteString(fmt.Sprintf("  %-12s %-5s %-6s %-16s %s\n",
			"contract", "0", "–", truncateText(pv.run.LeadModel.Spec, 16), truncateText(owns, innerW-46)))
	}

	for i, t := range pv.plan.Tasks {
		cur := "  "
		if i == pv.taskIdx {
			cur = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("▸ ")
		}
		row := fmt.Sprintf("%s%-12s %-5d %-6s %-16s %s",
			cur,
			truncateText(t.ID, 12),
			t.Wave,
			t.Size,
			truncateText(t.Model, 16),
			truncateText(strings.Join(t.Owns, ", "), innerW-46),
		)
		if i == pv.taskIdx {
			row = st.activeRowBg.Width(innerW).Render(row)
		}
		b.WriteString(row + "\n")
	}

	b.WriteString("\n")
	b.WriteString(pv.renderValidationBadges(st) + "\n")
	for _, err := range pv.validationErrs {
		b.WriteString(st.err.Render("  ✗ "+err.Error()) + "\n")
	}

	b.WriteString("\n")
	hints := []string{
		st.renderKeyHint("a", "approve"),
		st.renderKeyHint("s", "change model"),
		st.renderKeyHint("r", "reassign pool"),
		st.renderKeyHint("+/-", "parallel"),
		st.renderKeyHint("e", "edit plan.json"),
		st.renderKeyHint("v", "view brief"),
		st.renderKeyHint("q", "back"),
	}
	b.WriteString(strings.Join(hints, "  "))
	boxInnerH := height - 2
	if boxInnerH < 5 {
		boxInnerH = 5
	}
	return st.focusedBox.Width(width - 2).Height(boxInnerH).MaxHeight(height).Render(b.String())
}

func (pv teamPlanView) renderValidationBadges(st themeStyles) string {
	hasErr := func(substrs ...string) bool {
		for _, e := range pv.validationErrs {
			msg := strings.ToLower(e.Error())
			for _, sub := range substrs {
				if strings.Contains(msg, sub) {
					return true
				}
			}
		}
		return false
	}

	badge := func(bad bool, label string) string {
		if bad {
			return st.err.Render("✗ " + label)
		}
		return st.selectedRow.Render("✓ " + label)
	}

	parts := []string{
		badge(hasErr("overlap"), "ownership disjoint"),
		badge(hasErr("scaffold"), "scaffolds covered"),
		badge(hasErr("cycle", "depends on"), "dependencies acyclic"),
		badge(hasErr("model", "resolve"), "all models resolve"),
		badge(hasErr("spec_sections"), "spec sections found"),
	}
	return strings.Join(parts, "  ")
}

func (pv teamPlanView) viewScrollableOverlay(title, content string, scroll, width, height int, st themeStyles) string {
	innerW := width - 6
	if innerW < 40 {
		innerW = 40
	}
	var b strings.Builder
	b.WriteString(st.section.Render(title) + "\n")
	b.WriteString(st.muted.Render(strings.Repeat("─", innerW)) + "\n")

	lines := strings.Split(content, "\n")
	maxLines := height - 7
	if maxLines < 4 {
		maxLines = 4
	}
	start := scroll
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
		b.WriteString(lipgloss.NewStyle().Foreground(st.theme.Text).Render(truncateText(line, innerW)) + "\n")
	}
	b.WriteString("\n" + st.renderKeyHint("jk/pgup/pgdn", "scroll") + "  " + st.renderKeyHint("q/esc", "close"))
	boxInnerH := height - 2
	if boxInnerH < 5 {
		boxInnerH = 5
	}
	return st.focusedBox.Width(width - 2).Height(boxInnerH).MaxHeight(height).Render(b.String())
}
