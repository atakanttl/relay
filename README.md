# relay

On-demand, persistent cross-agent subagent runner + Bubble Tea TUI.

`relay` lets any coding agent (or human) spawn, steer, inspect, attach to, and clean up persistent subagents across **Pi**, **Codex**, **Claude Code**, **Antigravity (`agy`)**, and **OpenCode Go** — using your existing CLI logins and subscriptions, without rigid agent role frameworks.

## Why relay?

- **Use the right model for the job across vendors:** Stay in your primary harness (Pi, Claude Code, Codex, Antigravity) and delegate on demand to another vendor's CLI/model without managing API keys or copy-pasting between terminals.
- **Keep-alive steering (minimal context burn):** `relay spawn` keeps the subagent alive so `relay send` continues the same conversation instead of killing and respawning a cold context window on follow-ups.
- **Dual backend (automatic):**
  - **Herdr (`hc`)** when `$HC_TERMINAL_ID` is set: live interactive terminals you can fan out in parallel (`--bg`, `relay wait --any|--all`) and attach to (`relay attach <name>`, `Ctrl+Q` to detach on any keyboard layout). Reads full untruncated replies + exact usage from structured JSONL transcripts for `pi` and `claude` (500-line trimmed screen fallback for others).
  - **Headless fallback** outside Herdr (Antigravity Desktop, iTerm2, Ghostty, SSH): uses each CLI's native resumable session IDs (`pi --session-id`, `codex exec resume`, `claude --resume`, `agy --conversation`, `opencode --session`). `relay attach` resumes the session interactively in its working directory.
- **Per-model effort levels & live sync:** `relay sync` pulls available models and per-model supported reasoning/thinking efforts from installed CLIs and local caches; configure defaults and per-model efforts in the Bubble Tea TUI (`relay`) or CLI (`relay effort`).
- **Optional git worktree isolation (`--worktree`):** Spawns a subagent in its own worktree (`relay/<name>`); `relay kill` removes clean worktrees automatically and preserves dirty or committed ones with branch & path printed.
- **Concurrency & safety:** `flock`-locked atomic state store, `RELAY_DEPTH` recursion guard (default max `2`, override with `RELAY_MAX_DEPTH`), and `relay prune --stale <duration>` to clean up forgotten idle sessions.

## Prerequisites

- Go 1.22+ (for building from source / `go install`)
- One or more supported agent CLIs installed and logged in: `pi`, `codex`, `claude`, `agy`, `opencode`
- Optional: [Herdr](https://github.com/herdr-io/herdr) (`hc`) for live parallel terminals and `hc attach`

## Install

### Option 1: `go install`
```sh
go install github.com/atakanttl/relay/cmd/relay@latest
```

### Option 2: From source
```sh
git clone https://github.com/atakanttl/relay.git
cd relay
make install        # installs ~/.local/bin/relay
make install-skill  # symlinks skill/SKILL.md into Pi, Claude Code, Codex, Antigravity, OpenCode
```

First-time setup:
```sh
relay sync          # discover models & effort levels from your installed CLIs
relay               # open the Bubble Tea TUI to pick defaults, efforts, and aliases
```

## Skill (`skill/SKILL.md`)

`skill/SKILL.md` teaches your coding agents when and how to invoke `relay`:
- **Native-first routing:** If you're in Claude Code, Codex, or Antigravity and ask for a subagent *without* naming a different brand, the harness uses its native subagents. `relay` is used when you explicitly name a different brand (or when running in Pi, which has no built-in subagents).
- **Keep-alive lifecycle:** Agents spawn once, inspect, steer with `relay send`, and only kill when done or asked.

## Quick Usage

```sh
relay                                                   # open Bubble Tea TUI
relay sync                                              # sync models & efforts from installed CLIs
relay models [--all]                                    # show active defaults, aliases, and efforts
relay effort codex gpt-6.3-astra high                   # set per-model effort

relay spawn pi -m opus --name rev "Review main.go"      # spawn & wait (stays alive)
relay spawn claude -m haiku -f brief.md - < task.txt    # prepend context file + read stdin
relay send rev "Focus on error handling"                # steer same session
relay attach rev                                        # attach (hc: ctrl+q detach · headless: ctrl+d exit)
relay ls                                                # live status, stats, idle age, worktrees
relay prune --stale 2h                                  # clean up exited + idle sessions
relay kill rev                                          # stop session (& clean up clean worktree)
```

### Parallel fan-out (Herdr `hc` backend)
```sh
relay spawn pi -m hydrogen --bg --worktree --name api "Implement /health endpoint"
relay spawn codex -m sol --bg --worktree --name tests "Add unit tests for router"
relay wait --any
relay wait --all
```

> **Note:** `--bg`, `relay wait --any`, and `relay wait --all` require the Herdr (`hc`) backend (headless spawns run synchronously). `relay attach <name>` works on **both**: live PTY attach (`Ctrl+Q` to detach) on `hc`, and interactive CLI session resume on `headless`.

## TUI Shortcuts

- **Tab 1 (`Models & Aliases`):** `↑/↓` move · `←/→` switch pane · `enter` set brand default · `e` cycle per-model effort · `m` add model · `a` add alias · `d` delete · `s` sync models · `tab` switch to Sessions
- **Tab 2 (`Sessions`):** `↑/↓` select · `a` attach/resume · `x` kill selected · `p` prune exited · `K` kill all · `r` refresh · `tab` switch to Models

## Configuration & State

- Config: `~/.config/relay/config.json`
- Session state & lock: `~/.local/state/relay/sessions.json` (`sessions.lock`)
- Structured Pi transcripts (auto-cleaned on kill): `~/.local/state/relay/transcripts/`

## License

MIT
