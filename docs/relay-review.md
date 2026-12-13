# Relay — Executive Review & Prioritized Roadmap

**Bottom line:** **Strong build — pursue and harden.** Relay is a genuinely differentiated, high-leverage tool because it rejects the two heaviest traps of modern multi-agent frameworks: re-implementing an LLM harness around raw API keys, and paying an LLM "manager" millions of tokens to coordinate workers. Instead, it treats the five coding CLIs you already pay for (**Pi**, **Codex**, **Claude Code**, **Antigravity (`agy`)**, **OpenCode**) as persistent local workers and puts **deterministic Go code** in charge of isolation, merging, checks, failure routing, and subscription failover.

For full codebase evidence and detailed implementation specs, see the two companion deep dives:
- [docs/review/strengths-and-architecture.md](review/strengths-and-architecture.md) — architecture snapshot, code-level strengths, concrete bugs, and structural risks.
- [docs/review/feature-proposals.md](review/feature-proposals.md) — 26 scoped feature proposals with effort/impact ratings and design sketches.

---

## 1. Overall Verdict: Why Relay Is Differentiated

Generic multi-agent frameworks (LangGraph, CrewAI, AutoGen, or custom orchestrator loops) assume pay-as-you-go API keys, re-build file/shell tools from scratch, and burn massive context budgets having an LLM supervisor read diffs and babysit workers. Relay flips all three assumptions:

1. **Subscription-first, zero-proxy architecture:** By shelling out to official CLIs via existing local logins, relay inherits each vendor's native tools, prompt caching, and auth refresh while spreading parallel work across flat-rate subscriptions (`chatgpt`, `claude`, `google-ultra`, `agy-*`, `opencode-go`) instead of API billing.
2. **Persistence without a daemon:** `spawn` → `send` → `attach` → `kill` keeps sessions warm—either as live interactive PTYs inside Herdr (`hc`) or via native resumable session IDs outside it—eliminating cold-start re-exploration on follow-up turns without running an always-on background server.
3. **Zero-token deterministic orchestration:** In `relay team`, LLMs are restricted to bounded, high-leverage turns (planning, frozen contract, isolated task build, optional review). All wave scheduling, static glob ownership enforcement, integration merges, failure attribution, and quota failover run in plain Go (~20.4k prod LOC, ~9.8k test LOC, only 4 direct external dependencies).

---

## 2. Top Strong Aspects

- **Rigorous concurrency and session lifecycle hygiene:** Atomic session reservation with 8-byte `Generation` tokens (`internal/state/state.go`) prevents stale processes from clobbering recycled names; per-session `flock` files serialize `send`/`attach`; and pre-launch vs. post-launch rollback guarantees (`internal/backend/backend.go`) never delete a worktree once a child agent has run.
- **Structured transcript intelligence over brittle screen scraping:** For `pi`, `claude`, and `codex`, replies, deduplicated token usage, and two-tier quota signals (`internal/backend/transcript.go`, `quota.go`) are parsed from JSONL transcripts—including a 95% usage early warning—falling back to 500-line Herdr terminal capture only for `agy`/`opencode` or missing files.
- **Dual-backend reach (`hc` + headless) behind one CLI & skill boundary:** Inside Herdr, relay coordinates live interactive terminals via turn-counter tracking and protocol-aware PTY attach (`Ctrl+Q` across legacy/Kitty/`modifyOtherKeys` escapes). Outside Herdr, it degrades to native resumable CLI flags. `skill/SKILL.md` enforces clean coexistence: native subagents stay native; `relay` is invoked only for cross-CLI delegation or inside Pi.
- **Apples-to-apples competitive evaluation (`relay race`):** Spawns up to 6 agents from the exact same `BaseCommit` in isolated worktrees, serializes checks by default to prevent port/CPU contention, ranks deterministically (check → status → diff size → speed), and keeps winning/losing sessions alive for follow-ups before an explicit `race pick --merge`.
- **Mathematically enforced team ownership (`relay team`):** `internal/team/glob.go` uses memoized DP glob intersection—not string prefixes—to prove pairwise disjoint file ownership across tasks and contracts before a single worker spawns. Workers use `RELAY_REQUESTS.md` as a clean side-channel for cross-cutting edits, while detached `setsid` runners and `O_APPEND` JSONL logs let runs survive closed terminals.
- **Automation- and operator-ready UX:** Nearly every command supports `--json`, recovery/kill paths run before `config.Load()` (so broken config never locks out cleanup), `CleanGitEnv` + `SanitizeDisplayText` harden git/terminal boundaries, and the 3-tab Bubble Tea TUI syncs per-model effort capabilities (`pi --mode rpc`, CLI caches) asynchronously without blocking.

---

## 3. Key Risks & Gaps to Watch

Synthesizing the architectural audit and feature review surfaces five main risk areas:

1. **Fragile coupling to five fast-moving CLIs:** Agent flags, private model caches (`~/.codex/models_cache.json`, `~/.claude/cache/model-catalog/*`), internal JSONL schemas, Codex's 90-second heuristic rollout matching, and `agy`/`opencode` TUI screen-scraping heuristics all break silently when upstream CLIs ship updates. Fresh installs also hit machine-specific hardcoded defaults in `DefaultConfig()` until `relay sync` is run.
2. **Broad auto-approve blast radius & unreviewed `--yes` checks:** Subagents default to edit/auto-approve flags (`--permission-mode acceptEdits`, `--approve-for-me`, `--auto`), worktrees are logical git isolation rather than OS sandboxes, and `relay team --yes` executes Lead-generated `check` commands via `sh -c` without human review. Reviewers also have no real read-only CLI mode—mutations are only detected after the fact.
3. **Concrete bugs and `hc`-vs-headless parity gaps:**
   - *Headless bugs:* `pi` spawns with `--session <transcriptPath>` while `attach` passes `--session-id <syntheticID>` (breaking resume); headless `codex` never populates `TranscriptPath` (disabling structured quota detection and 95% early warnings).
   - *Team runner & state bugs:* TUI team controls (`team_tab.go`, `team_plan.go`) call `SendControl` without `EnsureRunner`/`WaitForControlAck` (silently dropping commands if the runner died); `runner.review()` records findings without routing fixes back to owners (leaving design §7.8 unfinished); `globalRound` is in-memory only; and `BuildRepoOverview` omits `CleanGitEnv`.
   - *Asymmetry:* `--bg`, `wait --any/--all`, and live `read` peeking only work on `hc`, while `Reconcile()` never checks dead headless `WorkerPID`s.
4. **Git worktree friction & state accumulation:** Sibling `<repo>-relay-*` directories clutter workspaces; fresh worktrees lack `.env`, `node_modules`, or `.venv`; ignored build/test artifacts (`.DS_Store`, `__pycache__`) block `kill`/`prune` from removing untouched worktrees; `MeasureDiff` leaves `intent-to-add` entries in the index; and `rXXX`/`tXXX` records never auto-prune (while `relay prune --stale` can accidentally kill idle team workers).
5. **Static cross-wave rigidity & Go-skewed attribution:** Requiring pairwise disjoint `owns` even across sequential `depends_on` waves makes wiring files (`main.go`, lockfiles) awkward. `BuildRepoOverview` truncates `git ls-files` at 200 files, and `AttributeFailure` favors `path:line` and Go `FAIL <pkg>` output over Python/JS/Rust error formats.

---

## 4. Prioritized Feature Roadmap & Non-Goals

> *Synthesis note:* The roadmap below reconciles the Wave 1 deep dives by placing **bug fixes for existing promises** alongside high-leverage **Now** quick wins, pairing **Permission Profiles** with a lightweight internal **Brand Adapter** table in **Next** (rather than gating profiles on a full 6th-harness rewrite), and addressing **worktree/attribution friction** directly.

### Now — Quick Wins & High-Leverage Fixes (1–2 weeks)
- **Fix concrete reliability bugs on the existing surface:** Fix headless `pi` `--session` attach, populate `TranscriptPath` on headless `codex` for structured quota tracking, wire `EnsureRunner` + `WaitForControlAck` into TUI team controls, persist `globalRound` in `run.json`, use `CleanGitEnv` in `BuildRepoOverview`, and prevent `relay prune` from killing active team sessions.
- **`relay doctor` (`--json`, `--fix`):** Single command validating installed CLIs, login health, `hc`/git versions, `Default`/alias resolution against synced models, stale locks, and team roster coverage—catching setup failures before a race or team run burns quota.
- **Finish team reviewer routing (design §7.8):** Route `runner.review()` findings via `AttributeFailure` to owning workers for one bounded fix round + integration check (`NO FINDINGS` fast-path; `--review-mode report` to keep today's log-only behavior).
- **Token/cost budgets (`--budget`):** Enforce total token or USD caps across `relay team` (80% warning, 100% suspend to `needs-you`) and per-entry caps in `relay race` using metrics relay already tracks.
- **`relay race recheck`:** Re-measure diff, checks, and token stats after `relay send` follow-ups so `race pick` never decides on stale frozen scoreboards.
- **Lightweight event hooks (`team.hook`) & passive quota gauges:** Run a user shell hook on key state transitions (`needs-you`, `review`, `waiting-quota`, `done`, `race-done`) instead of building OS-specific notifiers, and surface cached `QuotaInfo` warnings in `relay ls` and the TUI header.

### Next — Core Capability Upgrades
- **Permission profiles (`read-only` / `edit` / `full`) + internal adapter table:** Consolidate scattered `switch brand` CLI/transcript logic into a clean internal registry and map explicit profiles to each CLI's native flags/sandboxes (`claude --permission-mode plan`, Codex read-only sandbox, OpenCode without `--auto`). Default team reviewers and race judges to `read-only` (refusing or scratch-guarding brands without a native mode), and require explicit confirmation on Lead-proposed `check` commands when `--yes` is used.
- **Headless `--bg` and `relay wait --any|--all` parity:** Extract `team.LaunchRunnerProcess` into a shared detached-turn runner (`relay _turn`) and check `WorkerPID` in `Reconcile()`, making parallel fan-out work identically outside Herdr.
- **Persistent local usage ledger (`relay usage`):** Append per-turn token, cost, duration, and `plan_key` records to `~/.local/state/relay/usage.jsonl` before `kill`/`prune` erases session state.
- **Cross-agent `relay handoff` & `relay fork`:** Promote `team/switch.go`'s WIP-snapshot + handover-brief flow to standalone sessions so users can switch subscriptions mid-task without losing worktree context.
- **Worktree hygiene & non-Go failure attribution:** Add an optional repo worktree bootstrap hook (or `.env`/cache symlink config), ignore common untracked caches during clean-worktree detection, avoid mutating the index on read-only diffs, and expand `AttributeFailure` patterns for Python, TypeScript/Jest, and Rust.
- **Exportable reports, forge PRs, and richer `race` mechanics:** Add `relay team|race report` (Markdown/JSON), `finish --pr` / `pick --pr` via `gh`/`glab` CLI, `relay race stats` (historical win rates from local records), best-of-N (`claude:sonnet*3`), and multiple weighted `--check` commands.

### Later — Bigger Bets
- **Interactive task replanning (`relay team replan`) & structured requests (`RELAY_REQUESTS.md v2`):** Allow a bounded Lead turn to split/re-own a stuck unmerged task (with full glob validation and approval checkpoint), deduplicate/batch worker requests (`[dep]`, `[contract]`), and relax disjoint ownership across strictly sequential `depends_on` waves where safe.
- **Judge agent for races (`relay race --judge`):** Once `read-only` profiles exist, allow an optional cross-vendor judge turn with a rubric to rank passing diffs alongside mechanical metrics (advisory only—user still picks).
- **TUI Races tab, live transcript tail, and scrollable diff pager:** Bring `race` visibility, live `relay read` tailing, and check-log/diff paging into the TUI without bloating `tui.go`.
- **Polish & lifecycle cleanup:** `relay team notes` (route human review bullets to owning workers), `relay race graft` (whole-file checkout from losing entries), toolchain-aware monorepo check suggestions, shell completions, and `relay gc` for aging records/branches.

### Explicit Non-Goals (Protect Relay's Simplicity)
1. **No relay-owned LLM client or API-key proxy:** Value comes from reusing existing CLI logins and native harnesses.
2. **No LLM orchestrator loop for `relay team`:** Deterministic Go owns scheduling, merges, and retries; any Lead intervention (planning, escalation, replan) stays a single bounded turn.
3. **No always-on daemon, web dashboard, or SaaS control plane:** Per-run detached processes + local JSON/JSONL files are sufficient and crash-safe.
4. **No custom OS container/seccomp/VM sandbox:** Map onto each CLI's native sandbox/permission modes rather than maintaining virtualization infrastructure.
5. **No cross-vendor transcript translation or free-form agent chat:** Handovers transfer state via git worktrees + concise briefs; workers coordinate strictly through contracts, branches, and `RELAY_REQUESTS.md`.
6. **No automatic merges or hunk-level conflict resolution:** `finish` and `race pick` remain explicit human checkpoints, and disjoint ownership keeps merges conflict-free by design.
