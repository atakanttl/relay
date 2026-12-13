package team

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

var (
	headingPattern       = regexp.MustCompile(`^(#{1,6})(?:\s+(.*)|\s*)$`)
	sectionNumberPattern = regexp.MustCompile(`^(\d+(?:\.\d+)*)\.?(?:\s+|$)`)
)

// LoadSpec loads the user's spec from a file, inline prompt, stdin, or combination,
// normalizes line endings, and parses any Markdown headings into TOC sections.
func LoadSpec(filePath, inlinePrompt, stdinData string) (*Spec, error) {
	var fileContent string
	if filePath != "" {
		b, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read spec file %q: %w", filePath, err)
		}
		fileContent = normalizeNewlines(string(b))
	}

	inline := normalizeNewlines(inlinePrompt)
	stdin := normalizeNewlines(stdinData)

	var parts []string
	var sourceParts []string

	if filePath != "" {
		sourceParts = append(sourceParts, filePath)
		if strings.TrimSpace(fileContent) != "" {
			parts = append(parts, strings.TrimRight(fileContent, "\n"))
		}
	}
	if strings.TrimSpace(stdin) != "" {
		sourceParts = append(sourceParts, "stdin")
		parts = append(parts, strings.TrimSpace(stdin))
	}
	if strings.TrimSpace(inline) != "" {
		if filePath == "" && strings.TrimSpace(stdin) == "" {
			sourceParts = append(sourceParts, "inline")
		} else {
			sourceParts = append(sourceParts, "prompt")
		}
		parts = append(parts, strings.TrimSpace(inline))
	}

	content := strings.Join(parts, "\n\n")
	if strings.TrimSpace(content) == "" {
		return nil, errors.New("spec is empty: provide a prompt, file, or stdin")
	}

	source := strings.Join(sourceParts, "+")
	toc := ParseTOC(content)

	return &Spec{
		Source:  source,
		Content: content,
		TOC:     toc,
	}, nil
}

func normalizeNewlines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return s
}

type tocFrame struct {
	level      int
	id         string
	title      string
	path       string
	childCount int
	index      int
}

// ParseTOC parses Markdown ATX headings (#..######) outside fenced code blocks
// into TOCSection entries with stable IDs (S1, S1.1, S2, ...).
// Plain prompts with no headings return nil.
func ParseTOC(content string) []TOCSection {
	lines := strings.Split(normalizeNewlines(content), "\n")
	var sections []TOCSection
	var stack []tocFrame
	rootCount := 0

	var inFence bool
	var fenceChar byte
	var fenceLen int

	for i, line := range lines {
		lineNum := i + 1
		trimmed := strings.TrimLeft(line, " ")
		leadingSpaces := len(line) - len(trimmed)

		if leadingSpaces <= 3 {
			if ch, n, ok := parseFence(trimmed); ok {
				if !inFence {
					inFence = true
					fenceChar = ch
					fenceLen = n
					continue
				} else if ch == fenceChar && n >= fenceLen && isClosingFence(trimmed, ch) {
					inFence = false
					continue
				}
			}
		}
		if inFence {
			continue
		}

		m := headingPattern.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		level := len(m[1])
		rawTitle := cleanHeadingTitle(m[2])
		if rawTitle == "" {
			continue
		}

		// Close any open sections of the same or deeper level.
		for len(stack) > 0 && stack[len(stack)-1].level >= level {
			top := stack[len(stack)-1]
			sections[top.index].EndLine = lineNum - 1
			stack = stack[:len(stack)-1]
		}

		var id string
		var path string
		if len(stack) == 0 {
			rootCount++
			id = "S" + strconv.Itoa(rootCount)
			path = rawTitle
		} else {
			parent := &stack[len(stack)-1]
			parent.childCount++
			id = parent.id + "." + strconv.Itoa(parent.childCount)
			path = parent.path + " > " + rawTitle
		}

		var number string
		if nm := sectionNumberPattern.FindStringSubmatch(rawTitle); nm != nil {
			number = nm[1]
		}

		idx := len(sections)
		sections = append(sections, TOCSection{
			ID:        id,
			Level:     level,
			Title:     rawTitle,
			Path:      path,
			StartLine: lineNum,
			EndLine:   len(lines),
			Number:    number,
		})

		stack = append(stack, tocFrame{
			level: level,
			id:    id,
			title: rawTitle,
			path:  path,
			index: idx,
		})
	}

	// Close remaining open sections at EOF.
	for _, frame := range stack {
		sections[frame.index].EndLine = len(lines)
	}

	if len(sections) == 0 {
		return nil
	}
	return sections
}

func parseFence(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	// Backtick info strings cannot contain backticks in CommonMark.
	if ch == '`' && strings.ContainsRune(trimmed[n:], '`') {
		return 0, 0, false
	}
	return ch, n, true
}

func isClosingFence(trimmed string, ch byte) bool {
	i := 0
	for i < len(trimmed) && trimmed[i] == ch {
		i++
	}
	return strings.TrimSpace(trimmed[i:]) == ""
}

func cleanHeadingTitle(s string) string {
	s = strings.TrimSpace(s)
	// Strip optional closing ATX hashes preceded by whitespace.
	if idx := strings.LastIndexAny(s, " \t"); idx >= 0 {
		tail := strings.TrimSpace(s[idx:])
		if len(tail) > 0 && strings.Trim(tail, "#") == "" {
			s = strings.TrimSpace(s[:idx])
		}
	}
	return s
}

// FindSection finds a TOCSection by ID (case-insensitive, e.g. "S7.2"),
// leading Number (e.g. "7.2" or "§7.2"), exact Title (case-insensitive),
// or Path (case-insensitive).
func FindSection(toc []TOCSection, ref string) (TOCSection, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" || len(toc) == 0 {
		return TOCSection{}, false
	}

	numRef := strings.TrimSpace(strings.TrimPrefix(ref, "§"))

	// 1. Match by ID (case-insensitive)
	for _, sec := range toc {
		if strings.EqualFold(sec.ID, ref) {
			return sec, true
		}
	}
	// 2. Match by leading Number (with or without §)
	if numRef != "" {
		for _, sec := range toc {
			if sec.Number != "" && strings.EqualFold(sec.Number, numRef) {
				return sec, true
			}
		}
	}
	// 3. Match by exact Title (case-insensitive)
	for _, sec := range toc {
		if strings.EqualFold(sec.Title, ref) {
			return sec, true
		}
	}
	// 4. Match by Path (case-insensitive)
	for _, sec := range toc {
		if strings.EqualFold(sec.Path, ref) {
			return sec, true
		}
	}

	return TOCSection{}, false
}

// ExtractSection returns the matched TOCSection and its verbatim Markdown text.
func ExtractSection(content string, toc []TOCSection, ref string) (TOCSection, string, bool) {
	sec, ok := FindSection(toc, ref)
	if !ok {
		return TOCSection{}, "", false
	}
	lines := strings.Split(normalizeNewlines(content), "\n")
	if sec.StartLine < 1 || sec.EndLine > len(lines) || sec.StartLine > sec.EndLine {
		return TOCSection{}, "", false
	}
	text := strings.Join(lines[sec.StartLine-1:sec.EndLine], "\n")
	return sec, text, true
}

// FormatTOC renders a compact TOC list for the Lead's planning prompt.
func FormatTOC(toc []TOCSection) string {
	if len(toc) == 0 {
		return ""
	}
	minLevel := toc[0].Level
	for _, sec := range toc[1:] {
		if sec.Level < minLevel {
			minLevel = sec.Level
		}
	}
	var b strings.Builder
	for i, sec := range toc {
		if i > 0 {
			b.WriteByte('\n')
		}
		indent := strings.Repeat("  ", sec.Level-minLevel)
		fmt.Fprintf(&b, "%s- %s: %s (lines %d-%d)", indent, sec.ID, sec.Title, sec.StartLine, sec.EndLine)
	}
	return b.String()
}
