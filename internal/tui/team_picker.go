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

type pickerItem struct {
	Brand     string
	Alias     string
	Model     string
	Spec      string
	Effort    string
	PlanKey   string
	Held      bool
	HoldUntil time.Time
}

type modelPicker struct {
	title       string
	multi       bool
	allowAll    bool
	allSelected bool
	filter      string
	items       []pickerItem
	cursor      int
	selected    []string
	confirmHeld *pickerItem
	done        bool
	canceled    bool
	chosen      []string
}

func newModelPicker(cfg *config.Config, title string, multi bool, initial []string, holds map[string]team.Hold, now time.Time) modelPicker {
	p := modelPicker{
		title:    title,
		multi:    multi,
		allowAll: multi,
	}
	if cfg != nil {
		for _, brand := range cfg.EffectiveBrandOrder() {
			b, ok := cfg.Brands[brand]
			if !ok {
				continue
			}
			aliases := make([]string, 0, len(b.Aliases))
			for a := range b.Aliases {
				aliases = append(aliases, a)
			}
			sort.Strings(aliases)
			for _, a := range aliases {
				modelID := b.Aliases[a]
				planKey := cfg.PlanKey(brand, modelID)
				held, until := isPlanHeld(holds, planKey, now)
				p.items = append(p.items, pickerItem{
					Brand:     brand,
					Alias:     a,
					Model:     modelID,
					Spec:      brand + ":" + a,
					Effort:    cfg.ResolveEffort(brand, modelID, ""),
					PlanKey:   planKey,
					Held:      held,
					HoldUntil: until,
				})
			}
			for _, modelID := range b.Models {
				if b.Aliases[strings.ToLower(modelID)] == modelID {
					continue
				}
				planKey := cfg.PlanKey(brand, modelID)
				held, until := isPlanHeld(holds, planKey, now)
				p.items = append(p.items, pickerItem{
					Brand:     brand,
					Model:     modelID,
					Spec:      brand + ":" + modelID,
					Effort:    cfg.ResolveEffort(brand, modelID, ""),
					PlanKey:   planKey,
					Held:      held,
					HoldUntil: until,
				})
			}
		}
	}

	if multi {
		for _, entry := range initial {
			spec := strings.TrimSpace(entry)
			if spec == "" {
				continue
			}
			if strings.EqualFold(spec, "all") {
				p.allSelected = true
				continue
			}
			if !slices.Contains(p.selected, spec) {
				p.selected = append(p.selected, spec)
			}
		}
	} else if len(initial) > 0 {
		target := strings.TrimSpace(initial[0])
		if target != "" {
			for i, it := range p.items {
				if it.Spec == target || it.Alias == target || it.Model == target {
					p.cursor = i
					break
				}
			}
		}
	}

	return p
}

func isPlanHeld(holds map[string]team.Hold, planKey string, now time.Time) (bool, time.Time) {
	if len(holds) == 0 || planKey == "" {
		return false, time.Time{}
	}
	h, ok := holds[planKey]
	if !ok {
		return false, time.Time{}
	}
	if h.Until.After(now) {
		return true, h.Until
	}
	return false, time.Time{}
}

func (p modelPicker) filteredIndices() []int {
	if p.filter == "" {
		idxs := make([]int, len(p.items))
		for i := range p.items {
			idxs[i] = i
		}
		return idxs
	}
	q := strings.ToLower(p.filter)
	var idxs []int
	for i, it := range p.items {
		if strings.Contains(strings.ToLower(it.Brand), q) ||
			strings.Contains(strings.ToLower(it.Alias), q) ||
			strings.Contains(strings.ToLower(it.Model), q) ||
			strings.Contains(strings.ToLower(it.Spec), q) ||
			strings.Contains(strings.ToLower(it.PlanKey), q) {
			idxs = append(idxs, i)
		}
	}
	return idxs
}

func (p *modelPicker) clampCursor() {
	idxs := p.filteredIndices()
	if len(idxs) == 0 {
		p.cursor = 0
		return
	}
	if p.cursor >= len(idxs) {
		p.cursor = len(idxs) - 1
	}
	if p.cursor < 0 {
		p.cursor = 0
	}
}

func (p *modelPicker) currentItem() (pickerItem, bool) {
	idxs := p.filteredIndices()
	if len(idxs) == 0 || p.cursor < 0 || p.cursor >= len(idxs) {
		return pickerItem{}, false
	}
	return p.items[idxs[p.cursor]], true
}

func (p *modelPicker) reorderSelected(delta int) {
	it, ok := p.currentItem()
	if !ok {
		return
	}
	idx := slices.Index(p.selected, it.Spec)
	if idx < 0 {
		return
	}
	next := idx + delta
	if next < 0 || next >= len(p.selected) {
		return
	}
	p.selected[idx], p.selected[next] = p.selected[next], p.selected[idx]
}

func (p *modelPicker) Update(msg tea.KeyMsg) (finished bool, canceled bool) {
	if p.done {
		return true, p.canceled
	}

	if p.confirmHeld != nil {
		switch msg.Type {
		case tea.KeyEnter:
			item := *p.confirmHeld
			p.confirmHeld = nil
			return p.acceptHeld(item)
		case tea.KeyEsc:
			p.confirmHeld = nil
			return false, false
		case tea.KeyRunes:
			s := strings.ToLower(string(msg.Runes))
			if s == "y" {
				item := *p.confirmHeld
				p.confirmHeld = nil
				return p.acceptHeld(item)
			}
			if s == "n" {
				p.confirmHeld = nil
				return false, false
			}
		}
		return false, false
	}

	switch msg.Type {
	case tea.KeyEsc:
		p.canceled = true
		p.done = true
		return true, true

	case tea.KeyUp, tea.KeyCtrlP:
		if p.cursor > 0 {
			p.cursor--
		}
		return false, false

	case tea.KeyDown, tea.KeyCtrlN:
		idxs := p.filteredIndices()
		if p.cursor < len(idxs)-1 {
			p.cursor++
		}
		return false, false

	case tea.KeyBackspace:
		if len(p.filter) > 0 {
			r := []rune(p.filter)
			p.filter = string(r[:len(r)-1])
			p.clampCursor()
		}
		return false, false

	case tea.KeyCtrlJ:
		if p.multi {
			p.reorderSelected(1)
		}
		return false, false

	case tea.KeyCtrlK:
		if p.multi {
			p.reorderSelected(-1)
		}
		return false, false

	case tea.KeySpace:
		if p.multi {
			return p.toggleCurrent()
		}
		return false, false

	case tea.KeyEnter:
		if !p.multi {
			it, ok := p.currentItem()
			if !ok {
				return false, false
			}
			if it.Held {
				cp := it
				p.confirmHeld = &cp
				return false, false
			}
			p.chosen = []string{it.Spec}
			p.done = true
			return true, false
		}
		if p.allSelected {
			p.chosen = append([]string{"all"}, p.selected...)
		} else {
			p.chosen = slices.Clone(p.selected)
		}
		p.done = true
		return true, false

	case tea.KeyRunes:
		s := string(msg.Runes)
		if p.multi && s == " " {
			return p.toggleCurrent()
		}
		if p.multi && p.filter == "" {
			if s == "a" && p.allowAll {
				p.allSelected = !p.allSelected
				return false, false
			}
			if s == "J" {
				p.reorderSelected(1)
				return false, false
			}
			if s == "K" {
				p.reorderSelected(-1)
				return false, false
			}
		}
		p.filter += s
		p.clampCursor()
		return false, false
	}

	return false, false
}

func (p *modelPicker) acceptHeld(item pickerItem) (finished bool, canceled bool) {
	if !p.multi {
		p.chosen = []string{item.Spec}
		p.done = true
		return true, false
	}
	if !slices.Contains(p.selected, item.Spec) {
		p.selected = append(p.selected, item.Spec)
	}
	return false, false
}

func (p *modelPicker) toggleCurrent() (finished bool, canceled bool) {
	it, ok := p.currentItem()
	if !ok {
		return false, false
	}
	if idx := slices.Index(p.selected, it.Spec); idx >= 0 {
		p.selected = slices.Delete(p.selected, idx, idx+1)
		return false, false
	}
	if it.Held {
		cp := it
		p.confirmHeld = &cp
		return false, false
	}
	p.selected = append(p.selected, it.Spec)
	return false, false
}

func (p modelPicker) Chosen() []string {
	return slices.Clone(p.chosen)
}

func (p modelPicker) View(width, height int, st themeStyles) string {
	if width <= 0 {
		width = 92
	}
	if height <= 0 {
		height = 20
	}
	// st.focusedBox has 2 border chars + 4 horizontal padding chars = 6.
	innerW := width - 6
	if innerW < 40 {
		innerW = 40
	}
	boxInnerH := height - 2
	if boxInnerH < 5 {
		boxInnerH = 5
	}

	var b strings.Builder

	// Header: title on left, filter on right
	titleStr := st.section.Render(truncateText(p.title, innerW/2))
	if p.title == "" {
		titleStr = st.section.Render("pick model")
	}
	filterStr := st.muted.Render("filter: ") +
		lipgloss.NewStyle().Foreground(st.theme.Text).Bold(true).Render(truncateText(p.filter, innerW/3)) +
		st.warn.Render("▏")
	gap := innerW - lipgloss.Width(titleStr) - lipgloss.Width(filterStr)
	if gap < 2 {
		gap = 2
	}
	b.WriteString(titleStr + strings.Repeat(" ", gap) + filterStr + "\n")
	b.WriteString(st.muted.Render(strings.Repeat("─", innerW)) + "\n")

	// Multi-select summary bar
	headerLines := 2
	if p.multi {
		var parts []string
		if p.allowAll {
			if p.allSelected {
				parts = append(parts, st.selectedRow.Render("[✓] all (roster)"))
			} else {
				parts = append(parts, st.muted.Render("[ ] all"))
			}
		}
		if len(p.selected) > 0 {
			parts = append(parts, st.dim.Render("selected: ")+lipgloss.NewStyle().Foreground(st.theme.Text).Render(strings.Join(p.selected, ", ")))
		} else if !p.allSelected {
			parts = append(parts, st.muted.Render("none selected"))
		}
		b.WriteString(truncateText(strings.Join(parts, "  ·  "), innerW) + "\n")
		headerLines++
	}

	footerLines := 2 // blank separator + hints line
	if p.confirmHeld != nil {
		footerLines += 2 // blank separator + confirm line
	}
	maxVisible := boxInnerH - headerLines - footerLines
	if maxVisible < 1 {
		maxVisible = 1
	}

	idxs := p.filteredIndices()
	start := 0
	if p.cursor >= maxVisible {
		start = p.cursor - maxVisible + 1
	}
	end := start + maxVisible
	if end > len(idxs) {
		end = len(idxs)
	}

	if len(idxs) == 0 {
		b.WriteString(st.muted.Render("  (no matching models)") + "\n")
	} else {
		for pos := start; pos < end; pos++ {
			it := p.items[idxs[pos]]
			isFocused := pos == p.cursor

			cursor := "  "
			if isFocused {
				cursor = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("▸ ")
			}

			check := ""
			checkW := 0
			if p.multi {
				checkW = 4
				if selIdx := slices.Index(p.selected, it.Spec); selIdx >= 0 {
					check = st.selectedRow.Render(fmt.Sprintf("[%d] ", selIdx+1))
				} else {
					check = st.muted.Render("[ ] ")
				}
			}

			_, col := st.brandAccent(it.Brand)
			const (
				brandW = 8
				aliasW = 10
				effW   = 10
				planW  = 13
			)
			holdStr := ""
			holdW := 0
			if it.Held {
				holdStr = " ⏸ until " + it.HoldUntil.Format("15:04")
				holdW = lipgloss.Width(holdStr)
			}
			// Exact column budget: cursor(2) + checkW + brand(8) + " " + alias(10) + " " + modelW + " " + eff(10) + " " + plan(13) + holdW == innerW
			fixedW := 2 + checkW + brandW + 1 + aliasW + 1 + 1 + effW + 1 + planW + holdW
			modelW := innerW - fixedW
			if modelW < 10 {
				modelW = 10
			}

			brandStr := fmt.Sprintf("%-*s", brandW, truncateText(it.Brand, brandW))
			aliasStr := fmt.Sprintf("%-*s", aliasW, truncateText(it.Alias, aliasW))
			modelStr := fmt.Sprintf("%-*s", modelW, truncateText(it.Model, modelW))

			effStr := strings.Repeat(" ", effW)
			if it.Effort != "" {
				effStr = fmt.Sprintf("%-*s", effW, truncateText("["+it.Effort+"]", effW))
			}

			planStr := fmt.Sprintf("%-*s", planW, truncateText(it.PlanKey, planW))

			var row string
			if it.Held {
				row = cursor + check + st.muted.Render(brandStr+" "+aliasStr+" "+modelStr+" "+effStr+" "+planStr+holdStr)
			} else {
				bStyled := lipgloss.NewStyle().Foreground(col).Bold(true).Render(brandStr)
				aStyled := lipgloss.NewStyle().Foreground(st.theme.Sky).Render(aliasStr)
				mStyled := lipgloss.NewStyle().Foreground(st.theme.Text).Render(modelStr)
				eStyled := st.muted.Render(effStr)
				if it.Effort != "" {
					eStyled = st.warn.Render(effStr)
				}
				pStyled := st.dim.Render(planStr)
				row = cursor + check + bStyled + " " + aStyled + " " + mStyled + " " + eStyled + " " + pStyled
			}

			if isFocused {
				row = st.activeRowBg.Width(innerW).MaxWidth(innerW).Render(row)
			} else {
				row = lipgloss.NewStyle().MaxWidth(innerW).Render(row)
			}
			b.WriteString(row + "\n")
		}
	}

	if p.confirmHeld != nil {
		b.WriteString("\n" + st.warn.Render(truncateText(fmt.Sprintf("Plan %s is held until %s. Pick anyway? (y/n)", p.confirmHeld.PlanKey, p.confirmHeld.HoldUntil.Format("15:04")), innerW)))
	}

	b.WriteString("\n")
	var hints []string
	hints = append(hints, st.renderKeyHint("↑↓", "move"))
	if p.multi {
		hints = append(hints, st.renderKeyHint("space", "toggle"))
		if p.allowAll {
			hints = append(hints, st.renderKeyHint("a", "all"))
		}
		hints = append(hints, st.renderKeyHint("ctrl+j/k", "reorder"))
		hints = append(hints, st.renderKeyHint("↵", "done"))
	} else {
		hints = append(hints, st.renderKeyHint("↵", "select"))
	}
	hints = append(hints, st.renderKeyHint("esc", "cancel"))
	b.WriteString(lipgloss.NewStyle().MaxWidth(innerW).Render(strings.Join(hints, "  ")))

	return st.focusedBox.Width(width - 2).Height(boxInnerH).MaxHeight(height).Render(b.String())
}
