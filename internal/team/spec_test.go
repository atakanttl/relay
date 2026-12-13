package team

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadSpecSources(t *testing.T) {
	t.Run("empty returns error", func(t *testing.T) {
		if _, err := LoadSpec("", "   \n\t ", ""); err == nil {
			t.Fatal("expected error for empty spec")
		}
	})

	t.Run("inline prompt only", func(t *testing.T) {
		spec, err := LoadSpec("", "Add OAuth2 device flow", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if spec.Source != "inline" {
			t.Fatalf("Source = %q, want %q", spec.Source, "inline")
		}
		if spec.Content != "Add OAuth2 device flow" {
			t.Fatalf("Content = %q", spec.Content)
		}
		if spec.TOC != nil {
			t.Fatalf("expected nil TOC for plain prompt, got %+v", spec.TOC)
		}
	})

	t.Run("stdin only", func(t *testing.T) {
		spec, err := LoadSpec("", "", "Build a CLI tool\n")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if spec.Source != "stdin" {
			t.Fatalf("Source = %q, want %q", spec.Source, "stdin")
		}
		if spec.Content != "Build a CLI tool" {
			t.Fatalf("Content = %q", spec.Content)
		}
	})

	t.Run("file only", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "DESIGN.md")
		if err := os.WriteFile(p, []byte("# Overview\nHello\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		spec, err := LoadSpec(p, "", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if spec.Source != p {
			t.Fatalf("Source = %q, want %q", spec.Source, p)
		}
		if len(spec.TOC) != 1 || spec.TOC[0].ID != "S1" {
			t.Fatalf("unexpected TOC: %+v", spec.TOC)
		}
	})

	t.Run("file plus prompt", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "DESIGN.md")
		if err := os.WriteFile(p, []byte("# Design\nBody\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		spec, err := LoadSpec(p, "Focus on CLI", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if spec.Source != p+"+prompt" {
			t.Fatalf("Source = %q, want %q", spec.Source, p+"+prompt")
		}
		if !strings.Contains(spec.Content, "# Design") || !strings.Contains(spec.Content, "Focus on CLI") {
			t.Fatalf("Content missing expected parts: %q", spec.Content)
		}
	})

	t.Run("missing file returns error", func(t *testing.T) {
		if _, err := LoadSpec("/nonexistent/path/DESIGN.md", "", ""); err == nil {
			t.Fatal("expected error for missing file")
		}
	})
}

func TestParseTOCAndExtractSection(t *testing.T) {
	doc := strings.Join([]string{
		"# 1 Overview",
		"Intro line.",
		"",
		"```markdown",
		"# Not a heading inside backtick fence",
		"## Also ignored",
		"```",
		"",
		"~~~",
		"### Ignored in tilde fence",
		"~~~",
		"",
		"## 1.1 Goals",
		"Goal 1",
		"Goal 2",
		"",
		"# 2 Providers",
		"Provider intro",
		"### 7.2 Claude Code",
		"Claude details line 1",
		"Claude details line 2",
		"### 7.3 Codex",
		"Codex details",
	}, "\n")

	toc := ParseTOC(doc)
	if len(toc) != 5 {
		t.Fatalf("len(TOC) = %d, want 5; got %+v", len(toc), toc)
	}

	// Verify IDs, paths, numbers, and line ranges
	want := []struct {
		id, num, title, path string
		level, start, end    int
	}{
		{"S1", "1", "1 Overview", "1 Overview", 1, 1, 16},
		{"S1.1", "1.1", "1.1 Goals", "1 Overview > 1.1 Goals", 2, 13, 16},
		{"S2", "2", "2 Providers", "2 Providers", 1, 17, 23},
		{"S2.1", "7.2", "7.2 Claude Code", "2 Providers > 7.2 Claude Code", 3, 19, 21},
		{"S2.2", "7.3", "7.3 Codex", "2 Providers > 7.3 Codex", 3, 22, 23},
	}
	for i, w := range want {
		got := toc[i]
		if got.ID != w.id || got.Number != w.num || got.Title != w.title || got.Path != w.path ||
			got.Level != w.level || got.StartLine != w.start || got.EndLine != w.end {
			t.Errorf("toc[%d] = %+v, want %+v", i, got, w)
		}
	}

	// Extract by ID (case-insensitive)
	sec, text, ok := ExtractSection(doc, toc, "s2.1")
	if !ok || sec.ID != "S2.1" {
		t.Fatalf("ExtractSection(s2.1) failed: ok=%v sec=%+v", ok, sec)
	}
	if !strings.Contains(text, "### 7.2 Claude Code") || !strings.Contains(text, "Claude details line 2") || strings.Contains(text, "Codex details") {
		t.Fatalf("unexpected extracted text:\n%s", text)
	}

	// Extract by §number
	sec, _, ok = ExtractSection(doc, toc, "§7.2")
	if !ok || sec.ID != "S2.1" {
		t.Fatalf("ExtractSection(§7.2) failed: ok=%v sec=%+v", ok, sec)
	}

	// Extract by bare number
	sec, _, ok = ExtractSection(doc, toc, "7.3")
	if !ok || sec.ID != "S2.2" {
		t.Fatalf("ExtractSection(7.3) failed: ok=%v sec=%+v", ok, sec)
	}

	// Extract by title (case-insensitive)
	sec, _, ok = ExtractSection(doc, toc, "1.1 goals")
	if !ok || sec.ID != "S1.1" {
		t.Fatalf("ExtractSection(1.1 goals) failed: ok=%v sec=%+v", ok, sec)
	}

	// Extract by path (case-insensitive)
	sec, _, ok = ExtractSection(doc, toc, "2 Providers > 7.2 Claude Code")
	if !ok || sec.ID != "S2.1" {
		t.Fatalf("ExtractSection(path) failed: ok=%v sec=%+v", ok, sec)
	}

	// Missing section
	if _, _, ok := ExtractSection(doc, toc, "S99"); ok {
		t.Fatal("expected false for missing section")
	}

	// FormatTOC
	formatted := FormatTOC(toc)
	if !strings.Contains(formatted, "- S1: 1 Overview (lines 1-16)") ||
		!strings.Contains(formatted, "  - S1.1: 1.1 Goals (lines 13-16)") {
		t.Fatalf("unexpected FormatTOC:\n%s", formatted)
	}
	if FormatTOC(nil) != "" {
		t.Fatal("expected empty string for nil TOC")
	}
}
