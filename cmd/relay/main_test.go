package main

import (
	"strings"
	"testing"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

func TestResolvePrompt(t *testing.T) {
	tty := func() bool { return true }
	piped := func() bool { return false }

	t.Run("positional args", func(t *testing.T) {
		got, err := resolvePrompt([]string{"hello", "world"}, false, strings.NewReader(""), tty)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "hello world" {
			t.Fatalf("got %q, want %q", got, "hello world")
		}
	})

	t.Run("dash reads stdin", func(t *testing.T) {
		got, err := resolvePrompt([]string{"-"}, false, strings.NewReader("  from stdin\n\n"), tty)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "from stdin" {
			t.Fatalf("got %q, want %q", got, "from stdin")
		}
	})

	t.Run("piped stdin with no args", func(t *testing.T) {
		got, err := resolvePrompt(nil, false, strings.NewReader("\n  piped prompt \t\n"), piped)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "piped prompt" {
			t.Fatalf("got %q, want %q", got, "piped prompt")
		}
	})

	t.Run("explicit --stdin flag", func(t *testing.T) {
		got, err := resolvePrompt(nil, true, strings.NewReader("  explicit stdin  "), tty)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "explicit stdin" {
			t.Fatalf("got %q, want %q", got, "explicit stdin")
		}
	})

	t.Run("empty prompt errors", func(t *testing.T) {
		if _, err := resolvePrompt(nil, false, strings.NewReader(""), tty); err == nil {
			t.Fatal("expected error for empty args on TTY")
		}
		if _, err := resolvePrompt([]string{"-"}, false, strings.NewReader("   \n\t "), tty); err == nil {
			t.Fatal("expected error for whitespace-only stdin")
		}
		if _, err := resolvePrompt(nil, false, strings.NewReader("  \n"), piped); err == nil {
			t.Fatal("expected error for whitespace-only piped stdin")
		}
	})
}

func TestFormatDurationMsAndStats(t *testing.T) {
	if got := formatDurationMs(450); got != "450ms" {
		t.Fatalf("got %q, want 450ms", got)
	}
	if got := formatDurationMs(1420); got != "1.4s" {
		t.Fatalf("got %q, want 1.4s", got)
	}
	if got := formatDurationMs(65000); got != "1m5s" {
		t.Fatalf("got %q, want 1m5s", got)
	}

	s := &state.Session{
		LastDurationMs:  1200,
		TotalDurationMs: 3500,
		InputTokens:     1000,
		OutputTokens:    250,
		CostUSD:         0.015,
	}
	got := formatSessionStats(s)
	want := "1.2s/3.5s tok:1000/250 $0.015"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	empty := formatSessionStats(&state.Session{})
	if empty != "" {
		t.Fatalf("expected empty stats, got %q", empty)
	}
}

func TestCmdWaitValidation(t *testing.T) {
	cfg := config.DefaultConfig()
	if err := cmdWait(cfg, []string{"--all", "--any"}); err == nil {
		t.Fatal("expected error when both --all and --any are set")
	}
	if err := cmdWait(cfg, nil); err == nil {
		t.Fatal("expected error when no session name and no --all/--any")
	}
}

func TestReorderFlags(t *testing.T) {
	valFlags := map[string]bool{"m": true, "model": true, "n": true}
	boolFlags := map[string]bool{"bg": true, "worktree": true}
	got, err := reorderFlags([]string{"claude", "summarize this", "-m", "haiku", "--bg"}, valFlags, boolFlags)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"-m", "haiku", "--bg", "--", "claude", "summarize this"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d]=%q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}

	// Unknown flag like misspelled --worktre must fail instead of silently becoming prompt text!
	if _, err := reorderFlags([]string{"pi", "--worktre", "task"}, valFlags, boolFlags); err == nil {
		t.Fatalf("expected error for misspelled flag --worktre")
	}

	// "--" separator is consumed cleanly so prompts starting with "-" pass through verbatim.
	got2, err := reorderFlags([]string{"claude", "--", "--bg"}, valFlags, boolFlags)
	if err != nil {
		t.Fatalf("unexpected error after --: %v", err)
	}
	want2 := []string{"--", "claude", "--bg"}
	if len(got2) != len(want2) || got2[2] != "--bg" {
		t.Fatalf("got2=%v, want %v", got2, want2)
	}
}
