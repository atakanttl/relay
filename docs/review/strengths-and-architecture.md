# Relay — Concept, Architecture, and Strengths Review

> Codebase review covering product thesis, architectural strengths, implementation-level sharp edges, and structural risks. All findings are grounded in direct inspection of `README.md`, `skill/SKILL.md`, `docs/team-design.md`, `cmd/relay/*`, and `internal/{backend,config,race,state,sync,team,tui}/*`.

---

## Executive Summary & Architecture Snapshot

**relay** is a focused, single-binary Go CLI and Bubble Tea TUI (~20.4k lines of production Go, ~9.8k lines of tests, only 4 direct external dependencies in `go.mod`: `bubbletea`, `lipgloss`, `x/term`, `creack/pty`) that turns five existing coding agent CLIs — **Pi**, **Codex**, **Claude Code**, **Antigravity (`agy`)**, and **OpenCode** — into persistent, addressable subagents and deterministic multi-agent workflows.

| Package | Prod LOC | Test LOC | Primary Responsibility |
|---|---:|---:|---|
| `cmd/relay` | 2,516 | 1,194 | CLI subcommands (`spawn`/`send`/`wait`/`read`/`attach`/`ls`/`prune`/`kill`, `race`, `team`, `sync`/`models`/`effort`) |
| `internal/backend` | 4,030 | 1,374 | Dual `hc`/headless execution, PTY attach, JSONL transcript parsing, quota detection, worktrees, sanitization |
| `internal/team` | 4,946 | 3,207 | Deterministic Go orchestrator: spec/TOC slicing, glob algebra, plan validation, wave runner, merges, failover |
| `internal/tui` | 5,514 | 1,178 | 3-tab Bubble Tea TUI (`Models & Aliases`, `Sessions`, `Teams`), model picker, plan review, wizard, presets |
| `internal/race` | 1,528 | 2,205 | Worktree-isolated competitive evaluation, check runner, deterministic ranking, `pick --merge` / `clean` |
| `internal/config` | 884 | 383 | XDG config store (`flock` + atomic writes), brand aliases, per-model efforts, `plan_key` mapping, pools |
| `internal/sync` | 582 | 126 | Multi-CLI model & thinking/effort capability discovery (`pi --mode rpc`, caches, CLI listings) |
| `internal/state` | 411 | 133 | Generation-guarded `sessions.json` store, per-session locks, canonical name validation |

**Verdict in brief:** Relay's thesis is unusually well-aimed. Instead of building yet another LLM agent framework or API proxy, it treats installed agent CLIs as stateful local workers and layers three genuinely useful primitives on top: **persistent cross-CLI sessions**, **worktree-isolated racing**, and **zero-token deterministic team orchestration**. Its Go engineering is disciplined (atomic file writes, `flock` concurrency, generation guards, process-group teardown, clean test seams). Its primary risks are **upstream coupling to five fast-moving CLIs**, **broad auto-approve permissions without OS sandboxing**, **Herdr (`hc`) vs. headless parity gaps**, and a handful of **concrete bugs and design-vs-implementation gaps** detailed in §3.

---

## 1. Product Thesis & Positioning

### Why the core idea works

Most multi-agent coding tools assume you hold pay-as-you-go API keys and route everything through a unified HTTP proxy or custom agent loop. In practice, many individual developers and small teams already pay for multiple flat-rate or bundled CLI subscriptions (Claude Max/Pro, ChatGPT/Codex, Google AI Ultra / Antigravity, OpenCode Go, Pi multi-provider logins). Relay leans directly into that reality:

1. **Zero proxy, zero API-key lock-in, zero re-implementation of harnesses.** By shelling out to each vendor's official CLI (`pi`, `codex`, `claude`, `agy`, `opencode`) using existing local logins, relay inherits each harness's native toolset, prompt caching, auth refresh, and model-specific tuning without scraping OAuth tokens or proxying endpoints.
2. **Persistence as a first-class primitive.** One-shot CLI invocations throw away file exploration and reasoning state on every follow-up. Relay's `spawn` → `send` → `attach` → `kill` lifecycle keeps sessions warm (live PTYs inside Herdr or native resumable conversation IDs outside Herdr), turning cross-vendor delegation into an iterative conversation rather than repeated cold starts.
3. **Subscription spreading & quota resilience.** Flat-rate subscriptions have rolling rate windows (e.g., 5-hour caps). Relay models this explicitly via `plan_key` (`chatgpt`, `claude`, `google-ultra`, `agy-gemini`, `agy-3p`, `opencode-go`) in `internal/config/team.go`, allowing `relay team` to distribute parallel waves across separate quota buckets and automatically failover when one bucket saturates.
4. **Replacing the LLM orchestrator with plain Go.** As documented in `docs/team-design.md` §1, manual multi-agent builds suffer from an acute "orchestrator tax" (e.g., ~9.3M cached input tokens on an Opus orchestrator vs. ~208k/84k tokens across 4 workers) because an LLM manager re-reads growing transcripts and diffs on every turn. Relay keeps LLMs strictly in bounded, high-leverage roles (planning, writing a shared contract, building isolated tasks, optional review) and moves scheduling, ownership enforcement, merging, testing, failure routing, and failover into deterministic Go code costing **0 tokens**.
5. **Graceful coexistence with native subagents.** Rather than trying to replace Claude Code's or Codex's built-in subagents, `skill/SKILL.md` establishes a strict routing boundary: use native subagents for same-harness delegation; call `relay` only when crossing harnesses or when running in Pi (which has no native subagent mechanism).

### Who benefits most

- **Pi users** who want subagent delegation and multi-model fan-out without leaving Pi.
- **Multi-subscription power users** juggling 2–5 coding plans who want second opinions, cross-vendor code review, competitive `relay race` comparisons, or parallel `relay team` builds that drain multiple quota pools simultaneously.
- **Herdr (`hc`) terminal multiplexer users**, who unlock relay's richest interactive capabilities (background spawns, `wait --any`/`--all`, live peeking, seamless `Ctrl+Q` attach/detach).
- **Teams/developers valuing auditability and local control**, where everything lives in inspectable JSON/JSONL files under `~/.local/state/relay/` and standard git worktrees/branches rather than opaque SaaS orchestration state.

---

## 2. Strong Aspects (Evidence-Backed)

### 2.1 Persistent Sessions, Concurrency Hygiene, and Safe Attach

- **Atomic reservation & generation guards (`internal/state/state.go`, `internal/backend/backend.go`):** Before creating a git worktree or starting any subprocess, `SpawnContext` atomically reserves the session name via `state.PutNew` with an 8-byte random `Generation` token (`NewGeneration`). Subsequent updates (`UpdateGeneration`, `DeleteGeneration`) verify generation equality, preventing a stale/timed-out process from clobbering a recycled session name.
- **Per-session serialization (`state.WithSessionLock`):** `SendContext` and `attachHeadless` acquire an exclusive per-session `flock` in `<state>/locks/<name>.lock` (with stable lock inodes that are never unlinked while open), preventing concurrent `relay send` calls from corrupting a single CLI conversation ID.
- **Pre-launch vs. post-launch rollback discipline (`internal/backend/backend.go:250-303`):** If spawn fails *before* a child process starts, `preLaunchRollback` removes both the state entry and worktree. Once a child process has launched (`launched == true`), relay refuses to force-delete the worktree so potential edits or commits are never silently destroyed.
- **Protocol-aware interactive attach (`internal/backend/attach.go`):** For `hc` sessions, `AttachTerminal` proxies `hc attach` through a local PTY (`creack/pty`) with `SIGWINCH` forwarding and a stateful `detachScanner` that intercepts legacy `Ctrl+Q`/`Ctrl+\` as well as split Kitty keyboard protocol (`CSI u`) and xterm `modifyOtherKeys` escape sequences across `Read()` boundaries, then restores terminal modes (`\x1b[<u\x1b[?2004l`) on exit. For headless sessions, `attachHeadless` maps back to each CLI's interactive resume flags.
- **Recovery-first CLI dispatch (`cmd/relay/main.go:47-67`):** Inspection and cleanup commands (`read`, `ls`, `prune`, `kill`, `kill-all`, `race`, `team` read/clean paths) execute *before* `config.Load()`, ensuring operators can still inspect and stop runaway sessions even if `config.json` is malformed. `reorderFlags` (`cmd/relay/main.go:154-200`) allows natural flag placement after positional arguments while rejecting unknown `-flags` before `--` so typos like `--worktre` never silently turn into prompt text.

### 2.2 Dual Herdr (`hc`) + Headless Execution Architecture

- **Transparent backend selection (`internal/backend/backend.go:105-122`):** `DetectBackend("auto")` checks `$HC_TERMINAL_ID` and `hc` in `PATH`, seamlessly choosing live interactive Herdr terminals when inside Herdr and native resumable CLI sessions outside Herdr (e.g. Antigravity Desktop, plain terminals, CI).
- **Turn-counter-accurate Herdr coordination (`internal/backend/hc.go`, `hcwait.go`, `extras.go`):**
  - `hc` spawns tag terminals with `--label relay_gen=<gen>` so `Reconcile` verifies terminal ownership even if terminal addresses are reused.
  - `HCTurnBase` and `HCTurnConsumed` (`hcwait.go:93-112`, `scanHCChildren`) track Herdr's completed-turn counter so `relay wait --any` immediately drains children that already finished before blocking on `hc wait --children any --json`, avoids returning stale replies twice, and detects `"blocked"` terminals waiting on approvals.
  - Long waits loop in bounded `hcWaitChunkSecs` (120s) chunks with fast-return backoff (`pauseAfterFastReturn`) and distinct exit code `124` (`ErrStillRunning`) so callers can cleanly wait again.
  - `SpawnOpts.NoParent` (`hc.go:182-185`) intentionally clears `ParentTerminalID` for team workers so detached team runs never pollute an interactive caller's `relay wait --all/--any`.
- **Clean headless process management (`internal/backend/headless.go:278-305`):** Every headless turn runs in its own process group (`Setpgid: true`) with graceful `SIGTERM` → 1.5s grace → `SIGKILL` cancellation on timeout or context cancel, and records `WorkerPID` in `sessions.json` so `KillWithInfo` and team crash recovery can stop orphaned process trees.

### 2.3 JSONL Transcript Parsing, Usage Accounting, and Two-Tier Quota Detection

- **Structured reply extraction without truncation (`internal/backend/transcript.go`):** Rather than relying solely on terminal scrollback, `captureHCReply` reads full JSONL transcripts for `pi` (private generation-scoped file under `~/.local/state/relay/transcripts/`), `claude` (deterministic UUIDv4 passed via `--session-id`, located under `~/.claude/projects/*/<uuid>.jsonl`), and `codex` (atomically claimed rollout file under `~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl`).
- **Battle-hardened parsing details:**
  - `scanJSONLLines` streams with `bufio.Reader` and skips lines exceeding 16 MiB (`maxTranscriptLineBytes`) instead of aborting on huge base64 tool outputs (`bufio.Scanner` token-limit failure).
  - `parseClaudeTranscriptFile` deduplicates token counts by `message.id` (`usageByMsgID`) and groups multi-chunk text blocks sharing the same `message.id` so streaming assistant outputs aren't truncated or double-counted.
  - `parseCodexTranscriptFile` guards against capturing mid-turn progress text by checking `sawTurnStart && !turnCompleted` (waiting for `task_complete`).
  - `claimCodexTranscript` updates `sessions.json` under lock to claim an unclaimed rollout file matching normalized `CWD` and creation timestamp window.
- **False-positive-resistant two-tier quota detection (`internal/backend/quota.go`):**
  - *Tier 1 (structured, checked on every turn):* inspects Codex `token_count` events (`rate_limits.rate_limit_reached_type`, plus `used_percent >= 95%` early warning to proactively steer *new* tasks away from nearly exhausted plans), Claude `isApiErrorMessage` + `rate_limit`/`usage_limit_reached`/`<synthetic>`, and Pi `errorMessage`/`stopReason: "error"`. Because these check structured error metadata, normal agent output discussing "rate limits" in code or docs never triggers false positives.
  - *Tier 2 (text fallback, checked only on abnormal/empty turn end):* runs `quotaTextRe` + multi-format reset-time parsing (`after/in <dur>`, 12h clock with IANA timezone like `resets 1:30am (Europe/Istanbul)`, ISO-8601) only when `turnErr != nil` or output is empty.

### 2.4 `relay race`: Worktree-Isolated Competitive Evaluation

Implemented in `cmd/relay/race.go` and `internal/race/{parse,runner,measure,sort,pick,record}.go`:

- **Apples-to-apples isolation:** Inspects repo once (`InspectRepo`), warns if the main checkout is dirty, pins every participant (up to `MaxEntries = 6`) to the exact same `BaseCommit`, and spawns all entries concurrently in separate worktrees (`<repo>-relay-<raceID>-<slug>`).
- **Controlled measurement (`measure.go`, `runner.go`):** Runs `Check` commands serialized by default (`checkMu`, opt-in `--check-parallel`) so parallel test suites don't contend for ports/CPU/locks; captures interleaved stdout+stderr directly to `0600` log files (avoiding goroutine pipe hangs from inherited grandchild descriptors); enforces process-group `SIGTERM` → `SIGKILL` on check timeout; and compares `GitStatus(rec.Repo)` before and after to flag `MainRepoWarning` if an agent escaped its worktree.
- **Deterministic ranking (`sort.go`):** Orders entries stably by: (1) check passed < failed < none, (2) status done < timeout < error, (3) smaller diff (`insertions+deletions`, then files), (4) faster duration.
- **Post-race ergonomics & recovery (`runner.go`, `pick.go`):** Sessions stay alive after the race finishes so users can inspect diffs (`race diff`), read check log tails (`race show <id> <entry>`, using reverse-seeking `TailFile`), or send follow-ups before committing to a winner. Interrupting a running race leaves persistent sessions intact and `race show` triggers `Refresh` to collect completed results. `Pick` verifies clean-checkout merge preconditions *before* discarding losers (`PlanPick`), commits winner leftovers (`--no-verify`), recreates the winner branch if `backend.Kill` pruned a zero-commit branch, merges with `--no-ff --no-edit` when `--merge` is requested, and aborts cleanly on conflict while preserving the winner branch.

### 2.5 `relay team`: Deterministic Go Multi-Agent Orchestrator

This is relay's most architecturally distinctive subsystem (`internal/team/*`, `docs/team-design.md`):

- **Spec flexibility & verbatim TOC slicing (`spec.go`, `brief.go`):** Accepts inline prompts, files (`DESIGN.md`), stdin, or file+prompt, snapshotting to `<state>/teams/<id>/spec.md` (immune to uncommitted or mid-run edits). `ParseTOC` extracts Markdown ATX headings (skipping fenced code blocks) into stable IDs (`S1`, `S2.1`, …). Worker briefs embed *only* the task's tagged `spec_sections` verbatim (or the short prompt ≤2 KiB when untagged), slashing duplicated context reads across workers.
- **Rigorous static glob algebra (`glob.go`, `plan.go`):** Rather than brittle string-prefix checks, `internal/team/glob.go` implements brace expansion (capped at 1,024 expansions), path-traversal rejection, and memoized DP algorithms for `MatchGlob`, `GlobsIntersect` (existence of a common matching path between two globs), `GlobCovers`, and `GlobsCoverPattern`. `ValidatePlan` enforces:
  - task ID length ≤ 20 chars (`TaskIDPattern`) so `<runID>-<taskID>-2` always fits `state.ValidateName`'s 32-char limit,
  - pairwise disjointness across all tasks and `contract.owns` (both statically and against existing `git ls-files`),
  - separation of frozen `contract.owns` from replaceable `contract.scaffolds`, with every scaffold covered by some task's `owns`,
  - DAG acyclicity and topological wave computation (`ComputeWaves`),
  - TOC section existence and model resolvability.
- **Clean contract & side-channel protocol (`runner.go`, `integrate.go`, `brief.go`):** The Lead stays in one persistent session inside the dedicated integration worktree (`<repo>-relay-team-<id>` on `relay/team-<id>`), leaving the user's main checkout untouched until `finish --merge`. Workers edit only owned globs; cross-cutting needs go into `RELAY_REQUESTS.md` (exempt from ownership checks and stripped before committing). Failed checks with a pending request route immediately to the lead mid-wave (`afterCheck`), who applies shared changes on the integration branch which relay merges back into the worker (`syncTask`, advancing `ts.BaseCommit` so accepted shared changes aren't misflagged as ownership violations).
- **Deterministic integration & failure attribution (`integrate.go`, `runner.go`):** After a wave's tasks pass their own checks, relay merges task branches into `relay/team-<id>`, delivers deferred requests to the lead, runs the global check, and on failure extracts `path:line` and Go `FAIL <pkg>` references (`AttributeFailure`), routes fix briefs back to the *live* owning worker sessions (preserving warm context), and escalates unattributable or exhausted-fix-round failures to the lead before stopping in `needs-you`.
- **Quota holds & unified model switching (`assign.go`, `switch.go`, `runner.go`):**
  - Round-robin assignment rotates across distinct subscription `plan_key`s, skipping held keys and early-warned (≥95%) keys.
  - `agy` is prevented from replacing itself across `agy-gemini`/`agy-3p` (`PickReplacement`), preserving third-party quota.
  - Model switches use one unified path for both manual `swap` and automatic quota failover: in-place resume (`CanSwitchInPlace`) for headless `pi`/`opencode`, and universal worktree handover (kill old session without deleting team-owned worktree → commit WIP snapshot of owned edits → spawn `<id>-<task>-2` in the same worktree with `BuildHandoverBrief`).
- **Crash-resilient daemon & JSONL bus (`start.go`, `store.go`, `control.go`, `events.go`):** Runs execute inside a detached `setsid` subprocess (`relay team _runner <id>`) guarded by a non-blocking `runner.lock` `flock`. All state writes (`run.json`, `plan.json`) are atomic (`CreateTemp` + `Chmod(0600)` + `Sync` + `Rename`), while `events.jsonl` and `control.jsonl` use single-write `O_APPEND` lines with torn-tail-safe byte-offset readers (`readJSONLines`) and command acknowledgement IDs (`WaitForControlAck`). Crash recovery reconciles live `hc` sessions (`awaitHC`) and hands over orphaned `headless` workers (`recoverWorkers`).

### 2.6 Skill Routing Discipline, Recursion Guard, and Defensive Hygiene

- **Explicit harness routing (`skill/SKILL.md`, `Makefile` `install-skill`):** Prevents double-indirection by instructing agents in Claude Code, Codex, and Antigravity to use native subagents unless a *different* CLI is requested, while teaching Pi agents how to use relay cleanly and enforcing lifecycle discipline ("do NOT auto-kill immediately; keep alive until verified").
- **Recursion guard (`internal/backend/backend.go:20-58`):** `RELAY_DEPTH` propagates through both `hc` (`env RELAY_DEPTH=N ...`) and `headless` (`cmd.Env`), capping nested spawns at `2` by default (`RELAY_MAX_DEPTH` override) and checked up front in `Spawn`, `Send`, `race.Run`, and `team.InitRun`.
- **Input/output hygiene (`internal/backend/sanitize.go`):** `SanitizeDisplayText` strips ANSI CSI/OSC escapes and unsafe C0 bytes before printing untrusted agent output, branch names, or errors to the user's terminal. `CleanGitEnv` strips 8 Git override variables (`GIT_DIR`, `GIT_WORK_TREE`, `GIT_INDEX_FILE`, etc.) from every git and child-agent invocation so inherited hook/worktree environments never hijack the wrong repo.

### 2.7 Bubble Tea TUI & Multi-CLI `relay sync`

- **Non-blocking, race-safe TUI (`internal/tui/tui.go`):** Startup loads cached `sessions.json` immediately and runs `backend.Reconcile()` and `team.ListRuns()` asynchronously so a stalled `hc` never freezes the UI. `runSyncCmd` deep-clones `Config` (`cfg.Clone()`) before syncing in a goroutine and guards stale replies with a monotonic `syncSeq`. Input handling reads `msg.Runes` directly so bracketed paste works cleanly.
- **Capability-aware model sync (`internal/sync/sync.go`):** Queries each CLI's richest local source *outside* the config lock and merges under `config.Update`:
  - `pi`: speaks JSON-RPC (`pi --mode rpc --no-session` → `get_available_models`) to extract exact per-model `thinkingLevelMap` capabilities (with fallback to `pi --list-models`).
  - `codex`: parses `~/.codex/models_cache.json` including `supported_reasoning_levels`.
  - `claude`: parses the newest `~/.claude/cache/model-catalog/*-cc.json` for `runtime.effort_levels`, distinguishing unsupported (`[]string{}`) from unknown (`nil`).
  - `agy`: parses `agy models` and infers per-family effort levels from `-low`/`-medium`/`-high`/`-xhigh` variant suffixes.
  - `opencode`: parses `opencode models`, prioritizing `opencode-go/` entries.
  - Manually added models are preserved at the tail of each brand's list instead of being wiped.
- **Cohesive Teams TUI (`internal/tui/team_{tab,picker,plan,wizard,presets}.go`):** Adds a third tab with a `•` attention badge when a run needs approval/intervention, a shared searchable `modelPicker` showing quota hold reset times and inline effort cycling, a plan-review screen with live validation + `$EDITOR` editing + task brief preview, a multi-step new-run wizard, and an in-TUI preset/roster editor.

---

## 3. Weaknesses, Sharp Edges, and Architectural Risks

### 3.1 Fragile Coupling to Five Fast-Moving Upstream CLIs

Relay's core advantage (wrapping five native CLIs) is also its largest maintenance surface. Coupling spans four layers:

1. **CLI flag drift (`internal/backend/hc.go:88-140`, `headless.go:201-265`, `attach.go:138-178`):** Every brand uses bespoke flags (`--approve-for-me`, `--no-daemon`, `--mode accept-edits`, `--standalone --auto`, `OPENCODE_CONFIG_CONTENT`, `model#effort`, `-p=<prompt>`). Upstream quirks are already leaking through — e.g., `headless.go:227` notes that `codex exec resume` rejects `--approve-for-me` and must silently inherit approval policy from the initial thread.
2. **Undocumented internal cache & transcript schemas (`internal/sync/sync.go`, `transcript.go`, `quota.go`):**
   - `sync.go` reads private cache layouts (`~/.codex/models_cache.json`, `~/.claude/cache/model-catalog/*-cc.json`). Any schema rename silently breaks `relay sync` for that brand.
   - `transcript.go` and `quota.go` depend on internal JSONL formats (`~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl`, `~/.claude/projects/*/<uuid>.jsonl`, `isApiErrorMessage`, `apiError: "usage_limit_reached"`, `model: "<synthetic>"`, `rate_limits.rate_limit_reached_type`).
   - **Codex `hc` rollout matching is heuristic (`transcript.go:180-235`):** Because interactive `codex` lacks a `--session <path>` flag, relay scans date directories for `rollout-*.jsonl` files matching `CWD` within `[createdAt-2s, createdAt+90s]`. Slow startups (>90s), clock skew, or directory layout changes cause transcript discovery to silently fall back to 500-line screen scraping (losing exact token counts and structured quota detection).
3. **Brittle TUI screen scraping (`internal/backend/hc.go:650-800`):** For `agy` and `opencode` (and any transcript miss on `pi`/`claude`/`codex`), relay extracts replies from `hc read --lines 500` using hardcoded TUI chrome heuristics: `<hc from=...>` tags, ≥30-char box-drawing dividers, 20-space/40-space right-sidebar stripping (`stripOpenCodeSidebar`), Claude spinner glyphs (`✻`, `✶`, `✳`, `✽`, `✢`), Codex footer prefixes (`Worked for `, `› Ask Codex`, `5h limit:`), and English substrings for workspace trust dialogs (`trust this folder`, `1. yes` → `enter` vs `down` + `enter`). Any upstream TUI redesign or long >500-line reply silently degrades output quality.
4. **Machine-specific hardcoded defaults (`internal/config/config.go:82-215`):** `DefaultConfig()` hardcodes non-standard/local model slugs (`claude-sonnet-5-5`, `gemini-4-hydrogen`, `gpt-6.2-sol`, `opencode-go/glm-5.3`). Fresh installs fail to spawn on defaults until the user runs `relay sync` and manually re-selects defaults/aliases.

### 3.2 Security & Permission Blast Radius

- **Broad auto-approve flags by default (`hc.go`, `headless.go`):** Every subagent starts with write/tool auto-approval (`claude --permission-mode acceptEdits`, `codex --approve-for-me`, `agy --mode accept-edits`, `opencode --auto` unless `RELAY_OPENCODE_AUTO=0`, and `pi` without confirmation). While documented in `README.md` ("Only run `relay` on repositories you trust"), the blast radius is the user's full shell account, not just the repo.
- **Worktrees are logical isolation, not OS sandboxing:** Setting `CWD` to `<repo>-relay-<name>` does not stop a misbehaving or prompt-injected subagent from editing the main checkout, reading `~/.ssh`/`~/.config`, or running arbitrary commands. Relay can only detect main-checkout drift *after the fact* (`MainRepoWarning` in `race/runner.go:164` and `team/runner.go:1444`), and `team`'s "read-only" reviewer has no read-only CLI mode — `runner.go:921-935` can only abort after discovering the reviewer mutated the integration worktree!
- **Unreviewed shell execution under `relay team --yes` (`internal/race/measure.go:187`, `team/runner.go`):** `RunCheck` executes `sh -c <cmd>` for both global and per-task `check` commands. When `--yes` (`AutoApprove`) skips the plan checkpoint, a prompt injection inside a repo file or spec could cause the Lead to put an arbitrary shell command in `plan.json`'s `check` field and have relay execute it automatically.
- **Good baseline controls exist**, notably opt-in `RELAY_AUTO_TRUST=1` / `RELAY_TRUST_PATH=1`, `0700`/`0600` state files, `SanitizeDisplayText`, `CleanGitEnv`, and `RELAY_DEPTH` — so the gap is specifically around **execution sandboxing** and **tool-approval granularity** (e.g., read-only mode for reviewers/research subagents).

### 3.3 Herdr (`hc`) vs. Headless Parity Gaps & Concrete Bugs Found

Several asymmetries between `hc` and `headless` — plus concrete bugs spotted during code inspection — directly impact reliability:

1. **Concrete bug — Headless Pi `relay attach` mismatches `--session` vs `--session-id` (`internal/backend/headless.go:38-50,202-215` vs. `internal/backend/attach.go:145-149`):**
   `spawnHeadless` allocates a private `transcriptPath` for `pi` and launches `pi -p --session <transcriptPath>`, storing a synthetic `relay-<unixnano>` string in `sess.SessionID` that is never passed to `pi`. However, `buildHeadlessAttachArgs` ignores `sess.TranscriptPath` and runs `pi --session-id <sess.SessionID>`, which cannot resume the `--session <transcriptPath>` transcript file.
2. **Concrete bug — Headless Codex misses structured quota & 95% early-warning detection (`internal/backend/headless.go:351` vs. `internal/backend/quota.go:38-42`):**
   `DetectQuota` checks `if sess.TranscriptPath != ""` for `codex`. In `hc` mode, `captureHCReply` calls `claimCodexTranscript` to populate `TranscriptPath`, but `spawnHeadless` only stores `sess.SessionID` (`thread_id`) and never populates `TranscriptPath`. Consequently, headless Codex sessions in `relay team` never get structured `rate_limits` or 95% early warnings and fall back solely to stderr regexes on abnormal exit.
3. **Concrete bug — TUI team controls don't restart dead runners or verify acks (`internal/tui/team_tab.go:120`, `internal/tui/team_plan.go:76`):**
   Unlike `cmd/relay/team.go:688-704` (and contrary to `docs/team-design.md` §11), the TUI's default `sendControl` calls bare `team.SendControl(id, cmd)` without `team.EnsureRunner(id)` or `team.WaitForControlAck`. If the detached `_runner` exited or crashed, pressing `a`/`s`/`p`/`x` in the TUI appends to `control.jsonl` and displays an optimistic status banner while nothing acts on the command.
4. **Concrete implementation gaps vs. `docs/team-design.md`:**
   - **Reviewer findings aren't routed (`internal/team/runner.go:906-942`):** Design §7.8 states findings go back to owning workers for one fix round, but `review()` simply appends a `"review"` event and transitions straight to `PhaseDone`.
   - **In-memory `globalRound` (`internal/team/runner.go:93,1457-1462`):** `globalRound` is not persisted in `run.json`, so a runner crash/restart during wave integration resets the global fix-round budget to 0.
   - **Missing `CleanGitEnv` in `BuildRepoOverview` (`internal/team/plan.go:382-405`):** Uses `exec.Command("git", ...)` directly instead of `backend.GitCmd`, unlike `integrate.go` and `race/measure.go`.
5. **Structural `hc` vs. headless feature asymmetry:**
   - `--bg`, `relay wait <name> | --any | --all`, and live in-flight `relay read` peeking only work on `hc`. On `headless`, `--bg` silently degrades to synchronous execution (`backend.go:286,356`), `wait <name>` returns stale cached `LastOutput`, and `wait --any/--all` error out.
   - `Reconcile()` (`extras.go:97-101`) leaves headless sessions marked `"alive"` indefinitely without checking whether `WorkerPID` died or whether the underlying CLI still has the session.
   - Conversely, in-place model switching (`CanSwitchInPlace` in `internal/team/switch.go:17`) works *only* on `headless` `pi`/`opencode`; in `hc` mode, even `pi` and `opencode` lose conversation context via full worktree handover.

### 3.4 Git Worktree Ergonomics & Cleanup Edge Cases

- **Sibling directory clutter & prerequisites (`internal/backend/extras.go:314-345`, `team/integrate.go:63-74`):** Worktrees are created beside the repo (`<parent>/<repo>-relay-<name>`), requiring a writable parent directory and polluting workspace directories like `~/code/`. Repos with zero commits are rejected outright.
- **Cold worktrees lack local/gitignored state:** Uncommitted edits, `.env` files, `node_modules`, `.venv`, and local build caches are absent in fresh worktrees. Parallel workers in JS/Python/Rust/C++ repos may fail checks or spend minutes re-downloading/rebuilding dependencies unless a setup hook or cache sharing exists.
- **Ignored build artifacts block clean worktree removal (`internal/backend/extras.go:450`):** `KillWithInfo` runs `git status --porcelain --ignored=matching` to decide if a worktree is untouched. While protective against deleting untracked user files, running `go test`, `pytest` (`__pycache__`), or macOS Finder (`.DS_Store`) creates ignored artifacts that cause `relay kill` / `relay prune` to keep supposedly "clean" worktrees and branches indefinitely.
- **Read-only diff commands mutate the git index (`internal/race/measure.go:106-120`):** `MeasureDiff`, `DiffStatText`, and `DiffFull` run `git add -A --intent-to-add` to make untracked files appear in `git diff <base>`. Calling `relay race diff` or `relay team diff` therefore leaves intent-to-add entries in the worktree's git index.
- **Small ID space without retention pruning (`internal/race/record.go:142`, `team/types.go:295`, `team/start.go:40`):** Race (`rXXX`) and team (`tXXX`) IDs have only 4,096 values (3 hex digits), and neither race records nor team state directories are pruned automatically.
- **Manual `relay kill` / `relay prune` vs. team runner ownership:** Because team sessions appear in global `relay ls`, a user running `relay prune --stale 1h` during a `waiting-quota` or `paused` team run can kill the team's idle Lead or worker sessions out from under the runner, forcing unexpected session handovers or loss of lead context.

### 3.5 Team Planning, Static Ownership, and Attribution Constraints

- **Global cross-wave disjoint ownership is rigid (`internal/team/plan.go:196-206`):** `ValidatePlan` requires pairwise disjoint `owns` across *every* task in the plan — even when Task B explicitly `depends_on` Task A in a later wave. This guarantees conflict-free merges and unambiguous failure attribution, but makes common engineering patterns awkward:
  - Shared registration/wiring files (`cmd/main.go`, route tables, `go.mod`/`go.sum`, `package.json`/lockfiles, schema indices) cannot be touched by multiple feature tasks and must either funnel through the Lead via `RELAY_REQUESTS.md` (creating a serial bottleneck) or be deferred to a single downstream wiring task.
  - Cross-cutting refactors (renaming an interface or updating call sites across packages) fit poorly into static disjoint globs.
- **Lead context truncation on large repos (`internal/team/plan.go:369`):** `BuildRepoOverview` caps `git ls-files` at 200 files. On medium-to-large repositories (500–5,000+ files), the Lead's Turn 1 prompt shows only the alphabetically first 200 paths, increasing the risk of incomplete `owns` globs unless the Lead spends extra tool calls exploring.
- **Post-hoc ownership enforcement (`internal/team/runner.go:1253-1265`):** Ownership violations are caught only *after* a worker completes its turn, wasting tokens and wall time, with a single retry before failing the task.
- **Go-skewed failure attribution (`internal/team/integrate.go:392-455`):** `AttributeFailure` matches `path:line` tokens and Go-specific `FAIL <import-path>` lines. Non-Go ecosystems (Python tracebacks `File "foo/bar.py", line 12`, Jest/Vitest `FAIL src/foo.test.ts`, Rust `--> src/lib.rs:10:5`, or linker/typecheck errors lacking exact `file:line` formatting) may fail to match or misattribute, dumping extra work onto the Lead.
- **Polling & coarse observability:** Headless turns buffer stdout/stderr until exit (`headless.go:303-318`), offering no live streaming of progress or tool calls; the team runner polls `control.jsonl` every 500ms (`runner.go:73`) and TUI polls disk every 1s (`team_tab.go:168`).
- **POSIX-only runtime assumptions:** `syscall.Flock`, `Setsid`, `Setpgid`, and `sh -c` keep the implementation lean and dependency-free for macOS/Linux, but intentionally preclude native Windows or remote worker execution without an abstraction seam.

---

## 4. Overall Assessment

| Dimension | Rating | Summary |
|---|---|---|
| **Product Thesis & Fit** | **Strong** | Solves a real multi-subscription, cross-CLI delegation gap without proxies or API-key lock-in. |
| **Core Go Architecture** | **Strong** | Clean package boundaries, 4 direct deps, atomic persistence, `flock` + generation guards, high test density (~32% test LOC). |
| **Orchestration Design (`team` & `race`)** | **Very Strong** | Zero-token deterministic Go orchestrator + glob algebra + quota failover is a genuine differentiator over LLM-manager frameworks. |
| **Upstream Resilience** | **Moderate / Fragile** | High coupling to 5 CLIs' flags, undocumented cache/transcript formats, and screen-scraping heuristics. |
| **Backend Parity (`hc` vs. headless)** | **Moderate** | Noticeable feature gaps (`--bg`, `wait`, live `read`, in-place switch) plus concrete headless bugs (`pi` attach, `codex` quota). |
| **Security & Isolation** | **Basic (Trusted Repos Only)** | Good terminal/env hygiene, but broad auto-approve flags and no OS-level sandboxing or true read-only agent mode. |

**Bottom line:** Relay has an unusually strong foundation and a clear, differentiated architectural identity ("persistent CLI subagents + deterministic Go orchestration"). Hardening its existing surface — fixing the headless `pi` attach / `codex` quota / TUI runner-restart bugs, narrowing `hc`-vs-headless parity gaps, adding worktree bootstrap hooks and read-only/sandboxed execution modes, and easing cross-wave/shared-file friction in `relay team` — will compound its strengths far more effectively than adding heavyweight LLM orchestration complexity.
