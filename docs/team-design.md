# relay team — design document

> Build a project or feature from a prompt or design doc with a team of agents. A **lead** plans the work and writes a shared contract. **Workers** build the tasks in parallel git worktrees. relay itself (plain code, no LLM) merges, tests, sends failures back to the right worker, and swaps models when you ask or when a quota runs out. Available from the CLI and the TUI.

Status: draft · Owner: @atakantatli · Feature of `relay` (new `team` subcommand and TUI tab)

---

## 1. Problem

The tokleft build (Dec 2026) used this workflow by hand:

1. Write a frozen contract (shared types and stub packages) and commit it.
2. Write a brief and spawn 4 workers in worktrees, each owning separate packages.
3. Wait, merge the branches, run the tests.
4. Send failures back to the worker that owns the code (a data race) and polish rounds to others.
5. Merge again, verify, clean up worktrees.

It worked well (clean merges, all tests passing), but the orchestration was done by an LLM session: me, on Opus. That was the most expensive part by far. The four workers used about **208k input / 84k output tokens** in their first round. The orchestrating session reached about **9.3M cached input tokens**, because an LLM orchestrator re-reads its whole growing context (every report, log and diff) on every turn. That figure also includes unrelated research and docs, so it's an upper bound, but the pattern holds.

`relay team` keeps the workflow and drops the expensive part: **code orchestrates, and models only fill small, well-defined roles.**

## 2. Goals

- **One command or one TUI action** turns a prompt or design doc into merged, tested code on an integration branch.
- **No `DESIGN.md` required:** pass an inline prompt, a markdown spec file, stdin, or a combination. Structured specs unlock verbatim section slicing; plain prompts work out of the box.
- **Easy model choice per run:** `--lead neon --workers hydrogen` for a small job, `--lead opus --workers all` for a big one, saved presets, and live swapping in the TUI.
- **Merge conflicts impossible by construction:** each task owns a disjoint set of files, and relay enforces it.
- **No LLM in the loop for integration:** merging, testing, routing failures and switching models are deterministic.
- **Survive quota exhaustion:** switch models mid-run without losing work, or pause until the quota resets.
- **Resumable and observable:** a run survives relay exiting, terminal closes and Ctrl+C, and you can see and steer it from the CLI or TUI.
- **Reuse relay:** `backend.Spawn`/`Send`, worktrees with an explicit `BaseCommit`, `internal/race` measuring and merging, the state store, the TUI.

## 3. Non-goals

- Interactive requirements gathering. You bring a prompt or spec; the lead turns it straight into a plan for you to approve or edit.
- Depending on tokleft. Quota handling reacts to the agents' own failure signals (§9.2).
- Open-ended autonomy. There's a plan checkpoint and bounded fix rounds, and the run stops and asks when it's stuck.
- Arbitrary agent-to-agent chat. Workers communicate only through the contract, their branches and requests (§7.4).

## 4. Concepts

| Term | Meaning |
|---|---|
| **Run** | One `relay team` execution. Has an ID (`t4k2`), a state directory, an integration branch `relay/team-<id>`, an **integration worktree** `<repo>-relay-team-<id>`, and phases |
| **Spec** | What you want built: an inline prompt, a file (like `DESIGN.md`), stdin, or file + prompt. Snapshotted to `spec.md` in the run directory at start |
| **Lead** | One persistent session, running in the **integration worktree** for the whole run. Turn 1: spec → `plan.json`. Turn 2, after you approve: writes the **contract**. Later: handles requests and escalations with the merged code already on disk |
| **Contract** | Shared types, interfaces and build setup committed before any worker starts. **Frozen** paths (`contract.owns`) are read-only for workers; optional **scaffold** paths (`contract.scaffolds`) are initial stubs owned and replaced by a task |
| **Task** | A unit of work owned by one worker: `owns` globs, `depends_on`, `size`, `check`, optional spec sections, and the assigned model |
| **Worker** | A relay session in its own worktree, building one task. Fix rounds go back to the same session, which still has its context loaded |
| **Wave** | The set of tasks whose dependencies are all merged. Wave N+1 starts from the integration branch after wave N is merged, so it builds on real code, not stubs |
| **Reviewer** | Optional. One read-only review of the final integrated diff, preferably from a different vendor than the workers |
| **Plan key** | Which subscription a model draws quota from (`chatgpt`, `claude`, `google-ultra`, `agy-gemini`, `agy-3p`, `opencode-go`, …). Used to spread work and route around exhausted quotas (§9.3) |

## 5. Command line

### 5.1 Starting a run

```sh
relay team "Add OAuth2 device flow, token refresh, and status command"
relay team DESIGN.md                                   # default preset
relay team -f DESIGN.md "Focus on providers and CLI"   # spec file + extra instructions
relay team - < brief.txt                               # read prompt from stdin
relay team DESIGN.md --lead neon --workers hydrogen    # small team
relay team DESIGN.md --lead opus --workers all         # every model in your roster
relay team DESIGN.md --lead neon --workers all,-claude # roster minus a brand
relay team DESIGN.md --lead neon --workers hydrogen,luna,glm
relay team DESIGN.md -t full --lead neon               # preset + one-off override
```

| Flag | Meaning |
|---|---|
| `-f, --file <path>` | Read spec/context from a file (combinable with a positional prompt or stdin, same as `relay spawn -f`) |
| `-t, --preset <name>` | Saved team (§10) |
| `--lead <model>` | Lead model. Comma list = fallback order (`opus,astra`) |
| `--workers <list>` | Worker pool: models, `all` (the roster), `-<brand or model>` exclusions. Order = preference and fallback order |
| `--large <list>` | Optional pool for tasks the lead marks `size: large` (default: the worker pool) |
| `--reviewer <model>` | Optional final review |
| `--check "<cmd>"` | Global check run after each wave merge (default: the lead's proposal in `plan.json`) |
| `--parallel N` | Override the number of workers running at once (default: dynamic, §7.7) |
| `--on-limit switch\|wait\|stop` | Quota behavior (default `switch`, §9) |
| `--fix-rounds N` | Fix rounds per task before escalating to the lead (default 2) |
| `--review-contract` | Add a second checkpoint after the lead writes the contract, so you can read the shared code before workers build on it (off by default, §7.2) |
| `--yes` | Skip the plan checkpoint (not recommended) |
| `--bg` | Start and return immediately instead of following progress |

`relay team <arg>` is shorthand for `relay team start <arg>`. Resolution order: known subcommand (`ls`, `status`, `approve`, …) → `-` (stdin) → existing file path (read as spec file) → inline prompt. Use `relay team start` or `-f` when a prompt or filename could collide with a subcommand name.

### 5.2 Model names

- `neon`: a bare alias, resolved across agents in `team.brand_order` (default `pi, codex, claude, agy, opencode`). The first agent with that alias wins. `neon` and `hydrogen` exist for both Pi and agy, and Pi comes first.
- `agy:neon`: alias for one specific agent.
- `codex`: that agent's default model.
- `pi:google-ai-ultra/gemini-4-hydrogen`: a full model ID.
- Per-model effort from relay's config is applied automatically. `@high` overrides it (`codex:astra@xhigh`).
- **Before anything starts,** relay prints the resolved team, so ambiguity is never silent:

  ```text
  team t4k2 · ~/code/tokleft @ 3dd1876 (main)
    lead     pi:neon       → google-ai-ultra/gemini-4-neon [high]   plan: google-ultra
    workers  pi:hydrogen   → google-ai-ultra/gemini-4-hydrogen       plan: google-ultra
  ```

- **`all`** means `team.roster`, your ordered list of acceptable worker models. If unset, relay builds one: the default model of each installed and configured agent, deduplicated by plan key so the work spreads across subscriptions.

### 5.3 Managing a run

`[id]` defaults to the latest run in the current repo.

```sh
relay team ls                         # runs: id, repo, phase, progress, waiting?
relay team status [id]                # phase, task table, holds, last events
relay team attach [id]                # follow live events (Ctrl+C detaches; the run continues)
relay team approve [id]               # pass the plan checkpoint (or the contract review)
relay team send-lead [id] "<notes>"  # contract review: ask the lead for changes
relay team assign [id] --workers hydrogen,luna   # reassign models at the checkpoint (no LLM call)
relay team swap [id] <task|lead|reviewer> <model> # switch now (§9.1)
relay team workers [id] <list>        # change the pool for unstarted tasks and fallbacks
relay team pause|resume|stop [id]
relay team finish [id] [--merge]      # merge the integration branch into the base branch, clean up
relay team clean [id]                 # stop everything, remove worktrees and branches (confirms)
```

## 6. Terminal UI

A third tab joins the existing two: **`1 Models & Aliases · 2 Sessions · 3 Teams`**. A `•` appears on the Teams tab whenever a run needs you (plan approval, an escalation, or every quota exhausted).

### 6.1 Teams tab

```text
┌ Runs ─────────────────────┐┌ t4k2 · tokleft @ 3dd1876 → relay/team-t4k2 ─────────── wave 2/3 ┐
│▸ t4k2 tokleft   wave 2/3  ││ lead  pi:neon            phase: building      12m · 310k/96k tok │
│  r9a1 spoiler   ⏸ quota   ││                                                                  │
│  t2b7 relay     done ✓    ││ TASK          WAVE  MODEL          STATUS       FIX  DIFF   CHECK│
│                           ││ contract        0   pi:neon        merged        –   +210   ✓   │
│                           ││ agy-go          1   pi:hydrogen    merged        0   +480   ✓   │
│                           ││ claude          1   codex:luna     ⇄ pi:hydrogen 0   +390   …   │
│                           ││ codex           1   pi:hydrogen    fixing        1   +420   ✗   │
│                           ││ cli             2   opencode:glm   queued        –    –     –   │
│                           ││──────────────────────────────────────────────────────────────────│
│                           ││ 14:02 claude: codex:luna hit 5h limit (resets 18:40)            │
│                           ││        → continued on pi:hydrogen in the same worktree           │
│                           ││ 14:05 codex: check failed (race in fetchAppServer) → fix round 1 │
└───────────────────────────┘└──────────────────────────────────────────────────────────────────┘
 n new · enter open · s swap model · L lead · w workers · o attach task · d diff · p pause · f finish · x stop
```

### 6.2 Keys

| Key | Action |
|---|---|
| `n` | New run wizard (§6.3) |
| `enter` | Open the selected run. During the plan checkpoint this opens plan review (§6.4) |
| `s` | Swap the selected task's model, using the model picker (§6.5) |
| `L` / `R` | Swap the lead / the reviewer |
| `w` | Edit the worker pool (multi-select picker, reorderable) |
| `a` | Approve the plan, or the contract with `--review-contract` |
| `c` | Contract review: send change notes to the lead |
| `o` | Attach to the selected task's session (the same attach as the Sessions tab) |
| `d` | Show the selected task's diff against its base |
| `p` | Pause or resume |
| `f` | Finish: merge into the base branch (confirms, offers `--merge`) |
| `x` | Stop the run (confirms) |
| `P` | Presets and roster editor (§6.6) |

### 6.3 New-run wizard (`n`)

1. **Goal / spec:** type a prompt directly (or press `e` to write it in `$EDITOR`), optionally pick a `*.md` file from the repo (`DESIGN.md` is offered as a shortcut if present, never required), or combine both.
2. **Team:** pick a preset (`small` = neon + hydrogen, `full` = opus + all, …). The resolved lead and workers are shown with their plan keys.
3. **Adjust (optional):** change the lead (single picker), workers (multi-select, with an `all` toggle and exclusions), large pool, reviewer, `--parallel`, `--on-limit`, and a "review contract" toggle (off by default).
4. **Check:** pre-filled from a detected toolchain (`go build ./... && go vet ./... && go test ./...` when `go.mod` exists, etc.). The lead may propose something better, which you'll see at the checkpoint.
5. **Start:** launches the run in the background (§11) and opens it.

### 6.4 Plan review (the checkpoint)

```text
plan t4k2 · 5 tasks · 3 waves · 3 parallel workers ("3 independent providers; the CLI depends on them")
check: go build ./... && go vet ./... && go test ./...
TASK       WAVE  SIZE   MODEL          OWNS
contract     0   –      pi:neon        go.mod, internal/report/**  (+scaffolds: internal/provider/*/stub.go)
agy-go       1   small  pi:hydrogen    internal/provider/{agy,opencodego}/**, testdata/{agy,opencode-go}/**
claude       1   small  codex:luna     internal/provider/claude/**, testdata/claude/**
codex        1   small  pi:hydrogen    internal/provider/codex/**, testdata/codex/**
cli          2   large  codex:astra    cmd/tokleft/**, internal/{render,redact}/**
✓ ownership disjoint  ✓ scaffolds covered  ✓ dependencies acyclic  ✓ all models resolve  ✓ spec sections found
 a approve · s change model · r reassign pool · +/- parallel workers · e edit plan.json in $EDITOR · v view task brief · q back
```

Validation errors (overlapping ownership, uncovered scaffold, unknown dependency, unresolvable model) appear inline and block approval until fixed. `r` re-runs round-robin assignment with a new pool and makes no LLM call.

### 6.5 Model picker (shared component)

It's used for the lead, tasks, reviewer and pools. Typing filters the list.

```text
 pick model for task "claude"                                          filter: hy▏
 pi      hydrogen   google-ai-ultra/gemini-4-hydrogen   [high]   google-ultra
 agy     hydrogen   gemini-4-hydrogen-high              [high]   agy-gemini
 codex   luna       gpt-6-luna                                   chatgpt      ⏸ until 18:40
```

Models on a held plan key (§9.3) are dimmed with their reset time. They can still be chosen, with a confirmation.

### 6.6 Presets and roster (`P`)

- **Presets:** list, add, edit (lead / workers / large / reviewer via the picker), delete, set default.
- **Roster:** the ordered list that `all` means. Reorder with `J`/`K`, add or remove with the picker.
- Changes are saved to relay's config (§10). The editor reuses the Models tab's input styles.

## 7. Lifecycle

```text
planning ─► review* ─► contract? ─► [contract review**] ─► wave 1 ─► integrate ─► wave 2 ─► … ─► review? ─► done
   (lead)    (you)       (lead)           (you)             (workers)   (code)                  (reviewer)   (finish)
*  checkpoint; skipped with --yes.
** only with --review-contract.      Any phase can go to: paused · waiting-quota · needs-you · stopped
```

### 7.1 Setup and planning (lead, turn 1)

Before spawning anything, relay:

1. **Snapshots the spec** (inline prompt, spec file, stdin, or file + prompt) to `~/.local/state/relay/teams/<id>/spec.md`. This works even when `DESIGN.md` is uncommitted in the main checkout, and prevents drift if the user edits it mid-run.
2. **Creates the integration worktree** `<repo>-relay-team-<id>` on branch `relay/team-<id>` at `baseCommit`. The user's main checkout is never modified until `finish`.
3. **Parses a Markdown TOC** from `spec.md` if it has headings, giving each section a stable ID (e.g. `S1: Overview`, `S2.1: Claude Code`). Plain prompts without headings simply have an empty TOC.

The lead is spawned **inside the integration worktree** (where it stays for the whole run). It gets the spec, the parsed TOC (if any), a repository overview (file tree with sizes, `git log -20`, detected toolchain) and the plan rules. It writes `plan.json` into a staging file in the worktree (which relay moves to the run's state directory and deletes, so sandboxed CLIs never need write access outside their workspace) or returns it directly. relay validates `plan.json`; if invalid, the errors go back to the lead once, and then to you.

### 7.2 Contract (lead, turn 2)

After approval, relay records the integration worktree's `HEAD` and asks the lead (in the **same** session and integration worktree) to write the contract. relay verifies that:

- all modified/created files match `contract.owns` or `contract.scaffolds`, and
- `contract.check` passes.

If either fails, the lead gets one fix turn (or relay resets to pre-contract `HEAD` on retry). Once green, relay commits the contract on `relay/team-<id>`. Paths in `contract.owns` are now **frozen**; paths in `contract.scaffolds` are initial stubs that their owning Wave 1+ task may edit or replace.

For small prompt-driven tasks that don't need shared types or stubs, `contract` in `plan.json` may be empty/omitted, skipping Turn 2 cleanly.

By default, workers start right away. With `--review-contract` (or the wizard toggle), the run pauses in a `contract-review` phase instead:

- **TUI:** shows the contract diff, with `a` to approve or `c` to send change notes to the lead (one more lead turn, then back to review).
- **CLI:** `relay team approve` continues; `relay team send-lead "<notes>"` asks for changes.

The contract is the code every worker builds on, so this pause is worth it for larger or riskier designs. Small runs can rely on the requests channel (§7.4) to fix contract issues later.

### 7.3 Waves (workers)

- **Spawning:** for each ready task (dependencies merged), up to `--parallel` at once, the runner creates a task worktree `<repo>-relay-<id>-<task>` on branch `relay/<id>-<task>` from integration branch `HEAD`, and spawns the worker session in it (`CWD` = worktree, worktree lifecycle owned by the team runner so killing/swapping a session never deletes the worktree).
- **Worker done:** before committing anything, relay:
  1. Checks for `RELAY_REQUESTS.md` in the worktree root (exempt from ownership and never committed).
  2. Checks ownership across all changed and untracked files (`git diff --name-only --no-renames base..HEAD` plus untracked, excluding `RELAY_REQUESTS.md`). Every path must match the task's `owns`.
  3. **Ownership violation:** handled with an automatic `relay send`: *"You changed `X` outside your task. Revert it; if you need it changed, add a request (§7.4)."*
  4. Removes `RELAY_REQUESTS.md` (after reading it) and auto-commits any remaining owned leftovers.
- **Task check:** `task.check` runs in the worktree (one at a time by default, as in race).
  - If the worker filed a request in `RELAY_REQUESTS.md` and `task.check` fails (e.g. missing `go.mod` dependency or contract field), relay treats it as a **blocking request** (§7.4) instead of burning fix rounds.
  - Otherwise, a check failure starts a fix round (§7.6).

### 7.4 Requests

Workers sometimes need a change outside their files: a new dependency in `go.mod`, or a new field on a contract type. Instead of editing frozen/unowned files, they write `RELAY_REQUESTS.md` in the worktree root: one request per bullet, with a reason.

- **Blocking requests** (worker's check failed or worker explicitly marked itself blocked): relay routes them to the lead mid-wave (batching any other waiting requests). The lead applies or rejects them on `relay/team-<id>` in the integration worktree; if accepted, relay merges the updated integration branch into the requesting worker's worktree and resumes the worker.
- **Deferred requests** (worker's check already passed, e.g. wiring notes or cleanup): queued and delivered to the lead in one turn at wave integration, before the next wave starts.

### 7.5 Worker brief (generated by code, no LLM)

```markdown
# Task: claude — Claude Code provider          (team t4k2, wave 1)
You own ONLY: internal/provider/claude/**, testdata/claude/**
Read-only contract (do not edit): internal/report/report.go
Initial stubs you may replace: internal/provider/claude/stub.go
## Your task
<task.description from plan.json>
## Relevant spec (verbatim from spec.md)
### 7.2 Claude Code
<section text>
## Rules
- Stay inside your files. Need something else changed? Add it to RELAY_REQUESTS.md.
- Commit your work when done. Run your check: go test ./internal/provider/claude/...
- Final message: what you built · how you verified · anything uncertain.
```

When `spec.md` has headings, only the tagged `spec_sections` are included — not the whole document — removing most of the duplicated reading that makes multi-agent work expensive. When the run started from a plain prompt (no headings), `spec_sections` is omitted and relay includes the user's goal verbatim under `## Goal` (if short, e.g. ≤ 2 KB) alongside `task.description`.

### 7.6 Integration and fix routing (plain code)

1. When every task in the wave passes its own check, relay merges the task branches into `relay/team-<id>` inside the **integration worktree** (disjoint ownership means no conflicts), applies any deferred requests via the lead, and runs the global `check` in the integration worktree.
2. **When a check fails,** relay extracts file paths from the output (`path:line`, Go package paths, test file names), maps them to owners through the `owns` globs, and sends the relevant output to that worker's live session:
   - With `relay send` if the worker is still alive, so its context is still loaded.
   - Otherwise, a new session spawned in the **same worktree** with the brief plus the failure.
3. **Failures that can't be attributed** go to the lead (which is already in the integration worktree with all merged wave code on disk).
4. **After `--fix-rounds` rounds,** the task escalates to the lead (which knows the whole spec and sees the full integrated tree). If the lead also fails, the run enters `needs-you`, and the TUI and CLI say why.
5. **Polish rounds** (style, wording) are not automatic. You trigger them with `relay send <session>` or `o` in the TUI.

### 7.7 How many workers run at once (dynamic)

The number of parallel workers follows the size of the work, not a fixed setting:

1. **The lead proposes it** in `plan.json` (`parallel.workers` plus a one-line reason), following these rules from its planning prompt:
   - **3 is the normal choice.** Most designs split cleanly into about three substantial, independent pieces.
   - **1–2 for small work:** a single package, or work that can't be separated without workers stepping on each other.
   - **More than 3 only** when the design has many cleanly separable parts, up to `team.parallel_max` (default 6).
   - **Prefer fewer, larger tasks over many small ones.** Every extra worker re-reads the contract and its spec sections.
2. **relay applies it per wave:** workers running = min(`parallel.workers`, tasks ready in this wave). A wave with only 2 ready tasks runs 2, even if the plan says 3.
3. **You can change it at the checkpoint:** `+`/`-` in the TUI plan review, `--parallel N` on the command line, or `relay team workers` during the run.
4. **Fallback:** if the lead leaves it out, relay uses `team.parallel_default` (3).

### 7.8 Final review and finish

- **Optional review:** with `--reviewer`, one read-only session gets the spec, the plan and the integrated diff, and returns findings. Findings go to the owning workers through the same routing (one round), or to you.
- **`finish`:** merges `relay/team-<id>` into the base branch, `--no-ff` with `--merge`, and requires a clean checkout (same rules as `race pick`). It then removes the integration and task worktrees, kills sessions and keeps the run record.

## 8. `plan.json`

```jsonc
{
  "version": 1,
  "spec": "DESIGN.md",               // source path or "inline" / "stdin"
  "summary": "Go CLI that reports remaining agent quota",
  "parallel": { "workers": 3, "reason": "3 independent providers; the CLI depends on them" },
  "check": "go build ./... && go vet ./... && go test ./...",
  "contract": {                      // optional; omit when no shared contract is needed
    "description": "report types, Provider interface, stub packages",
    "owns": ["go.mod", "internal/report/**"],              // frozen; read-only for workers
    "scaffolds": ["internal/provider/*/stub.go"],          // initial stubs; owned/replaceable by tasks
    "check": "go build ./..."
  },
  "tasks": [
    {
      "id": "claude",
      "title": "Claude Code provider",
      "description": "Implement the provider per §7.2 …",
      "owns": ["internal/provider/claude/**", "testdata/claude/**"],
      "reads": ["internal/report/**"],
      "spec_sections": ["S7.2", "S8"],   // optional; TOC IDs/headings from spec.md
      "depends_on": [],
      "size": "small",
      "check": "go test ./internal/provider/claude/...",
      "model": "codex:luna"              // filled by relay, editable at the checkpoint
    }
  ]
}
```

**Validation (blocks approval):**

- **IDs:** unique, matching `^[a-z0-9][a-z0-9_-]{0,19}$` (≤ 20 chars so session names `<id>-<task>` and handover suffixes `<id>-<task>-2` always stay within `state.ValidateName`'s 32-char limit).
- **Glob grammar:** `owns` and `scaffolds` use a clean subset — exact paths, directory `/**`, single-segment `*`, and `{a,b}` brace expansion — checked via segment-level intersection (not a naive prefix heuristic).
- **`owns`:** pairwise disjoint across all tasks and `contract.owns`, checked both statically and against existing repo files.
- **`contract.scaffolds`:** disjoint from `contract.owns`, and every scaffold pattern must be covered by some task's `owns` (so the stub has an owner that can replace it).
- **`depends_on`:** refers to existing tasks, with no cycles. The waves are derived from it.
- **`spec_sections`:** optional (empty for plain prompts). When present, each entry must match a parsed TOC ID or heading in `spec.md`.
- **`size`:** `small` or `large`.
- **`parallel.workers`:** between 1 and `team.parallel_max`, with a non-empty `reason`.
- **Models:** every model resolves.

## 9. Models: assignment, manual switching, quota fallback

### 9.1 Assignment and manual switching

- **Assignment:** the lead only sets `size`. relay assigns models from the pool (`small` → workers, `large` → large pool, falling back to workers) **round-robin, skipping held plan keys**, and writes them into `plan.json`.
- **Manual switching works the same way from the CLI (`relay team swap`) and the TUI (`s`, `L`, `R`, `w`):**
  - **Queued task:** the assignment changes.
  - **Running or failed task:** the current turn is cancelled (via per-worker `context.Context` / `hc` interrupt), and the task continues on the new model (§9.4).
  - **Lead or reviewer:** applied at the next turn. A new lead continues in the integration worktree from the files on disk (spec, plan, contract, run log).
  - **Pool change:** affects unstarted tasks and future fallbacks only.

### 9.2 Detecting quota exhaustion

Detection uses the signals relay already reads, split into two tiers:

- **Structured transcript signals (checked on every turn completion):** in interactive `hc` mode, CLIs like Claude and Codex often print a limit error and return cleanly to the idle prompt (`hc wait` exits 0). Because these are structured metadata fields — not free text — checking them on every turn has zero false-positive risk from code mentioning rate limits.
- **Screen-text fallback (checked only on abnormal/empty turn end):** for agents without structured error transcripts (`agy`, `opencode`), narrow regex patterns run only when a turn exits non-zero, errors, or ends abruptly without output.

| Agent | Tier | Signal |
|---|---|---|
| codex | structured | Transcript `token_count` event has `rate_limits.rate_limit_reached_type` set. `used_percent` (≥ 95%) is also used **early** to stop assigning *new* tasks to that plan |
| claude | structured | An `assistant` entry on the latest turn with `isApiErrorMessage: true`, `error: "rate_limit"`, `apiError: "usage_limit_reached"`, model `<synthetic>`, and text like `You've hit your 5-hour limit · resets 1:30am (Europe/Istanbul)` (reset time parsed from text). Verified in an existing transcript on this machine |
| pi | structured | Error message entry in the Pi session JSONL file (HTTP 429 / quota text; Google AI Ultra includes the reset time). Headless Pi passes `--session <path>` so both quota detection and token stats work identically in headless and `hc` mode |
| agy, opencode | screen fallback | Screen/stderr text of an abnormally ended turn, matched against narrow patterns |

Reset time: parsed from the error when present. Otherwise assumed to be 5 hours (adjustable with `team.default_hold`).

### 9.3 Plan keys and holds

- **Mapping:** relay maps each model to the subscription it draws from:
  - `claude/*` → `claude`
  - `codex/*` and pi `openai-codex/*` → `chatgpt`
  - pi `google-ai-ultra/*` → `google-ultra`
  - agy Gemini models → `agy-gemini`; agy Claude/GPT models → `agy-3p`
  - opencode or pi `opencode-go/*` → `opencode-go`
  - anything else → `<agent>:<provider>` (e.g. `pi:anthropic`, overridable to `claude` in `team.plan_keys` if your Pi Anthropic login shares your Claude subscription)
- **Overrides:** `team.plan_keys` (pattern → key).
- **Holds:** when a limit is hit, that plan key is **held** until its reset time. No new tasks are assigned to it, and queued tasks are reassigned to models on other keys (shown in the TUI with `⇄`).
- **agy is never its own replacement:** while `agy-gemini` and `agy-3p` are separate keys so independent tasks can run in parallel, an `agy` task that hits a limit is always handed over to a **different tool** rather than spilling into `agy`'s other quota group (preserving `agy-3p` quota and avoiding `agy`-specific handover quirks).
- **When every key in a pool is held,** the run enters `waiting-quota`, shown as `⏸ quota · earliest reset 18:40`, and resumes on its own at that time unless `--on-limit stop`.

### 9.4 Continuing on another model (one mechanism for manual and automatic switches)

1. **Switch in place when the backend supports it cleanly.** The same session continues on a new model, keeping its context:
   - **pi (headless):** Pi sessions are model-independent (`model_change` entries); update the session's model/effort and resume with `--session <path> --model <new>`.
   - **opencode (headless):** update the session's model and resume with `--session <id> --model <new>`.
   - **hc mode & other agents (`claude`, `codex`, `agy`):** use worktree handover (step 2). (`claude` and `codex` are tied to one vendor; `agy` switches to a different tool by design; in `hc` mode, `opencode` fixes its model at launch and live `/model` keystrokes in `pi` are fragile compared to worktree handover.)
2. **Worktree handover (universal fallback).** relay kills the old session (without removing the team-owned worktree), commits a WIP snapshot (`wip: <task> by codex:luna (limit hit)`) if there are uncommitted owned edits, and spawns a new session (`<id>-<task>-2`) in the **same worktree** (`Worktree: false`, `CWD: taskWorktree`). Its brief is the original task brief plus: *"A previous worker made progress; see `git diff <base>`. Its last message: … Continue; don't redo finished work."*
   - The task brief, contract and worktree already contain everything needed, so no transcript conversion is required.

Every switch is a run event: `claude: codex:luna hit 5h limit (resets 18:40) → continued on pi:hydrogen in the same worktree`.

## 10. Configuration

This lives in relay's existing config (`~/.config/relay/config.json`) as a new `team` key. Everything can be edited in the TUI (§6.6).

```jsonc
"team": {
  "default": "small",
  "presets": {
    "small": { "lead": "neon", "workers": ["hydrogen"] },
    "full":  { "lead": ["opus", "codex:astra"], "workers": "all", "large": ["codex:astra"], "reviewer": "codex:astra" }
  },
  "roster": ["pi:hydrogen", "codex:luna", "opencode:glm", "agy:sonnet", "claude:sonnet"],
  "brand_order": ["pi", "codex", "claude", "agy", "opencode"],
  "parallel_default": 3,
  "parallel_max": 6,
  "fix_rounds": 2,
  "on_limit": "switch",
  "default_hold": "5h",
  "plan_keys": { "pi:anthropic/*": "pi-anthropic" }
}
```

Precedence: CLI flags or wizard choices > `--preset` > `team.default` preset > built-in fallback (lead = the first agent default in `brand_order`, workers = `all`).

## 11. Runner and control

- **Background runner:** a run is driven by `relay team _runner <id>`, started detached (`setsid`) by the CLI or TUI. CLI `relay team <spec>` starts it and then follows events like `attach`, so Ctrl+C detaches and doesn't stop the run.
- **Backend pinning & Herdr isolation:** the run records its chosen backend (`hc` or `headless`) in `run.json` at start so `resume` from another terminal never flips backends mid-run. When running on `hc`, the detached runner spawns team sessions with no `ParentTerminalID` so team workers never collide with the caller's `relay wait --all/--any`. Because fresh worktrees trigger CLI workspace trust prompts in `hc` mode unless `RELAY_AUTO_TRUST=1` (or `RELAY_TRUST_PATH=1`), blocked sessions surface clearly in the TUI/CLI so you can `o` attach or opt in.
- **Single runner & crash recovery:** a `runner.lock` file lock ensures one runner per run. `resume`, CLI control commands, and the TUI opening a run restart the runner if the lock is stale. On recovery:
  - live `hc` sessions are reconciled (`backend.Reconcile`) and re-awaited;
  - dead/orphaned `headless` workers (whose stdout pipe broke when the previous runner died) are detected via `WorkerPID` and continued in their existing worktree via handover (§9.4).
- **State directory:** `~/.local/state/relay/teams/<id>/`

  | File | Contents |
  |---|---|
  | `run.json` | Phase, backend, integration worktree, tasks, holds, assignments. Written atomically, by the runner only |
  | `spec.md` | Snapshotted prompt and/or spec file (with parsed TOC metadata in `run.json`) |
  | `plan.json` | The plan (§8) |
  | `events.jsonl` | Append-only event log. The source for `status`, `attach`, control acks and the TUI log pane |
  | `control.jsonl` | Commands from clients (approve, swap, workers, pause, resume, stop), each with a `cmd_id`. The runner reads new lines every 500 ms and writes a matching ack/error event to `events.jsonl`; CLI commands ensure the runner is live and wait briefly for the ack so invalid commands return a real error |
  | `briefs/<task>.md` | Generated worker briefs |
  | `logs/<task>.check.log` | Check output |

- **Sessions & worktrees:** worker and lead sessions are ordinary relay sessions named `<id>-<task>` / `<id>-lead` (with `-2`, `-3` on handovers). They appear in `relay ls` and the Sessions tab, and can be attached as usual. Worktree creation and cleanup are owned by the team runner — not `backend.Kill` — so killing a swapped or failed worker never deletes its worktree out from under a replacement.

## 12. Token economics

| Phase | Cost |
|---|---|
| Planning | One lead turn: spec + repo overview in, `plan.json` out |
| Contract | One lead turn, with the spec already loaded (skipped if no contract needed) |
| Workers | Each worker reads its brief (its task + tagged spec sections or short goal), the contract files, and whatever it explores. Duplicated reading is limited to the contract and the tagged sections |
| Fix rounds | Usually 0–2 per task, sent to sessions that already have the context loaded |
| Integration, routing, switching | **0 tokens** (plain code) |
| Review | Optional, one turn |

Compared with one agent building everything: total tokens are somewhat higher, mainly from duplicated context. My estimate is about 1.3–2× (not measured). Wall-clock time is much shorter, and the work is spread across subscriptions. Compared with an LLM orchestrator (what was done by hand for tokleft), the orchestration overhead disappears. `relay team status` shows tokens per task and in total, using relay's existing transcript stats (including headless Pi via `--session`).

## 13. Implementation

- **New:**
  - `cmd/relay/team.go` (CLI)
  - `internal/team/`:
    - `spec.go`: input loading (prompt / file / stdin), snapshot, Markdown TOC extraction
    - `plan.go`: schema, glob intersection, and validation
    - `assign.go`: pools, round-robin, plan keys
    - `brief.go`
    - `runner.go`: the phase state machine and worktree lifecycle
    - `integrate.go`: merge, check, attribution
    - `quota.go`: detection, holds
    - `switch.go`: in place and handover
    - `control.go`, `events.go`
  - `internal/config`: the `team` section plus `ResolveAny(alias)` across agents using `brand_order`.
- **Backend additions (`internal/backend`):**
  - `SpawnContext` / `SendContext` (per-worker cancellation for `swap` and `pause`)
  - Headless Pi `--session <path>` support (for structured quota errors and token stats)
  - Option to suppress `ParentTerminalID` on `hc` spawns for team-managed sessions
- **TUI:**
  - `internal/tui/team_*.go`: runs list, run view, wizard, plan review, model picker, presets editor. `tui.go` is already 1,245 lines, so the team UI goes in separate files.
  - The model picker is written so the Models tab can reuse it later.
- **Reused:**
  - `internal/race`: `measure.go` (diff/check), `pick.go` merge helpers and `runner.go` concurrency patterns
  - `backend.Spawn` / `backend.Send`, `backend.Reconcile`, `backend.Attach`
  - The `state` store and locks
  - Transcript stats parsers (extended with the quota signals of §9.2)
- **Rollout order:**
  1. **Core engine + CLI:** spec/TOC, integration worktree, lead (plan + contract), wave runner, ownership/requests, merge/check/attribution, `start`/`ls`/`status`/`attach`/`approve`/`finish`/`clean`.
  2. **Quota & live steering:** cancellable turns, structured quota detection, plan keys & holds, worktree handover + headless in-place switch, `swap`/`workers`/`pause`/`resume`, reviewer.
  3. **TUI Teams tab:** runs list, live run view, plan review, model picker, new-run wizard, presets/roster editor.

## 14. Testing

- **Spec & TOC:** inline prompt, file, stdin, file + prompt, uncommitted `DESIGN.md`, numbered and unnumbered Markdown headings, duplicate subheadings.
- **Plan validation:** segment-level glob overlap cases (`a/**` vs `a/b.go`, brace globs, `contract.owns` vs `contract.scaffolds`, uncovered scaffolds), task ID length limits, cycles, missing spec sections, unresolvable models.
- **Assignment:** round-robin with sizes, holds skipping, `all`, exclusions, bare-alias resolution with `brand_order`.
- **Runner:** a fake spawner/sender simulates success, ownership violation (including renames), blocking vs. deferred `RELAY_REQUESTS.md`, check failure → fix round → pass, escalation, limit hit (including normal-exit `hc` turn with structured error) → hold → switch (in place and handover), all keys held → `waiting-quota` → auto-resume (with an injected clock), and crash → resume from `run.json` (both `hc` and orphaned `headless`).
- **Integration:** temporary repos with disjoint branches merge cleanly in the integration worktree without touching the main checkout. Failure output with `path:line` and Go package lines is attributed to the right owner, and unattributable output goes to the lead.
- **Quota detection:** transcript fixtures per agent, including false-positive guards (normal output mentioning "rate limit" must not trigger) and normal-exit interactive limit transcripts.
- **TUI:** model-level tests in the style of the existing `tui_test.go` (views render, keys dispatch the right control commands), plus golden views for plan review and the run table.
- **End to end:** stub agent CLIs that edit owned files and exit, running a 3-task plan through two waves headless (both with a `DESIGN.md` and with an inline prompt).

## 15. Risks

| Risk | Mitigation |
|---|---|
| The lead writes a bad split (tasks too coupled, missing ownership) | Plan checkpoint with validation; `e` to edit; tasks can declare `depends_on` instead of sharing files |
| Workers need cross-cutting changes | The requests channel to the lead; unowned files belong to the lead |
| Check failures misattributed | Unattributable → lead; bounded rounds; everything logged |
| Quota detection misses a format change | Falls back to "turn failed" handling (a fix round with the same model); captured fixtures; manual `swap` always available |
| Runaway cost | Bounded fix rounds, escalation, a `needs-you` stop, and token totals visible live |
| Agent edits outside its worktree | Main-checkout `git status` compared at each wave, as in race |

## 16. Later

- Polish-round helper: send a list of review notes to their owners in one command.
- Mixed runs: compete on a single hard task inside a team run (a race embedded as a task).
- Desktop notification when a run needs you.
- Exporting a run report (plan, assignments, switches, tokens, time) for comparing presets over time.

## 17. Open questions

None open.

Resolved:
- `DESIGN.md` is optional: inline prompts, `-f <file>`, stdin, and file + prompt all work; inputs are snapshotted to `spec.md` (§5.1, §7.1).
- Lead and wave integration share one integration worktree (`<repo>-relay-team-<id>` on `relay/team-<id>`) so the lead stays in one session/directory for the whole run (§7.1, §7.2, §7.6).
- Contract splits frozen paths (`contract.owns`) from replaceable initial stubs (`contract.scaffolds`) so stubs never collide with worker ownership (§8).
- Contract review: no pause by default; `--review-contract` adds one (§7.2).
- agy limits: handed over to a different tool, not switched to agy's other quota group (§9.3, §9.4).
- Pi and OpenCode limits: switched in place in headless mode; `hc` mode and other agents use universal worktree handover (§9.4).
- Structured quota signals (Claude, Codex, Pi) run on every turn completion; screen-text fallback (`agy`, `opencode`) runs only on abnormal turn end (§9.2).
- Parallelism is dynamic, proposed by the lead, with 3 as the normal choice (§7.7).
