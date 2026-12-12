package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

func TestViewSessionsStatusStatsAndWorktree(t *testing.T) {
	m := Model{
		cfg:       config.DefaultConfig(),
		activeTab: tabSessions,
		sessions: []*state.Session{
			{
				Name:           "pi-1234",
				Brand:          "pi",
				Model:          "claude-sonnet-5-5",
				Backend:        "hc",
				Status:         "alive",
				TerminalID:     "t1",
				Turns:          2,
				LastDurationMs: 1400,
				InputTokens:    500,
				OutputTokens:   120,
				CostUSD:        0.012,
				WorktreeBranch: "relay/pi-1234",
			},
			{
				Name:    "codex-5678",
				Brand:   "codex",
				Model:   "gpt-6.2-sol",
				Backend: "headless",
				Status:  "exited",
				Turns:   1,
			},
		},
	}

	view := m.View()
	for _, want := range []string{
		"alive",
		"exited",
		"1.4s",
		"tok:500/120",
		"$0.012",
		"wt:relay/pi-1234",
		"attach",
		"prune",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("expected view to contain %q\nview:\n%s", want, view)
		}
	}
}

func TestHandleSessionsKeyAttachGuards(t *testing.T) {
	m := Model{
		cfg:       config.DefaultConfig(),
		activeTab: tabSessions,
		sessions: []*state.Session{
			{
				Name:    "hl-1",
				Backend: "headless",
				Status:  "alive",
			},
			{
				Name:       "hc-dead",
				Backend:    "hc",
				TerminalID: "t99",
				Status:     "exited",
			},
			{
				Name:      "hl-resumable",
				Backend:   "headless",
				SessionID: "sess-123",
				Status:    "alive",
			},
		},
	}

	// Headless session without SessionID -> clear error message
	next, cmd := m.handleSessionsKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	if cmd != nil {
		t.Fatal("expected nil cmd when attaching to headless session without session ID")
	}
	nm := next.(Model)
	if !nm.statusErr || !strings.Contains(nm.statusMsg, "headless") {
		t.Fatalf("expected headless attach error, got err=%v msg=%q", nm.statusErr, nm.statusMsg)
	}

	// Exited hc session -> clear error message
	nm.sessionIdx = 1
	next2, cmd2 := nm.handleSessionsKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	if cmd2 != nil {
		t.Fatal("expected nil cmd when attaching to exited session")
	}
	nm2 := next2.(Model)
	if !nm2.statusErr || !strings.Contains(nm2.statusMsg, "exited") {
		t.Fatalf("expected exited attach error, got err=%v msg=%q", nm2.statusErr, nm2.statusMsg)
	}

	// Headless session WITH SessionID -> returns exec command to resume interactively
	nm2.sessionIdx = 2
	_, cmd3 := nm2.handleSessionsKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	if cmd3 == nil {
		t.Fatal("expected non-nil exec cmd when attaching to resumable headless session")
	}
}

func TestTUIInputBracketedPasteAndKillAllReset(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("XDG_STATE_HOME", home)

	// 1. Bracketed paste must NOT wrap pasted alias in "[" and "]".
	m := Model{
		cfg:       config.DefaultConfig(),
		brands:    config.DefaultConfig().OrderedBrands(),
		activeTab: tabModels,
		inputMode: inputAddAlias,
	}
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("review=myid"), Paste: true})
	nm := next.(Model)
	if nm.inputBuf != "review=myid" {
		t.Fatalf("paste corrupted inputBuf: got %q, want %q", nm.inputBuf, "review=myid")
	}
	next2, _ := nm.Update(tea.KeyMsg{Type: tea.KeyEnter})
	nm2 := next2.(Model)
	if got := nm2.cfg.Brands[nm2.currentBrandKey()].Aliases["review"]; got != "myid" {
		t.Fatalf("saved alias = %q, want %q", got, "myid")
	}

	// 2. Kill-all confirmation MUST cancel when switching tabs (2 K 1 2 K must NOT kill on second K).
	sm := Model{
		cfg:       config.DefaultConfig(),
		brands:    config.DefaultConfig().OrderedBrands(),
		activeTab: tabSessions,
		sessions:  []*state.Session{{Name: "keep-me", Backend: "headless", Status: "alive"}},
	}
	s1, _ := sm.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'K'}})
	if !s1.(Model).confirmKillAll {
		t.Fatalf("expected confirmKillAll=true after first K")
	}
	s2, _ := s1.(Model).Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	if s2.(Model).confirmKillAll {
		t.Fatalf("expected confirmKillAll to reset on tab switch")
	}

	// 3. Pressing 't' cycles themes (including light themes) and persists to config.
	t1, _ := s2.(Model).Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'t'}})
	tm1 := t1.(Model)
	if tm1.cfg.Theme != "catppuccin-latte" {
		t.Fatalf("expected catppuccin-latte after first t, got %q", tm1.cfg.Theme)
	}
	reloaded, err := config.Load()
	if err != nil || reloaded.Theme != "catppuccin-latte" {
		t.Fatalf("expected persisted theme catppuccin-latte, got %q (err=%v)", reloaded.Theme, err)
	}
}
