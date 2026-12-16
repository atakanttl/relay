# relay

Small Go CLI + TUI to spawn and talk to persistent subagents across **Pi**, **Codex**, **Claude Code**, **Antigravity (`agy`)**, and **OpenCode** using your existing CLI logins.

Built mainly for switching/delegating across multiple subscriptions (especially from Pi) without throwing away context between follow-up turns. Supports **macOS and Linux**.

## How it works

- `relay spawn` starts a subagent and **keeps it alive**; `relay send` continues the same session instead of starting over; `relay kill` stops it.
- **Inside [Herdr](https://github.com/herdr-io/herdr) (`$HC_TERMINAL_ID` set):** runs live interactive terminals via `hc` (supports `--bg`, `wait --any|--all` scoped to the caller, and `attach` with `Ctrl+Q` detach). Reads final replies and token usage from JSONL transcripts for `pi`, `claude`, and `codex` (500-line trimmed screen fallback for `agy` and `opencode`).
- **Outside Herdr:** falls back to each CLI's native resumable session IDs (`pi --session-id`, `codex exec resume`, `claude --resume`, `agy --conversation`, `opencode --session`). `relay attach` resumes interactively (`Ctrl+D` to exit).
- Includes `skill/` (`skill/SKILL.md`) so coding agents only call `relay` when you ask for a *different* agent CLI than your current harness (or in Pi, which has no built-in subagents).

## Install

Requires Go 1.24+ (macOS/Linux) and whichever agent CLIs you want to use (`pi`, `codex`, `claude`, `agy`, `opencode`), already logged in.

```sh
git clone https://github.com/atakanttl/relay.git
cd relay
make install        # builds and installs ~/.local/bin/relay
make install-skill  # symlinks skill/ into detected agent skills dirs (make uninstall-skill to undo)
```

For `agy`, the skill is copied to `~/.gemini/config/skills/relay` instead of symlinked (agy refuses to read skills through links outside its config dir), so re-run `make install-skill` after updating the repo.

Or install just the binary with Go (clone or copy `skill/SKILL.md` manually if you also want the agent skill):
```sh
go install github.com/atakanttl/relay/cmd/relay@latest
```

Then sync your local model lists and pick defaults:
```sh
relay sync
relay
```

## Usage

```sh
relay                                                # TUI: models, per-model efforts, aliases, sessions
relay sync                                           # pull model/effort lists from installed CLIs
relay models [--all]                                 # show defaults, aliases, efforts
relay effort codex <model> high                      # set per-model effort

relay spawn pi -m opus --name rev "Review main.go"   # spawn & wait (stays alive)
relay spawn claude -m haiku -f brief.md - < task.txt # prepend file + read stdin
relay send rev "Check error handling too"            # follow up in same session
relay attach rev                                     # attach (hc: ctrl+q · headless: ctrl+d)
relay ls                                             # live status, stats, idle age
relay prune [--stale 2h]                             # remove exited (or idle) sessions + clean worktrees
relay kill rev                                       # stop session
```

Parallel work in Herdr (`hc` only):
```sh
relay spawn pi -m sonnet --bg --worktree --name a "Implement X"
relay spawn codex --bg --worktree --name b "Write tests for X"
relay wait --all
```

Race the same task across agents (each in its own worktree from the same base commit), then compare and pick:
```sh
relay race --agents claude:sonnet,codex:astra,pi:hydrogen --check "go test ./..." "Fix the flaky TestCacheExpiry"
relay race ls                                        # past races: winner, entries
relay race show r7f3 [entry]                         # scoreboard (check, time, tokens, diff) or one entry's detail
relay race diff r7f3 codex:astra                     # full diff vs base commit
relay race pick r7f3 codex:astra [--merge]           # keep winner's branch (optionally merge), discard the rest
relay race clean r7f3                                # kill all entries, remove race worktrees
```

Worktrees are created beside the repo as `<repo>-relay-<name>` on branch `relay/<name>` (requires at least one git commit). Clean worktrees are removed on `relay kill` / `relay prune`; dirty or committed ones are kept and printed.

`relay race` runs up to 6 `brand[:model]` entries concurrently and ranks them by check result, then diff size, then time. Checks run one at a time in each worktree. Sessions stay alive after the race so you can `relay send` follow-ups before `race pick`, which discards the losers; `--merge` (clean checkout of the original branch required) runs `git merge --no-ff`, otherwise the winner's `relay/<race>-<entry>` branch is kept.

Run a multi-wave parallel build from a `plan.json` (your calling agent acts as the lead — committing any shared contract types and writing `plan.json`, while plain Go runs parallel worktree waves, enforces disjoint file ownership, merges, tests, routes failures, and hands off across subscriptions on quota limits):
```sh
relay team plan.json --workers pi:hydrogen,codex:luna,opencode:glm [--parallel 3] [--fix-rounds 2]
relay team ls                                        # past runs: phase, waves, merged tasks
relay team status [id]                               # phase, task table, holds, tokens
relay team diff [id] [task]                          # integrated (or per-task) diff vs base
relay team resume [id]                               # continue after fixing a needs-you / Ctrl+C pause
relay team finish [id] [--merge]                     # clean up worktrees; --merge merges into base branch
relay team clean [id]                                # kill sessions, remove worktrees and branches
```

If a worker needs changes outside its owned paths it writes `RELAY_REQUESTS.md`; on blocking requests or exhausted fix rounds, `relay team` pauses in `needs-you` with the integration worktree path so the calling agent can fix/commit there and run `relay team resume [id]`.

## Permissions & Safety

- Subagents start with edit/tool approvals configured per CLI: `claude --permission-mode acceptEdits`, `codex --approve-for-me`, `agy --mode accept-edits`, and `opencode --auto` (which approves non-denied permissions broadly; set `RELAY_OPENCODE_AUTO=0` to disable `--auto`). Only run `relay` on repositories you trust.
- Automatic workspace trust prompts and the optional `trust-path` hook on `hc` are disabled by default; set `RELAY_AUTO_TRUST=1` or `RELAY_TRUST_PATH=1` to opt in.
- Recursion guard: `RELAY_DEPTH` limits nested spawns to `2` by default (override with `RELAY_MAX_DEPTH`).

## Files

- Config: `~/.config/relay/config.json` (respects `XDG_CONFIG_HOME`)
- State & locks: `~/.local/state/relay/sessions.json` (respects `XDG_STATE_HOME`, `0700`/`0600`)
- Race records: `~/.local/state/relay/races/` (scoreboards, check logs; never pruned automatically)
- Team runs: `~/.local/state/relay/teams/` (specs, plans, event logs; never pruned automatically)
- Private Pi transcripts: `~/.local/state/relay/transcripts/` (cleaned up on `kill`/`prune`)

## License

MIT
