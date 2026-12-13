package team

import (
	"fmt"
	"strings"
)

const shortGoalLimit = 2048

// BuildWorkerBrief generates the deterministic worker brief for a task (§7.5).
func BuildWorkerBrief(runID string, spec *Spec, plan *Plan, task TaskSpec) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# Task: %s — %s          (team %s, wave %d)\n", task.ID, task.Title, runID, task.Wave)
	fmt.Fprintf(&b, "You own ONLY: %s\n", strings.Join(task.Owns, ", "))

	if plan != nil && plan.Contract != nil {
		if len(plan.Contract.Owns) > 0 {
			fmt.Fprintf(&b, "Read-only contract (do not edit): %s\n", strings.Join(plan.Contract.Owns, ", "))
		}
		if len(plan.Contract.Scaffolds) > 0 {
			var taskScaffolds []string
			for _, sc := range plan.Contract.Scaffolds {
				for _, own := range task.Owns {
					if GlobsIntersect(own, sc) {
						taskScaffolds = append(taskScaffolds, sc)
						break
					}
				}
			}
			if len(taskScaffolds) > 0 {
				fmt.Fprintf(&b, "Initial stubs you may replace: %s\n", strings.Join(taskScaffolds, ", "))
			}
		}
	}

	b.WriteString("## Your task\n")
	b.WriteString(strings.TrimSpace(task.Description))
	b.WriteByte('\n')

	if spec != nil {
		if len(task.SpecSections) > 0 {
			var sections []string
			for _, ref := range task.SpecSections {
				if _, text, ok := ExtractSection(spec.Content, spec.TOC, ref); ok {
					sections = append(sections, strings.TrimSpace(text))
				}
			}
			if len(sections) > 0 {
				b.WriteString("## Relevant spec (verbatim from spec.md)\n")
				b.WriteString(strings.Join(sections, "\n\n"))
				b.WriteByte('\n')
			}
		} else if len(spec.TOC) == 0 && len(spec.Content) <= shortGoalLimit && strings.TrimSpace(spec.Content) != "" {
			b.WriteString("## Goal\n")
			b.WriteString(strings.TrimSpace(spec.Content))
			b.WriteByte('\n')
		}
	}

	b.WriteString("## Rules\n")
	fmt.Fprintf(&b, "- Stay inside your files. Need something else changed? Add it to %s.\n", RequestsFile)
	if strings.TrimSpace(task.Check) != "" {
		fmt.Fprintf(&b, "- Commit your work when done. Run your check: %s\n", task.Check)
	} else {
		b.WriteString("- Commit your work when done.\n")
	}
	b.WriteString("- Final message: what you built · how you verified · anything uncertain.\n")

	return b.String()
}

// BuildHandoverBrief wraps the original task brief with handover context from
// a previous worker in the same worktree (§9.4).
func BuildHandoverBrief(origBrief, baseCommit, prevModel, lastMessage string) string {
	var b strings.Builder
	b.WriteString(strings.TrimRight(origBrief, "\n"))
	b.WriteString("\n\n## Handover context\n")
	if prevModel != "" {
		fmt.Fprintf(&b, "A previous worker (%s) already made progress in this worktree.\n", prevModel)
	} else {
		b.WriteString("A previous worker already made progress in this worktree.\n")
	}
	if baseCommit != "" {
		fmt.Fprintf(&b, "Inspect `git diff %s` and `git status` to see what has already been done.\n", baseCommit)
	} else {
		b.WriteString("Inspect `git status` and `git log -n 5` to see what has already been done.\n")
	}
	if strings.TrimSpace(lastMessage) != "" {
		b.WriteString("\nPrevious worker's last message:\n")
		b.WriteString(strings.TrimSpace(lastMessage))
		b.WriteByte('\n')
	}
	b.WriteString("\nContinue from the existing work; don't redo finished work.\n")
	return b.String()
}

// BuildFixBrief constructs a targeted fix prompt when a task's check fails.
func BuildFixBrief(task TaskSpec, checkCmd, failureOutput string, round int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Fix round %d for task %s (%s).\n\n", round, task.ID, task.Title)
	if strings.TrimSpace(checkCmd) != "" {
		fmt.Fprintf(&b, "Failed check command: `%s`\n\n", checkCmd)
	}
	if strings.TrimSpace(failureOutput) != "" {
		b.WriteString("Failure output:\n```\n")
		b.WriteString(strings.TrimSpace(failureOutput))
		b.WriteString("\n```\n\n")
	}
	fmt.Fprintf(&b, "Fix the failure while staying strictly inside your owned files (%s). Commit your fix, re-run the check, and summarize what you changed.\n", strings.Join(task.Owns, ", "))
	return b.String()
}

// BuildOwnershipViolationPrompt instructs a worker to revert edits outside its
// owned globs and use RELAY_REQUESTS.md if cross-cutting changes are needed (§7.3).
func BuildOwnershipViolationPrompt(violations []string) string {
	var b strings.Builder
	b.WriteString("You changed files outside your task ownership:\n")
	for _, v := range violations {
		fmt.Fprintf(&b, "- `%s`\n", v)
	}
	fmt.Fprintf(&b, "\nRevert those changes immediately. If you need any of them changed, add a bullet with the reason to `%s` instead.\n", RequestsFile)
	return b.String()
}
