package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/atakanttl/relay/internal/backend"
)

// ValidatePlanOpts configures plan validation.
type ValidatePlanOpts struct {
	TOC          []TOCSection
	RepoFiles    []string
	ParallelMax  int
	ResolveModel func(spec string) error
}

// ParsePlan parses raw JSON or extracts a JSON block from fenced Markdown
// (```json ... ``` or ``` ... ```) if the lead wrapped its reply.
func ParsePlan(raw []byte) (*Plan, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("plan output is empty")
	}

	candidate := extractJSONBlock(string(trimmed))
	var p Plan
	if err := json.Unmarshal([]byte(candidate), &p); err != nil {
		return nil, fmt.Errorf("parse plan JSON: %w", err)
	}
	return &p, nil
}

func extractJSONBlock(s string) string {
	// If it already starts with '{', try it directly first.
	if strings.HasPrefix(s, "{") {
		return s
	}

	// Look for ```json ... ``` or ``` ... ``` fenced blocks.
	lines := strings.Split(normalizeNewlines(s), "\n")
	inBlock := false
	var buf []string
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if !inBlock {
			if strings.HasPrefix(t, "```") {
				lang := strings.TrimSpace(strings.TrimPrefix(t, "```"))
				if lang == "" || strings.EqualFold(lang, "json") || strings.EqualFold(lang, "jsonc") {
					inBlock = true
					buf = buf[:0]
				}
			}
			continue
		}
		if strings.HasPrefix(t, "```") {
			joined := strings.TrimSpace(strings.Join(buf, "\n"))
			if strings.HasPrefix(joined, "{") {
				return joined
			}
			inBlock = false
			continue
		}
		buf = append(buf, line)
	}

	// Fallback: slice from first '{' to last '}'.
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}

// ValidatePlan validates a Plan against structural, glob, dependency, TOC,
// parallelism, and model rules. It also computes Wave on tasks when dependencies are valid.
func ValidatePlan(p *Plan, opts ValidatePlanOpts) []error {
	if p == nil {
		return []error{errors.New("plan is nil")}
	}

	var errs []error
	parallelMax := opts.ParallelMax
	if parallelMax <= 0 {
		parallelMax = 6
	}

	if p.Parallel.Workers < 1 || p.Parallel.Workers > parallelMax {
		errs = append(errs, fmt.Errorf("parallel.workers (%d) must be between 1 and %d", p.Parallel.Workers, parallelMax))
	}
	if strings.TrimSpace(p.Parallel.Reason) == "" {
		errs = append(errs, errors.New("parallel.reason must not be empty"))
	}

	if len(p.Tasks) == 0 {
		errs = append(errs, errors.New("plan must contain at least one task"))
		return errs
	}

	seenIDs := make(map[string]int, len(p.Tasks))
	var allTaskOwns []string

	for i, t := range p.Tasks {
		label := fmt.Sprintf("task[%d]", i)
		if t.ID != "" {
			label = fmt.Sprintf("task %q", t.ID)
		}

		if !TaskIDPattern.MatchString(t.ID) {
			errs = append(errs, fmt.Errorf("%s: invalid ID %q (must match %s)", label, t.ID, TaskIDPattern.String()))
		} else if prev, dup := seenIDs[t.ID]; dup {
			errs = append(errs, fmt.Errorf("duplicate task ID %q (tasks %d and %d)", t.ID, prev, i))
		} else {
			seenIDs[t.ID] = i
		}

		if strings.TrimSpace(t.Title) == "" {
			errs = append(errs, fmt.Errorf("%s: title must not be empty", label))
		}
		if strings.TrimSpace(t.Description) == "" {
			errs = append(errs, fmt.Errorf("%s: description must not be empty", label))
		}
		if len(t.Owns) == 0 {
			errs = append(errs, fmt.Errorf("%s: owns must not be empty", label))
		}
		for _, g := range t.Owns {
			if err := ValidateGlob(g); err != nil {
				errs = append(errs, fmt.Errorf("%s: invalid owns glob %q: %w", label, g, err))
			} else {
				allTaskOwns = append(allTaskOwns, g)
			}
		}
		if t.Size != "small" && t.Size != "large" {
			errs = append(errs, fmt.Errorf("%s: size %q must be \"small\" or \"large\"", label, t.Size))
		}
		for _, secRef := range t.SpecSections {
			if _, ok := FindSection(opts.TOC, secRef); !ok {
				errs = append(errs, fmt.Errorf("%s: spec_sections entry %q not found in spec TOC", label, secRef))
			}
		}
		if opts.ResolveModel != nil && strings.TrimSpace(t.Model) != "" {
			if err := opts.ResolveModel(t.Model); err != nil {
				errs = append(errs, fmt.Errorf("%s: model %q failed to resolve: %w", label, t.Model, err))
			}
		}
	}

	// Contract validation
	if p.Contract != nil {
		for _, g := range p.Contract.Owns {
			if err := ValidateGlob(g); err != nil {
				errs = append(errs, fmt.Errorf("contract.owns: invalid glob %q: %w", g, err))
			}
		}
		for _, g := range p.Contract.Scaffolds {
			if err := ValidateGlob(g); err != nil {
				errs = append(errs, fmt.Errorf("contract.scaffolds: invalid glob %q: %w", g, err))
			}
		}

		// contract.owns vs contract.scaffolds disjointness
		for _, co := range p.Contract.Owns {
			for _, sc := range p.Contract.Scaffolds {
				if globsOverlap(co, sc, opts.RepoFiles) {
					errs = append(errs, fmt.Errorf("contract.owns %q overlaps with contract.scaffolds %q", co, sc))
				}
			}
		}

		// contract.owns vs task.owns disjointness
		for _, co := range p.Contract.Owns {
			for _, t := range p.Tasks {
				for _, to := range t.Owns {
					if globsOverlap(co, to, opts.RepoFiles) {
						errs = append(errs, fmt.Errorf("contract.owns %q overlaps with task %q owns %q", co, t.ID, to))
					}
				}
			}
		}

		// contract.scaffolds must be covered by task owns
		for _, sc := range p.Contract.Scaffolds {
			if !GlobsCoverPattern(allTaskOwns, sc, opts.RepoFiles) {
				errs = append(errs, fmt.Errorf("contract.scaffolds %q is not covered by any task's owns", sc))
			}
		}
	}

	// Pairwise task ownership disjointness
	for i := 0; i < len(p.Tasks); i++ {
		for j := i + 1; j < len(p.Tasks); j++ {
			t1, t2 := p.Tasks[i], p.Tasks[j]
			for _, g1 := range t1.Owns {
				for _, g2 := range t2.Owns {
					if globsOverlap(g1, g2, opts.RepoFiles) {
						errs = append(errs, fmt.Errorf("task %q owns %q overlaps with task %q owns %q", t1.ID, g1, t2.ID, g2))
					}
				}
			}
		}
	}

	// Dependencies and waves
	if _, err := ComputeWaves(p); err != nil {
		errs = append(errs, err)
	}

	return errs
}

func globsOverlap(a, b string, repoFiles []string) bool {
	if GlobsIntersect(a, b) {
		return true
	}
	for _, f := range repoFiles {
		if MatchGlob(a, f) && MatchGlob(b, f) {
			return true
		}
	}
	return false
}

// ComputeWaves validates task dependencies (existence, no self-deps, acyclic)
// and sets 1-indexed Wave on every task. Returns total wave count.
func ComputeWaves(p *Plan) (int, error) {
	if p == nil || len(p.Tasks) == 0 {
		return 0, errors.New("plan has no tasks")
	}

	idxByID := make(map[string]int, len(p.Tasks))
	for i, t := range p.Tasks {
		if t.ID != "" {
			if _, exists := idxByID[t.ID]; !exists {
				idxByID[t.ID] = i
			}
		}
	}

	// Validate references and self-dependencies first.
	for _, t := range p.Tasks {
		for _, dep := range t.DependsOn {
			if dep == t.ID {
				return 0, fmt.Errorf("task %q depends on itself", t.ID)
			}
			if _, ok := idxByID[dep]; !ok {
				return 0, fmt.Errorf("task %q depends on unknown task %q", t.ID, dep)
			}
		}
	}

	// Build adjacency list: dep -> dependents, plus in-degrees.
	inDeg := make([]int, len(p.Tasks))
	dependents := make([][]int, len(p.Tasks))
	for i, t := range p.Tasks {
		seenDep := make(map[string]bool)
		for _, dep := range t.DependsOn {
			if seenDep[dep] {
				continue
			}
			seenDep[dep] = true
			depIdx := idxByID[dep]
			dependents[depIdx] = append(dependents[depIdx], i)
			inDeg[i]++
		}
	}

	waves := make([]int, len(p.Tasks))
	var queue []int
	for i, deg := range inDeg {
		if deg == 0 {
			waves[i] = 1
			queue = append(queue, i)
		}
	}

	visited := 0
	maxWave := 0
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visited++
		if waves[cur] > maxWave {
			maxWave = waves[cur]
		}
		for _, nxt := range dependents[cur] {
			if waves[cur]+1 > waves[nxt] {
				waves[nxt] = waves[cur] + 1
			}
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				queue = append(queue, nxt)
			}
		}
	}

	if visited != len(p.Tasks) {
		return 0, errors.New("task dependency cycle detected")
	}

	for i := range p.Tasks {
		p.Tasks[i].Wave = waves[i]
	}
	return maxWave, nil
}

// DetectDefaultCheck inspects repoRoot for common project manifests and returns
// a sensible default test/build check command, or "" if none is detected.
func DetectDefaultCheck(repoRoot string) string {
	if repoRoot == "" {
		return ""
	}
	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(repoRoot, name))
		return err == nil
	}

	if exists("go.mod") {
		return "go build ./... && go vet ./... && go test ./..."
	}
	if exists("Cargo.toml") {
		return "cargo test"
	}
	if exists("package.json") {
		switch {
		case exists("pnpm-lock.yaml"):
			return "pnpm test"
		case exists("yarn.lock"):
			return "yarn test"
		case exists("bun.lockb") || exists("bun.lock"):
			return "bun test"
		default:
			return "npm test"
		}
	}
	if exists("pyproject.toml") || exists("pytest.ini") || exists("setup.py") {
		return "pytest"
	}
	if exists("Makefile") {
		return "make test"
	}
	return ""
}

// BuildRepoOverview generates a concise repository summary (detected check,
// recent git log, and capped file tree with sizes) for the Lead's planning prompt.
func BuildRepoOverview(repoRoot string) string {
	var b strings.Builder

	if check := DetectDefaultCheck(repoRoot); check != "" {
		fmt.Fprintf(&b, "Detected default check: `%s`\n\n", check)
	}

	if logOut := gitLogOneline(repoRoot, 20); logOut != "" {
		b.WriteString("Recent commits:\n```\n")
		b.WriteString(logOut)
		if !strings.HasSuffix(logOut, "\n") {
			b.WriteByte('\n')
		}
		b.WriteString("```\n\n")
	}

	files := listRepoFilesWithSizes(repoRoot, 200)
	if len(files) > 0 {
		b.WriteString("Repository files:\n```\n")
		for _, f := range files {
			b.WriteString(f)
			b.WriteByte('\n')
		}
		b.WriteString("```\n")
	}

	return strings.TrimSpace(b.String())
}

func gitLogOneline(repoRoot string, n int) string {
	cmd := backend.GitCmd(repoRoot, "log", fmt.Sprintf("-n%d", n), "--oneline")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func listRepoFilesWithSizes(repoRoot string, maxFiles int) []string {
	if repoRoot == "" {
		return nil
	}

	var relPaths []string
	cmd := backend.GitCmd(repoRoot, "ls-files")
	if out, err := cmd.Output(); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if line != "" {
				relPaths = append(relPaths, filepath.ToSlash(line))
			}
		}
	} else {
		_ = filepath.WalkDir(repoRoot, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			name := d.Name()
			if d.IsDir() {
				if name == ".git" || name == "node_modules" || name == "vendor" {
					return filepath.SkipDir
				}
				return nil
			}
			rel, relErr := filepath.Rel(repoRoot, p)
			if relErr == nil {
				relPaths = append(relPaths, filepath.ToSlash(rel))
			}
			return nil
		})
	}

	sort.Strings(relPaths)
	truncated := false
	if len(relPaths) > maxFiles {
		relPaths = relPaths[:maxFiles]
		truncated = true
	}

	lines := make([]string, 0, len(relPaths)+1)
	for _, rel := range relPaths {
		info, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			lines = append(lines, rel)
			continue
		}
		lines = append(lines, fmt.Sprintf("%s (%dB)", rel, info.Size()))
	}
	if truncated {
		lines = append(lines, fmt.Sprintf("... (truncated at %d files)", maxFiles))
	}
	return lines
}

// BuildPlanningPrompt constructs the Lead's Turn 1 prompt for producing plan.json.
func BuildPlanningPrompt(spec *Spec, overview string, parallelMax int) string {
	if parallelMax <= 0 {
		parallelMax = 6
	}

	var b strings.Builder
	b.WriteString("You are the Lead for a `relay team` run. Produce an execution plan as JSON.\n\n")
	fmt.Fprintf(&b, "Write the JSON plan to `%s` in the current worktree (or return it in a ```json fenced block).\n\n", StagingPlanFile)

	b.WriteString("## Plan schema & rules\n")
	b.WriteString("- `version`: `1`\n")
	b.WriteString("- `summary`: concise 1-line summary\n")
	b.WriteString("- `parallel`: `{\"workers\": <N>, \"reason\": \"...\"}`:\n")
	fmt.Fprintf(&b, "  - `1 <= workers <= %d` (3 is the normal choice; 1-2 for small work; >3 only when cleanly separable).\n", parallelMax)
	b.WriteString("  - Prefer fewer, larger tasks over many tiny ones.\n")
	b.WriteString("- `check`: global build/test command run after each wave merge\n")
	b.WriteString("- `contract` (optional; omit for small prompt-driven tasks that need no shared types/stubs):\n")
	b.WriteString("  - `description`, `owns` (frozen read-only paths), `scaffolds` (optional initial stubs covered by some task's `owns`), `check`\n")
	b.WriteString("- `tasks`: list of tasks, each with:\n")
	b.WriteString("  - `id`: unique, <= 20 chars, matching `^[a-z0-9][a-z0-9_-]{0,19}$`\n")
	b.WriteString("  - `title`, `description`, `owns` (non-empty glob list), `reads`, `spec_sections`, `depends_on`, `size` (`\"small\"` or `\"large\"`), `check`\n")
	b.WriteString("- All `owns` globs across `contract.owns` and every task must be pairwise disjoint.\n")
	b.WriteString("- Glob syntax: exact paths, `dir/**`, single-segment `*`, and `{a,b}` braces only.\n\n")

	if overview != "" {
		b.WriteString("## Repository overview\n")
		b.WriteString(overview)
		b.WriteString("\n\n")
	}

	if spec != nil {
		if len(spec.TOC) > 0 {
			b.WriteString("## Spec TOC (use IDs like S1, S2.1 in `spec_sections`)\n")
			b.WriteString(FormatTOC(spec.TOC))
			b.WriteString("\n\n")
		}
		b.WriteString("## Spec\n")
		b.WriteString(spec.Content)
		b.WriteByte('\n')
	}

	return b.String()
}

// BuildContractPrompt constructs the Lead's Turn 2 prompt to write the shared contract.
func BuildContractPrompt(plan *Plan) string {
	var b strings.Builder
	b.WriteString("The plan has been approved. Now write the shared contract in the integration worktree.\n\n")

	if plan != nil && plan.Contract != nil {
		if plan.Contract.Description != "" {
			fmt.Fprintf(&b, "## Contract goal\n%s\n\n", plan.Contract.Description)
		}
		if len(plan.Contract.Owns) > 0 {
			fmt.Fprintf(&b, "- Frozen contract files you own: %s\n", strings.Join(plan.Contract.Owns, ", "))
		}
		if len(plan.Contract.Scaffolds) > 0 {
			fmt.Fprintf(&b, "- Initial replaceable stubs: %s\n", strings.Join(plan.Contract.Scaffolds, ", "))
		}
		if plan.Contract.Check != "" {
			fmt.Fprintf(&b, "- Verify with: `%s`\n", plan.Contract.Check)
		}
	}

	b.WriteString("\n## Rules\n")
	b.WriteString("- Only create or modify files matching `contract.owns` or `contract.scaffolds`.\n")
	b.WriteString("- Ensure the contract compiles/passes its check cleanly before finishing.\n")
	return b.String()
}
