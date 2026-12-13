// Package team implements `relay team`: deterministic multi-agent orchestration
// with a planning/contract lead, parallel worktree workers, wave integration,
// failure routing, and quota failover.
package team

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"regexp"
	"time"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/race"
	"github.com/atakanttl/relay/internal/state"
)

// Run phases.
const (
	PhasePlanning       = "planning"
	PhaseReview         = "review"
	PhaseContract       = "contract"
	PhaseContractReview = "contract-review"
	PhaseBuilding       = "building"
	PhaseReviewing      = "reviewing"
	PhaseDone           = "done"
	PhasePaused         = "paused"
	PhaseWaitingQuota   = "waiting-quota"
	PhaseNeedsYou       = "needs-you"
	PhaseStopped        = "stopped"
)

// Task statuses.
const (
	TaskQueued    = "queued"
	TaskRunning   = "running"
	TaskChecking  = "checking"
	TaskFixing    = "fixing"
	TaskBlocked   = "blocked"
	TaskMerged    = "merged"
	TaskFailed    = "failed"
	TaskEscalated = "escalated"
)

// Quota limit behaviors (--on-limit).
const (
	OnLimitSwitch = "switch"
	OnLimitWait   = "wait"
	OnLimitStop   = "stop"
)

// RequestsFile is the worktree-root side channel workers use to request changes
// outside their owned files (§7.4). Exempt from ownership checks and never committed.
const RequestsFile = "RELAY_REQUESTS.md"

// StagingPlanFile is the temporary file inside the integration worktree where
// the lead writes plan.json before relay moves it into the run state directory.
const StagingPlanFile = ".relay-plan.json"

// TaskIDPattern enforces <= 20 chars so session names `<runID>-<taskID>` and
// handover suffixes (`<runID>-<taskID>-2`) always stay within state.ValidateName (32 chars).
var TaskIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,19}$`)

// TOCSection describes one Markdown heading in spec.md.
type TOCSection struct {
	ID        string `json:"id"`               // stable ID such as "S1", "S2.1"
	Level     int    `json:"level"`            // heading level 1..6
	Title     string `json:"title"`            // raw heading title without leading '#'
	Path      string `json:"path"`             // full heading breadcrumb, e.g. "7 Lifecycle > 7.2 Contract"
	StartLine int    `json:"start_line"`       // 1-indexed line number in spec.md
	EndLine   int    `json:"end_line"`         // inclusive 1-indexed end line in spec.md
	Number    string `json:"number,omitempty"` // optional leading section number such as "7.2"
}

// Spec holds the snapshotted user input (inline prompt, file, stdin, or combination).
type Spec struct {
	Source  string       `json:"source"`            // file path, "inline", "stdin", or "file+prompt"
	Content string       `json:"content,omitempty"` // omitted in run.json (stored in spec.md)
	TOC     []TOCSection `json:"toc,omitempty"`
}

// Plan is the structured task graph produced by the lead in Turn 1 (§8).
type Plan struct {
	Version  int           `json:"version"`
	Spec     string        `json:"spec,omitempty"`
	Summary  string        `json:"summary"`
	Parallel ParallelSpec  `json:"parallel"`
	Check    string        `json:"check,omitempty"`
	Contract *ContractSpec `json:"contract,omitempty"`
	Tasks    []TaskSpec    `json:"tasks"`
}

// ParallelSpec captures the lead's dynamic parallelism proposal (§7.7).
type ParallelSpec struct {
	Workers int    `json:"workers"`
	Reason  string `json:"reason"`
}

// ContractSpec describes shared frozen code and optional replaceable stubs (§7.2, §8).
type ContractSpec struct {
	Description string   `json:"description"`
	Owns        []string `json:"owns"`
	Scaffolds   []string `json:"scaffolds,omitempty"`
	Check       string   `json:"check,omitempty"`
}

// TaskSpec defines one unit of work owned by a worker (§8).
type TaskSpec struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	Owns         []string `json:"owns"`
	Reads        []string `json:"reads,omitempty"`
	SpecSections []string `json:"spec_sections,omitempty"`
	DependsOn    []string `json:"depends_on,omitempty"`
	Size         string   `json:"size"` // "small" or "large"
	Check        string   `json:"check,omitempty"`
	Model        string   `json:"model,omitempty"` // assigned by relay, editable at checkpoint
	Wave         int      `json:"wave,omitempty"`  // derived by topological sort (1-indexed)
}

// ModelRef is a resolved model specification with its subscription plan key.
type ModelRef struct {
	Spec    string `json:"spec"`             // canonical user-facing spec, e.g. "pi:hydrogen" or "codex:astra@xhigh"
	Brand   string `json:"brand"`            // normalized agent brand
	Model   string `json:"model"`            // concrete CLI model ID
	Effort  string `json:"effort,omitempty"` // resolved or overridden effort
	PlanKey string `json:"plan_key"`         // subscription quota key (§9.3)
}

// Hold records an active quota hold on a subscription plan key (§9.3).
type Hold struct {
	PlanKey string    `json:"plan_key"`
	Until   time.Time `json:"until"`
	Reason  string    `json:"reason,omitempty"`
	Source  string    `json:"source,omitempty"` // e.g. "codex:luna"
}

// RunConfig stores the run's effective options and pools.
type RunConfig struct {
	Preset           string   `json:"preset,omitempty"`
	LeadSelf         bool     `json:"lead_self,omitempty"`
	LeadPool         []string `json:"lead_pool"`
	WorkerPool       []string `json:"worker_pool"`
	LargePool        []string `json:"large_pool,omitempty"`
	ReviewerPool     []string `json:"reviewer_pool,omitempty"`
	CheckOverride    string   `json:"check_override,omitempty"`
	ParallelOverride int      `json:"parallel_override,omitempty"`
	OnLimit          string   `json:"on_limit"`
	FixRounds        int      `json:"fix_rounds"`
	ReviewContract   bool     `json:"review_contract,omitempty"`
	AutoApprove      bool     `json:"auto_approve,omitempty"`
	TurnTimeoutSec   int      `json:"turn_timeout_sec,omitempty"`
	CheckTimeoutSec  int      `json:"check_timeout_sec,omitempty"`
}

// RunState is the canonical persisted state in ~/.local/state/relay/teams/<id>/run.json.
// Written atomically by the runner only (§11).
type RunState struct {
	ID                  string                `json:"id"`
	Repo                string                `json:"repo"`
	BaseBranch          string                `json:"base_branch"`
	BaseCommit          string                `json:"base_commit"`
	IntegrationBranch   string                `json:"integration_branch"`
	IntegrationWorktree string                `json:"integration_worktree"`
	Backend             string                `json:"backend"` // pinned "hc" or "headless"
	SpecSource          string                `json:"spec_source"`
	TOC                 []TOCSection          `json:"toc,omitempty"`
	Config              RunConfig             `json:"config"`
	Phase               string                `json:"phase"`
	PrevPhase           string                `json:"prev_phase,omitempty"` // restored on resume from paused/waiting-quota
	CurrentWave         int                   `json:"current_wave,omitempty"`
	TotalWaves          int                   `json:"total_waves,omitempty"`
	NeedsYouReason      string                `json:"needs_you_reason,omitempty"`
	LeadSession         string                `json:"lead_session,omitempty"`
	LeadModel           ModelRef              `json:"lead_model"`
	LeadInputTokens     int                   `json:"lead_input_tokens,omitempty"`
	LeadOutputTokens    int                   `json:"lead_output_tokens,omitempty"`
	LeadCostUSD         float64               `json:"lead_cost_usd,omitempty"`
	ReviewerSession     string                `json:"reviewer_session,omitempty"`
	ReviewerModel       *ModelRef             `json:"reviewer_model,omitempty"`
	ContractMerged      bool                  `json:"contract_merged,omitempty"`
	ContractDiff        *race.DiffStat        `json:"contract_diff,omitempty"`
	Tasks               map[string]*TaskState `json:"tasks,omitempty"`
	Holds               map[string]Hold       `json:"holds,omitempty"`
	MainRepoWarning     string                `json:"main_repo_warning,omitempty"`
	CreatedAt           time.Time             `json:"created_at"`
	UpdatedAt           time.Time             `json:"updated_at"`
	FinishedAt          *time.Time            `json:"finished_at,omitempty"`
	ControlOffset       int64                 `json:"control_offset,omitempty"`
	GlobalFixRound      int                   `json:"global_fix_round,omitempty"`
	ReviewRouted        bool                  `json:"review_routed,omitempty"`
}

// TaskState tracks the runtime execution of one TaskSpec.
type TaskState struct {
	ID           string            `json:"id"`
	Title        string            `json:"title"`
	Wave         int               `json:"wave"`
	Size         string            `json:"size"`
	Status       string            `json:"status"`
	Model        ModelRef          `json:"model"`
	SwitchedFrom string            `json:"switched_from,omitempty"`
	Session      string            `json:"session,omitempty"`
	Attempt      int               `json:"attempt,omitempty"` // incremented on handover
	Worktree     string            `json:"worktree,omitempty"`
	Branch       string            `json:"branch,omitempty"`
	BaseCommit   string            `json:"base_commit,omitempty"`
	FixRounds    int               `json:"fix_rounds,omitempty"`
	Diff         *race.DiffStat    `json:"diff,omitempty"`
	Check        *race.CheckResult `json:"check,omitempty"`
	LastMessage  string            `json:"last_message,omitempty"`
	LastError    string            `json:"last_error,omitempty"`
	InputTokens  int               `json:"input_tokens,omitempty"`
	OutputTokens int               `json:"output_tokens,omitempty"`
	CostUSD      float64           `json:"cost_usd,omitempty"`
	StartedAt    *time.Time        `json:"started_at,omitempty"`
	FinishedAt   *time.Time        `json:"finished_at,omitempty"`
}

// Event is one line in events.jsonl (§11).
type Event struct {
	Timestamp time.Time `json:"ts"`
	Kind      string    `json:"kind"` // phase, task, check, switch, quota, request, control_ack, error, info
	TaskID    string    `json:"task_id,omitempty"`
	CmdID     string    `json:"cmd_id,omitempty"`
	OK        *bool     `json:"ok,omitempty"`
	Message   string    `json:"message"`
}

// Control command actions written to control.jsonl (§11).
const (
	CmdApprove  = "approve"
	CmdSendLead = "send-lead"
	CmdAssign   = "assign"
	CmdSwap     = "swap"
	CmdWorkers  = "workers"
	CmdPause    = "pause"
	CmdResume   = "resume"
	CmdStop     = "stop"
	CmdParallel = "parallel"
)

// ControlCmd is one line in control.jsonl sent by a CLI or TUI client.
type ControlCmd struct {
	ID        string    `json:"cmd_id"`
	Timestamp time.Time `json:"ts"`
	Action    string    `json:"action"`
	Target    string    `json:"target,omitempty"`  // task ID, "lead", or "reviewer"
	Model     string    `json:"model,omitempty"`   // model spec for swap
	Workers   []string  `json:"workers,omitempty"` // pool update for assign/workers
	Large     []string  `json:"large,omitempty"`   // optional large pool update
	Message   string    `json:"message,omitempty"` // notes for send-lead
	Parallel  int       `json:"parallel,omitempty"`
}

// PathMatcher tests whether a repo-relative slash path matches a glob pattern.
type PathMatcher func(pattern, path string) bool

// Spawner abstracts backend session creation for runner tests.
type Spawner func(ctx context.Context, cfg *config.Config, opts backend.SpawnOpts) (*backend.TurnResult, error)

// Sender abstracts backend follow-up turns for runner tests.
type Sender func(ctx context.Context, cfg *config.Config, opts backend.SendOpts) (*backend.TurnResult, error)

// Killer abstracts backend session termination for runner tests.
type Killer func(name string) error

// Reconciler abstracts backend session reconciliation for runner tests.
type Reconciler func() ([]*state.Session, error)

// Dir returns <state.Dir()>/teams.
func Dir() (string, error) {
	base, err := state.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "teams"), nil
}

// ValidateID checks a team run ID against the canonical session-name grammar.
func ValidateID(id string) error {
	return state.ValidateName(id)
}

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

// GenerateID creates a short unique run ID like "t4k2" (4 chars: 't' + 3 hex/alnum chars,
// keeping session names short and readable).
func GenerateID() (string, error) {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate team run id: %w", err)
	}
	return "t" + hex.EncodeToString(b[:])[:3], nil
}
