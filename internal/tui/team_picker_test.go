package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/team"
)

func testKeyRunes(s string) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func TestModelPickerFilteringAndSingleSelect(t *testing.T) {
	cfg := config.DefaultConfig()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.Local)
	p := newModelPicker(cfg, `pick model for task "claude"`, false, nil, nil, now)

	if len(p.items) == 0 {
		t.Fatal("expected picker items from default config")
	}

	// Type "hy" to filter to hydrogen models
	p.Update(testKeyRunes("h"))
	p.Update(testKeyRunes("y"))
	if p.filter != "hy" {
		t.Fatalf("filter = %q, want %q", p.filter, "hy")
	}

	idxs := p.filteredIndices()
	if len(idxs) == 0 {
		t.Fatal("expected matches for 'hy'")
	}
	for _, idx := range idxs {
		it := p.items[idx]
		if !strings.Contains(strings.ToLower(it.Alias+it.Model), "hy") {
			t.Fatalf("unexpected filtered item: %+v", it)
		}
	}

	// Backspace removes 'y'
	p.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	if p.filter != "h" {
		t.Fatalf("filter after backspace = %q, want %q", p.filter, "h")
	}

	// Filter to "agy:neon"
	p.filter = ""
	p.Update(testKeyRunes("agy:neon"))
	idxs = p.filteredIndices()
	if len(idxs) != 1 || p.items[idxs[0]].Spec != "agy:neon" {
		t.Fatalf("expected single match agy:neon, got %d", len(idxs))
	}

	// Enter selects
	finished, canceled := p.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !finished || canceled {
		t.Fatalf("expected finished=true, canceled=false; got (%v, %v)", finished, canceled)
	}
	if got := p.Chosen(); !slices.Equal(got, []string{"agy:neon"}) {
		t.Fatalf("Chosen() = %v, want [agy:neon]", got)
	}
}

func TestModelPickerCancel(t *testing.T) {
	cfg := config.DefaultConfig()
	p := newModelPicker(cfg, "pick lead", false, nil, nil, time.Now())

	finished, canceled := p.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if !finished || !canceled {
		t.Fatalf("expected finished=true, canceled=true; got (%v, %v)", finished, canceled)
	}
	if len(p.Chosen()) != 0 {
		t.Fatalf("expected empty Chosen() on cancel, got %v", p.Chosen())
	}
}

func TestModelPickerHeldConfirmation(t *testing.T) {
	cfg := config.DefaultConfig()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.Local)
	holds := map[string]team.Hold{
		"chatgpt": {
			PlanKey: "chatgpt",
			Until:   now.Add(4*time.Hour + 40*time.Minute), // 18:40
		},
		"claude": {
			PlanKey: "claude",
			Until:   now.Add(-5 * time.Minute), // expired
		},
	}

	p := newModelPicker(cfg, `pick model for task "claude"`, false, nil, holds, now)

	// Verify expired hold is not marked held
	for _, it := range p.items {
		if it.PlanKey == "claude" && it.Held {
			t.Fatalf("expired hold for claude should not be marked held: %+v", it)
		}
	}

	// Filter to codex:luna (on chatgpt plan)
	p.Update(testKeyRunes("codex:luna"))
	st := buildStyles(lookupTheme("catppuccin-mocha"))
	view := p.View(100, 20, st)
	if !strings.Contains(view, "⏸ until 18:40") {
		t.Fatalf("expected held indicator in view:\n%s", view)
	}

	// Enter triggers confirmation, does not finish yet
	finished, canceled := p.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if finished || canceled || p.confirmHeld == nil {
		t.Fatalf("expected confirmHeld prompt, got finished=%v canceled=%v confirmHeld=%v", finished, canceled, p.confirmHeld)
	}
	confirmView := p.View(100, 20, st)
	if !strings.Contains(confirmView, "Plan chatgpt is held until 18:40. Pick anyway? (y/n)") {
		t.Fatalf("expected hold confirmation prompt in view:\n%s", confirmView)
	}

	// 'n' dismisses confirmation
	finished, _ = p.Update(testKeyRunes("n"))
	if finished || p.confirmHeld != nil {
		t.Fatalf("expected confirmation dismissed on 'n'")
	}

	// Enter again, then 'y' accepts
	p.Update(tea.KeyMsg{Type: tea.KeyEnter})
	finished, canceled = p.Update(testKeyRunes("y"))
	if !finished || canceled {
		t.Fatalf("expected finished=true, canceled=false after 'y'; got (%v, %v)", finished, canceled)
	}
	if got := p.Chosen(); !slices.Equal(got, []string{"codex:luna"}) {
		t.Fatalf("Chosen() = %v, want [codex:luna]", got)
	}
}

func TestModelPickerMultiSelectAllAndReorder(t *testing.T) {
	cfg := config.DefaultConfig()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.Local)
	p := newModelPicker(cfg, "pick workers", true, []string{"pi:hydrogen"}, nil, now)

	// Toggle 'a' for all when filter is empty
	p.Update(testKeyRunes("a"))
	if !p.allSelected {
		t.Fatal("expected allSelected=true after pressing 'a'")
	}

	// Filter to codex:luna and toggle it on
	p.Update(testKeyRunes("codex:luna"))
	p.Update(tea.KeyMsg{Type: tea.KeySpace})
	if !slices.Equal(p.selected, []string{"pi:hydrogen", "codex:luna"}) {
		t.Fatalf("selected = %v, want [pi:hydrogen codex:luna]", p.selected)
	}

	// Move codex:luna up using ctrl+k
	p.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	if !slices.Equal(p.selected, []string{"codex:luna", "pi:hydrogen"}) {
		t.Fatalf("selected after ctrl+k = %v, want [codex:luna pi:hydrogen]", p.selected)
	}

	// Clear filter, move cursor to codex:luna, and reorder down with 'J'
	p.filter = ""
	for i, it := range p.items {
		if it.Spec == "codex:luna" {
			p.cursor = i
			break
		}
	}
	p.Update(testKeyRunes("J"))
	if !slices.Equal(p.selected, []string{"pi:hydrogen", "codex:luna"}) {
		t.Fatalf("selected after J = %v, want [pi:hydrogen codex:luna]", p.selected)
	}

	// Toggle 'pi:hydrogen' off with space
	for i, it := range p.items {
		if it.Spec == "pi:hydrogen" {
			p.cursor = i
			break
		}
	}
	p.Update(tea.KeyMsg{Type: tea.KeySpace})
	if !slices.Equal(p.selected, []string{"codex:luna"}) {
		t.Fatalf("selected after untoggle = %v, want [codex:luna]", p.selected)
	}

	// Confirm with enter
	finished, canceled := p.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !finished || canceled {
		t.Fatalf("expected finished=true, canceled=false; got (%v, %v)", finished, canceled)
	}
	if got := p.Chosen(); !slices.Equal(got, []string{"all", "codex:luna"}) {
		t.Fatalf("Chosen() = %v, want [all codex:luna]", got)
	}

	st := buildStyles(lookupTheme("tokyo-night"))
	view := p.View(100, 24, st)
	if !strings.Contains(view, "pick workers") || !strings.Contains(view, "[✓] all") {
		t.Fatalf("unexpected multi-select view:\n%s", view)
	}
}

func TestModelPickerDeduplicatesModels(t *testing.T) {
	cfg := config.DefaultConfig()
	p := newModelPicker(cfg, "pick lead", false, nil, nil, time.Now())

	seen := map[string]bool{}
	piHydrogenCount := 0
	for _, it := range p.items {
		key := it.Brand + "\x00" + it.Model
		if seen[key] {
			t.Fatalf("duplicate model in picker: %s %s (alias=%q)", it.Brand, it.Model, it.Alias)
		}
		seen[key] = true
		if it.Brand == "pi" && it.Model == "google-ai-ultra/gemini-4-hydrogen" {
			piHydrogenCount++
		}
	}
	if piHydrogenCount != 1 {
		t.Fatalf("expected exactly 1 pi hydrogen entry, got %d", piHydrogenCount)
	}

	// Secondary alias ("flash" -> deepseek-v4.1-flash) should still match filter.
	p.filter = "flash"
	if len(p.filteredIndices()) == 0 {
		t.Fatal("expected secondary alias 'flash' to match filter")
	}
}

func TestModelPickerEffortCycle(t *testing.T) {
	cfg := config.DefaultConfig()
	b := cfg.Brands["pi"]
	b.ModelLevels["google-ai-ultra/gemini-4-hydrogen"] = []string{"low", "medium", "high", "xhigh"}
	cfg.Brands["pi"] = b

	// Single-select: filter to pi:hydrogen, cycle effort with Right, confirm -> pi:hydrogen@low
	p := newModelPicker(cfg, "pick lead", false, nil, nil, time.Now())
	p.filter = "pi:hydrogen"
	p.clampCursor()

	p.Update(tea.KeyMsg{Type: tea.KeyRight})
	p.Update(tea.KeyMsg{Type: tea.KeyRight})
	p.Update(tea.KeyMsg{Type: tea.KeyRight}) // low -> medium -> high
	finished, canceled := p.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !finished || canceled {
		t.Fatalf("expected finished=true, canceled=false; got (%v, %v)", finished, canceled)
	}
	if got := p.Chosen(); !slices.Equal(got, []string{"pi:hydrogen@high"}) {
		t.Fatalf("Chosen() = %v, want [pi:hydrogen@high]", got)
	}

	// Multi-select: pre-loads @high, cycling updates selected in place.
	mp := newModelPicker(cfg, "pick workers", true, []string{"pi:hydrogen@high"}, nil, time.Now())
	if !slices.Equal(mp.selected, []string{"pi:hydrogen@high"}) {
		t.Fatalf("initial selected = %v, want [pi:hydrogen@high]", mp.selected)
	}
	mp.filter = "pi:hydrogen"
	mp.clampCursor()
	mp.Update(tea.KeyMsg{Type: tea.KeyTab}) // high -> xhigh
	if !slices.Equal(mp.selected, []string{"pi:hydrogen@xhigh"}) {
		t.Fatalf("selected after tab = %v, want [pi:hydrogen@xhigh]", mp.selected)
	}
	mp.Update(tea.KeyMsg{Type: tea.KeyLeft}) // xhigh -> high
	if !slices.Equal(mp.selected, []string{"pi:hydrogen@high"}) {
		t.Fatalf("selected after left = %v, want [pi:hydrogen@high]", mp.selected)
	}
	mp.Update(tea.KeyMsg{Type: tea.KeyRight}) // high -> xhigh
	mp.Update(tea.KeyMsg{Type: tea.KeyRight}) // xhigh -> back to default (no @override)
	if !slices.Equal(mp.selected, []string{"pi:hydrogen"}) {
		t.Fatalf("selected after cycling back to default = %v, want [pi:hydrogen]", mp.selected)
	}
}
