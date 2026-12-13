package tui

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/atakanttl/relay/internal/config"
)

func fakeSaveFn(cfg *config.Config, calls *int) func(func(*config.Config) error) (*config.Config, error) {
	return func(fn func(*config.Config) error) (*config.Config, error) {
		*calls++
		cloned := cfg.Clone()
		if err := fn(cloned); err != nil {
			return nil, err
		}
		*cfg = *cloned
		return cloned, nil
	}
}

func TestPresetsEditorListAddEditDefaultDelete(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Team = config.TeamConfig{
		Default: "small",
		Presets: map[string]config.TeamPreset{
			"small": {
				Lead:    config.StringList{"pi:neon"},
				Workers: config.StringList{"pi:hydrogen"},
			},
		},
		Roster: []string{"pi:hydrogen", "codex:luna"},
	}

	var saveCalls int
	ed := newPresetsEditor(cfg, nil, fakeSaveFn(cfg, &saveCalls))

	st := buildStyles(lookupTheme("catppuccin-mocha"))
	view := ed.View(110, 24, st)
	for _, want := range []string{"PRESETS", "ROSTER (all)", "small", "★ default", "pi:neon", "pi:hydrogen", "codex:luna"} {
		if !strings.Contains(view, want) {
			t.Fatalf("expected view to contain %q\nview:\n%s", want, view)
		}
	}

	// Add preset "fast"
	ed.Update(testKeyRunes("a"))
	ed.Update(testKeyRunes("fast"))
	closed, msg, isErr := ed.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if closed || isErr {
		t.Fatalf("unexpected result creating preset: closed=%v isErr=%v msg=%q", closed, isErr, msg)
	}
	if _, ok := cfg.Team.Presets["fast"]; !ok {
		t.Fatal("expected preset 'fast' to be saved")
	}

	// "fast" is now selected (index 0 since "fast" < "small"). Edit lead via '1'.
	ed.Update(testKeyRunes("1"))
	if ed.picker == nil {
		t.Fatal("expected modelPicker to open for lead")
	}
	ed.Update(testKeyRunes("agy:neon"))
	_, msg, isErr = ed.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if isErr {
		t.Fatalf("unexpected error updating lead: %q", msg)
	}
	if got := []string(cfg.Team.Presets["fast"].Lead); !slices.Equal(got, []string{"agy:neon"}) {
		t.Fatalf("fast.Lead = %v, want [agy:neon]", got)
	}

	// Edit workers via '2' (multi-select)
	ed.Update(testKeyRunes("2"))
	if ed.picker == nil || !ed.picker.multi {
		t.Fatal("expected multi-select modelPicker for workers")
	}
	ed.Update(testKeyRunes("a")) // toggle 'all'
	_, msg, isErr = ed.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if isErr {
		t.Fatalf("unexpected error updating workers: %q", msg)
	}
	if got := []string(cfg.Team.Presets["fast"].Workers); !slices.Equal(got, []string{"all"}) {
		t.Fatalf("fast.Workers = %v, want [all]", got)
	}

	// Set "fast" as default with 'd'
	_, msg, isErr = ed.Update(testKeyRunes("d"))
	if isErr || cfg.Team.Default != "fast" {
		t.Fatalf("expected default preset 'fast', got %q (err=%v msg=%q)", cfg.Team.Default, isErr, msg)
	}

	// Delete "fast": first cancel with 'n', then confirm with 'y'
	ed.Update(testKeyRunes("x"))
	if ed.confirmDelete != "fast" {
		t.Fatalf("expected confirmDelete='fast', got %q", ed.confirmDelete)
	}
	ed.Update(testKeyRunes("n"))
	if _, ok := cfg.Team.Presets["fast"]; !ok {
		t.Fatal("expected 'fast' to remain after canceling delete")
	}

	ed.Update(testKeyRunes("x"))
	_, msg, isErr = ed.Update(testKeyRunes("y"))
	if isErr {
		t.Fatalf("unexpected error deleting preset: %q", msg)
	}
	if _, ok := cfg.Team.Presets["fast"]; ok {
		t.Fatal("expected 'fast' to be deleted")
	}
	if cfg.Team.Default != "" {
		t.Fatalf("expected Team.Default cleared when deleting default preset, got %q", cfg.Team.Default)
	}
	if saveCalls == 0 {
		t.Fatal("expected fakeSaveFn to be called")
	}
}

func TestPresetsEditorRosterAddReorderRemoveAndClose(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Team.Roster = []string{"pi:hydrogen", "codex:luna"}

	var saveCalls int
	ed := newPresetsEditor(cfg, nil, fakeSaveFn(cfg, &saveCalls))

	// Switch to Roster pane with tab
	ed.Update(tea.KeyMsg{Type: tea.KeyTab})
	if ed.pane != paneRoster {
		t.Fatalf("expected paneRoster after tab, got %v", ed.pane)
	}

	// Add opencode:glm via 'a'
	ed.Update(testKeyRunes("a"))
	if ed.picker == nil {
		t.Fatal("expected modelPicker when pressing 'a' in roster")
	}
	ed.Update(testKeyRunes("opencode:glm"))
	_, msg, isErr := ed.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if isErr {
		t.Fatalf("unexpected error adding to roster: %q", msg)
	}
	if !slices.Equal(cfg.Team.Roster, []string{"pi:hydrogen", "codex:luna", "opencode:glm"}) {
		t.Fatalf("roster after add = %v", cfg.Team.Roster)
	}

	// Reorder: move index 0 down with 'J', then index 2 up with 'K'
	ed.Update(testKeyRunes("J"))
	if !slices.Equal(cfg.Team.Roster, []string{"codex:luna", "pi:hydrogen", "opencode:glm"}) {
		t.Fatalf("roster after J = %v", cfg.Team.Roster)
	}
	ed.Update(testKeyRunes("j")) // move cursor to index 2
	ed.Update(testKeyRunes("K"))
	if !slices.Equal(cfg.Team.Roster, []string{"codex:luna", "opencode:glm", "pi:hydrogen"}) {
		t.Fatalf("roster after K = %v", cfg.Team.Roster)
	}

	// Remove selected item ('opencode:glm' at index 1) with 'x'
	_, msg, isErr = ed.Update(testKeyRunes("x"))
	if isErr {
		t.Fatalf("unexpected error removing from roster: %q", msg)
	}
	if !slices.Equal(cfg.Team.Roster, []string{"codex:luna", "pi:hydrogen"}) {
		t.Fatalf("roster after remove = %v", cfg.Team.Roster)
	}

	// Switch back to presets pane with 'h', then close with 'q'
	ed.Update(testKeyRunes("h"))
	if ed.pane != panePresets {
		t.Fatalf("expected panePresets after 'h', got %v", ed.pane)
	}
	closed, _, _ := ed.Update(testKeyRunes("q"))
	if !closed {
		t.Fatal("expected editor to close on 'q'")
	}
}
