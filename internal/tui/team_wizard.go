package tui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/team"
)

type wizardStep int

const (
	wizardStepSpec wizardStep = iota
	wizardStepPreset
	wizardStepAdjust
	wizardStepCheck
	wizardStepStart
)

type wizardSpecFocus int

const (
	specFocusPrompt wizardSpecFocus = iota
	specFocusFiles
)

type wizardEditorDoneMsg struct {
	content string
	err     error
}

type teamWizard struct {
	cfg   *config.Config
	cwd   string
	holds map[string]team.Hold
	step  wizardStep

	// Step 1: Goal / Spec
	specFocus wizardSpecFocus
	prompt    string
	mdFiles   []string
	fileIdx   int
	specFile  string

	// Step 2: Preset
	presetNames []string
	presetIdx   int
	preset      string

	// Step 3: Adjust
	adjustIdx      int
	lead           []string
	workers        []string
	large          []string
	reviewer       []string
	parallel       int
	onLimit        string
	reviewContract bool

	// Step 4: Check
	check string

	// Sub-picker
	picker       *modelPicker
	pickerTarget string

	// Result
	errMsg string
}

func newTeamWizard(cfg *config.Config, cwd string, holds map[string]team.Hold) teamWizard {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		} else {
			cwd = "."
		}
	}

	w := teamWizard{
		cfg:     cfg,
		cwd:     cwd,
		holds:   holds,
		step:    wizardStepSpec,
		mdFiles: discoverMarkdownFiles(cwd),
		onLimit: cfg.EffectiveOnLimit(),
		check:   team.DetectDefaultCheck(cwd),
	}

	// Build preset list: default first, then sorted, then (custom).
	for name := range cfg.Team.Presets {
		w.presetNames = append(w.presetNames, name)
	}
	sort.Strings(w.presetNames)
	if cfg.Team.Default != "" {
		if idx := slices.Index(w.presetNames, cfg.Team.Default); idx > 0 {
			w.presetNames = slices.Delete(w.presetNames, idx, idx+1)
			w.presetNames = append([]string{cfg.Team.Default}, w.presetNames...)
		}
	}
	w.presetNames = append(w.presetNames, "(custom)")
	if len(w.presetNames) > 0 {
		w.applyPreset(w.presetNames[0])
	}
	return w
}

func discoverMarkdownFiles(cwd string) []string {
	var files []string
	addIfMD := func(rel string) {
		if strings.HasSuffix(strings.ToLower(rel), ".md") {
			files = append(files, rel)
		}
	}
	if ents, err := os.ReadDir(cwd); err == nil {
		for _, e := range ents {
			if e.IsDir() {
				if e.Name() == "docs" {
					if dents, err := os.ReadDir(filepath.Join(cwd, "docs")); err == nil {
						for _, de := range dents {
							if !de.IsDir() {
								addIfMD(filepath.Join("docs", de.Name()))
							}
						}
					}
				}
				continue
			}
			addIfMD(e.Name())
		}
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i] == "DESIGN.md" {
			return true
		}
		if files[j] == "DESIGN.md" {
			return false
		}
		return files[i] < files[j]
	})
	return files
}

func (w *teamWizard) applyPreset(name string) {
	if name == "(custom)" || name == "" {
		w.preset = ""
		if len(w.lead) == 0 {
			for _, brand := range w.cfg.EffectiveBrandOrder() {
				if strings.TrimSpace(w.cfg.Brands[brand].Default) != "" {
					w.lead = []string{brand}
					break
				}
			}
		}
		if len(w.workers) == 0 {
			w.workers = []string{"all"}
		}
		return
	}
	w.preset = name
	p := w.cfg.Team.Presets[name]
	w.lead = slices.Clone(p.Lead)
	w.workers = slices.Clone(p.Workers)
	w.large = slices.Clone(p.Large)
	w.reviewer = slices.Clone(p.Reviewer)
	if len(w.lead) == 0 {
		if def, ok := w.cfg.Team.Presets[w.cfg.Team.Default]; ok && len(def.Lead) > 0 {
			w.lead = slices.Clone(def.Lead)
		}
	}
	if len(w.workers) == 0 {
		w.workers = []string{"all"}
	}
}

func (w *teamWizard) buildStartOpts() team.StartOpts {
	return team.StartOpts{
		CWD:            w.cwd,
		SpecFile:       w.specFile,
		Prompt:         strings.TrimSpace(w.prompt),
		Preset:         w.preset,
		Lead:           slices.Clone(w.lead),
		Workers:        slices.Clone(w.workers),
		Large:          slices.Clone(w.large),
		Reviewer:       slices.Clone(w.reviewer),
		Check:          strings.TrimSpace(w.check),
		Parallel:       w.parallel,
		OnLimit:        w.onLimit,
		ReviewContract: w.reviewContract,
	}
}

func (w *teamWizard) Update(msg tea.KeyMsg) (done bool, canceled bool, startOpts *team.StartOpts, cmd tea.Cmd) {
	w.errMsg = ""

	if w.picker != nil {
		finished, pCanceled := w.picker.Update(msg)
		if !finished {
			return false, false, nil, nil
		}
		chosen := w.picker.Chosen()
		target := w.pickerTarget
		w.picker = nil
		w.pickerTarget = ""
		if !pCanceled {
			switch target {
			case "lead":
				w.lead = chosen
			case "workers":
				w.workers = chosen
			case "large":
				w.large = chosen
			case "reviewer":
				w.reviewer = chosen
			}
		}
		return false, false, nil, nil
	}

	switch w.step {
	case wizardStepSpec:
		return w.updateSpec(msg)
	case wizardStepPreset:
		return w.updatePreset(msg)
	case wizardStepAdjust:
		return w.updateAdjust(msg)
	case wizardStepCheck:
		return w.updateCheck(msg)
	case wizardStepStart:
		return w.updateStart(msg)
	}
	return false, false, nil, nil
}

func (w *teamWizard) updateSpec(msg tea.KeyMsg) (bool, bool, *team.StartOpts, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		return true, true, nil, nil
	case tea.KeyTab:
		if len(w.mdFiles) > 0 {
			if w.specFocus == specFocusPrompt {
				w.specFocus = specFocusFiles
			} else {
				w.specFocus = specFocusPrompt
			}
		}
		return false, false, nil, nil
	case tea.KeyEnter:
		if w.specFocus == specFocusFiles && len(w.mdFiles) > 0 {
			chosen := w.mdFiles[w.fileIdx]
			if w.specFile == chosen {
				w.specFile = ""
			} else {
				w.specFile = chosen
			}
			return false, false, nil, nil
		}
		if strings.TrimSpace(w.prompt) == "" && w.specFile == "" {
			w.errMsg = "Enter a prompt or pick a spec file"
			return false, false, nil, nil
		}
		w.step = wizardStepPreset
		return false, false, nil, nil
	}

	if w.specFocus == specFocusFiles && len(w.mdFiles) > 0 {
		switch msg.String() {
		case "up", "k":
			if w.fileIdx > 0 {
				w.fileIdx--
			}
		case "down", "j":
			if w.fileIdx < len(w.mdFiles)-1 {
				w.fileIdx++
			}
		case " ":
			chosen := w.mdFiles[w.fileIdx]
			if w.specFile == chosen {
				w.specFile = ""
			} else {
				w.specFile = chosen
			}
		case "n":
			if strings.TrimSpace(w.prompt) == "" && w.specFile == "" {
				w.errMsg = "Enter a prompt or pick a spec file"
				return false, false, nil, nil
			}
			w.step = wizardStepPreset
		}
		return false, false, nil, nil
	}

	// Prompt input
	switch msg.Type {
	case tea.KeyBackspace:
		r := []rune(w.prompt)
		if len(r) > 0 {
			w.prompt = string(r[:len(r)-1])
		}
	case tea.KeySpace:
		w.prompt += " "
	case tea.KeyCtrlE:
		return false, false, nil, w.openEditorCmd()
	case tea.KeyRunes:
		if string(msg.Runes) == "e" && w.prompt == "" {
			return false, false, nil, w.openEditorCmd()
		}
		w.prompt += string(msg.Runes)
	}
	return false, false, nil, nil
}

func (w *teamWizard) openEditorCmd() tea.Cmd {
	tmp, err := os.CreateTemp("", "relay-team-prompt-*.md")
	if err != nil {
		w.errMsg = err.Error()
		return nil
	}
	tmpPath := tmp.Name()
	_, _ = tmp.WriteString(w.prompt)
	_ = tmp.Close()

	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	cmd := exec.Command(editor, tmpPath)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		defer os.Remove(tmpPath)
		if err != nil {
			return wizardEditorDoneMsg{err: err}
		}
		data, rerr := os.ReadFile(tmpPath)
		if rerr != nil {
			return wizardEditorDoneMsg{err: rerr}
		}
		return wizardEditorDoneMsg{content: strings.TrimSpace(string(data))}
	})
}

func (w *teamWizard) updatePreset(msg tea.KeyMsg) (bool, bool, *team.StartOpts, tea.Cmd) {
	switch msg.String() {
	case "esc":
		w.step = wizardStepSpec
		return false, false, nil, nil
	case "up", "k":
		if w.presetIdx > 0 {
			w.presetIdx--
			w.applyPreset(w.presetNames[w.presetIdx])
		}
	case "down", "j":
		if w.presetIdx < len(w.presetNames)-1 {
			w.presetIdx++
			w.applyPreset(w.presetNames[w.presetIdx])
		}
	case "enter":
		w.applyPreset(w.presetNames[w.presetIdx])
		w.step = wizardStepAdjust
	}
	return false, false, nil, nil
}

func (w *teamWizard) updateAdjust(msg tea.KeyMsg) (bool, bool, *team.StartOpts, tea.Cmd) {
	const adjustRows = 8 // 0:lead, 1:workers, 2:large, 3:reviewer, 4:parallel, 5:on-limit, 6:review-contract, 7:continue
	switch msg.String() {
	case "esc":
		w.step = wizardStepPreset
		return false, false, nil, nil
	case "up", "k":
		if w.adjustIdx > 0 {
			w.adjustIdx--
		}
	case "down", "j":
		if w.adjustIdx < adjustRows-1 {
			w.adjustIdx++
		}
	case "tab", "n":
		w.step = wizardStepCheck
		return false, false, nil, nil
	case "left", "h", "-":
		switch w.adjustIdx {
		case 4:
			if w.parallel > 0 {
				w.parallel--
			}
		case 5:
			w.cycleOnLimit(-1)
		case 6:
			w.reviewContract = !w.reviewContract
		}
	case "right", "l", "+", "=":
		switch w.adjustIdx {
		case 4:
			maxP := w.cfg.EffectiveParallelMax()
			if w.parallel < maxP {
				w.parallel++
			}
		case 5:
			w.cycleOnLimit(1)
		case 6:
			w.reviewContract = !w.reviewContract
		}
	case "x":
		switch w.adjustIdx {
		case 2:
			w.large = nil
		case 3:
			w.reviewer = nil
		}
	case " ", "enter":
		switch w.adjustIdx {
		case 0:
			p := newModelPicker(w.cfg, "pick lead model", false, w.lead, w.holds, time.Now())
			w.picker = &p
			w.pickerTarget = "lead"
		case 1:
			p := newModelPicker(w.cfg, "pick worker pool", true, w.workers, w.holds, time.Now())
			w.picker = &p
			w.pickerTarget = "workers"
		case 2:
			p := newModelPicker(w.cfg, "pick large-task pool", true, w.large, w.holds, time.Now())
			w.picker = &p
			w.pickerTarget = "large"
		case 3:
			p := newModelPicker(w.cfg, "pick reviewer model", false, w.reviewer, w.holds, time.Now())
			w.picker = &p
			w.pickerTarget = "reviewer"
		case 4:
			maxP := w.cfg.EffectiveParallelMax()
			w.parallel = (w.parallel + 1) % (maxP + 1)
		case 5:
			w.cycleOnLimit(1)
		case 6:
			w.reviewContract = !w.reviewContract
		case 7:
			w.step = wizardStepCheck
		}
	}
	return false, false, nil, nil
}

func (w *teamWizard) cycleOnLimit(delta int) {
	opts := []string{team.OnLimitSwitch, team.OnLimitWait, team.OnLimitStop}
	idx := slices.Index(opts, w.onLimit)
	if idx < 0 {
		idx = 0
	}
	idx = (idx + delta + len(opts)) % len(opts)
	w.onLimit = opts[idx]
}

func (w *teamWizard) updateCheck(msg tea.KeyMsg) (bool, bool, *team.StartOpts, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		w.step = wizardStepAdjust
	case tea.KeyEnter:
		w.step = wizardStepStart
	case tea.KeyBackspace:
		r := []rune(w.check)
		if len(r) > 0 {
			w.check = string(r[:len(r)-1])
		}
	case tea.KeySpace:
		w.check += " "
	case tea.KeyRunes:
		w.check += string(msg.Runes)
	}
	return false, false, nil, nil
}

func (w *teamWizard) updateStart(msg tea.KeyMsg) (bool, bool, *team.StartOpts, tea.Cmd) {
	switch msg.String() {
	case "esc":
		w.step = wizardStepCheck
		return false, false, nil, nil
	case "enter", "y":
		opts := w.buildStartOpts()
		return true, false, &opts, nil
	}
	return false, false, nil, nil
}

func (w teamWizard) View(width, height int, st themeStyles) string {
	if width <= 0 {
		width = 96
	}
	if height <= 0 {
		height = 24
	}
	if w.picker != nil {
		return w.picker.View(width, height, st)
	}

	innerW := width - 6
	if innerW < 40 {
		innerW = 40
	}

	var b strings.Builder
	steps := []string{"1. Goal/Spec", "2. Team", "3. Adjust", "4. Check", "5. Start"}
	var stepPills []string
	for i, s := range steps {
		if wizardStep(i) == w.step {
			stepPills = append(stepPills, st.activeTab.Render(s))
		} else {
			stepPills = append(stepPills, st.inactiveTab.Render(s))
		}
	}
	b.WriteString(st.section.Render("NEW TEAM RUN") + "  " + strings.Join(stepPills, " ") + "\n")
	b.WriteString(st.muted.Render(strings.Repeat("─", innerW)) + "\n\n")

	switch w.step {
	case wizardStepSpec:
		b.WriteString(w.viewStepSpec(innerW, st))
	case wizardStepPreset:
		b.WriteString(w.viewStepPreset(innerW, st))
	case wizardStepAdjust:
		b.WriteString(w.viewStepAdjust(innerW, st))
	case wizardStepCheck:
		b.WriteString(w.viewStepCheck(innerW, st))
	case wizardStepStart:
		b.WriteString(w.viewStepStart(innerW, st))
	}

	if w.errMsg != "" {
		b.WriteString("\n" + st.err.Render("✗ "+w.errMsg))
	}

	b.WriteString("\n\n")
	b.WriteString(w.viewHints(st))
	boxInnerH := height - 2
	if boxInnerH < 5 {
		boxInnerH = 5
	}
	return st.focusedBox.Width(width - 2).Height(boxInnerH).MaxHeight(height).Render(b.String())
}

func (w teamWizard) viewStepSpec(innerW int, st themeStyles) string {
	var b strings.Builder
	promptLabel := st.section.Render("Prompt (inline goal)")
	if w.specFocus == specFocusPrompt {
		promptLabel = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("● Prompt (inline goal)")
	}
	b.WriteString(promptLabel + "  " + st.muted.Render("(ctrl+e or e when empty for $EDITOR)") + "\n")
	promptBox := st.accent.Render("› ") + lipgloss.NewStyle().Foreground(st.theme.Text).Render(truncateText(w.prompt, innerW-6))
	if w.specFocus == specFocusPrompt {
		promptBox += st.warn.Render("█")
	}
	b.WriteString(promptBox + "\n\n")

	filesLabel := st.section.Render("Optional spec file (*.md)")
	if w.specFocus == specFocusFiles {
		filesLabel = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("● Optional spec file (*.md)")
	}
	b.WriteString(filesLabel + "\n")
	if len(w.mdFiles) == 0 {
		b.WriteString(st.muted.Render("  (no *.md files found in repo — prompt alone works great)") + "\n")
	} else {
		maxShow := 6
		start := 0
		if w.fileIdx >= maxShow {
			start = w.fileIdx - maxShow + 1
		}
		end := start + maxShow
		if end > len(w.mdFiles) {
			end = len(w.mdFiles)
		}
		for i := start; i < end; i++ {
			f := w.mdFiles[i]
			cur := "  "
			if w.specFocus == specFocusFiles && i == w.fileIdx {
				cur = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("▸ ")
			}
			mark := st.muted.Render("[ ] ")
			if w.specFile == f {
				mark = st.selectedRow.Render("[✓] ")
			}
			label := lipgloss.NewStyle().Foreground(st.theme.Text).Render(f)
			if f == "DESIGN.md" {
				label += " " + st.accent.Render("(shortcut)")
			}
			b.WriteString(cur + mark + label + "\n")
		}
	}
	return b.String()
}

func (w teamWizard) viewStepPreset(innerW int, st themeStyles) string {
	var b strings.Builder
	b.WriteString(st.section.Render("Select Team Preset") + "\n")
	for i, name := range w.presetNames {
		cur := "  "
		if i == w.presetIdx {
			cur = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("▸ ")
		}
		label := lipgloss.NewStyle().Foreground(st.theme.Text).Bold(i == w.presetIdx).Render(name)
		if name == w.cfg.Team.Default {
			label += " " + st.selectedRow.Render("★ default")
		}
		row := cur + label
		if i == w.presetIdx {
			row = st.activeRowBg.Width(innerW).Render(row)
		}
		b.WriteString(row + "\n")
	}
	b.WriteString("\n" + st.section.Render("Resolved Team Preview") + "\n")
	b.WriteString(w.renderResolvedPreview(st))
	return b.String()
}

func (w teamWizard) renderResolvedPreview(st themeStyles) string {
	var b strings.Builder
	if refs, err := w.cfg.ResolvePool(w.lead); err == nil && len(refs) > 0 {
		b.WriteString(fmt.Sprintf("  lead:     %s  %s\n",
			lipgloss.NewStyle().Foreground(st.theme.Text).Render(refs[0].Spec),
			st.dim.Render("plan: "+refs[0].PlanKey)))
	} else {
		b.WriteString("  lead:     " + st.muted.Render(strings.Join(w.lead, ", ")) + "\n")
	}
	if refs, err := w.cfg.ResolvePool(w.workers); err == nil && len(refs) > 0 {
		var parts []string
		for _, r := range refs {
			parts = append(parts, fmt.Sprintf("%s (%s)", r.Spec, r.PlanKey))
		}
		b.WriteString("  workers:  " + lipgloss.NewStyle().Foreground(st.theme.Text).Render(strings.Join(parts, ", ")) + "\n")
	} else {
		b.WriteString("  workers:  " + st.muted.Render(strings.Join(w.workers, ", ")) + "\n")
	}
	return b.String()
}

func (w teamWizard) viewStepAdjust(innerW int, st themeStyles) string {
	var b strings.Builder
	parallelStr := "auto (lead proposes)"
	if w.parallel > 0 {
		parallelStr = fmt.Sprintf("%d", w.parallel)
	}
	reviewStr := "off"
	if w.reviewContract {
		reviewStr = "on"
	}
	rows := []struct {
		label string
		val   string
	}{
		{"Lead", joinOrDash(w.lead)},
		{"Workers", joinOrDash(w.workers)},
		{"Large pool", joinOrDash(w.large)},
		{"Reviewer", joinOrDash(w.reviewer)},
		{"Parallel", parallelStr},
		{"On limit", w.onLimit},
		{"Review contract", reviewStr},
		{"Continue →", ""},
	}
	for i, r := range rows {
		cur := "  "
		if i == w.adjustIdx {
			cur = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("▸ ")
		}
		line := cur + fmt.Sprintf("%-16s ", r.label) + lipgloss.NewStyle().Foreground(st.theme.Text).Render(r.val)
		if i == w.adjustIdx {
			line = st.activeRowBg.Width(innerW).Render(line)
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func (w teamWizard) viewStepCheck(innerW int, st themeStyles) string {
	var b strings.Builder
	b.WriteString(st.section.Render("Global Check Command") + "\n")
	b.WriteString(st.muted.Render("Pre-filled from repo toolchain (editable; lead may refine in plan.json):") + "\n\n")
	b.WriteString(st.accent.Render("› ") + lipgloss.NewStyle().Foreground(st.theme.Text).Bold(true).Render(truncateText(w.check, innerW-6)) + st.warn.Render("█") + "\n")
	return b.String()
}

func (w teamWizard) viewStepStart(innerW int, st themeStyles) string {
	var b strings.Builder
	b.WriteString(st.section.Render("Ready to Launch") + "\n")
	specDesc := strings.TrimSpace(w.prompt)
	if w.specFile != "" && specDesc != "" {
		specDesc = w.specFile + " + " + truncateText(specDesc, 40)
	} else if w.specFile != "" {
		specDesc = w.specFile
	} else {
		specDesc = truncateText(specDesc, 60)
	}
	b.WriteString(fmt.Sprintf("  spec:            %s\n", specDesc))
	b.WriteString(fmt.Sprintf("  preset:          %s\n", emptyOr(w.preset, "(custom)")))
	b.WriteString(fmt.Sprintf("  lead:            %s\n", joinOrDash(w.lead)))
	b.WriteString(fmt.Sprintf("  workers:         %s\n", joinOrDash(w.workers)))
	if len(w.reviewer) > 0 {
		b.WriteString(fmt.Sprintf("  reviewer:        %s\n", joinOrDash(w.reviewer)))
	}
	b.WriteString(fmt.Sprintf("  on-limit:        %s\n", w.onLimit))
	b.WriteString(fmt.Sprintf("  review-contract: %v\n", w.reviewContract))
	b.WriteString(fmt.Sprintf("  check:           %s\n", emptyOr(w.check, "(none)")))
	return b.String()
}

func (w teamWizard) viewHints(st themeStyles) string {
	var hints []string
	switch w.step {
	case wizardStepSpec:
		if len(w.mdFiles) > 0 {
			hints = append(hints, st.renderKeyHint("tab", "prompt/files"))
		}
		if w.specFocus == specFocusFiles {
			hints = append(hints, st.renderKeyHint("space", "toggle"), st.renderKeyHint("n", "next"))
		} else {
			hints = append(hints, st.renderKeyHint("ctrl+e", "$EDITOR"), st.renderKeyHint("↵", "next"))
		}
		hints = append(hints, st.renderKeyHint("esc", "cancel"))
	case wizardStepPreset:
		hints = append(hints, st.renderKeyHint("jk", "select"), st.renderKeyHint("↵", "next"), st.renderKeyHint("esc", "back"))
	case wizardStepAdjust:
		hints = append(hints, st.renderKeyHint("jk", "move"), st.renderKeyHint("↵/space", "edit"), st.renderKeyHint("n/tab", "next"), st.renderKeyHint("esc", "back"))
	case wizardStepCheck:
		hints = append(hints, st.renderKeyHint("↵", "next"), st.renderKeyHint("esc", "back"))
	case wizardStepStart:
		hints = append(hints, st.renderKeyHint("↵/y", "start run"), st.renderKeyHint("esc", "back"))
	}
	return strings.Join(hints, "  ")
}

func joinOrDash(list []string) string {
	if len(list) == 0 {
		return "—"
	}
	return strings.Join(list, ", ")
}

func emptyOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
