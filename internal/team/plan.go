// Package team implements `relay team`: a lightweight, deterministic multi-agent
// wave runner driven by a caller-supplied plan.json.
package team

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/race"
	"github.com/atakanttl/relay/internal/state"
)

// Run phases.
const (
	PhaseBuilding = "building"
	PhaseNeedsYou = "needs-you"
	PhaseDone     = "done"
	PhaseStopped  = "stopped"
)

// Task statuses.
const (
	TaskQueued   = "queued"
	TaskRunning  = "running"
	TaskChecking = "checking"
	TaskFixing   = "fixing"
	TaskBlocked  = "blocked"
	TaskMerged   = "merged"
	TaskFailed   = "failed"
)

// RequestsFile is the worktree-root side channel workers use to request changes
// outside their owned files. Exempt from ownership checks and never committed.
const RequestsFile = "RELAY_REQUESTS.md"

// TaskIDPattern enforces <= 20 chars so session names `<runID>-<taskID>` and
// handover suffixes (`<runID>-<taskID>-2`) stay within state.ValidateName (32 chars).
var TaskIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,19}$`)

// Plan is the task graph supplied by the calling agent via plan.json.
type Plan struct {
	Version  int        `json:"version,omitempty"`
	Summary  string     `json:"summary,omitempty"`
	Check    string     `json:"check,omitempty"`
	Parallel int        `json:"parallel,omitempty"`
	Frozen   []string   `json:"frozen,omitempty"` // optional read-only paths (disjoint from all task owns)
	Tasks    []TaskSpec `json:"tasks"`
}

// TaskSpec defines one unit of work owned by a single worker.
type TaskSpec struct {
	ID          string   `json:"id"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description"`
	Owns        []string `json:"owns"`
	Reads       []string `json:"reads,omitempty"`
	DependsOn   []string `json:"depends_on,omitempty"`
	Check       string   `json:"check,omitempty"`
	Model       string   `json:"model,omitempty"` // optional explicit brand[:model[@effort]]
	Wave        int      `json:"wave,omitempty"`  // derived by topological sort (1-indexed)
}

// ModelRef is a resolved worker model specification with its subscription plan key.
type ModelRef struct {
	Spec    string `json:"spec"`             // e.g. "pi:hydrogen" or "codex:astra@xhigh"
	Brand   string `json:"brand"`            // normalized agent brand
	Model   string `json:"model"`            // concrete CLI model ID
	Effort  string `json:"effort,omitempty"` // resolved or overridden effort
	PlanKey string `json:"plan_key"`         // subscription quota key
}

// Hold records an active quota hold on a subscription plan key.
type Hold struct {
	PlanKey string    `json:"plan_key"`
	Until   time.Time `json:"until"`
	Reason  string    `json:"reason,omitempty"`
	Source  string    `json:"source,omitempty"`
}

// RunConfig stores the run's effective options.
type RunConfig struct {
	WorkerPool      []string `json:"worker_pool"`
	CheckOverride   string   `json:"check_override,omitempty"`
	Parallel        int      `json:"parallel"`
	FixRounds       int      `json:"fix_rounds"`
	TurnTimeoutSec  int      `json:"turn_timeout_sec,omitempty"`
	CheckTimeoutSec int      `json:"check_timeout_sec,omitempty"`
}

// RunState is persisted atomically to ~/.local/state/relay/teams/<id>/run.json.
type RunState struct {
	ID                  string                `json:"id"`
	Repo                string                `json:"repo"`
	BaseBranch          string                `json:"base_branch"`
	BaseCommit          string                `json:"base_commit"`
	IntegrationBranch   string                `json:"integration_branch"`
	IntegrationWorktree string                `json:"integration_worktree"`
	Backend             string                `json:"backend"` // pinned "hc" or "headless"
	Summary             string                `json:"summary,omitempty"`
	Config              RunConfig             `json:"config"`
	Phase               string                `json:"phase"`
	CurrentWave         int                   `json:"current_wave,omitempty"`
	TotalWaves          int                   `json:"total_waves,omitempty"`
	NeedsYouReason      string                `json:"needs_you_reason,omitempty"`
	Tasks               map[string]*TaskState `json:"tasks,omitempty"`
	Holds               map[string]Hold       `json:"holds,omitempty"`
	MainRepoWarning     string                `json:"main_repo_warning,omitempty"`
	CreatedAt           time.Time             `json:"created_at"`
	UpdatedAt           time.Time             `json:"updated_at"`
	FinishedAt          *time.Time            `json:"finished_at,omitempty"`
}

// TaskState tracks runtime execution of one TaskSpec.
type TaskState struct {
	ID             string            `json:"id"`
	Title          string            `json:"title,omitempty"`
	Wave           int               `json:"wave"`
	Status         string            `json:"status"`
	Model          ModelRef          `json:"model"`
	SwitchedFrom   string            `json:"switched_from,omitempty"`
	Session        string            `json:"session,omitempty"`
	Attempt        int               `json:"attempt,omitempty"`
	Worktree       string            `json:"worktree,omitempty"`
	Branch         string            `json:"branch,omitempty"`
	BaseCommit     string            `json:"base_commit,omitempty"`
	FixRounds      int               `json:"fix_rounds,omitempty"`
	PendingRequest string            `json:"pending_request,omitempty"`
	BlockedOnce    bool              `json:"blocked_once,omitempty"`
	Diff           *race.DiffStat    `json:"diff,omitempty"`
	Check          *race.CheckResult `json:"check,omitempty"`
	LastMessage    string            `json:"last_message,omitempty"`
	LastError      string            `json:"last_error,omitempty"`
	InputTokens    int               `json:"input_tokens,omitempty"`
	OutputTokens   int               `json:"output_tokens,omitempty"`
	CostUSD        float64           `json:"cost_usd,omitempty"`
	StartedAt      *time.Time        `json:"started_at,omitempty"`
	FinishedAt     *time.Time        `json:"finished_at,omitempty"`
}

// PathMatcher tests whether a repo-relative slash path matches a glob pattern.
type PathMatcher func(pattern, path string) bool

// Spawner, Sender, Killer abstract backend calls for testing.
type Spawner func(ctx context.Context, cfg *config.Config, opts backend.SpawnOpts) (*backend.TurnResult, error)
type Sender func(ctx context.Context, cfg *config.Config, opts backend.SendOpts) (*backend.TurnResult, error)
type Killer func(name string) error

// Dir returns <state.Dir()>/teams.
func Dir() (string, error) {
	base, err := state.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "teams"), nil
}

// ValidateID checks a run ID against the canonical session-name grammar.
func ValidateID(id string) error { return state.ValidateName(id) }

// RunDir returns <state.Dir()>/teams/<id> for a valid run ID.
func RunDir(id string) (string, error) {
	if err := ValidateID(id); err != nil {
		return "", err
	}
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, id), nil
}

// GenerateID creates a short unique run ID like "t4k2".
func GenerateID() (string, error) {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate team run id: %w", err)
	}
	return "t" + hex.EncodeToString(b[:])[:3], nil
}

// PlanKey maps (brand, model) to the subscription quota pool it draws from.
func PlanKey(brand, model string) string {
	b := strings.ToLower(strings.TrimSpace(brand))
	m := strings.ToLower(strings.TrimSpace(model))
	switch b {
	case "claude":
		return "claude"
	case "codex":
		return "chatgpt"
	case "opencode":
		return "opencode-go"
	case "agy":
		if strings.Contains(m, "gemini") {
			return "agy-gemini"
		}
		return "agy-3p"
	case "pi":
		if strings.HasPrefix(m, "openai-codex/") {
			return "chatgpt"
		}
		if strings.HasPrefix(m, "google-ai-ultra/") {
			return "google-ultra"
		}
		if strings.HasPrefix(m, "opencode-go/") {
			return "opencode-go"
		}
		if prov, _, ok := strings.Cut(m, "/"); ok && prov != "" {
			return "pi:" + prov
		}
	}
	if prov, _, ok := strings.Cut(m, "/"); ok && prov != "" {
		return b + ":" + prov
	}
	return b
}

// ParseWorkerSpec resolves a worker spec of the form `brand[:model|alias][@effort]`
// (or a bare alias resolved across config.BrandOrder).
func ParseWorkerSpec(cfg *config.Config, raw string) (ModelRef, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ModelRef{}, errors.New("empty worker model spec")
	}
	name, effOverride, hasEff := strings.Cut(s, "@")
	name = strings.TrimSpace(name)
	effOverride = strings.TrimSpace(effOverride)
	if name == "" || (hasEff && (effOverride == "" || strings.Contains(effOverride, "@"))) {
		return ModelRef{}, fmt.Errorf("invalid worker spec %q", raw)
	}

	var brand, requested string
	if left, right, hasColon := strings.Cut(name, ":"); hasColon {
		nb, err := config.NormalizeBrand(left)
		if err != nil {
			return ModelRef{}, err
		}
		brand, requested = nb, strings.TrimSpace(right)
	} else if nb, err := config.NormalizeBrand(name); err == nil {
		brand = nb
	} else {
		// Bare alias lookup across canonical brand order.
		low := strings.ToLower(name)
		for _, b := range config.BrandOrder {
			bc, ok := cfg.Brands[b]
			if !ok {
				continue
			}
			if _, ok := bc.Aliases[low]; ok || slices.Contains(bc.Models, name) {
				brand, requested = b, name
				break
			}
		}
		if brand == "" {
			return ModelRef{}, fmt.Errorf("unknown model or agent %q (use brand[:model[@effort]])", raw)
		}
	}

	model, err := cfg.ResolveModel(brand, requested)
	if err != nil {
		return ModelRef{}, err
	}
	var effort string
	if hasEff {
		effort, err = cfg.ValidateEffort(brand, model, effOverride)
		if err != nil {
			return ModelRef{}, err
		}
	} else {
		effort = cfg.ResolveEffort(brand, model, "")
	}

	display := model
	if requested != "" {
		if target, ok := cfg.Brands[brand].Aliases[strings.ToLower(requested)]; ok && target == model {
			display = strings.ToLower(requested)
		}
	}
	spec := brand + ":" + display
	if hasEff {
		spec += "@" + effort
	}
	return ModelRef{
		Spec:    spec,
		Brand:   brand,
		Model:   model,
		Effort:  effort,
		PlanKey: PlanKey(brand, model),
	}, nil
}

// ParseWorkerPool parses a list of comma-separated worker specs into resolved ModelRefs.
func ParseWorkerPool(cfg *config.Config, raw []string) ([]ModelRef, error) {
	var out []ModelRef
	seen := map[string]bool{}
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			ref, err := ParseWorkerSpec(cfg, part)
			if err != nil {
				return nil, err
			}
			key := ref.Brand + "\x00" + ref.Model + "\x00" + ref.Effort
			if !seen[key] {
				seen[key] = true
				out = append(out, ref)
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("worker pool is empty (pass --workers brand[:model],...)")
	}
	return out, nil
}

// ---- compact glob engine (exact paths, dir/**, single-segment *, {a,b} braces) ----

func normalizeRelPath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimSuffix(p, "/")
	return p
}

// ExpandBraces expands `{a,b}` alternatives (recursively for multiple/nested braces).
func ExpandBraces(pattern string) ([]string, error) {
	p := normalizeRelPath(pattern)
	if p == "" {
		return nil, errors.New("empty glob pattern")
	}
	if strings.HasPrefix(p, "/") || slices.Contains(strings.Split(p, "/"), "..") {
		return nil, fmt.Errorf("invalid repo-relative glob %q", pattern)
	}
	return expandBracesRec(p, 0)
}

func expandBracesRec(p string, depth int) ([]string, error) {
	if depth > 8 {
		return nil, fmt.Errorf("brace expansion too deep in %q", p)
	}
	open := strings.IndexByte(p, '{')
	if open < 0 {
		if strings.ContainsRune(p, '}') {
			return nil, fmt.Errorf("unmatched '}' in %q", p)
		}
		return []string{p}, nil
	}
	lvl, closeIdx := 0, -1
	var alts []string
	start := open + 1
	for i := open; i < len(p); i++ {
		switch p[i] {
		case '{':
			lvl++
		case '}':
			lvl--
			if lvl == 0 {
				alts = append(alts, p[start:i])
				closeIdx = i
			}
		case ',':
			if lvl == 1 {
				alts = append(alts, p[start:i])
				start = i + 1
			}
		}
		if closeIdx >= 0 {
			break
		}
	}
	if closeIdx < 0 || len(alts) == 0 {
		return nil, fmt.Errorf("unclosed '{' in %q", p)
	}
	prefix, suffix := p[:open], p[closeIdx+1:]
	var out []string
	for _, alt := range alts {
		expanded, err := expandBracesRec(prefix+alt+suffix, depth+1)
		if err != nil {
			return nil, err
		}
		out = append(out, expanded...)
	}
	return out, nil
}

// MatchGlob reports whether repo-relative path relPath matches pattern.
func MatchGlob(pattern, relPath string) bool {
	rel := normalizeRelPath(relPath)
	if rel == "" {
		return false
	}
	alts, err := ExpandBraces(pattern)
	if err != nil {
		return false
	}
	relSegs := strings.Split(rel, "/")
	for _, alt := range alts {
		if matchSegments(strings.Split(alt, "/"), relSegs) {
			return true
		}
	}
	return false
}

func matchSegments(pat, segs []string) bool {
	if len(pat) == 0 {
		return len(segs) == 0
	}
	if pat[0] == "**" {
		if len(pat) == 1 {
			return true
		}
		for i := 0; i <= len(segs); i++ {
			if matchSegments(pat[1:], segs[i:]) {
				return true
			}
		}
		return false
	}
	if len(segs) == 0 {
		return false
	}
	ok, err := path.Match(pat[0], segs[0])
	if err != nil || !ok {
		return false
	}
	return matchSegments(pat[1:], segs[1:])
}

// GlobsIntersect reports whether two glob patterns can match any common path.
func GlobsIntersect(a, b string) bool {
	as, errA := ExpandBraces(a)
	bs, errB := ExpandBraces(b)
	if errA != nil || errB != nil {
		return false
	}
	for _, pa := range as {
		sa := strings.Split(pa, "/")
		for _, pb := range bs {
			if segsIntersect(sa, strings.Split(pb, "/")) {
				return true
			}
		}
	}
	return false
}

func segsIntersect(a, b []string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	if len(a) > 0 && a[0] == "**" {
		if len(a) == 1 {
			return true
		}
		// ** matches 0 or more segments
		if segsIntersect(a[1:], b) {
			return true
		}
		if len(b) > 0 && segsIntersect(a, b[1:]) {
			return true
		}
		return false
	}
	if len(b) > 0 && b[0] == "**" {
		return segsIntersect(b, a)
	}
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	if !atomIntersects(a[0], b[0]) {
		return false
	}
	return segsIntersect(a[1:], b[1:])
}

// atomIntersects checks whether two single-segment glob atoms (literal + '*') can match a common string.
func atomIntersects(a, b string) bool {
	if a == b || a == "*" || b == "*" {
		return true
	}
	aWild := strings.ContainsAny(a, "*?")
	bWild := strings.ContainsAny(b, "*?")
	if !aWild && !bWild {
		return a == b
	}
	if !aWild {
		ok, _ := path.Match(b, a)
		return ok
	}
	if !bWild {
		ok, _ := path.Match(a, b)
		return ok
	}
	// Both contain wildcards: check compatible literal prefix and suffix.
	aPre, _, _ := strings.Cut(a, "*")
	bPre, _, _ := strings.Cut(b, "*")
	minPre := min(len(aPre), len(bPre))
	if aPre[:minPre] != bPre[:minPre] {
		return false
	}
	aSuf := a[strings.LastIndex(a, "*")+1:]
	bSuf := b[strings.LastIndex(b, "*")+1:]
	minSuf := min(len(aSuf), len(bSuf))
	return aSuf[len(aSuf)-minSuf:] == bSuf[len(bSuf)-minSuf:]
}

// ---- plan parsing & validation ----

// ParsePlan decodes a plan.json payload.
func ParsePlan(raw []byte) (*Plan, error) {
	var p Plan
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("parse plan.json: %w", err)
	}
	return &p, nil
}

// ValidatePlan validates task IDs, disjoint ownership, acyclic dependencies
// (computing 1-indexed waves), and optional per-task model specs.
func ValidatePlan(p *Plan, cfg *config.Config) error {
	if p == nil {
		return errors.New("plan is nil")
	}
	if len(p.Tasks) == 0 {
		return errors.New("plan has no tasks")
	}
	var errs []error
	for _, g := range p.Frozen {
		if _, err := ExpandBraces(g); err != nil {
			errs = append(errs, fmt.Errorf("frozen glob %q: %w", g, err))
		}
	}
	seenID := map[string]bool{}
	for i := range p.Tasks {
		t := &p.Tasks[i]
		if !TaskIDPattern.MatchString(t.ID) {
			errs = append(errs, fmt.Errorf("task %q: ID must match %s", t.ID, TaskIDPattern.String()))
		}
		if t.ID == "lead" || t.ID == "reviewer" {
			errs = append(errs, fmt.Errorf("task %q: reserved task ID", t.ID))
		}
		if seenID[t.ID] {
			errs = append(errs, fmt.Errorf("duplicate task ID %q", t.ID))
		}
		seenID[t.ID] = true
		if strings.TrimSpace(t.Description) == "" {
			errs = append(errs, fmt.Errorf("task %q: empty description", t.ID))
		}
		if len(t.Owns) == 0 {
			errs = append(errs, fmt.Errorf("task %q: owns must not be empty", t.ID))
		}
		for _, g := range t.Owns {
			if _, err := ExpandBraces(g); err != nil {
				errs = append(errs, fmt.Errorf("task %q owns %q: %w", t.ID, g, err))
			}
			for _, f := range p.Frozen {
				if GlobsIntersect(g, f) {
					errs = append(errs, fmt.Errorf("task %q owns %q overlaps frozen path %q", t.ID, g, f))
				}
			}
		}
		if cfg != nil && strings.TrimSpace(t.Model) != "" {
			if _, err := ParseWorkerSpec(cfg, t.Model); err != nil {
				errs = append(errs, fmt.Errorf("task %q model %q: %w", t.ID, t.Model, err))
			}
		}
	}
	// Pairwise disjoint ownership across tasks.
	for i := 0; i < len(p.Tasks); i++ {
		for j := i + 1; j < len(p.Tasks); j++ {
			for _, gi := range p.Tasks[i].Owns {
				for _, gj := range p.Tasks[j].Owns {
					if GlobsIntersect(gi, gj) {
						errs = append(errs, fmt.Errorf("ownership overlap between %q (%s) and %q (%s)", p.Tasks[i].ID, gi, p.Tasks[j].ID, gj))
					}
				}
			}
		}
	}
	if _, err := ComputeWaves(p); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// ComputeWaves verifies depends_on references and acyclicity, setting 1-indexed Wave on every task.
func ComputeWaves(p *Plan) (int, error) {
	byID := make(map[string]*TaskSpec, len(p.Tasks))
	for i := range p.Tasks {
		byID[p.Tasks[i].ID] = &p.Tasks[i]
		p.Tasks[i].Wave = 0
	}
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	color := make(map[string]int, len(p.Tasks))
	var dfs func(id string) (int, error)
	dfs = func(id string) (int, error) {
		switch color[id] {
		case visiting:
			return 0, fmt.Errorf("dependency cycle involving task %q", id)
		case visited:
			return byID[id].Wave, nil
		}
		color[id] = visiting
		t := byID[id]
		wave := 1
		for _, dep := range t.DependsOn {
			if dep == id {
				return 0, fmt.Errorf("task %q depends on itself", id)
			}
			if byID[dep] == nil {
				return 0, fmt.Errorf("task %q depends on unknown task %q", id, dep)
			}
			dw, err := dfs(dep)
			if err != nil {
				return 0, err
			}
			if dw+1 > wave {
				wave = dw + 1
			}
		}
		t.Wave = wave
		color[id] = visited
		return wave, nil
	}
	total := 0
	for i := range p.Tasks {
		w, err := dfs(p.Tasks[i].ID)
		if err != nil {
			return 0, err
		}
		if w > total {
			total = w
		}
	}
	return total, nil
}

// ---- worker prompts ----

// BuildWorkerBrief generates the deterministic prompt for one worker task.
func BuildWorkerBrief(runID string, plan *Plan, task TaskSpec) string {
	var b strings.Builder
	title := task.Title
	if title == "" {
		title = task.ID
	}
	fmt.Fprintf(&b, "# Task: %s — %s (team %s, wave %d)\n", task.ID, title, runID, task.Wave)
	fmt.Fprintf(&b, "You own ONLY: %s\n", strings.Join(task.Owns, ", "))
	if len(plan.Frozen) > 0 {
		fmt.Fprintf(&b, "Read-only frozen paths (do not edit): %s\n", strings.Join(plan.Frozen, ", "))
	}
	if len(task.Reads) > 0 {
		fmt.Fprintf(&b, "Helpful context to read: %s\n", strings.Join(task.Reads, ", "))
	}
	fmt.Fprintf(&b, "\n## Your task\n%s\n", strings.TrimSpace(task.Description))
	b.WriteString("\n## Rules\n")
	fmt.Fprintf(&b, "- Edit ONLY files matching your owned paths. Need a change outside them? Write it as a bullet list in `%s` (in the repo root) with the reason.\n", RequestsFile)
	if strings.TrimSpace(task.Check) != "" {
		fmt.Fprintf(&b, "- Run your check and make sure it passes: `%s`\n", task.Check)
	}
	b.WriteString("- Commit your changes cleanly when done.\n")
	b.WriteString("- Final message: what you built, how you verified it, and anything uncertain.\n")
	return b.String()
}

// BuildHandoverBrief wraps the original brief for a replacement worker continuing in the same worktree.
func BuildHandoverBrief(origBrief, baseCommit, prevModel, lastMessage string) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(origBrief))
	b.WriteString("\n\n## Handover context\n")
	fmt.Fprintf(&b, "A previous worker (%s) already made progress in this worktree. Inspect `git diff %s` and `git log -n 5` before editing.\n", prevModel, baseCommit)
	if msg := strings.TrimSpace(lastMessage); msg != "" {
		if len(msg) > 1200 {
			msg = msg[:1200] + "…"
		}
		fmt.Fprintf(&b, "Previous worker's last message:\n%s\n", msg)
	}
	b.WriteString("Continue from its progress; do not redo finished work.\n")
	return b.String()
}

// BuildFixBrief formats a check failure for a follow-up fix round on the same worker.
func BuildFixBrief(task TaskSpec, checkCmd, failureOutput string, round int) string {
	out := strings.TrimSpace(failureOutput)
	if len(out) > 6000 {
		out = out[len(out)-6000:]
	}
	return fmt.Sprintf("Check failed (fix round %d) for task %q.\nCommand: `%s`\n\nOutput:\n```\n%s\n```\n\nFix the failure strictly inside your owned files (%s), verify the check passes, and commit your fix.",
		round, task.ID, checkCmd, out, strings.Join(task.Owns, ", "))
}

// BuildOwnershipViolationPrompt tells a worker to revert out-of-bounds edits.
func BuildOwnershipViolationPrompt(violations []string) string {
	return fmt.Sprintf("Ownership violation: you modified files outside your task's owned paths:\n- %s\n\nRevert those changes (`git checkout -- ...` / remove untracked files). If you need any of those files changed, add a bullet to `%s` explaining why.",
		strings.Join(violations, "\n- "), RequestsFile)
}
