# relay team — lean design

> Run a multi-wave parallel build from a `plan.json` written by your calling agent (Pi, Claude Code, Codex, …). Your agent is the lead; plain Go handles worktree isolation, ownership enforcement, wave merges, checks, fix routing, and quota handover across subscriptions.

## Why lean?

The calling agent already has full codebase context and can commit shared types/interfaces and write `plan.json` directly. Keeping `relay team` synchronous and CLI-only (like `relay race`) removes ~12k LOC of daemon, TUI tab, preset schema, and standalone-lead prompt machinery while preserving everything `relay spawn` cannot do on its own:

- **Zero orchestrator tokens while workers run:** your calling session doesn't poll, merge, or re-read worker transcripts wave by wave.
- **Enforced disjoint ownership:** every task declares `owns` globs; `relay` checks them before committing and auto-sends revert prompts on violations.
- **Wave merges + check attribution:** each wave merges into `relay/team-<id>` inside a dedicated integration worktree (`<repo>-relay-team-<id>`); global check failures are mapped back to owning workers.
- **Quota handover across subscriptions:** structured quota detection (`codex`, `claude`, `pi`) and failed-turn fallback (`agy`, `opencode`) hold exhausted plan keys and hand the same worktree (or in-place headless `pi`/`opencode` session) to the next model in `--workers`.
- **Resumable:** Ctrl+C or `needs-you` (blocking `RELAY_REQUESTS.md` / exhausted fix rounds) saves `run.json`; fix in the integration worktree and run `relay team resume [id]`.

## CLI

```sh
relay team <plan.json> --workers pi:hydrogen,codex:luna,opencode:glm [--parallel 3] [--fix-rounds 2] [--check "<cmd>"]
relay team resume [id] [--workers ...]
relay team ls [--json]
relay team status [id] [--json]
relay team diff [id] [task]
relay team finish [id] [--merge]
relay team clean [id] [--yes]
```

## `plan.json`

```json
{
  "version": 1,
  "summary": "Short description of the build",
  "parallel": 3,
  "check": "go build ./... && go vet ./... && go test ./...",
  "frozen": ["go.mod", "internal/shared/**"],
  "tasks": [
    {
      "id": "claude",
      "title": "Claude provider",
      "description": "Implement provider in internal/provider/claude/...",
      "owns": ["internal/provider/claude/**", "testdata/claude/**"],
      "reads": ["internal/shared/**"],
      "depends_on": [],
      "check": "go test ./internal/provider/claude/...",
      "model": "codex:luna"
    }
  ]
}
```

- `frozen`, `parallel`, `check`, `reads`, `depends_on`, `model` are all optional.
- Workers needing edits outside `owns` write bullets to `RELAY_REQUESTS.md` (exempt from ownership, never committed). Blocking requests pause in `needs-you` so the calling agent updates the integration worktree and runs `relay team resume`.

## State

`~/.local/state/relay/teams/<id>/`:
- `run.json` — phase, waves, tasks, holds, tokens
- `plan.json` — validated plan snapshot
- `logs/<task>.check.log` — check output
