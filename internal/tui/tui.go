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

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
	modelsync "github.com/atakanttl/relay/internal/sync"
)

type tab int

const (
	tabModels tab = iota
	tabSessions
	tabTeams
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

type Model struct {
	cfg    *config.Config
	brands []string

	activeTab tab
	focusPane pane

	brandIdx   int
	itemIdx    int
	sessionIdx int

	sessions []*state.Session
	teams    teamTab

	inputMode          inputMode
	inputBuf           string
	confirmKillAll     bool
	confirmKillTargets []*state.Session
	syncSeq            int
	statusMsg          string
	statusErr          bool
	width              int
	height             int
}

// Run launches the interactive Bubble Tea TUI.
func Run(cfg *config.Config) error {
	m := newModel(cfg)
	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err := p.Run()
	return err
}

func newModel(cfg *config.Config) Model {
	m := Model{
		cfg:    cfg,
		brands: cfg.OrderedBrands(),
		teams:  newTeamTab(),
	}
	if st, err := state.Load(); err == nil && st != nil {
		m.sessions = st.List()
	} else if err != nil {
		m.setErr("Load sessions: " + err.Error())
	}
	return m
}

func (m Model) Init() tea.Cmd {
	// Reconcile sessions asynchronously so a slow/stalled `hc` never freezes TUI startup.
	return tea.Batch(runReconcileCmd(), m.teams.loadRunsCmd())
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

func (m *Model) clampIndices() {
	if m.brandIdx >= len(m.brands) && len(m.brands) > 0 {
		m.brandIdx = len(m.brands) - 1
	}
	if len(m.brands) == 0 {
		m.brandIdx = 0
	}
	items := m.currentBrandItems()
	if m.itemIdx >= len(items) && len(items) > 0 {
		m.itemIdx = len(items) - 1
	}
	if len(items) == 0 {
		m.itemIdx = 0
	}
	if m.sessionIdx >= len(m.sessions) && len(m.sessions) > 0 {
		m.sessionIdx = len(m.sessions) - 1
	}
	if len(m.sessions) == 0 {
		m.sessionIdx = 0
	}
}

func (m *Model) reloadSessions() error {
	sessions, err := backend.Reconcile()
	if err != nil {
		m.setErr(err.Error())
		return err
	}
	m.sessions = sessions
	m.clampIndices()
	return nil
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
	seq     int
	cfg     *config.Config
	results []modelsync.BrandResult
	saveErr error
}

type reconcileDoneMsg struct {
	sessions []*state.Session
	err      error
	announce bool
}

type attachDoneMsg struct {
	name string
	err  error
}

// runSyncCmd syncs a deep clone of cfg to avoid concurrent map read/write races with View/Update.
func runSyncCmd(cfg *config.Config, seq int) tea.Cmd {
	cloned := cfg.Clone()
	return func() tea.Msg {
		res, committed, saveErr := modelsync.All(cloned)
		return syncDoneMsg{seq: seq, cfg: committed, results: res, saveErr: saveErr}
	}
}

func runReconcileCmd() tea.Cmd {
	return func() tea.Msg {
		sessions, err := backend.Reconcile()
		return reconcileDoneMsg{sessions: sessions, err: err}
	}
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case reconcileDoneMsg:
		if msg.err != nil {
			m.setErr("Refresh failed: " + msg.err.Error())
			return m, nil
		}
		m.sessions = msg.sessions
		m.clampIndices()
		if msg.announce {
			m.setStatus("Refreshed sessions")
		}
		return m, nil

	case syncDoneMsg:
		if msg.seq != m.syncSeq {
			return m, nil
		}
		if msg.saveErr != nil {
			m.setErr("Sync save failed: " + msg.saveErr.Error())
			return m, nil
		}
		if msg.cfg != nil {
			m.cfg = msg.cfg
			m.brands = msg.cfg.OrderedBrands()
			m.clampIndices()
		}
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
		if msg.err != nil {
			m.setErr(fmt.Sprintf("Attach %s: %v", msg.name, msg.err))
		} else {
			m.setStatus(fmt.Sprintf("Returned from %s", msg.name))
		}
		if m.activeTab == tabTeams {
			return m, tea.Batch(runReconcileCmd(), m.teams.loadRunsCmd())
		}
		return m, runReconcileCmd()

	case teamRunsLoadedMsg:
		if msg.err != nil {
			if m.activeTab == tabTeams {
				m.setErr("Load team runs: " + msg.err.Error())
			}
			return m, nil
		}
		m.teams.applyLoaded(msg)
		return m, nil

	case teamTickMsg:
		if m.activeTab == tabTeams {
			return m, tea.Batch(m.teams.loadRunsCmd(), teamTickCmd())
		}
		return m, nil

	case wizardEditorDoneMsg:
		if m.teams.wizard != nil {
			if msg.err != nil {
				m.setErr("Editor: " + msg.err.Error())
			} else if msg.content != "" {
				m.teams.wizard.prompt = msg.content
				m.setStatus("Updated prompt from $EDITOR")
			}
		}
		return m, nil

	case planEditDoneMsg:
		if m.teams.planView != nil {
			if msg.err != nil {
				m.setErr("Edit plan.json: " + msg.err.Error())
			} else if err := m.teams.planView.reloadPlan(); err != nil {
				m.setErr("Reload plan.json: " + err.Error())
			} else {
				m.setStatus("Reloaded plan.json")
			}
		}
		return m, nil

	case tea.KeyMsg:
		// Clear kill-all confirmation on ANY intervening key other than 'K' (including global shortcuts).
		if msg.String() != "K" {
			m.confirmKillAll = false
			m.confirmKillTargets = nil
		}

		if m.inputMode != inputNone {
			return m.handleInputKey(msg)
		}

		if m.activeTab == tabTeams && m.teams.capturesGlobalKeys() {
			if msg.String() == "ctrl+c" {
				return m, tea.Quit
			}
			statusMsg, isErr, updatedCfg, cmd := m.teams.Update(msg, m.cfg)
			if updatedCfg != nil {
				m.cfg = updatedCfg
				m.brands = updatedCfg.OrderedBrands()
			}
			if statusMsg != "" {
				if isErr {
					m.setErr(statusMsg)
				} else {
					m.setStatus(statusMsg)
				}
			}
			return m, cmd
		}

		switch msg.String() {
		case "ctrl+c", "q":
			return m, tea.Quit
		case "t":
			cur := ""
			if m.cfg != nil {
				cur = m.cfg.Theme
			}
			nextID := nextThemeID(cur)
			nextTheme := lookupTheme(nextID)
			committed, err := config.Update(func(live *config.Config) error {
				live.Theme = nextTheme.ID
				return nil
			})
			if err != nil {
				m.setErr("Save theme: " + err.Error())
			} else {
				m.cfg = committed
				m.setStatus("Theme → " + nextTheme.Label)
			}
			return m, nil
		case "tab":
			switch m.activeTab {
			case tabModels:
				m.activeTab = tabSessions
				return m, runReconcileCmd()
			case tabSessions:
				m.activeTab = tabTeams
				return m, tea.Batch(m.teams.loadRunsCmd(), teamTickCmd())
			default:
				m.activeTab = tabModels
				return m, nil
			}
		case "1":
			m.activeTab = tabModels
			return m, nil
		case "2":
			m.activeTab = tabSessions
			return m, runReconcileCmd()
		case "3":
			m.activeTab = tabTeams
			return m, tea.Batch(m.teams.loadRunsCmd(), teamTickCmd())
		}

		if m.activeTab == tabModels {
			return m.handleModelsKey(msg)
		}
		if m.activeTab == tabTeams {
			statusMsg, isErr, updatedCfg, cmd := m.teams.Update(msg, m.cfg)
			if updatedCfg != nil {
				m.cfg = updatedCfg
				m.brands = updatedCfg.OrderedBrands()
			}
			if statusMsg != "" {
				if isErr {
					m.setErr(statusMsg)
				} else {
					m.setStatus(statusMsg)
				}
			}
			return m, cmd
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
		if mode == inputAddModel {
			committed, err := config.Update(func(live *config.Config) error {
				b := live.Brands[key]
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
				live.Brands[key] = b
				return nil
			})
			if err != nil {
				m.setErr(err.Error())
			} else {
				m.cfg = committed
				m.setStatus(fmt.Sprintf("Set %s default model → %s", key, val))
			}
		} else if mode == inputAddAlias {
			parts := strings.SplitN(val, "=", 2)
			if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
				m.setErr("Format: alias=model-id (e.g. luna=gpt-6-luna)")
				return m, nil
			}
			alias := strings.ToLower(strings.TrimSpace(parts[0]))
			target := strings.TrimSpace(parts[1])
			committed, err := config.Update(func(live *config.Config) error {
				b := live.Brands[key]
				if b.Aliases == nil {
					b.Aliases = map[string]string{}
				}
				b.Aliases[alias] = target
				live.Brands[key] = b
				return nil
			})
			if err != nil {
				m.setErr(err.Error())
			} else {
				m.cfg = committed
				m.setStatus(fmt.Sprintf("Saved alias %s:%s → %s", key, alias, target))
			}
		}
		return m, nil
	case tea.KeyBackspace:
		runes := []rune(m.inputBuf)
		if len(runes) > 0 {
			m.inputBuf = string(runes[:len(runes)-1])
		}
		return m, nil
	case tea.KeySpace:
		m.inputBuf += " "
		return m, nil
	default:
		// Append msg.Runes directly (never msg.String()) so Bubble Tea bracketed paste
		// does not wrap pasted text in "[" and "]".
		if msg.Type == tea.KeyRunes && len(msg.Runes) > 0 {
			m.inputBuf += string(msg.Runes)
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
			committed, err := config.Update(func(live *config.Config) error {
				b := live.Brands[key]
				b.Default = it.value
				live.Brands[key] = b
				return nil
			})
			if err != nil {
				m.setErr(err.Error())
			} else {
				m.cfg = committed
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
			committed, err := config.Update(func(live *config.Config) error {
				live.SetModelEffort(key, targetModel, next)
				return nil
			})
			if err != nil {
				m.setErr(err.Error())
			} else {
				m.cfg = committed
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
		m.syncSeq++
		m.setStatus("Syncing models from installed CLIs...")
		return m, runSyncCmd(m.cfg, m.syncSeq)
	case "d":
		if m.focusPane == paneItems && key != "" && m.itemIdx < len(items) {
			it := items[m.itemIdx]
			var status string
			committed, err := config.Update(func(live *config.Config) error {
				b := live.Brands[key]
				if it.kind == itemModel {
					var filtered []string
					for _, mdl := range b.Models {
						if mdl != it.value {
							filtered = append(filtered, mdl)
						}
					}
					b.Models = filtered
					if b.Default == it.value {
						if len(filtered) > 0 {
							b.Default = filtered[0]
						} else {
							b.Default = ""
						}
					}
					status = fmt.Sprintf("Removed model %s from %s", it.value, key)
				} else {
					delete(b.Aliases, it.label)
					status = fmt.Sprintf("Removed alias %s from %s", it.label, key)
				}
				live.Brands[key] = b
				return nil
			})
			if err != nil {
				m.setErr(err.Error())
			} else {
				m.cfg = committed
				m.setStatus(status)
			}
			m.clampIndices()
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
		return m, func() tea.Msg {
			sessions, err := backend.Reconcile()
			return reconcileDoneMsg{sessions: sessions, err: err, announce: true}
		}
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
			names := make([]string, 0, len(pruned))
			kept := 0
			for _, p := range pruned {
				names = append(names, p.Name)
				if p.WorktreeKept {
					kept++
				}
			}
			status := fmt.Sprintf("Pruned %d exited session(s): %s", len(pruned), strings.Join(names, ", "))
			if kept > 0 {
				status += fmt.Sprintf(" (%d worktree(s) kept)", kept)
			}
			m.setStatus(status)
		}
		return m, runReconcileCmd()
	case "x":
		if len(m.sessions) > 0 && m.sessionIdx < len(m.sessions) {
			name := m.sessions[m.sessionIdx].Name
			info, err := backend.KillWithInfo(name)
			if err != nil {
				m.setErr(err.Error())
			} else {
				status := fmt.Sprintf("Killed %s", name)
				if info != nil {
					if info.WorktreeKept {
						status += fmt.Sprintf(" · worktree kept: %s (%s)", info.WorktreeBranch, info.WorktreePath)
					} else if info.WorktreeRemoved {
						status += " · worktree removed"
					}
					if info.Note != "" {
						status += " · " + info.Note
					}
				}
				m.setStatus(status)
			}
			return m, runReconcileCmd()
		}
	case "K":
		if len(m.sessions) == 0 {
			m.setStatus("No sessions to kill")
			return m, nil
		}
		if !m.confirmKillAll {
			m.confirmKillAll = true
			m.confirmKillTargets = append([]*state.Session(nil), m.sessions...)
			m.setErr(fmt.Sprintf("Press K again to kill ALL %d displayed session(s) across all projects", len(m.confirmKillTargets)))
			return m, nil
		}
		targets := m.confirmKillTargets
		m.confirmKillAll = false
		m.confirmKillTargets = nil
		killed, err := backend.KillGenerations(targets)
		if err != nil {
			m.setErr(fmt.Sprintf("Killed %d, errors: %v", len(killed), err))
		} else {
			kept := 0
			for _, k := range killed {
				if k.WorktreeKept {
					kept++
				}
			}
			status := fmt.Sprintf("Killed %d session(s)", len(killed))
			if kept > 0 {
				status += fmt.Sprintf(" (%d worktree(s) kept)", kept)
			}
			m.setStatus(status)
		}
		return m, runReconcileCmd()
	}
	return m, nil
}

func (m Model) totalWidth() int {
	if m.width <= 0 {
		return 100
	}
	w := m.width - 2
	if w < 60 {
		w = 60
	}
	if w > 140 {
		w = 140
	}
	return w
}

func (m Model) bodyInnerHeight() int {
	// Reserve: header(2) + status(1) + footer(2) + box borders(2) = 7 lines
	if m.height <= 0 {
		return 20
	}
	h := m.height - 7
	if m.inputMode != inputNone {
		h -= 4
	}
	if h < 6 {
		h = 6
	}
	return h
}

func (m Model) styles() themeStyles {
	id := ""
	if m.cfg != nil {
		id = m.cfg.Theme
	}
	return buildStyles(lookupTheme(id))
}

func (m Model) viewHeader(totalW int, st themeStyles) string {
	liveCount := 0
	for _, s := range m.sessions {
		if s.Status != "exited" {
			liveCount++
		}
	}

	sessLabel := fmt.Sprintf("2 Sessions (%d)", len(m.sessions))
	if liveCount > 0 && liveCount != len(m.sessions) {
		sessLabel = fmt.Sprintf("2 Sessions (%d/%d)", liveCount, len(m.sessions))
	}

	teamsLabel := "3 Teams"
	if m.teams.needsAttention() {
		teamsLabel = "3 Teams •"
	}

	t1 := st.inactiveTab.Render("1 Models & Aliases")
	t2 := st.inactiveTab.Render(sessLabel)
	t3 := st.inactiveTab.Render(teamsLabel)
	switch m.activeTab {
	case tabModels:
		t1 = st.activeTab.Render("1 Models & Aliases")
	case tabSessions:
		t2 = st.activeTab.Render(sessLabel)
	case tabTeams:
		t3 = st.activeTab.Render(teamsLabel)
	}

	left := lipgloss.JoinHorizontal(lipgloss.Center,
		st.logo.Render("⚡ relay"),
		"  ",
		t1,
		" ",
		t2,
		" ",
		t3,
	)

	var badge string
	if detected, err := backend.DetectBackend("auto"); err == nil && detected == "hc" {
		badge = st.backendHC.Render("● hc")
	} else {
		badge = st.backendHL.Render("◎ headless")
	}

	gap := totalW - lipgloss.Width(left) - lipgloss.Width(badge)
	if gap < 2 {
		gap = 2
	}
	topLine := left + strings.Repeat(" ", gap) + badge
	rule := st.muted.Render(strings.Repeat("─", totalW))
	return topLine + "\n" + rule
}

func (m Model) View() string {
	totalW := m.totalWidth()
	st := m.styles()
	var b strings.Builder

	b.WriteString(m.viewHeader(totalW, st) + "\n")

	if m.activeTab == tabModels {
		b.WriteString(m.viewModels(totalW, st))
	} else if m.activeTab == tabTeams {
		b.WriteString(m.teams.View(totalW, m.bodyInnerHeight(), st))
	} else {
		b.WriteString(m.viewSessions(totalW, st))
	}

	// Input dialog or status toast
	if m.inputMode != inputNone {
		b.WriteString("\n")
		prompt := st.accent.Render("› ") + lipgloss.NewStyle().Foreground(st.theme.Text).Bold(true).Render(m.inputBuf) + st.warn.Render("█")
		hint := st.muted.Render("enter save · esc cancel")
		b.WriteString(st.focusedBox.Width(totalW - 2).Render(st.warn.Render(m.statusMsg) + "  " + hint + "\n" + prompt))
	} else if m.statusMsg != "" {
		b.WriteString("\n")
		if m.statusErr {
			b.WriteString(" " + st.err.Render("✗ "+m.statusMsg))
		} else {
			b.WriteString(" " + st.selectedRow.Render("✓ "+m.statusMsg))
		}
	}

	// Styled keycap footer
	b.WriteString("\n")
	if m.activeTab == tabModels {
		hints := []string{
			st.renderKeyHint("↑↓", "move"),
			st.renderKeyHint("←→", "pane"),
			st.renderKeyHint("↵", "default"),
			st.renderKeyHint("e", "effort"),
			st.renderKeyHint("m", "model"),
			st.renderKeyHint("a", "alias"),
			st.renderKeyHint("d", "del"),
			st.renderKeyHint("s", "sync"),
			st.renderKeyHint("t", "theme"),
			st.renderKeyHint("tab", "sessions"),
			st.renderKeyHint("q", "quit"),
		}
		b.WriteString(" " + strings.Join(hints, "  "))
	} else if m.activeTab == tabTeams {
		if !m.teams.capturesGlobalKeys() {
			b.WriteString(" " + strings.Join(m.teams.footerHints(st), "  "))
		}
	} else {
		attachDesc := "attach"
		if len(m.sessions) > 0 && m.sessionIdx < len(m.sessions) {
			if m.sessions[m.sessionIdx].Backend == "hc" {
				attachDesc = "attach (ctrl+q detach)"
			} else {
				attachDesc = "attach (ctrl+d exit)"
			}
		}
		hints := []string{
			st.renderKeyHint("↑↓", "move"),
			st.renderKeyHint("a", attachDesc),
			st.renderKeyHint("x", "kill"),
			st.renderKeyHint("p", "prune"),
			st.renderKeyHint("K", "kill all"),
			st.renderKeyHint("r", "refresh"),
			st.renderKeyHint("t", "theme"),
			st.renderKeyHint("tab", "models"),
			st.renderKeyHint("q", "quit"),
		}
		b.WriteString(" " + strings.Join(hints, "  "))
	}

	return b.String()
}

func truncateText(s string, max int) string {
	if max <= 3 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-1]) + "…"
}

func (m Model) viewModels(totalW int, st themeStyles) string {
	leftWidth := 40
	if totalW < 90 {
		leftWidth = 30
	} else if totalW >= 115 {
		leftWidth = 44
	}
	rightWidth := totalW - leftWidth - 5 // borders(4) + gap(1)
	if rightWidth < 34 {
		rightWidth = 34
	}

	innerH := m.bodyInnerHeight()
	compact := innerH < 17

	// Left pane: agents
	var left strings.Builder
	leftTitle := st.section.Render("AGENTS")
	if m.focusPane == paneBrands {
		leftTitle = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("● AGENTS")
	}
	left.WriteString(leftTitle + "\n")
	if !compact {
		left.WriteString(st.muted.Render(strings.Repeat("─", leftWidth-4)) + "\n")
	}

	maxModelLen := leftWidth - 7
	for i, key := range m.brands {
		br := m.cfg.Brands[key]
		icon, col := st.brandAccent(key)
		iconStyled := lipgloss.NewStyle().Foreground(col).Bold(true).Render(icon)

		eff := m.cfg.ResolveEffort(key, br.Default, "")
		effStr := ""
		if eff != "" {
			effStr = " " + st.warn.Render("["+eff+"]")
		}

		isSel := i == m.brandIdx
		cursor := "  "
		nameStr := lipgloss.NewStyle().Foreground(st.theme.Text).Render(key)
		if isSel {
			cursor = lipgloss.NewStyle().Foreground(col).Bold(true).Render("▸ ")
			nameStr = lipgloss.NewStyle().Foreground(col).Bold(true).Render(key)
		}

		line1 := fmt.Sprintf("%s%s %s%s", cursor, iconStyled, nameStr, effStr)
		if isSel && m.focusPane == paneBrands {
			line1 = st.activeRowBg.Width(leftWidth - 4).Render(line1)
		}
		left.WriteString(line1 + "\n")

		if !compact {
			defModel := truncateText(br.Default, maxModelLen)
			left.WriteString("    " + st.dim.Render(defModel) + "\n")
			if i < len(m.brands)-1 {
				left.WriteString("\n")
			}
		}
	}

	// Right pane: models + aliases
	var right strings.Builder
	key := m.currentBrandKey()
	br := m.cfg.Brands[key]
	icon, col := st.brandAccent(key)
	items := m.currentBrandItems()

	activeModel := br.Default
	if m.focusPane == paneItems && m.itemIdx < len(items) {
		activeModel = items[m.itemIdx].value
	}

	brandTitle := lipgloss.NewStyle().Foreground(col).Bold(true).Render(icon + " " + br.DisplayName)
	posBadge := st.muted.Render(fmt.Sprintf("%d models · %d aliases", len(br.Models), len(br.Aliases)))
	if m.focusPane == paneItems && len(items) > 0 {
		posBadge = st.muted.Render(fmt.Sprintf("%d/%d", m.itemIdx+1, len(items)))
	}
	rightInnerW := rightWidth - 4
	titleGap := rightInnerW - lipgloss.Width(brandTitle) - lipgloss.Width(posBadge)
	if titleGap < 2 {
		titleGap = 2
	}
	right.WriteString(brandTitle + strings.Repeat(" ", titleGap) + posBadge + "\n")

	// Effort pill bar for the highlighted/default model
	lvls := m.cfg.SupportedEfforts(key, activeModel)
	curEff := m.cfg.ResolveEffort(key, activeModel, "")
	if len(lvls) > 0 {
		var pills []string
		for _, lv := range lvls {
			if lv == curEff {
				pills = append(pills, st.effortActivePill.Render(lv))
			} else {
				pills = append(pills, st.effortIdlePill.Render(lv))
			}
		}
		right.WriteString(st.dim.Render("effort ") + strings.Join(pills, " ") + "\n")
	} else {
		right.WriteString(st.dim.Render("effort ") + st.muted.Render("not supported for "+truncateText(activeModel, 24)) + "\n")
	}
	right.WriteString(st.muted.Render(strings.Repeat("─", rightInnerW)) + "\n")

	headerLines := 8
	maxVisible := innerH - headerLines
	if maxVisible < 3 {
		maxVisible = 3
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
		right.WriteString(st.muted.Render(fmt.Sprintf("  ▲ %d more above", start)) + "\n")
	}

	shownModelsHeader := false
	shownAliasesHeader := false
	for i := start; i < end; i++ {
		it := items[i]
		if it.kind == itemModel && !shownModelsHeader {
			right.WriteString(st.section.Render("Models") + "\n")
			shownModelsHeader = true
		}
		if it.kind == itemAlias && !shownAliasesHeader {
			if shownModelsHeader {
				right.WriteString("\n")
			}
			right.WriteString(st.section.Render("Aliases") + "\n")
			shownAliasesHeader = true
		}

		isFocusedItem := m.focusPane == paneItems && i == m.itemIdx
		cursor := "  "
		if isFocusedItem {
			cursor = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("▸ ")
		}

		var row string
		if it.kind == itemModel {
			mark := st.muted.Render("○ ")
			label := lipgloss.NewStyle().Foreground(st.theme.Text).Render(it.value)
			if it.value == br.Default {
				mark = st.alivePill.Render("● ")
				label = st.selectedRow.Render(it.value) + " " + lipgloss.NewStyle().Foreground(st.theme.Green).Render("default")
			}
			effBadge := ""
			if eff, explicit := m.cfg.HasModelEffort(key, it.value); explicit {
				effBadge = " " + st.warn.Render("["+eff+"]")
			} else if eff := m.cfg.ResolveEffort(key, it.value, ""); eff != "" {
				effBadge = " " + st.dim.Render("("+eff+")")
			}
			row = cursor + mark + label + effBadge
		} else {
			aliasName := lipgloss.NewStyle().Foreground(st.theme.Sky).Bold(isFocusedItem).Render(fmt.Sprintf("%-10s", it.label))
			arrow := st.muted.Render(" → ")
			target := st.dim.Render(truncateText(it.value, rightInnerW-18))
			if isFocusedItem {
				target = lipgloss.NewStyle().Foreground(st.theme.Text).Bold(true).Render(truncateText(it.value, rightInnerW-18))
			}
			row = cursor + aliasName + arrow + target
		}

		if isFocusedItem {
			row = st.activeRowBg.Width(rightInnerW).Render(row)
		}
		right.WriteString(row + "\n")
	}
	if end < len(items) {
		right.WriteString(st.muted.Render(fmt.Sprintf("  ▼ %d more below", len(items)-end)) + "\n")
	}

	lStyle := st.box.Width(leftWidth).Height(innerH).MaxHeight(innerH + 2)
	rStyle := st.box.Width(rightWidth).Height(innerH).MaxHeight(innerH + 2)
	if m.focusPane == paneBrands {
		lStyle = st.focusedBox.Width(leftWidth).Height(innerH).MaxHeight(innerH + 2)
	} else {
		rStyle = st.focusedBox.Width(rightWidth).Height(innerH).MaxHeight(innerH + 2)
	}

	return lipgloss.JoinHorizontal(lipgloss.Top, lStyle.Render(left.String()), " ", rStyle.Render(right.String()))
}

func (m Model) viewSessions(totalW int, st themeStyles) string {
	innerH := m.bodyInnerHeight()

	if len(m.sessions) == 0 {
		var empty strings.Builder
		empty.WriteString(st.section.Render("ACTIVE SESSIONS") + "\n")
		empty.WriteString(st.muted.Render(strings.Repeat("─", totalW-6)) + "\n\n")
		empty.WriteString(st.dim.Render("  No active relay sessions.") + "\n\n")
		empty.WriteString("  " + st.muted.Render("Spawn one with: ") + st.accent.Render("relay spawn pi -m opus \"Review this repo\""))
		return st.focusedBox.Width(totalW - 2).Height(innerH).MaxHeight(innerH + 2).Render(empty.String())
	}

	if totalW >= 94 {
		leftW := totalW*46/100 - 2
		if leftW < 40 {
			leftW = 40
		}
		rightW := totalW - leftW - 5
		if rightW < 36 {
			rightW = 36
		}

		leftPane := m.renderSessionList(leftW, innerH, st)
		rightPane := m.renderSessionDetail(rightW, innerH, st)
		return lipgloss.JoinHorizontal(
			lipgloss.Top,
			st.focusedBox.Width(leftW).Height(innerH).MaxHeight(innerH+2).Render(leftPane),
			" ",
			st.box.Width(rightW).Height(innerH).MaxHeight(innerH+2).Render(rightPane),
		)
	}

	var b strings.Builder
	b.WriteString(m.renderSessionList(totalW-2, innerH/2+2, st))
	b.WriteString("\n")
	b.WriteString(m.renderSessionDetail(totalW-2, innerH/2-1, st))
	return st.focusedBox.Width(totalW - 2).Height(innerH).MaxHeight(innerH + 2).Render(b.String())
}

func (m Model) renderSessionList(paneW, innerH int, st themeStyles) string {
	innerW := paneW - 4
	if innerW < 24 {
		innerW = 24
	}
	var b strings.Builder
	b.WriteString(st.section.Render(fmt.Sprintf("SESSIONS (%d)", len(m.sessions))) + "\n")
	b.WriteString(st.muted.Render(strings.Repeat("─", innerW)) + "\n")

	maxRows := (innerH - 3) / 2
	if maxRows < 2 {
		maxRows = 2
	}
	start := 0
	if m.sessionIdx >= maxRows {
		start = m.sessionIdx - maxRows + 1
	}
	end := start + maxRows
	if end > len(m.sessions) {
		end = len(m.sessions)
	}

	for i := start; i < end; i++ {
		s := m.sessions[i]
		isSel := i == m.sessionIdx
		icon, col := st.brandAccent(s.Brand)

		cursor := "  "
		displayName := truncateText(s.Name, innerW-22)
		nameStr := lipgloss.NewStyle().Foreground(st.theme.Text).Bold(true).Render(displayName)
		if isSel {
			cursor = lipgloss.NewStyle().Foreground(st.theme.Mauve).Bold(true).Render("▸ ")
			nameStr = st.selectedRow.Render(displayName)
		}

		statusBadge := st.alivePill.Render("● alive")
		if s.Status == "exited" {
			statusBadge = st.exitedPill.Render("○ exited")
		}

		brandBadge := lipgloss.NewStyle().Foreground(col).Render(icon + " " + s.Brand)
		row1 := fmt.Sprintf("%s%s  %s  %s", cursor, statusBadge, nameStr, brandBadge)
		if isSel {
			row1 = st.activeRowBg.Width(innerW).Render(row1)
		}
		b.WriteString(row1 + "\n")

		metaParts := []string{
			truncateText(s.Model, 24),
			s.Backend,
			fmt.Sprintf("t:%d", s.Turns),
		}
		if stats := formatTUIStats(s); stats != "" {
			metaParts = append(metaParts, stats)
		}
		if s.WorktreeBranch != "" {
			metaParts = append(metaParts, "wt:"+s.WorktreeBranch)
		}
		metaLine := truncateText(strings.Join(metaParts, " · "), innerW-4)
		b.WriteString("    " + st.dim.Render(metaLine) + "\n")
	}

	if end < len(m.sessions) {
		b.WriteString(st.muted.Render(fmt.Sprintf("  ▼ %d more below", len(m.sessions)-end)))
	}
	return b.String()
}

func (m Model) renderSessionDetail(paneW, innerH int, st themeStyles) string {
	if m.sessionIdx < 0 || m.sessionIdx >= len(m.sessions) {
		return ""
	}
	s := m.sessions[m.sessionIdx]
	innerW := paneW - 4
	if innerW < 24 {
		innerW = 24
	}

	icon, col := st.brandAccent(s.Brand)
	var b strings.Builder
	b.WriteString(lipgloss.NewStyle().Foreground(col).Bold(true).Render(icon+" "+s.Name) + "\n")
	b.WriteString(st.muted.Render(strings.Repeat("─", innerW)) + "\n")

	kv := func(k, v string) {
		b.WriteString(st.muted.Render(fmt.Sprintf("%-9s ", k)) + v + "\n")
	}

	modelText := lipgloss.NewStyle().Foreground(st.theme.Text).Render(s.Brand + "/" + s.Model)
	if s.Effort != "" {
		modelText += " " + st.warn.Render("["+s.Effort+"]")
	}
	kv("model", modelText)

	backendText := st.accent.Render(s.Backend)
	if s.Backend == "hc" && s.TerminalID != "" {
		backendText += " " + st.dim.Render("("+s.TerminalID+")")
	}
	kv("backend", backendText)

	turnText := fmt.Sprintf("%d", s.Turns)
	if stats := formatTUIStats(s); stats != "" {
		turnText += "  " + st.dim.Render(stats)
	}
	if idle := formatTUIIdleAge(s); idle != "" {
		turnText += "  " + st.muted.Render("idle:"+idle)
	}
	kv("turns", lipgloss.NewStyle().Foreground(st.theme.Text).Render(turnText))

	if s.WorktreeBranch != "" {
		kv("worktree", st.wtBadge.Render("wt:"+s.WorktreeBranch))
	}
	if s.CWD != "" {
		kv("cwd", st.dim.Render(truncateText(s.CWD, innerW-12)))
	}

	b.WriteString("\n" + st.section.Render("Last Output") + "\n")
	preview := strings.TrimSpace(backend.SanitizeDisplayText(s.LastOutput))
	if preview == "" {
		preview = "(no captured output yet)"
	}

	maxPreviewLines := innerH - 10
	if maxPreviewLines < 3 {
		maxPreviewLines = 3
	}
	wrapped := lipgloss.NewStyle().Width(innerW).Foreground(st.theme.Subtext).Render(preview)
	lines := strings.Split(wrapped, "\n")
	if len(lines) > maxPreviewLines {
		lines = lines[:maxPreviewLines-1]
		lines = append(lines, st.muted.Render("… (run `relay read "+s.Name+"` for full output)"))
	}
	b.WriteString(strings.Join(lines, "\n"))
	return b.String()
}

func formatTUIIdleAge(s *state.Session) string {
	if s == nil {
		return ""
	}
	ref := s.LastTurnAt
	if ref.IsZero() {
		ref = s.CreatedAt
	}
	if ref.IsZero() {
		return ""
	}
	d := time.Since(ref)
	if d < time.Minute {
		return ""
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh", int(d.Hours()))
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
