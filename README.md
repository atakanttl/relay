# relay

On-demand, persistent cross-agent subagent runner + Bubble Tea TUI.

`relay` lets any coding agent (or human) spawn, steer, inspect, attach to, and clean up persistent subagents across **Pi**, **Codex**, **Claude Code**, **Antigravity (`agy`)**, and **OpenCode Go** using your existing CLI logins and subscriptions.

## Features

- **Keep-alive sessions:** `relay spawn` keeps the subagent alive so `relay send` continues the same conversation instead of burning context by respawning.
- **Dual backend (automatic):**
  - **Herdr (`hc`)** when `$HC_TERMINAL_ID` is set: live interactive terminals you can watch and attach to (`relay attach <name>`, detach with `Ctrl+Q` on any keyboard layout). Reads full untruncated replies + exact usage from structured JSONL transcripts for `pi` and `claude` (500-line trimmed screen fallback for others).
  - **Headless fallback** outside Herdr (e.g. Antigravity Desktop, standard terminals): uses each CLI's native resumable session IDs (`pi --session-id`, `codex exec resume`, `claude --resume`, `agy --conversation`, `opencode --session`).
- **Per-model effort levels & live sync:** `relay sync` discovers models and per-model supported reasoning/thinking efforts from installed CLIs/caches; `relay effort` or the TUI sets them per model.
- **Optional git worktree isolation (`--worktree`):** Spawns a subagent in its own worktree (`relay/<name>`); `relay kill` removes clean worktrees automatically and preserves dirty/committed ones with branch & path printed.
- **Concurrency & safety:** `flock`-locked atomic state store, `RELAY_DEPTH` recursion guard (default max `2`, override with `RELAY_MAX_DEPTH`), and `relay prune --stale <duration>` to clean up forgotten idle sessions.

## Install

```sh
make install   # builds and installs ~/.local/bin/relay
```

## Quick Usage

```sh
relay                                                   # open Bubble Tea TUI
relay sync                                              # sync models & efforts from installed CLIs
relay models [--all]                                    # show active defaults, aliases, and efforts
relay effort codex gpt-6.3-astra high                   # set per-model effort

relay spawn pi -m opus --name rev "Review main.go"      # spawn & wait (stays alive)
relay spawn claude -m haiku -f brief.md - < task.txt    # prepend context file + read stdin
relay send rev "Focus on error handling"                # steer same session
relay attach rev                                        # attach interactively (Ctrl+Q to detach)
relay ls                                                # live status, stats, idle age, worktrees
relay prune --stale 2h                                  # clean up exited + idle sessions
relay kill rev                                          # stop session (& clean up clean worktree)
```

> **Note:** `--bg`, `relay wait --any`, and `relay wait --all` require the Herdr (`hc`) backend (headless spawns run synchronously). `relay attach <name>` works on **both**: live PTY attach (`Ctrl+Q` to detach) on `hc`, and interactive CLI session resume on `headless`.
