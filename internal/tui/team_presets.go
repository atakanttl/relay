package tui

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/team"
)

type presetsPane int

const (
	panePresets presetsPane = iota
	paneRoster
)

type presetsEditor struct {
	cfg           *config.Config
	holds         map[string]team.Hold
	saveFn        func(func(*config.Config) error) (*config.Config, error)
	pane          presetsPane
	presetNames   []string
	presetIdx     int
	rosterIdx     int
	addingPreset  bool
	newPresetName string
	confirmDelete string
	picker        *modelPicker
	pickerTarget  string
	pickerPreset  string
}

func newPresetsEditor(cfg *config.Config, holds map[string]team.Hold, saveFn func(func(*config.Config) error) (*config.Config, error)) presetsEditor {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	if saveFn == nil {
		saveFn = config.Update
	}
	e := presetsEditor{
		cfg:    cfg,
		holds:  holds,
		saveFn: saveFn,
		pane:   panePresets,
	}
	e.refreshPresetNames()
	return e
}

func (e *presetsEditor) refreshPresetNames() {
	e.presetNames = e.presetNames[:0]
	for name := range e.cfg.Team.Presets {
		e.presetNames = append(e.presetNames, name)
	}
	sort.Strings(e.presetNames)
	if len(e.presetNames) == 0 {
		e.presetIdx = 0
	} else if e.presetIdx >= len(e.presetNames) {
		e.presetIdx = len(e.presetNames) - 1
	}
}

func (e presetsEditor) effectiveRoster() (items []string, isAuto bool) {
	if len(e.cfg.Team.Roster) > 0 {
		return e.cfg.Team.Roster, false
	}
	return e.cfg.AutoRoster(), true
}

func (e *presetsEditor) clampRosterIdx() {
	items, _ := e.effectiveRoster()
	if len(items) == 0 {
		e.rosterIdx = 0
		return
	}
	if e.rosterIdx >= len(items) {
		e.rosterIdx = len(items) - 1
	}
	if e.rosterIdx < 0 {
		e.rosterIdx = 0
	}
}

func (e *presetsEditor) save(fn func(*config.Config) error) (string, bool) {
	updated, err := e.saveFn(fn)
	if err != nil {
		return err.Error(), true
	}
	if updated != nil {
		e.cfg = updated
	}
	e.refreshPresetNames()
	e.clampRosterIdx()
	return "", false
}

func (e *presetsEditor) currentPresetName() (string, bool) {
	if len(e.presetNames) == 0 || e.presetIdx < 0 || e.presetIdx >= len(e.presetNames) {
		return "", false
	}
	return e.presetNames[e.presetIdx], true
}

func (e *presetsEditor) openPresetPicker(target string, multi bool) {
	name, ok := e.currentPresetName()
	if !ok {
		return
	}
	p := e.cfg.Team.Presets[name]
	var initial []string
	switch target {
	case "lead":
		initial = p.Lead
	case "workers":
		initial = p.Workers
	case "large":
		initial = p.Large
	case "reviewer":
		initial = p.Reviewer
	}
	picker := newModelPicker(
		e.cfg,
		fmt.Sprintf("pick %s for preset %q", target, name),
		multi,
		initial,
		e.holds,
		time.Now(),
	)
	e.picker = &picker
	e.pickerTarget = target
	e.pickerPreset = name
}

func (e *presetsEditor) Update(msg tea.KeyMsg) (closed bool, statusMsg string, isErr bool) {
	if e.picker != nil {
		finished, canceled := e.picker.Update(msg)
		if !finished {
			return false, "", false
		}
		chosen := e.picker.Chosen()
		target := e.pickerTarget
		presetName := e.pickerPreset
		e.picker = nil
		e.pickerTarget = ""
		e.pickerPreset = ""
		if canceled {
			return false, "canceled", false
		}
		if target == "roster" {
			if len(chosen) == 0 {
				return false, "", false
			}
			errMsg, failed := e.save(func(c *config.Config) error {
				if len(c.Team.Roster) == 0 {
					c.Team.Roster = c.AutoRoster()
				}
				for _, spec := range chosen {
					if !slices.Contains(c.Team.Roster, spec) {
						c.Team.Roster = append(c.Team.Roster, spec)
					}
				}
				return nil
			})
			if failed {
				return false, errMsg, true
			}
			return false, "added " + strings.Join(chosen, ", ") + " to roster", false
		}

		errMsg, failed := e.save(func(c *config.Config) error {
			if c.Team.Presets == nil {
				c.Team.Presets = map[string]config.TeamPreset{}
			}
			p := c.Team.Presets[presetName]
			switch target {
			case "lead":
				p.Lead = config.StringList(chosen)
			case "workers":
				p.Workers = config.StringList(chosen)
			case "large":
				p.Large = config.StringList(chosen)
			case "reviewer":
				p.Reviewer = config.StringList(chosen)
			}
			c.Team.Presets[presetName] = p
			return nil
		})
		if failed {
			return false, errMsg, true
		}
		return false, fmt.Sprintf("updated %s.%s", presetName, target), false
	}

	if e.addingPreset {
		switch msg.Type {
		case tea.KeyEsc:
			e.addingPreset = false
			e.newPresetName = ""
			return false, "canceled", false
		case tea.KeyBackspace:
			if len(e.newPresetName) > 0 {
				r := []rune(e.newPresetName)
				e.newPresetName = string(r[:len(r)-1])
			}
			return false, "", false
		case tea.KeyEnter:
			name := strings.TrimSpace(e.newPresetName)
			e.addingPreset = false
			e.newPresetName = ""
			if name == "" {
				return false, "preset name cannot be empty", true
			}
			if _, exists := e.cfg.Team.Presets[name]; exists {
				return false, fmt.Sprintf("preset %q already exists", name), true
			}
			errMsg, failed := e.save(func(c *config.Config) error {
				if c.Team.Presets == nil {
					c.Team.Presets = map[string]config.TeamPreset{}
				}
				c.Team.Presets[name] = config.TeamPreset{}
				return nil
			})
			if failed {
				return false, errMsg, true
			}
			if idx := slices.Index(e.presetNames, name); idx >= 0 {
				e.presetIdx = idx
			}
			return false, fmt.Sprintf("created preset %q (press 1-4 to configure)", name), false
		case tea.KeyRunes:
			e.newPresetName += string(msg.Runes)
			return false, "", false
		}
		return false, "", false
	}

	if e.confirmDelete != "" {
		switch msg.Type {
		case tea.KeyEsc:
			e.confirmDelete = ""
			return false, "canceled", false
		case tea.KeyEnter:
			return e.commitDeletePreset()
		case tea.KeyRunes:
			s := strings.ToLower(string(msg.Runes))
			if s == "y" || s == "x" {
				return e.commitDeletePreset()
			}
			if s == "n" {
				e.confirmDelete = ""
				return false, "canceled", false
			}
		}
		return false, "", false
	}

	switch msg.Type {
	case tea.KeyEsc:
		return true, "", false
	case tea.KeyTab:
		if e.pane == panePresets {
			e.pane = paneRoster
		} else {
			e.pane = panePresets
		}
		return false, "", false
	case tea.KeyLeft:
		e.pane = panePresets
		return false, "", false
	case tea.KeyRight:
		e.pane = paneRoster
		return false, "", false
	case tea.KeyUp:
		e.moveCursor(-1)
		return false, "", false
	case tea.KeyDown:
		e.moveCursor(1)
		return false, "", false
	case tea.KeyEnter:
		if e.pane == panePresets {
			e.openPresetPicker("lead", false)
		}
		return false, "", false
	case tea.KeyRunes:
		switch string(msg.Runes) {
		case "q":
			return true, "", false
		case "h":
			e.pane = panePresets
			return false, "", false
		case "l":
			e.pane = paneRoster
			return false, "", false
		case "j":
			e.moveCursor(1)
			return false, "", false
		case "k":
			e.moveCursor(-1)
			return false, "", false
		}
	}

	if e.pane == panePresets {
		return e.handlePresetsKey(msg)
	}
	return e.handleRosterKey(msg)
}

func (e *presetsEditor) commitDeletePreset() (closed bool, statusMsg string, isErr bool) {
	name := e.confirmDelete
	e.confirmDelete = ""
	errMsg, failed := e.save(func(c *config.Config) error {
		delete(c.Team.Presets, name)
		if c.Team.Default == name {
			c.Team.Default = ""
		}
		return nil
	})
	if failed {
		return false, errMsg, true
	}
	return false, fmt.Sprintf("deleted preset %q", name), false
}

func (e *presetsEditor) moveCursor(delta int) {
	if e.pane == panePresets {
		n := len(e.presetNames)
		if n == 0 {
			e.presetIdx = 0
			return
		}
		e.presetIdx += delta
		if e.presetIdx < 0 {
			e.presetIdx = 0
		}
		if e.presetIdx >= n {
			e.presetIdx = n - 1
		}
		return
	}
	items, _ := e.effectiveRoster()
	n := len(items)
	if n == 0 {
		e.rosterIdx = 0
		return
	}
	e.rosterIdx += delta
	if e.rosterIdx < 0 {
		e.rosterIdx = 0
	}
	if e.rosterIdx >= n {
		e.rosterIdx = n - 1
	}
}

func (e *presetsEditor) handlePresetsKey(msg tea.KeyMsg) (closed bool, statusMsg string, isErr bool) {
	if msg.Type != tea.KeyRunes {
		return false, "", false
	}
	switch string(msg.Runes) {
	case "a":
		e.addingPreset = true
		e.newPresetName = ""
		return false, "", false
	case "1":
		e.openPresetPicker("lead", false)
		return false, "", false
	case "2":
		e.openPresetPicker("workers", true)
		return false, "", false
	case "3":
		e.openPresetPicker("large", true)
		return false, "", false
	case "4":
		e.openPresetPicker("reviewer", false)
		return false, "", false
	case "d":
		name, ok := e.currentPresetName()
		if !ok {
			return false, "", false
		}
		errMsg, failed := e.save(func(c *config.Config) error {
			c.Team.Default = name
			return nil
		})
		if failed {
			return false, errMsg, true
		}
		return false, fmt.Sprintf("default preset set to %q", name), false
	case "x":
		name, ok := e.currentPresetName()
		if !ok {
			return false, "", false
		}
		e.confirmDelete = name
		return false, "", false
	}
	return false, "", false
}

func (e *presetsEditor) handleRosterKey(msg tea.KeyMsg) (closed bool, statusMsg string, isErr bool) {
	if msg.Type != tea.KeyRunes {
		return false, "", false
	}
	switch string(msg.Runes) {
	case "a":
		picker := newModelPicker(e.cfg, "add model to roster", false, nil, e.holds, time.Now())
		e.picker = &picker
		e.pickerTarget = "roster"
		e.pickerPreset = ""
		return false, "", false
	case "J":
		return e.reorderRoster(1)
	case "K":
		return e.reorderRoster(-1)
	case "x":
		items, _ := e.effectiveRoster()
		if len(items) == 0 || e.rosterIdx < 0 || e.rosterIdx >= len(items) {
			return false, "", false
		}
		removed := items[e.rosterIdx]
		idx := e.rosterIdx
		errMsg, failed := e.save(func(c *config.Config) error {
			if len(c.Team.Roster) == 0 {
				c.Team.Roster = c.AutoRoster()
			}
			if idx >= 0 && idx < len(c.Team.Roster) {
				c.Team.Roster = slices.Delete(c.Team.Roster, idx, idx+1)
			}
			return nil
		})
		if failed {
			return false, errMsg, true
		}
		return false, fmt.Sprintf("removed %s from roster", removed), false
	}
	return false, "", false
}

func (e *presetsEditor) reorderRoster(delta int) (closed bool, statusMsg string, isErr bool) {
	items, _ := e.effectiveRoster()
	if len(items) < 2 || e.rosterIdx < 0 || e.rosterIdx >= len(items) {
		return false, "", false
	}
	next := e.rosterIdx + delta
	if next < 0 || next >= len(items) {
		return false, "", false
	}
	cur := e.rosterIdx
	errMsg, failed := e.save(func(c *config.Config) error {
		if len(c.Team.Roster) == 0 {
			c.Team.Roster = c.AutoRoster()
		}
		if cur >= 0 && cur < len(c.Team.Roster) && next >= 0 && next < len(c.Team.Roster) {
			c.Team.Roster[cur], c.Team.Roster[next] = c.Team.Roster[next], c.Team.Roster[cur]
		}
		return nil
	})
	if failed {
		return false, errMsg, true
	}
	e.rosterIdx = next
	return false, "", false
}

func (e presetsEditor) View(width, height int, st themeStyles) string {
	if width <= 0 {
		width = 100
	}
	if height <= 0 {
		height = 24
	}

	if e.picker != nil {
		return e.picker.View(width, height, st)
	}

	leftW := width/2 - 2
	if leftW < 36 {
		leftW = 36
	}
	rightW := width - leftW - 5
	if rightW < 32 {
		rightW = 32
	}
	innerH := height - 3 // 2 box borders + 1 hints line
	if e.addingPreset {
		innerH -= 3
	} else if e.confirmDelete != "" {
		innerH -= 1
	}
	if innerH < 6 {
		innerH = 6
	}

	leftPane := e.viewPresetsPane(leftW, st)
	rightPane := e.viewRosterPane(rightW, st)

	lStyle := st.box.Width(leftW).Height(innerH).MaxHeight(innerH + 2)
	rStyle := st.box.Width(rightW).Height(innerH).MaxHeight(innerH + 2)
	if e.pane == panePresets {
		lStyle = st.focusedBox.Width(leftW).Height(innerH).MaxHeight(innerH + 2)
	} else {
		rStyle = st.focusedBox.Width(rightW).Height(innerH).MaxHeight(innerH + 2)
	}

	var b strings.Builder
	b.WriteString(lipgloss.JoinHorizontal(lipgloss.Top, lStyle.Render(leftPane), " ", rStyle.Render(rightPane)))

	if e.addingPreset {
		b.WriteString("\n")
		prompt := st.accent.Render("new preset name › ") +
			lipgloss.NewStyle().Foreground(st.theme.Text).Bold(true).Render(e.newPresetName) +
			st.warn.Render("█") +
			"  " + st.muted.Render("enter create · esc cancel")
		b.WriteString(st.focusedBox.Width(width - 2).Render(prompt))
	} else if e.confirmDelete != "" {
		b.WriteString("\n" + st.warn.Render(fmt.Sprintf(" Delete preset %q? (y/n)", e.confirmDelete)))
	}

	b.WriteString("\n")
	var hints []string
	hints = append(hints, st.renderKeyHint("tab/hl", "pane"), st.renderKeyHint("jk", "move"))
	if e.pane == panePresets {
		hints = append(hints,
			st.renderKeyHint("a", "add"),
			st.renderKeyHint("1-4", "lead/workers/large/rev"),
			st.renderKeyHint("d", "default"),
			st.renderKeyHint("x", "del"),
		)
	} else {
		hints = append(hints,
			st.renderKeyHint("a", "add"),
			st.renderKeyHint("J/K", "reorder"),
			st.renderKeyHint("x", "remove"),
		)
	}
	hints = append(hints, st.renderKeyHint("esc/q", "close"))
	b.WriteString(" " + strings.Join(hints, "  "))
	return b.String()
}

func (e presetsEditor) viewPresetsPane(paneW int, st themeStyles) string {
	innerW := paneW - 4
	if innerW < 24 {
		innerW = 24
	}
	var b strings.Builder
	title := st.section.Render("PRESETS")
	if e.pane == panePresets {
		title = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("● PRESETS")
	}
	b.WriteString(title + "\n")
	b.WriteString(st.muted.Render(strings.Repeat("─", innerW)) + "\n")

	if len(e.presetNames) == 0 {
		b.WriteString(st.muted.Render("  No saved presets. Press 'a' to add one.") + "\n")
		return b.String()
	}

	for i, name := range e.presetNames {
		p := e.cfg.Team.Presets[name]
		isSel := i == e.presetIdx
		isDefault := e.cfg.Team.Default == name

		cursor := "  "
		if isSel && e.pane == panePresets {
			cursor = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("▸ ")
		}

		nameStr := lipgloss.NewStyle().Foreground(st.theme.Text).Bold(isSel).Render(name)
		if isDefault {
			nameStr += " " + st.selectedRow.Render("★ default")
		}
		header := cursor + nameStr
		if isSel && e.pane == panePresets {
			header = st.activeRowBg.Width(innerW).Render(header)
		}
		b.WriteString(header + "\n")

		fmtList := func(list config.StringList) string {
			if len(list) == 0 {
				return st.muted.Render("—")
			}
			return lipgloss.NewStyle().Foreground(st.theme.Text).Render(truncateText(strings.Join(list, ", "), innerW-15))
		}
		b.WriteString("    " + st.dim.Render("1 lead:     ") + fmtList(p.Lead) + "\n")
		b.WriteString("    " + st.dim.Render("2 workers:  ") + fmtList(p.Workers) + "\n")
		b.WriteString("    " + st.dim.Render("3 large:    ") + fmtList(p.Large) + "\n")
		b.WriteString("    " + st.dim.Render("4 reviewer: ") + fmtList(p.Reviewer) + "\n")
		if i < len(e.presetNames)-1 {
			b.WriteString("\n")
		}
	}
	return b.String()
}

func (e presetsEditor) viewRosterPane(paneW int, st themeStyles) string {
	innerW := paneW - 4
	if innerW < 24 {
		innerW = 24
	}
	var b strings.Builder
	title := st.section.Render("ROSTER (all)")
	if e.pane == paneRoster {
		title = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("● ROSTER (all)")
	}
	b.WriteString(title + "\n")
	b.WriteString(st.muted.Render(strings.Repeat("─", innerW)) + "\n")

	items, isAuto := e.effectiveRoster()
	if isAuto {
		b.WriteString(st.muted.Render("  auto-roster (press a or J/K to customize)") + "\n")
	}
	if len(items) == 0 {
		b.WriteString(st.muted.Render("  Roster is empty. Press 'a' to add a model.") + "\n")
		return b.String()
	}

	for i, spec := range items {
		isSel := i == e.rosterIdx && e.pane == paneRoster
		cursor := "  "
		if isSel {
			cursor = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("▸ ")
		}

		num := st.muted.Render(fmt.Sprintf("%2d. ", i+1))
		detail := ""
		if rm, err := e.cfg.ResolveAny(spec); err == nil {
			detail = st.dim.Render("  " + rm.PlanKey)
		}
		row := cursor + num + lipgloss.NewStyle().Foreground(st.theme.Text).Bold(isSel).Render(spec) + detail
		if isSel {
			row = st.activeRowBg.Width(innerW).Render(row)
		}
		b.WriteString(row + "\n")
	}
	return b.String()
}
