# relay

Small Go CLI + TUI to spawn and talk to persistent subagents across **Pi**, **Codex**, **Claude Code**, **Antigravity (`agy`)**, and **OpenCode** using your existing CLI logins.

Built mainly for switching/delegating across multiple subscriptions (especially from Pi) without throwing away context between follow-up turns.

## How it works

- `relay spawn` starts a subagent and **keeps it alive**; `relay send` continues the same session instead of starting over; `relay kill` stops it.
- **Inside [Herdr](https://github.com/herdr-io/herdr) (`$HC_TERMINAL_ID` set):** runs live interactive terminals via `hc` (supports `--bg`, `wait --any|--all`, and `attach` with `Ctrl+Q` detach).
- **Outside Herdr:** falls back to each CLI's native resumable session IDs (`pi --session-id`, `codex exec resume`, `claude --resume`, `agy --conversation`, `opencode --session`). `relay attach` resumes interactively (`Ctrl+D` to exit).
- Includes `skill/SKILL.md` so coding agents only call `relay` when you ask for a *different* agent CLI than your current harness (or in Pi, which has no built-in subagents).

## Install

Requires Go and whichever agent CLIs you want to use (`pi`, `codex`, `claude`, `agy`, `opencode`), already logged in.

```sh
git clone https://github.com/atakanttl/relay.git
cd relay
make install        # builds and installs ~/.local/bin/relay
make install-skill  # symlinks skill/SKILL.md into your agent skill dirs
```

Or with Go:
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
relay effort codex gpt-6.3-astra high                # set per-model effort

relay spawn pi -m opus --name rev "Review main.go"   # spawn & wait (stays alive)
relay spawn claude -m haiku -f brief.md - < task.txt # prepend file + read stdin
relay send rev "Check error handling too"            # follow up in same session
relay attach rev                                     # attach (hc: ctrl+q · headless: ctrl+d)
relay ls                                             # live status, stats, idle age
relay prune [--stale 2h]                             # remove exited (or idle) sessions
relay kill rev                                       # stop session
```

Parallel work in Herdr (`hc` only):
```sh
relay spawn pi -m hydrogen --bg --worktree --name a "Implement X"
relay spawn codex -m sol --bg --worktree --name b "Write tests for X"
relay wait --all
```
Clean `--worktree` checkouts are removed on `relay kill`; dirty or committed ones are kept and printed.

## Files

- Config: `~/.config/relay/config.json`
- State: `~/.local/state/relay/sessions.json`

## License

MIT
