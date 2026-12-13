package team

import (
	"strings"
	"testing"
)

func TestBuildWorkerBriefWithSpecSections(t *testing.T) {
	specContent := strings.Join([]string{
		"# 7 Lifecycle",
		"Lifecycle intro.",
		"### 7.2 Claude Code",
		"Implement Claude Code provider.",
		"### 7.3 Codex",
		"Implement Codex provider.",
	}, "\n")
	spec := &Spec{
		Source:  "DESIGN.md",
		Content: specContent,
		TOC:     ParseTOC(specContent),
	}
	plan := &Plan{
		Contract: &ContractSpec{
			Owns:      []string{"internal/report/report.go"},
			Scaffolds: []string{"internal/provider/claude/stub.go", "internal/provider/codex/stub.go"},
		},
	}
	task := TaskSpec{
		ID:           "claude",
		Title:        "Claude Code provider",
		Description:  "Build the Claude provider.",
		Owns:         []string{"internal/provider/claude/**", "testdata/claude/**"},
		SpecSections: []string{"7.2"},
		Check:        "go test ./internal/provider/claude/...",
		Wave:         1,
	}

	brief := BuildWorkerBrief("t4k2", spec, plan, task)

	checks := []string{
		"# Task: claude — Claude Code provider",
		"(team t4k2, wave 1)",
		"You own ONLY: internal/provider/claude/**, testdata/claude/**",
		"Read-only contract (do not edit): internal/report/report.go",
		"Initial stubs you may replace: internal/provider/claude/stub.go",
		"## Your task\nBuild the Claude provider.",
		"## Relevant spec (verbatim from spec.md)",
		"### 7.2 Claude Code\nImplement Claude Code provider.",
		"Add it to RELAY_REQUESTS.md.",
		"Run your check: go test ./internal/provider/claude/...",
	}
	for _, want := range checks {
		if !strings.Contains(brief, want) {
			t.Errorf("brief missing %q\nGot:\n%s", want, brief)
		}
	}
	if strings.Contains(brief, "internal/provider/codex/stub.go") {
		t.Errorf("brief should not include unowned codex scaffold")
	}
	if strings.Contains(brief, "Implement Codex provider.") {
		t.Errorf("brief should not include unrelated spec section 7.3")
	}
	if strings.Contains(brief, "## Goal") {
		t.Errorf("brief with spec_sections should not include ## Goal")
	}
}

func TestBuildWorkerBriefPlainPromptGoal(t *testing.T) {
	spec := &Spec{
		Source:  "inline",
		Content: "Add OAuth2 device flow and token refresh.",
		TOC:     nil,
	}
	task := TaskSpec{
		ID:          "oauth",
		Title:       "OAuth2 flow",
		Description: "Implement device flow.",
		Owns:        []string{"internal/auth/**"},
		Wave:        1,
	}

	brief := BuildWorkerBrief("t9a1", spec, nil, task)
	if !strings.Contains(brief, "## Goal\nAdd OAuth2 device flow and token refresh.") {
		t.Errorf("expected ## Goal for short plain prompt, got:\n%s", brief)
	}

	// Long plain prompt (> 2048 bytes) should omit ## Goal
	longSpec := &Spec{
		Source:  "inline",
		Content: strings.Repeat("x", 2049),
		TOC:     nil,
	}
	longBrief := BuildWorkerBrief("t9a1", longSpec, nil, task)
	if strings.Contains(longBrief, "## Goal") {
		t.Errorf("expected ## Goal to be omitted when plain prompt > 2048 bytes")
	}
}

func TestBuildHandoverFixAndViolationBriefs(t *testing.T) {
	handover := BuildHandoverBrief("ORIG BRIEF", "abc1234", "codex:luna", "Implemented parser, tests pending.")
	for _, want := range []string{
		"ORIG BRIEF",
		"## Handover context",
		"codex:luna",
		"git diff abc1234",
		"Implemented parser, tests pending.",
		"don't redo finished work",
	} {
		if !strings.Contains(handover, want) {
			t.Errorf("handover brief missing %q", want)
		}
	}

	task := TaskSpec{
		ID:    "codex",
		Title: "Codex provider",
		Owns:  []string{"internal/provider/codex/**"},
	}
	fix := BuildFixBrief(task, "go test ./internal/provider/codex/...", "FAIL: TestFetch (0.01s)", 2)
	for _, want := range []string{
		"Fix round 2 for task codex (Codex provider).",
		"Failed check command: `go test ./internal/provider/codex/...`",
		"FAIL: TestFetch (0.01s)",
		"internal/provider/codex/**",
	} {
		if !strings.Contains(fix, want) {
			t.Errorf("fix brief missing %q", want)
		}
	}

	viol := BuildOwnershipViolationPrompt([]string{"go.mod", "internal/report/types.go"})
	for _, want := range []string{
		"`go.mod`",
		"`internal/report/types.go`",
		"Revert those changes",
		RequestsFile,
	} {
		if !strings.Contains(viol, want) {
			t.Errorf("violation prompt missing %q", want)
		}
	}
}
