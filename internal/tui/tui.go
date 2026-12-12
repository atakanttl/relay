package tui

import (
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"relay/internal/backend"
	"relay/internal/config"
	"relay/internal/state"
	modelsync "relay/internal/sync"
)

type tab int

const (
	tabModels tab = iota
	tabSessions
)

type pane int

const (
	paneBrands pane = iota
	paneItems
)

type inputMode int

const (
	inputNone inputMode = iota
	inputAddModel
	inputAddAlias
)

type itemKind int

const (
	itemModel itemKind = iota
	itemAlias
)

type listItem struct {
	kind  itemKind
	label string
	value string
}

var (
	colorMauve   = lipgloss.Color("#cba6f7")
	colorBlue    = lipgloss.Color("#89b4fa")
	colorGreen   = lipgloss.Color("#a6e3a1")
	colorPeach   = lipgloss.Color("#fab387")
	colorRed     = lipgloss.Color("#f38ba8")
	colorText    = lipgloss.Color("#cdd6f4")
	colorSubtext = lipgloss.Color("#a6adc8")
	colorSurface = lipgloss.Color("#313244")
	colorOverlay = lipgloss.Color("#6c7086")

	titleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorMauve).
			Padding(0, 1)

	activeTabStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#1e1e2e")).
			Background(colorMauve).
			Padding(0, 2)

	inactiveTabStyle = lipgloss.NewStyle().
				Foreground(colorSubtext).
				Background(colorSurface).
				Padding(0, 2)

	boxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorOverlay).
			Padding(1, 2)

	focusedBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorMauve).
			Padding(1, 2)

	selectedRowStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorGreen)

	dimStyle = lipgloss.NewStyle().
			Foreground(colorSubtext)

	accentStyle = lipgloss.NewStyle().
			Foreground(colorBlue).
			Bold(true)

	warnStyle = lipgloss.NewStyle().
			Foreground(colorPeach)

	errStyle = lipgloss.NewStyle().
			Foreground(colorRed)

	helpStyle = lipgloss.NewStyle().
			Foreground(colorOverlay).
			Padding(1, 1, 0, 1)
)

type Model struct {
	cfg    *config.Config
	brands []string

	activeTab tab
	focusPane pane

	brandIdx   int
	itemIdx    int
	sessionIdx int

	sessions []*state.Session

	inputMode  inputMode
	inputBuf   string
	statusMsg  string
	statusErr  bool
	width      int
	height     int
}

// Run launches the interactive Bubble Tea TUI.
func Run(cfg *config.Config) error {
	m := newModel(cfg)
	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err := p.Run()
	return err
}

func newModel(cfg *config.Config) Model {
	sessions, err := backend.Reconcile()
	if err != nil {
		if st, loadErr := state.Load(); loadErr == nil && st != nil {
			sessions = st.List()
		}
	}
	return Model{
		cfg:      cfg,
		brands:   cfg.OrderedBrands(),
		sessions: sessions,
	}
}

func (m Model) Init() tea.Cmd {
	return nil
}

func (m Model) currentBrandKey() string {
	if len(m.brands) == 0 {
		return ""
	}
	if m.brandIdx >= len(m.brands) {
		m.brandIdx = len(m.brands) - 1
	}
	return m.brands[m.brandIdx]
}

func (m Model) currentBrandItems() []listItem {
	key := m.currentBrandKey()
	if key == "" {
		return nil
	}
	b := m.cfg.Brands[key]
	var items []listItem
	for _, mdl := range b.Models {
		items = append(items, listItem{kind: itemModel, label: mdl, value: mdl})
	}
	aliases := make([]string, 0, len(b.Aliases))
	for k := range b.Aliases {
		aliases = append(aliases, k)
	}
	sort.Strings(aliases)
	for _, a := range aliases {
		items = append(items, listItem{kind: itemAlias, label: a, value: b.Aliases[a]})
	}
	return items
}

func (m *Model) reloadSessions() {
	sessions, err := backend.Reconcile()
	if err != nil {
		m.setErr(err.Error())
		return
	}
	m.sessions = sessions
	if m.sessionIdx >= len(m.sessions) && len(m.sessions) > 0 {
		m.sessionIdx = len(m.sessions) - 1
	}
	if len(m.sessions) == 0 {
		m.sessionIdx = 0
	}
}

func (m *Model) setStatus(msg string) {
	m.statusMsg = msg
	m.statusErr = false
}

func (m *Model) setErr(msg string) {
	m.statusMsg = msg
	m.statusErr = true
}

type syncDoneMsg struct {
	results []modelsync.BrandResult
}

type attachDoneMsg struct {
	name string
	err  error
}

func runSyncCmd(cfg *config.Config) tea.Cmd {
	return func() tea.Msg {
		return syncDoneMsg{results: modelsync.All(cfg)}
	}
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case syncDoneMsg:
		var okParts []string
		var errParts []string
		for _, r := range msg.results {
			if r.Err != nil {
				errParts = append(errParts, fmt.Sprintf("%s: skipped", r.Brand))
			} else {
				okParts = append(okParts, fmt.Sprintf("%s:%d", r.Brand, r.Count))
			}
		}
		summary := "Synced (" + strings.Join(okParts, ", ") + ")"
		if len(errParts) > 0 {
			summary += " · " + strings.Join(errParts, ", ")
		}
		m.setStatus(summary)
		return m, nil

	case attachDoneMsg:
		m.reloadSessions()
		if msg.err != nil {
			m.setErr(fmt.Sprintf("Attach %s: %v", msg.name, msg.err))
		} else {
			m.setStatus(fmt.Sprintf("Detached from %s", msg.name))
		}
		return m, nil

	case tea.KeyMsg:
		if m.inputMode != inputNone {
			return m.handleInputKey(msg)
		}

		switch msg.String() {
		case "ctrl+c", "q":
			return m, tea.Quit
		case "tab":
			if m.activeTab == tabModels {
				m.activeTab = tabSessions
				m.reloadSessions()
			} else {
				m.activeTab = tabModels
			}
			return m, nil
		case "1":
			m.activeTab = tabModels
			return m, nil
		case "2":
			m.activeTab = tabSessions
			m.reloadSessions()
			return m, nil
		}

		if m.activeTab == tabModels {
			return m.handleModelsKey(msg)
		}
		return m.handleSessionsKey(msg)
	}
	return m, nil
}

func (m Model) handleInputKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		m.inputMode = inputNone
		m.inputBuf = ""
		m.setStatus("Cancelled")
		return m, nil
	case tea.KeyEnter:
		val := strings.TrimSpace(m.inputBuf)
		mode := m.inputMode
		m.inputMode = inputNone
		m.inputBuf = ""
		if val == "" {
			return m, nil
		}
		key := m.currentBrandKey()
		b := m.cfg.Brands[key]
		if mode == inputAddModel {
			exists := false
			for _, existing := range b.Models {
				if existing == val {
					exists = true
					break
				}
			}
			if !exists {
				b.Models = append(b.Models, val)
			}
			b.Default = val
			m.cfg.Brands[key] = b
			if err := config.Save(m.cfg); err != nil {
				m.setErr(err.Error())
			} else {
				m.setStatus(fmt.Sprintf("Set %s default model → %s", key, val))
			}
		} else if mode == inputAddAlias {
			parts := strings.SplitN(val, "=", 2)
			if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
				m.setErr("Format: alias=model-id (e.g. luna=gpt-6-luna)")
				return m, nil
			}
			alias := strings.TrimSpace(parts[0])
			target := strings.TrimSpace(parts[1])
			if b.Aliases == nil {
				b.Aliases = map[string]string{}
			}
			b.Aliases[alias] = target
			m.cfg.Brands[key] = b
			if err := config.Save(m.cfg); err != nil {
				m.setErr(err.Error())
			} else {
				m.setStatus(fmt.Sprintf("Saved alias %s:%s → %s", key, alias, target))
			}
		}
		return m, nil
	case tea.KeyBackspace:
		if len(m.inputBuf) > 0 {
			m.inputBuf = m.inputBuf[:len(m.inputBuf)-1]
		}
		return m, nil
	default:
		if msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace {
			m.inputBuf += msg.String()
		}
		return m, nil
	}
}

func (m Model) handleModelsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	items := m.currentBrandItems()
	key := m.currentBrandKey()

	switch msg.String() {
	case "left", "h":
		m.focusPane = paneBrands
	case "right", "l":
		m.focusPane = paneItems
		if m.itemIdx >= len(items) && len(items) > 0 {
			m.itemIdx = len(items) - 1
		}
	case "up", "k":
		if m.focusPane == paneBrands {
			if m.brandIdx > 0 {
				m.brandIdx--
				m.itemIdx = 0
			}
		} else if m.itemIdx > 0 {
			m.itemIdx--
		}
	case "down", "j":
		if m.focusPane == paneBrands {
			if m.brandIdx < len(m.brands)-1 {
				m.brandIdx++
				m.itemIdx = 0
			}
		} else if m.itemIdx < len(items)-1 {
			m.itemIdx++
		}
	case "enter":
		if m.focusPane == paneBrands {
			m.focusPane = paneItems
			m.itemIdx = 0
			return m, nil
		}
		if key != "" && m.itemIdx < len(items) {
			it := items[m.itemIdx]
			b := m.cfg.Brands[key]
			b.Default = it.value
			m.cfg.Brands[key] = b
			if err := config.Save(m.cfg); err != nil {
				m.setErr(err.Error())
			} else {
				m.setStatus(fmt.Sprintf("Set %s default → %s", key, it.value))
			}
		}
	case "e":
		if key != "" {
			targetModel := m.cfg.Brands[key].Default
			if m.focusPane == paneItems && m.itemIdx < len(items) {
				targetModel = items[m.itemIdx].value
			}
			supported := m.cfg.SupportedEfforts(key, targetModel)
			if len(supported) == 0 {
				m.setErr(fmt.Sprintf("%s does not support effort levels", targetModel))
				return m, nil
			}
			cycle := append([]string{""}, supported...)
			cur := m.cfg.ResolveEffort(key, targetModel, "")
			next := supported[0]
			for i, v := range cycle {
				if v == cur {
					next = cycle[(i+1)%len(cycle)]
					break
				}
			}
			m.cfg.SetModelEffort(key, targetModel, next)
			if err := config.Save(m.cfg); err != nil {
				m.setErr(err.Error())
			} else {
				label := next
				if label == "" {
					label = "(cli default)"
				}
				m.setStatus(fmt.Sprintf("Set %s effort → %s", targetModel, label))
			}
		}
	case "m":
		m.inputMode = inputAddModel
		m.inputBuf = ""
		m.setStatus(fmt.Sprintf("Add model for %s (also sets default):", key))
	case "a":
		m.inputMode = inputAddAlias
		m.inputBuf = ""
		m.setStatus(fmt.Sprintf("Add alias for %s (format: alias=model-id):", key))
	case "s":
		m.setStatus("Syncing models from installed CLIs...")
		return m, runSyncCmd(m.cfg)
	case "d":
		if m.focusPane == paneItems && key != "" && m.itemIdx < len(items) {
			it := items[m.itemIdx]
			b := m.cfg.Brands[key]
			if it.kind == itemModel {
				var filtered []string
				for _, mdl := range b.Models {
					if mdl != it.value {
						filtered = append(filtered, mdl)
					}
				}
				b.Models = filtered
				m.setStatus(fmt.Sprintf("Removed model %s from %s", it.value, key))
			} else {
				delete(b.Aliases, it.label)
				m.setStatus(fmt.Sprintf("Removed alias %s from %s", it.label, key))
			}
			m.cfg.Brands[key] = b
			if err := config.Save(m.cfg); err != nil {
				m.setErr(err.Error())
			}
			newLen := len(m.currentBrandItems())
			if m.itemIdx >= newLen && newLen > 0 {
				m.itemIdx = newLen - 1
			}
		}
	}
	return m, nil
}

func (m Model) handleSessionsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.sessionIdx > 0 {
			m.sessionIdx--
		}
	case "down", "j":
		if m.sessionIdx < len(m.sessions)-1 {
			m.sessionIdx++
		}
	case "r":
		m.reloadSessions()
		m.setStatus("Refreshed sessions")
	case "a":
		if len(m.sessions) > 0 && m.sessionIdx < len(m.sessions) {
			sel := m.sessions[m.sessionIdx]
			if sel.Status == "exited" {
				m.setErr(fmt.Sprintf("%s has exited (cannot attach)", sel.Name))
				return m, nil
			}
			if sel.Backend == "hc" && sel.TerminalID == "" {
				m.setErr(fmt.Sprintf("%s has no hc terminal ID to attach", sel.Name))
				return m, nil
			}
			if sel.Backend != "hc" && sel.SessionID == "" {
				m.setErr(fmt.Sprintf("%s is a %s session with no session ID to resume", sel.Name, sel.Backend))
				return m, nil
			}
			exe, err := os.Executable()
			if err != nil || exe == "" {
				exe = "relay"
			}
			return m, tea.ExecProcess(exec.Command(exe, "attach", sel.Name), func(err error) tea.Msg {
				return attachDoneMsg{name: sel.Name, err: err}
			})
		}
	case "p":
		pruned, err := backend.Prune()
		if err != nil {
			m.setErr(err.Error())
		} else if len(pruned) == 0 {
			m.setStatus("No exited sessions to prune")
		} else {
			m.setStatus(fmt.Sprintf("Pruned %d exited session(s): %s", len(pruned), strings.Join(pruned, ", ")))
		}
		m.reloadSessions()
	case "x", "d":
		if len(m.sessions) > 0 && m.sessionIdx < len(m.sessions) {
			name := m.sessions[m.sessionIdx].Name
			info, err := backend.KillWithInfo(name)
			if err != nil {
				m.setErr(err.Error())
			} else {
				status := fmt.Sprintf("Killed %s", name)
				if info != nil {
					if info.Note != "" {
						status += " · " + info.Note
					} else if info.WorktreeKept {
						status += fmt.Sprintf(" · worktree kept: %s (%s)", info.WorktreeBranch, info.WorktreePath)
					} else if info.WorktreeRemoved {
						status += " · worktree removed"
					}
				}
				m.setStatus(status)
			}
			m.reloadSessions()
		}
	case "K":
		killed, err := backend.KillAll()
		if err != nil {
			m.setErr(err.Error())
		} else {
			m.setStatus(fmt.Sprintf("Killed %d session(s)", len(killed)))
		}
		m.reloadSessions()
	}
	return m, nil
}

func (m Model) View() string {
	var b strings.Builder

	// Header + Tabs
	t1 := inactiveTabStyle.Render("1  Models & Aliases")
	t2 := inactiveTabStyle.Render(fmt.Sprintf("2  Sessions (%d)", len(m.sessions)))
	if m.activeTab == tabModels {
		t1 = activeTabStyle.Render("1  Models & Aliases")
	} else {
		t2 = activeTabStyle.Render(fmt.Sprintf("2  Sessions (%d)", len(m.sessions)))
	}
	header := lipgloss.JoinHorizontal(lipgloss.Center,
		titleStyle.Render("⚡ relay"),
		"  ",
		t1,
		" ",
		t2,
	)
	b.WriteString(header + "\n\n")

	if m.activeTab == tabModels {
		b.WriteString(m.viewModels())
	} else {
		b.WriteString(m.viewSessions())
	}

	if m.inputMode != inputNone {
		b.WriteString("\n\n")
		prompt := accentStyle.Render("› ") + m.inputBuf + "█"
		b.WriteString(focusedBoxStyle.Render(m.statusMsg + "\n" + prompt))
	} else if m.statusMsg != "" {
		b.WriteString("\n")
		if m.statusErr {
			b.WriteString("  " + errStyle.Render("✗ "+m.statusMsg))
		} else {
			b.WriteString("  " + selectedRowStyle.Render("✓ "+m.statusMsg))
		}
	}

	b.WriteString("\n")
	if m.activeTab == tabModels {
		b.WriteString(helpStyle.Render("↑/↓ move · ←/→ pane · enter default · e effort · m model · a alias · d del · s sync · tab sessions · q quit"))
	} else {
		attachHint := "a attach"
		if len(m.sessions) > 0 && m.sessionIdx < len(m.sessions) {
			if m.sessions[m.sessionIdx].Backend == "hc" {
				attachHint = "a attach (detach: ctrl+q)"
			} else {
				attachHint = "a attach (exit: ctrl+d)"
			}
		}
		b.WriteString(helpStyle.Render("↑/↓ move · " + attachHint + " · x kill · p prune · K kill all · r refresh · tab models · q quit"))
	}

	return b.String()
}

func (m Model) viewModels() string {
	leftWidth := 34
	rightWidth := 56
	if m.width > 0 {
		if m.width < 96 {
			leftWidth = 28
			rightWidth = m.width - leftWidth - 7
			if rightWidth < 30 {
				rightWidth = 30
			}
		} else {
			rightWidth = m.width - leftWidth - 10
			if rightWidth > 80 {
				rightWidth = 80
			}
		}
	}

	// Keep the top header + tabs always visible even in small terminals.
	// Overhead: header(2) + status(1) + help(2) + box border/padding(4) = 9 lines.
	compact := m.height > 0 && m.height < 26
	innerHeight := 16
	if m.height > 0 {
		innerHeight = m.height - 9
		if innerHeight < 5 {
			innerHeight = 5
		}
	}

	// Left pane: brands
	var left strings.Builder
	left.WriteString(accentStyle.Render("BRANDS") + "\n")
	if !compact {
		left.WriteString("\n")
	}
	for i, key := range m.brands {
		br := m.cfg.Brands[key]
		cursor := "  "
		name := key
		if i == m.brandIdx {
			cursor = "▸ "
			name = selectedRowStyle.Render(key)
		}
		effort := ""
		if eff := m.cfg.ResolveEffort(key, br.Default, ""); eff != "" {
			effort = dimStyle.Render(" [" + eff + "]")
		}
		if compact {
			left.WriteString(fmt.Sprintf("%s%s%s\n", cursor, name, effort))
		} else {
			left.WriteString(fmt.Sprintf("%s%s%s\n", cursor, name, effort))
			left.WriteString(fmt.Sprintf("  %s\n\n", dimStyle.Render(br.Default)))
		}
	}

	// Right pane: models + aliases
	var right strings.Builder
	key := m.currentBrandKey()
	br := m.cfg.Brands[key]
	right.WriteString(accentStyle.Render(strings.ToUpper(br.DisplayName)) + "\n")
	if !compact {
		right.WriteString(dimStyle.Render("cmd: "+br.Command) + "\n")
	}

	items := m.currentBrandItems()
	activeModel := br.Default
	if m.focusPane == paneItems && m.itemIdx < len(items) {
		activeModel = items[m.itemIdx].value
	}
	if lvls := m.cfg.SupportedEfforts(key, activeModel); len(lvls) > 0 {
		right.WriteString(dimStyle.Render("efforts: "+strings.Join(lvls, " · ")) + "\n")
	} else {
		right.WriteString(dimStyle.Render("efforts: none") + "\n")
	}
	if !compact {
		right.WriteString("\n")
	}

	// Reserve lines for right-pane headers + optional ↑/↓ indicators + Models/Aliases labels.
	headerLines := 4
	if !compact {
		headerLines = 6
	}
	maxVisible := innerHeight - headerLines
	if maxVisible < 3 {
		maxVisible = 3
	}
	if maxVisible > 18 {
		maxVisible = 18
	}
	start := 0
	if m.focusPane == paneItems && m.itemIdx >= maxVisible {
		start = m.itemIdx - maxVisible + 1
	}
	end := start + maxVisible
	if end > len(items) {
		end = len(items)
	}
	if start > 0 {
		right.WriteString(dimStyle.Render(fmt.Sprintf("  ↑ %d more above\n", start)))
	}

	shownModelsHeader := false
	shownAliasesHeader := false
	for i := start; i < end; i++ {
		it := items[i]
		if it.kind == itemModel && !shownModelsHeader {
			right.WriteString(warnStyle.Render("Models") + "\n")
			shownModelsHeader = true
		}
		if it.kind == itemAlias && !shownAliasesHeader {
			if shownModelsHeader {
				right.WriteString("\n")
			}
			right.WriteString(warnStyle.Render("Aliases") + "\n")
			shownAliasesHeader = true
		}

		cursor := "  "
		if m.focusPane == paneItems && i == m.itemIdx {
			cursor = "▸ "
		}

		if it.kind == itemModel {
			mark := "○ "
			label := it.value
			if it.value == br.Default {
				mark = "● "
				label = selectedRowStyle.Render(it.value + " (default)")
			} else if m.focusPane == paneItems && i == m.itemIdx {
				label = lipgloss.NewStyle().Foreground(colorText).Bold(true).Render(it.value)
			}
			effBadge := ""
			if eff, explicit := m.cfg.HasModelEffort(key, it.value); explicit {
				effBadge = warnStyle.Render(" [" + eff + "]")
			} else if eff := m.cfg.ResolveEffort(key, it.value, ""); eff != "" {
				effBadge = dimStyle.Render(" (" + eff + ")")
			}
			right.WriteString(fmt.Sprintf("%s%s%s%s\n", cursor, mark, label, effBadge))
		} else {
			line := fmt.Sprintf("%-10s → %s", it.label, it.value)
			if m.focusPane == paneItems && i == m.itemIdx {
				line = lipgloss.NewStyle().Foreground(colorText).Bold(true).Render(line)
			} else {
				line = dimStyle.Render(line)
			}
			right.WriteString(fmt.Sprintf("%s%s\n", cursor, line))
		}
	}
	if end < len(items) {
		right.WriteString(dimStyle.Render(fmt.Sprintf("  ↓ %d more below\n", len(items)-end)))
	}

	lStyle := boxStyle.Width(leftWidth).MaxHeight(innerHeight + 4)
	rStyle := boxStyle.Width(rightWidth).MaxHeight(innerHeight + 4)
	if m.focusPane == paneBrands {
		lStyle = focusedBoxStyle.Width(leftWidth).MaxHeight(innerHeight + 4)
	} else {
		rStyle = focusedBoxStyle.Width(rightWidth).MaxHeight(innerHeight + 4)
	}

	return lipgloss.JoinHorizontal(lipgloss.Top, lStyle.Render(left.String()), " ", rStyle.Render(right.String()))
}

func (m Model) viewSessions() string {
	width := 90
	if m.width > 60 && m.width-6 < width {
		width = m.width - 6
	}

	var b strings.Builder
	b.WriteString(accentStyle.Render("ACTIVE SESSIONS") + "\n\n")
	if len(m.sessions) == 0 {
		b.WriteString(dimStyle.Render("No active relay sessions. Spawn one with `relay spawn <brand> <prompt>`."))
		return focusedBoxStyle.Width(width).Render(b.String())
	}

	for i, s := range m.sessions {
		cursor := "  "
		name := s.Name
		if i == m.sessionIdx {
			cursor = "▸ "
			name = selectedRowStyle.Render(s.Name)
		}
		statusBadge := ""
		switch s.Status {
		case "alive":
			statusBadge = selectedRowStyle.Render("● alive") + " "
		case "exited":
			statusBadge = errStyle.Render("○ exited") + " "
		}
		metaParts := []string{
			s.Brand,
			s.Model,
			s.Backend,
			fmt.Sprintf("turns:%d", s.Turns),
		}
		if stats := formatTUIStats(s); stats != "" {
			metaParts = append(metaParts, stats)
		}
		if s.WorktreeBranch != "" {
			metaParts = append(metaParts, "wt:"+s.WorktreeBranch)
		}
		meta := dimStyle.Render("[" + strings.Join(metaParts, " · ") + "]")
		b.WriteString(fmt.Sprintf("%s%s%s  %s\n", cursor, statusBadge, name, meta))
	}

	if m.sessionIdx < len(m.sessions) {
		sel := m.sessions[m.sessionIdx]
		b.WriteString("\n" + warnStyle.Render("Last output ("+sel.Name+")") + "\n")
		preview := sel.LastOutput
		if len(preview) > 600 {
			preview = preview[len(preview)-600:]
		}
		if preview == "" {
			preview = "(no captured output yet)"
		}
		b.WriteString(dimStyle.Render(preview))
	}

	return focusedBoxStyle.Width(width).Render(b.String())
}

func formatTUIDurationMs(ms int64) string {
	if ms <= 0 {
		return ""
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if ms < 60000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
	}
	d := time.Duration(ms) * time.Millisecond
	return d.Round(time.Second).String()
}

func formatTUIStats(s *state.Session) string {
	if s == nil {
		return ""
	}
	var parts []string
	if s.LastDurationMs > 0 {
		dur := formatTUIDurationMs(s.LastDurationMs)
		if s.TotalDurationMs > s.LastDurationMs {
			dur += "/" + formatTUIDurationMs(s.TotalDurationMs)
		}
		parts = append(parts, dur)
	} else if s.TotalDurationMs > 0 {
		parts = append(parts, formatTUIDurationMs(s.TotalDurationMs))
	}
	if s.InputTokens > 0 || s.OutputTokens > 0 {
		parts = append(parts, fmt.Sprintf("tok:%d/%d", s.InputTokens, s.OutputTokens))
	}
	if s.CostUSD > 0 {
		parts = append(parts, fmt.Sprintf("$%.3f", s.CostUSD))
	}
	return strings.Join(parts, " ")
}
