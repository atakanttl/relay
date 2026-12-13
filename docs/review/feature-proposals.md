# relay — feature proposals

> Review of what relay does well and which features would add the most for the least extra weight. Every proposal is tied to the code as of `c6e1eb2` (file and function names are real, not guessed). Effort: **S** ≈ ≤1 day, **M** ≈ a few days, **L** ≈ a week or more. Impact is judged against relay's main job: *running work across all of my agent subscriptions without losing context or money*.

---

## 0. Strong aspects worth keeping

These are the design choices the proposals below try to build on, not water down.

| Strength | Where it lives | Why it matters |
|---|---|---|
| **Uses your existing CLI logins.** No API keys, no relay-side model client | `internal/backend/{hc,headless}.go`, `internal/sync/sync.go` | Spreads work across flat-rate subscriptions (ChatGPT, Claude, Google Ultra, OpenCode Go) instead of pay-per-token APIs. This is the reason relay exists. |
| **Persistent sessions on both backends.** `spawn` → `send` → `attach` keep context | `backend.SpawnContext` / `SendContext`, `state.Session` (`SessionID`, `TranscriptPath`, `Generation`) | Follow-ups don't start over. Generation IDs make name reuse safe. |
| **Two backends behind one API** (`hc` live terminals, headless resumable IDs) | `backend.DetectBackend` | The same commands work inside and outside Herdr. |
| **Structured signals before screen scraping.** Final replies, token usage and quota errors come from JSONL transcripts, with screen text only as a fallback | `backend/transcript.go`, `backend/quota.go` (`DetectQuota`, split into structured and fallback tiers) | Accurate stats and very few false quota alarms. |
| **Git worktrees as the only isolation tool**, with an explicit `BaseCommit` | `backend.setupWorktree`, `race`, `team/integrate.go` | Cheap, local, easy to inspect, and gives every flow (spawn, race, team) the same safety story. |
| **No LLM orchestrating `relay team`.** Merging, checks, failure attribution and quota switching are plain Go | `team/runner.go`, `team/integrate.go` (`AttributeFailure`), `team/assign.go` (`PickReplacement`) | Avoids the ~9.3M-token orchestrator cost described in `docs/team-design.md` §1. Runs behave the same way every time and can be tested. |
| **Disjoint ownership is enforced, not just suggested** | `team/glob.go` (segment-level intersection), `CheckOwnership`, `RELAY_REQUESTS.md` | Merge conflicts can't happen by design. Requests give agents a safe way out. |
| **Crash-safe, file-based control plane** (`run.json`, `events.jsonl`, `control.jsonl`, `runner.lock`) | `team/store.go`, `team/events.go`, `team/control.go`, `team.LaunchRunnerProcess` | Runs survive terminal closes. The CLI and TUI are just clients. No daemon. |
| **Safety defaults:** recursion depth limit, trust prompts off by default, `0700`/`0600` state, name validation | `backend.checkAndNextRelayDepth`, `state.ValidateName` | Sensible behavior for a tool that hands write access to autonomous agents. |
| **Machine-readable output almost everywhere** (`--json` on spawn/send/wait/read/ls/prune/kill/models/sync/race/team) | `cmd/relay/*.go` → `printJSON` | Agents (via `skill/SKILL.md`) and scripts can already drive relay. |

---

## 1. Prioritized summary

Sorted by impact ÷ effort. ★ = recommended for the next milestone.

| # | Proposal | Theme | Effort | Impact |
|---|---|---|---|---|
| ★ 1.1 | `relay doctor` health check | Core | S | High |
| ★ 4.1 | Permission profiles (`read-only` / `edit` / `full`) per spawn, role and task | Safety | M | High |
| ★ 3.1 | Route reviewer findings to owners (finish design §7.8) | Team | S | High |
| ★ 3.2 | Token/cost budgets for team runs and races | Team | S | High |
| ★ 2.1 | `race recheck`: re-measure entries after follow-ups | Race | S | High |
| ★ 1.2 | Headless `--bg` / `wait` parity | Core | M | High |
| ★ 4.2 | Persistent usage ledger + `relay usage` | Observability | M | High |
| 3.3 | Hook command for run events (notifications, CI glue) | Team | S | Medium |
| 2.2 | `relay race stats`: local leaderboard from past races | Race | S | Medium |
| 1.3 | `relay handoff` / `relay fork` across agents | Core | M | High |
| 3.4 | `relay team report` / `relay race report` export | DX | S | Medium |
| 2.3 | Best-of-N entries (`claude:sonnet*3`) | Race | S | Medium |
| 2.4 | Multiple named checks with a weighted scoreboard | Race | M | Medium |
| 3.5 | Polish-notes routing (`relay team notes`) | Team | S | Medium |
| 4.3 | Shell completions | DX | S | Medium |
| 3.6 | Structured, deduplicated requests (`RELAY_REQUESTS.md` v2) | Team | M | Medium |
| 3.7 | `finish --pr` via `gh`/`glab` | Team | M | Medium |
| 2.5 | Judge agent / rubric scoring | Race | M | Medium |
| 3.8 | Replan a stuck task (`relay team replan`) | Team | L | High |
| 4.4 | Quota gauges in `ls` and the TUI | Observability | S | Medium |
| 4.5 | TUI: Races view, transcript tail, scrollable diff | DX | M | Medium |
| 2.6 | `race --bg` (detached race runner) | Race | M | Medium |
| 1.4 | Turn telemetry: tool calls, files touched, errors | Core | M | Medium |
| 3.9 | Toolchain/monorepo-aware check detection | Team | M | Medium |
| 2.7 | Graft files from a losing entry into the winner | Race | M | Low |
| 1.5 | Brand adapter table (makes new harnesses cheap) | Core | L | Medium |
| 4.6 | `relay gc` for old race/team records | DX | S | Low |

---

## 2. Theme 1: core session and backend capabilities

### 1.1 `relay doctor`: check installed CLIs, logins and environment ★

- **Problem / gap.** Setup problems only show up when a spawn fails: a CLI missing from `PATH`, an expired login, `hc` missing inside Herdr, a git version without `worktree`, a stale `sessions.lock`, or a configured `Default` model that `relay sync` no longer lists. `relay config` just dumps JSON (`cmdConfig`), and `relay sync` reports fetch errors but checks nothing else.
- **Proposed UX.**
  ```text
  $ relay doctor [--json] [--fix]
  backend   hc ✓ (HC_TERMINAL_ID set, hc 0.9.2)          git ✓ 2.47 (worktree)
  pi        ✓ pi 1.10.0   login ✓   default anthropic/claude-sonnet-5-5 ✓ synced   effort high ✓
  codex     ✓ 0.98       login ✓   models_cache.json 2d old (run relay sync)
  claude    ✓ 3.1        login ✗   `claude auth status`: not logged in
  agy       – not installed (skipped in team roster)
  opencode  ✓ ~/.opencode/bin/opencode   RELAY_OPENCODE_AUTO=1 (broad auto-approve)
  state     ✓ ~/.local/state/relay 0700   2 stale locks   14 race records   3 team runs
  team      roster: 4/5 resolve   plan keys: claude, chatgpt, google-ultra, opencode-go
  ```
- **Design sketch.** New `cmd/relay/doctor.go`. For each brand in `cfg.OrderedBrands()`: `exec.LookPath(BrandConfig.Command)`, a `--version` probe with a short timeout (reuse `sync.runSyncCommand`), an optional cheap per-brand login probe, and checking `Default`/aliases against `BrandConfig.Models` with `ResolveModel`. Environment: `DetectBackend("auto")`, `git version`, permissions on `state.Dir()`. Team: `cfg.ResolvePool(cfg.AutoRoster())` and `PlanKey`. `--fix` only does safe things: run `relay sync`, remove stale locks.
- **Fit.** Read-only, local, and calls only the CLIs the user already has installed. It saves a failed race or team run.
- **Effort:** S · **Impact:** High (the first thing new users need; also lets the TUI explain why a model is dimmed).

### 1.2 Headless `--bg` and `wait` parity ★

- **Problem / gap.** Outside Herdr, `spawn --bg` prints *"--bg is only asynchronous on the Herdr (hc) backend; running synchronously"* (`backend.SpawnContext`), and `relay wait --any|--all` only works for hc sessions (`backend.WaitAll`/`WaitAny`). Parallel fan-out, the most common skill pattern, only works inside Herdr.
- **Proposed UX.** Same commands, now on every backend:
  ```sh
  relay spawn codex --bg --worktree --name a "Implement X"
  relay spawn claude --bg --worktree --name b "Write tests for X"
  relay wait --all        # works headless too
  ```
- **Design sketch.** Reuse the detached-runner pattern that already exists for teams (`team.LaunchRunnerProcess`: `setsid`, log file, lock handshake). Add a hidden `relay _turn <name> <gen>` that runs `runHeadlessTurnCtx` and records results through `state.UpdateGeneration`. `state.Session.WorkerPID` and `Activity` already track a running headless worker. `stopHeadlessWorker` already handles kill. `WaitAll`/`WaitAny` gain a headless branch that polls `state.Get` until `Activity` leaves `busy`, scoped by a new `ParentRelayPID`/caller token, the headless counterpart of `ParentTerminalID`. Docs: drop the "hc only" notes in `README.md` and `skill/SKILL.md`.
- **Fit.** No daemon: one short-lived detached process per turn, with state in the existing JSON store.
- **Effort:** M · **Impact:** High.

### 1.3 `relay handoff` / `relay fork` across agents

- **Problem / gap.** Moving a session to another agent (quota hit, or "let Codex continue what Claude started") only exists inside teams (`team/switch.go`: `prepareSwitch`, `snapshotWIP`, `BuildHandoverBrief`). Standalone users kill the session and re-explain everything by hand.
- **Proposed UX.**
  ```sh
  relay handoff rev codex:astra            # same worktree, new agent; old session killed
  relay fork rev pi:hydrogen --name rev2   # new worktree branched from rev's HEAD; both stay alive
  ```
- **Design sketch.** Move `BuildHandoverBrief` and `snapshotWIP` from `internal/team` into a small shared helper (e.g. `internal/backend/handoff.go`). The team keeps calling it. `handoff`: WIP-commit owned edits, keep the worktree (as the team runner does, so `Kill` doesn't remove it), and spawn with `CWD=worktree, Worktree=false`, giving it `LastPrompt`, `LastOutput` and `git diff <WorktreeBaseCommit>`. Use the in-place path (`SendOpts.Model`, already supported for headless pi/opencode, see `CanSwitchInPlace`) when brands match. `fork`: `SpawnOpts{Worktree:true, BaseCommit:<source HEAD>}`.
- **Fit.** No transcript conversion between vendors. The worktree plus a short brief carries the context, the same design the team already relies on.
- **Effort:** M · **Impact:** High (this is relay's main "switch subscriptions without losing context" promise).

### 1.4 Turn telemetry: tool calls, files touched, errors

- **Problem / gap.** `TurnResult` holds only `Output` plus session stats. The transcript parsers (`parseClaudeTranscriptFile`, `parseCodexTranscriptFile`, `parsePiTranscriptFile`) already walk every entry but keep only the final text and usage. Users can't tell whether a turn edited 40 files or ran one `ls`, and the team runner can't spot "the agent stopped without doing anything."
- **Proposed UX.** `relay ls` / `relay read --json` add `tools: 23 (edit 9, bash 11, read 3) · files 6 · errors 1`. The race scoreboard and team task table get a `TOOLS` column.
- **Design sketch.** Extend `turnUsage` with `ToolCalls map[string]int`, `ToolErrors int` and `FilesTouched []string` (capped). Fill them in the three structured parsers. agy and opencode leave them empty, which is honest. Persist the counts on `state.Session` and `race.EntryRecord`. No raw tool payloads are stored.
- **Fit.** It reads data relay already parses, so there's no new dependency and no extra polling.
- **Effort:** M · **Impact:** Medium.

### 1.5 Brand adapter table (makes new harnesses cheap)

- **Problem / gap.** Each agent's behavior is spread over about 9 `switch brand` sites: `headless.go` (argument building and parsing), `hc.go` (`buildHCCommand`, `isFooterBoundary`), `attach.go` (`buildHeadlessAttachArgs`), `sync.go`, `config.NormalizeBrand`, `config.PlanKey`, `tui/themes.go`. Adding another harness (e.g. Gemini CLI, Aider, Goose, Cursor agent) means touching all of them, and missing one fails silently.
- **Proposed UX.** None for users. Contributors add `internal/backend/adapter_<brand>.go`.
- **Design sketch.** An internal `Adapter` interface: `HeadlessArgs(model, effort, resumeID, cwd)`, `ParseHeadless(raw) (sessionID, text, usage, isErr)`, `HCArgv`, `AttachArgs`, `FooterBoundary`, `TranscriptLocator`, `FetchModels`, `PlanKey(model)`, plus a registry keyed by brand. Migrate one brand per PR, with the existing per-brand tests (`headless_test.go`, `hc_test.go`, `sync_test.go`) as a safety net. The permission flags from 4.1 become an adapter method.
- **Fit.** Internal tidy-up: no plugin loading, no config DSL, still compiled Go.
- **Effort:** L · **Impact:** Medium (low on its own, but it makes 4.1 and new harnesses cheap).

---

## 3. Theme 2: `relay race`

### 2.1 `race recheck`: re-measure after follow-ups ★

- **Problem / gap.** The README encourages `relay send` follow-ups before `race pick`, but `race.RefreshWithDeps` returns early unless `rec.Status == running`. Once a race is done, the diff, check, tokens and ranking are frozen, so the scoreboard shows stale results and `pick` decides on outdated data.
- **Proposed UX.**
  ```sh
  relay send r7f3-codex-astra "Also handle the nil cache case"
  relay race recheck r7f3 [entry]   # re-run diff + check, re-pull session tokens, re-rank
  ```
- **Design sketch.** `cmd/relay/race.go` adds a `recheck` subcommand. `internal/race/runner.go` gets `Recheck(ctx, rec, entries, timeout)`, which calls the existing `copySession` + `measure` (it already writes check logs through `CheckLogRelPath`) and then `SortEntries`. Add `EntryRecord.MeasuredAt` and show `stale` in `race show` when `sess.LastTurnAt > MeasuredAt`.
- **Fit.** Around 60 lines that reuse existing helpers, and it makes the documented workflow correct.
- **Effort:** S · **Impact:** High.

### 2.2 `relay race stats`: a local leaderboard

- **Problem / gap.** Race records are kept forever (`~/.local/state/relay/races/`, never pruned) and hold check, time, tokens, cost and winner per model, but nothing aggregates them. Users can't answer "which model actually wins on *my* repos?"
- **Proposed UX.**
  ```text
  $ relay race stats [--repo .] [--since 30d] [--json]
  MODEL             RACES  WINS  CHECK✓   MEDIAN TIME  MEDIAN TOK   $/WIN
  codex:astra          14     7    86%         6m12s     210k/38k   –
  claude:sonnet        14     4    79%         4m40s     160k/29k   0.00
  pi:hydrogen          11     3    64%         8m03s     290k/41k   –
  ```
- **Design sketch.** `internal/race/stats.go` over `ListRecords()`, grouped by `Brand:Model` (and `Effort`). "Win" means `Winner` when picked, otherwise rank 1 after `SortEntries`. The TUI preset editor (`team_presets.go`) can show the win rate next to roster models.
- **Fit.** Read-only and computed from data that's already on disk. It also gives the "benchmark" idea a home without building a separate benchmark tool.
- **Effort:** S · **Impact:** Medium.

### 2.3 Best-of-N entries (`claude:sonnet*3`)

- **Problem / gap.** `ParseAgents` rejects duplicates (`duplicate agent %s with model %s`). Sampling one strong model several times is often cheaper and better than racing mixed models, and it's the natural way to use a single subscription.
- **Proposed UX.** `relay race --agents codex:astra*3,claude:sonnet --check "go test ./..." "…"` → entries `codex:astra#1..#3`.
- **Design sketch.** `internal/race/parse.go`: parse a `*N` suffix and give each copy a `#i` entry name and `-i` session suffix, still within `maxSessionLen` (the existing `truncateClean` handles it). `MaxEntries` (6) still caps the total. `FindEntry` accepts `codex:astra#2`.
- **Fit.** A small extension to the grammar. No new concepts.
- **Effort:** S · **Impact:** Medium.

### 2.4 Multiple named checks with a weighted scoreboard

- **Problem / gap.** `--check` is a single command and `checkRank` is pass/fail. Real choices weigh several signals ("tests pass, lint is clean, benchmark didn't regress"), and today one failing lint ties with a failing build.
- **Proposed UX.**
  ```sh
  relay race --agents … \
    --check test="go test ./..." --check lint:0.3="golangci-lint run" --check bench:0.2="./scripts/bench.sh"
  ```
  The scoreboard shows one column per check plus a total score. Unnamed `--check` behaves exactly as it does now.
- **Design sketch.** `EntryRecord.Checks []NamedCheck{Name, Weight, Result}` (keep `Check` for the first one so old records still load). `RunCheck` is reused per check, logged to `CheckLogRelPath(id, entry+"."+name)`. `SortEntries`: the required check (the first one, or one marked `!`) gates first, then the weighted pass score, then the existing diff/time tie-breakers.
- **Fit.** Checks stay shell commands the user owns. Relay doesn't learn any language toolchain.
- **Effort:** M · **Impact:** Medium.

### 2.5 Judge agent / rubric scoring

- **Problem / gap.** When several entries pass the check, "smaller diff wins" is a weak stand-in for quality. Reading 3–6 diffs by hand is exactly the work relay is meant to delegate.
- **Proposed UX.** `relay race … --judge codex:astra [--rubric rubric.md]`, or afterwards: `relay race judge r7f3 claude:opus`. The judge returns a ranked list with a one-line reason per entry. The scoreboard shows `JUDGE` rank next to the mechanical rank, and the **user still picks**.
- **Design sketch.** `internal/race/judge.go` builds one prompt: task, rubric, and per entry the `DiffStatText`, `DiffFull` (size-capped), check summaries and `FinalMessage`. It runs in a throwaway session with the **read-only profile (4.1)** in a scratch directory, never in an entry worktree. It asks for a strict JSON reply (`[{entry, rank, reason}]`); if parsing fails, the reply is shown as plain text. Record it as `RaceRecord.Judge`. Optionally the judge should come from a different vendor than the entries (same idea as `--reviewer` in teams).
- **Fit.** One bounded LLM turn whose output is advice and never triggers an automatic merge. That matches the design rule that models fill small, well-defined roles.
- **Effort:** M · **Impact:** Medium.

### 2.6 `race --bg` (detached race runner)

- **Problem / gap.** `relay race` runs in the foreground. Ctrl+C leaves a `running` record that `race show` later finishes through `Refresh`, which works but means relay re-attaches by polling. In a headless shell, the race lives and dies with the terminal.
- **Proposed UX.** `relay race --bg …` prints the ID and returns. `relay race show r7f3 --follow` streams progress.
- **Design sketch.** Reuse `team.LaunchRunnerProcess` (generalize it to `internal/runner/detach.go`) with a hidden `relay race _runner <id>`. `race.Run` already persists through `SaveRecord` after each entry. Progress events go to `races/<id>.events.jsonl`, with the same shape as `team/events.go`.
- **Fit.** Same pattern as teams: no daemon, everything in files.
- **Effort:** M · **Impact:** Medium.

### 2.7 Graft files from a losing entry into the winner

- **Problem / gap.** Often entry A has the best implementation and entry B has the best tests. `race pick` is all-or-nothing, and the losers' branches are deleted (`discardEntry`).
- **Proposed UX.** `relay race graft r7f3 --from claude:sonnet --paths 'internal/cache/*_test.go' --into codex:astra`, then `race recheck` (2.1) and `pick`.
- **Design sketch.** `git checkout <from-branch> -- <paths>` in the target worktree, committed as `graft: <paths> from <entry>`. Path matching reuses `team.MatchGlob`. Whole files only. **No hunk-level cherry-picking**, which needs an interactive merge UI and conflict handling relay shouldn't own.
- **Fit.** Deterministic git commands. Users who need hunks can still `relay send` the winner "port the tests from branch X".
- **Effort:** M · **Impact:** Low.

---

## 4. Theme 3: `relay team` orchestration

### 3.1 Route reviewer findings to owners (finish design §7.8) ★

- **Problem / gap.** `docs/team-design.md` §7.8 says reviewer findings *"go to the owning workers through the same routing (one round)"*. `runner.review()` only records them as a `review` event and moves to `PhaseDone`. Nothing acts on them, and the integration tree is marked done with known issues.
- **Proposed UX.** `--reviewer codex:astra` now ends with: findings → attributed per task → one fix round → global check → `done`. `--review-mode report` keeps today's behavior. Findings that can't be attributed go to the lead (or to `needs-you` with `--review-mode ask`).
- **Design sketch.** In `team/runner.go`, after `roleTurn(true, …)`, run `AttributeFailure(reply, r.plan.Tasks, MatchGlob)` (it already extracts `path:line`), then reuse `routeFailure`-style dispatch with `BuildFixBrief(task, "review", findings, 1)`, then the existing `integrate()` check. Ask the reviewer to answer `NO FINDINGS` when it has none, so that case can be detected reliably.
- **Fit.** It reuses the existing deterministic routing and stays limited to one round, so there's no open-ended loop.
- **Effort:** S · **Impact:** High.

### 3.2 Token/cost budgets for team runs and races ★

- **Problem / gap.** `RunState` already sums `Lead*Tokens`, per-task `InputTokens`/`OutputTokens`/`CostUSD`, and the design lists "runaway cost" as a risk (§15). The only protections are fix-round limits. Nothing stops a run that is burning tokens, and on subscriptions that budget *is* the quota.
- **Proposed UX.**
  ```sh
  relay team DESIGN.md --budget 3M            # total tokens in+out across lead/workers/reviewer
  relay team DESIGN.md --budget '$5'          # where CostUSD is reported (pi/opencode/claude headless)
  relay team budget [id] +1M                  # raise mid-run
  relay race … --budget 800k                  # per-entry cap
  ```
  At 80%: an event plus a TUI warning. At 100%: `needs-you` (team) or cancel the turn (race entry → `StatusError: budget`).
- **Design sketch.** `RunConfig.BudgetTokens` / `BudgetUSD` plus `team.default_budget` in `config/team.go`. Check after each `turnInfo` in `runner.complete` and `roleTurn`, then call `r.suspend(PhaseNeedsYou, "budget …")`. Add a `budget` control command in `control.go`. For races, check `OnProgress` stats and cancel through the per-entry `ctx`.
- **Fit.** A plain-code guardrail made from numbers relay already collects.
- **Effort:** S · **Impact:** High.

### 3.3 Hook command for run events

- **Problem / gap.** A run can wait in `review`, `needs-you` or `waiting-quota` for hours unless the user watches the TUI. Design §16 lists "desktop notification when a run needs you". Building in notifications per OS (osascript, notify-send, ntfy…) would be bloat.
- **Proposed UX.** `"team": {"hook": "~/.config/relay/hook.sh"}` (also used for races). Relay runs it with the event JSON on stdin for a small set of kinds: `needs-you`, `review`, `contract-review`, `waiting-quota`, `done`, `stopped`, `race-done`.
- **Design sketch.** In `team/events.go` `AppendEvent` (runner side only), a non-blocking `exec.Command` with a 10 s timeout and output going to `runner.log`. Failures are logged and never fatal. The README gets three example one-liners (macOS `osascript`, Linux `notify-send`, `ntfy`).
- **Fit.** One escape hatch instead of N integrations. Fully local, and the user owns the script.
- **Effort:** S · **Impact:** Medium.

### 3.4 `relay team report` / `relay race report`

- **Problem / gap.** Design §16: *"Exporting a run report (plan, assignments, switches, tokens, time) for comparing presets over time."* All the data is in `run.json`, `plan.json` and `events.jsonl`, but `team status` is meant for the terminal only.
- **Proposed UX.** `relay team report [id] [--format md|json] > report.md`, and the same for `race report <id>`. The Markdown version works as a PR description (see 3.7).
- **Design sketch.** `internal/team/report.go`: summary, model per task (including `SwitchedFrom` and handovers taken from events), fix rounds, diffstat, check timings, tokens/cost per role, quota holds, wall-clock time per phase (derived from `phase` event timestamps). It's pure rendering.
- **Fit.** Text output from local state, with no service involved.
- **Effort:** S · **Impact:** Medium.

### 3.5 Polish-notes routing (`relay team notes`)

- **Problem / gap.** Design §7.6.5/§16: polish rounds are manual and there's no helper. Users copy review notes into several `relay send` calls.
- **Proposed UX.** `relay team notes [id] notes.md` (or stdin). Each bullet is routed to the task that owns the paths it mentions, unattributed bullets go to the lead, and a preview with confirmation comes first.
- **Design sketch.** Split the input into bullets and run `AttributeFailure` per bullet. Send a `notes` control command so the runner (which owns sessions) dispatches the fix turns and then re-runs task and global checks. This is allowed after `done` as long as the integration worktree still exists (before `finish`).
- **Fit.** Deterministic routing of text the human wrote. No LLM is involved in the routing.
- **Effort:** S · **Impact:** Medium.

### 3.6 Structured, deduplicated requests (`RELAY_REQUESTS.md` v2)

- **Problem / gap.** `ReadAndRemoveRequests` returns raw text. Blocking requests go to the lead one task at a time (`afterCheck`), and deferred ones are concatenated at integration. Two workers asking for the same `go.mod` dependency cost two lead turns, the lead can't easily reject one request without rejecting all of them, and the user has no view of the request queue.
- **Proposed UX.** Workers can (optionally) use simple tagged bullets:
  ```markdown
  - [dep] github.com/foo/bar v1.2.0 — needed for X
  - [contract] report.Usage: add field ResetAt time.Time — provider needs it
  - [other] …
  ```
  `relay team requests [id]` and a TUI pane show pending/applied/rejected requests. A `team.requests: ask` setting makes the user approve contract changes before the lead applies them.
- **Design sketch.** `team/requests.go` parses the tags (untagged text stays as `other`, so old behavior is unchanged), deduplicates by normalized text plus kind, and batches all pending blocking requests into one lead turn (design §7.4 already says to batch). The lead replies per request (`applied|rejected: reason`) and each answer becomes a `request_done` event. **No auto-applying** `go get` or similar: the lead still makes the edit.
- **Fit.** Fewer lead turns (cheaper), and it stays a plain-file protocol.
- **Effort:** M · **Impact:** Medium.

### 3.7 `finish --pr` through `gh` / `glab`

- **Problem / gap.** `FinishRun` either merges locally (`--merge`) or leaves `relay/team-<id>`. Most teams review through a forge, so users push and open the PR by hand.
- **Proposed UX.** `relay team finish [id] --pr [--draft] [--remote origin]` pushes the integration branch, opens a PR with the report from 3.4 as the body, prints the URL and keeps the branch. The same flag works for `race pick --pr`.
- **Design sketch.** `internal/team/forge.go`: detect `gh` or `glab` with `exec.LookPath`, `git push -u`, then `gh pr create --base <BaseBranch> --head <branch> --title … --body-file -`. Fail with a clear message if no forge CLI is found. **No forge API client, no tokens.**
- **Fit.** Same approach as the agents: borrow the CLI login the user already has.
- **Effort:** M · **Impact:** Medium.

### 3.8 Replan a stuck task (`relay team replan`)

- **Problem / gap.** When a task fails its fix rounds *and* the lead's escalation, the run errors out to `needs-you` (`"lead escalation failed"`). Hitting the ownership violation twice also errors out. The user's only options are hand-editing `plan.json` (TUI `e`) or swapping models. Often the real fix is to split the task or move a file to another owner.
- **Proposed UX.** In `needs-you`: `relay team replan [id] <task> ["hint"]` (TUI `r`). The lead proposes a replacement for *only that task's subtree* (split, re-own, add `depends_on`). It's validated with the full `plan.go` rules and shown as a plan diff for approval. Merged tasks are left alone.
- **Design sketch.** A new control command. `runner.editPlan`/`installPlan` already handle swapping the plan at the checkpoint; generalize them to allow edits that touch only non-merged tasks, reusing the glob intersection against merged owners. New task worktrees branch from the current integration `HEAD`. Optional `team.auto_replan: 1` allows one automatic replan per run before `needs-you`.
- **Fit.** One bounded lead turn plus validation and an approval checkpoint, never open-ended autonomy (design §3).
- **Effort:** L · **Impact:** High.

### 3.9 Toolchain- and monorepo-aware check detection

- **Problem / gap.** `plan.go` (around line 314) detects a default check only for `go.mod` and `package.json` at the repo root. Monorepos (`apps/*/package.json`, Cargo workspaces, `pyproject.toml`, Makefiles) get either nothing or a slow full-repo check per task.
- **Proposed UX.** The wizard and the planning prompt suggest a scoped check per task, e.g. `go test ./internal/provider/claude/...` or `pnpm --filter web test`, plus `team.checks` overrides in config:
  ```jsonc
  "team": { "checks": { "Cargo.toml": "cargo test", "pyproject.toml": "uv run pytest" } }
  ```
- **Design sketch.** A detection table in `team/plan.go` (marker file → global check, plus a template for "the owned dir's nearest marker" → scoped check). `BuildRepoOverview` lists the nested markers it found so the lead can write per-task `check` fields. Commands remain user-editable strings.
- **Fit.** Suggestions only, with no build-system plugins.
- **Effort:** M · **Impact:** Medium.

---

## 5. Theme 4: safety, observability and developer experience

### 4.1 Permission profiles: `read-only` / `edit` / `full` ★

- **Problem / gap.** Permission flags are hard-coded per brand in three places (`hc.go` `buildHCCommand`, `headless.go` `runHeadlessTurnCtx`, `attach.go`), always "accept edits" or broader. The team reviewer is supposed to be read-only but `runner.review()` admits *"The backend has no read-only mode"* and only detects changes afterwards. Users can't spawn a safe "explain this repo" agent, and teams can't give a docs-only task tighter rights.
- **Proposed UX.**
  ```sh
  relay spawn claude --profile read-only "Audit auth flow"
  relay team DESIGN.md --reviewer codex:astra          # reviewer defaults to read-only
  ```
  Config: `"profiles": {"default": "edit", "team_reviewer": "read-only", "race_judge": "read-only"}`. `relay doctor` (1.1) prints what each profile maps to for each brand.
- **Design sketch.** `SpawnOpts.Profile` / `state.Session.Profile`, mapped per brand in one table (or the adapter from 1.5). Examples: claude `--permission-mode plan` vs `acceptEdits`; codex's read-only sandbox vs `--approve-for-me`; opencode without `--auto`. Where a CLI has no real read-only mode, relay **refuses** the profile for that brand, or runs it in a scratch `git worktree` and applies the existing post-turn guard (`HEAD`/`GitStatus` comparison from `review()`). It never pretends. The `full` profile requires opt-in (`RELAY_ALLOW_FULL=1`).
- **Fit.** It maps onto each CLI's own sandbox, so relay doesn't build a sandbox of its own. The defaults stay the same.
- **Effort:** M · **Impact:** High.

### 4.2 Persistent usage ledger and `relay usage` ★

- **Problem / gap.** Tokens/cost live on `state.Session`, which is deleted on `kill`/`prune`. Race and team records keep their own totals, but plain spawns lose their history. Users can't answer "how much did I spend through relay this week, per subscription?"
- **Proposed UX.**
  ```text
  $ relay usage [--since 7d] [--by plan|model|repo|kind] [--json]
  PLAN          TURNS   IN TOK   OUT TOK   COST    TIME
  chatgpt          84    6.1M      0.9M      –     3h12m
  claude           51    3.4M      0.6M   $0.00    2h05m
  google-ultra     39    4.8M      0.7M      –     2h40m
  ```
- **Design sketch.** Append one JSONL line per completed turn to `state.Dir()/usage.jsonl` (`ts, name, kind=spawn|race|team, brand, model, plan_key, in, out, cost, dur, repo`). Write it from the shared turn-completion paths in `headless.go`/`hc.go` (where `s.InputTokens += …` happens now), using the same `0600` file permissions as the existing state. `PlanKey` comes from `config.PlanKey`. Rotate by size. `internal/state/usage.go` handles reading and aggregation.
- **Fit.** An append-only local file with no telemetry sent anywhere, and it's the cost and quota history that a multi-subscription user wants.
- **Effort:** M · **Impact:** High.

### 4.3 Shell completions

- **Problem / gap.** There are many subcommands, `brand[:model][@effort]` specs, session names, and race/team IDs, but no completion. `grep completion` returns nothing.
- **Proposed UX.** `relay completion zsh|bash|fish > …`. It completes subcommands, flags, brands, aliases from config, live session names, and race/team IDs.
- **Design sketch.** `cmd/relay/completion.go` with static scripts that call a hidden `relay __complete <words…>`. Dynamic values come from `state.Load`, `race.ListRecords`, `team.ListRuns` and `cfg.Brands[*].Aliases`. `make install` prints the one-line setup hint.
- **Fit.** Standard CLI polish with no dependencies (flag sets stay on stdlib `flag`).
- **Effort:** S · **Impact:** Medium.

### 4.4 Quota gauges in `relay ls` and the TUI

- **Problem / gap.** `detectCodexQuota` already reads `used_percent`, and `QuotaInfo.EarlyWarn` exists, but the numbers are only used inside team assignment. Users notice exhaustion only when a turn fails.
- **Proposed UX.** `relay ls` footer / TUI header: `chatgpt 72% (5h) · claude limit until 18:40 · google-ultra ok`. The team model picker already dims held keys; the same data would appear for normal spawns.
- **Design sketch.** Cache the last `QuotaInfo` per plan key in `state.Dir()/quota.json` whenever `DetectQuota` runs (team) or after normal turns (call it in the backend's post-turn path), with a timestamp. Show nothing when the data is older than the reset window. No polling of vendor endpoints.
- **Fit.** Passive. It only shows signals relay already received.
- **Effort:** S · **Impact:** Medium.

### 4.5 TUI: Races view, transcript tail, scrollable diffs

- **Problem / gap.** The TUI has Models, Sessions and Teams tabs, but nothing for races (`grep race internal/tui` → none). The Sessions tab shows stats but not what the agent is doing now. The team `d` diff is a one-shot view.
- **Proposed UX.** (a) The Sessions tab gets a `Races` toggle (or a 4th tab) with the scoreboard, `enter` → entry detail, `d` diff, `c` recheck (2.1), and `p` pick with confirmation. (b) `l` on a session tails the last N transcript messages / `relay read` output, refreshing every 1–2 s. (c) A shared scrollable, filterable pager component for diffs and check logs (`logs/<task>.check.log`).
- **Design sketch.** New `internal/tui/race_tab.go` and `internal/tui/pager.go` (keeping `tui.go`, already 1,349 lines, from growing). Data comes from `race.ListRecords`/`LoadRecord`, `backend.Read`, and `race.DiffFull` / `team.RunDiff`.
- **Fit.** It shows existing state. The TUI stays a client of the CLI's data model.
- **Effort:** M · **Impact:** Medium.

### 4.6 `relay gc` for old race/team records

- **Problem / gap.** The README says race and team records are *"never pruned automatically"*, and they also keep check logs, specs and events. There's no command to trim them, and leftover `relay/<race>-*` branches pile up if a pick was skipped.
- **Proposed UX.** `relay gc [--older-than 30d] [--dry-run]` removes finished race/team records (keeping running and unpicked ones unless `--all`) and lists orphaned `relay/*` branches/worktrees whose records are gone. Deleting them needs `--branches`.
- **Design sketch.** `cmd/relay/gc.go` over `race.ListRecords`, `team.ListRuns`, `git worktree list --porcelain`, and `git branch --list 'relay/*'`. Reuse `race.Clean` / `team.CleanRun` for the actual removal.
- **Fit.** Explicit, dry-run by default for branches, and local only.
- **Effort:** S · **Impact:** Low.

---

## 6. Non-goals / ideas to avoid

These would make relay heavier or work against its core design (code orchestrates, CLIs do the thinking, everything is local files):

1. **A relay-owned LLM/API client or API-key management.** The value comes from reusing subscription CLI logins. Calling vendor APIs directly would bring billing, keys, and model-specific tool-use code. Judges and reviewers (2.5, 3.1) stay ordinary relay sessions.
2. **An LLM orchestrator loop for teams.** The whole point of `relay team` (design §1, §12) is zero-token integration. Features like replanning (3.8) must stay *single bounded turns with validation and a checkpoint*, never "let the lead keep going until done."
3. **A daemon, server, web UI or hosted dashboard.** Detached per-run processes plus JSON/JSONL files already give resumability. A background service adds lifecycle, ports and auth problems for no gain. Exported reports (3.4) and hooks (3.3) cover sharing.
4. **Arbitrary agent-to-agent chat or shared memory, vector stores, or cross-session RAG.** Workers communicate only through the contract, branches and `RELAY_REQUESTS.md`. Free-form chat kills determinism and multiplies token cost.
5. **Transcript conversion between vendors.** Handoff (1.3) should keep using worktree + brief. Translating Claude JSONL into a Codex thread is fragile and breaks whenever a vendor changes formats.
6. **Building relay's own sandbox** (containers, seccomp, VMs). Map onto each CLI's own permission and sandbox modes (4.1), and refuse honestly when one doesn't exist.
7. **A plugin system with dynamic loading or a config DSL for agents.** The internal adapter table (1.5) is enough. New harnesses should be a reviewed Go file with tests.
8. **Forge API clients and tokens** (GitHub/GitLab SDKs). Shell out to `gh`/`glab` when present (3.7), the same way agents are used.
9. **Hunk-level interactive merging or auto-resolving conflicts.** Disjoint ownership makes conflicts impossible in teams. For races, whole-file grafts (2.7) are the limit, and anything finer is a `relay send` instruction.
10. **Non-git isolation for race/team.** Worktrees with an explicit `BaseCommit` are the core safety mechanism. Plain `spawn` already works outside git; race/team should keep requiring a repo rather than adding a weaker copy-directory mode.
11. **Automatic merges into the user's base branch without a checkpoint.** `finish` and `race pick` stay explicit. Budgets, judges and reviews give advice or stop a run; they never merge.
12. **Taking over the CLIs' own features** (MCP server config, skills management, model login flows). relay reads what the CLIs expose (`relay sync`) and leaves configuring them to the CLIs.

---

## 7. Suggested sequencing

1. **Quick wins (1–2 weeks):** 1.1 doctor, 2.1 race recheck, 3.1 reviewer routing, 3.2 budgets, 3.3 hook, 4.3 completions, 4.4 quota gauges.
2. **Platform:** 4.1 permission profiles (needs 1.5 for the reviewer/judge defaults to be clean), 4.2 usage ledger, 1.2 headless bg/wait (this pulls out a shared detached-runner helper that 2.6 reuses).
3. **Workflow depth:** 1.3 handoff/fork, 3.4 reports → 3.7 `--pr`, 2.2 stats, 2.3 best-of-N, 2.4 multi-check, 3.5 notes, 3.6 structured requests.
4. **Larger bets:** 3.8 replan, 2.5 judge (after 4.1), 4.5 TUI races/pager, 1.5 adapter refactor once a sixth harness is actually requested.
