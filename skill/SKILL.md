---
name: relay
description: Spawn and converse with on-demand persistent coding subagents across Pi (any configured model/provider), Codex, Claude Code, Antigravity/Gemini, and OpenCode via the `relay` CLI. Use whenever the user asks to spawn, call, or delegate to a different coding agent CLI than the current harness (e.g. "spawn an opencode / claude / codex / gemini / pi subagent"), OR when running in Pi (which has no built-in subagents) and the user asks to spawn a subagent or switch models. If running in a harness with native subagents (Claude Code, Codex, Antigravity) and the user does NOT name a different agent CLI, DO NOT use this skill — use native subagents instead.
---

# Relay — On-Demand Cross-Agent Subagents

`relay` spawns persistent subagents across **Pi** (`pi` — any provider/model configured in Pi), **Codex** (`codex`), **Claude Code** (`claude`), **Antigravity/Gemini** (`agy`), and **OpenCode** (`opencode`). It automatically uses Herdr (`hc`) when inside Herdr and falls back to resumable headless CLI sessions outside Herdr (e.g. Antigravity Desktop).

## 1. Routing Rule (Strict)
- **Same agent / no agent specified (in Claude Code, Codex, Antigravity):** Do **NOT** use `relay`. Continue with your harness's native subagent process.
- **In Pi (no native subagents):** Use `relay spawn pi -m <alias|provider/model>` when the user wants a subagent on another model without switching CLIs, or `relay spawn <agent>` if they ask for another agent CLI explicitly.
- **Different agent explicitly named:** ALWAYS use the `relay` CLI via your shell/bash tool (`relay spawn <agent> ...`). You DO have access to Codex, Claude Code, OpenCode, Antigravity/Gemini, and Pi through `relay`.

## 2. Lifecycle: Keep Alive Until Done
Never kill-and-respawn on a bad answer, and **do NOT auto-kill a subagent immediately after spawning it** unless the user explicitly asked you to kill it (or you have fully verified a multi-step coding task). Always tell the user the live session handle name so it isn't forgotten:

1. **Spawn** (stays alive after returning):
   ```sh
   relay spawn <agent> [-m <alias|model>] [--name <handle>] [--cwd <dir>] [--worktree] [-f <context-file>] [--bg] "<task>"
   ```
   - Agents: `pi`, `codex`, `claude`, `agy` (or `gemini`), `opencode`.
   - Put flags (`-m`, `--effort`, `--name`, `--cwd`, `--worktree`, `-f`, `--bg`) before the prompt (or use `--` before prompts starting with `-`).
   - Subagents run with edit/tool approval flags (`claude acceptEdits`, `codex --approve-for-me`, `agy accept-edits`, `opencode --auto` unless `RELAY_OPENCODE_AUTO=0`); only spawn them on trusted repositories.
   - For long/multi-line prompts, pass `-` (or pipe stdin) to avoid shell quoting issues, or `-f <file>` to prepend a brief/context file.
   - Pass `--worktree` when spawning parallel subagents that edit code in the same git repo (creates `<repo>-relay-<name>`, requires ≥1 git commit).
   - **Herdr (`hc`) only:** Use `--bg` to launch multiple subagents in parallel, then `relay wait --any` or `relay wait --all` (scoped to this terminal's children). Outside Herdr (headless backend), `spawn` runs synchronously.
2. **Inspect** the returned output (or `relay read <handle>`).
3. **Steer / fix in-place** if anything is wrong or incomplete:
   ```sh
   relay send <handle> "<concise correction or follow-up>"
   ```
4. **Kill** ONLY when the user asks you to stop it, or once a multi-step task is completely verified:
   ```sh
   relay kill <handle>
   ```
   (Clean worktrees are removed automatically; dirty/committed worktrees are kept and their branch/path is printed.)

## 3. Useful Commands
- `relay models [--all]` — show active defaults, efforts, and aliases (`--all` lists every synced model).
- `relay effort <agent> <model|alias> <level|none>` — set or clear per-model effort.
- `relay sync` — fetch the latest model lists from installed CLIs/caches.
- `relay ls` — list sessions with live `alive`/`exited` status, duration, idle age, tokens/cost, and worktree branch.
- `relay prune [--stale 2h]` — clean up exited sessions (and optionally kill/prune forgotten sessions idle longer than `--stale`).
- `relay read <handle> [--raw]` — read latest output.
- `relay attach <handle>` — attach interactively (`hc`: `Ctrl+Q` to detach; `headless`: `Ctrl+D` to exit).
- `relay wait <handle> | --any | --all` — wait for `--bg` session(s) to finish (Herdr `hc` only). Blocks until done unless `-t <sec>` is given; exit code `124` means timed out but still running (just wait again). `--any` first returns children that already finished but haven't been returned yet; it prints `No running child sessions to wait for.` once none are left.
- `relay race --agents <brand[:model],...> [--check "<cmd>"] [--check-timeout <dur>] [--timeout <dur>] [--effort <level>] "<task>"` — run the same task on up to 6 agents in parallel worktrees from the same base commit, then print a scoreboard (check result, time, tokens, diff). Only when the user asks to compare/race agents. Sessions stay alive afterwards. Follow up with `relay race ls` (history), `relay race show <id> [entry]`, `relay race diff <id> <entry>`, `relay race pick <id> <entry> [--merge]` (keeps winner's branch, discards losers; `--merge` needs a clean checkout), and `relay race clean <id>` (kills all entries, removes worktrees). Ask the user before `pick`/`clean`.
- `relay team <plan.json> --workers <brand[:model],...> [--parallel N] [--fix-rounds N] [--check "<cmd>"]` — run a multi-wave parallel build from a `plan.json` you write (commit any shared contract types first). Use for 4+ tasks or multi-wave builds (use `relay spawn` for 1–3 ad-hoc tasks). Relay runs parallel worktree workers, enforces disjoint `owns` globs, merges waves, runs checks, routes fix rounds, and hands worktrees across subscriptions on quota limits — with zero extra Lead spawns. On blocking `RELAY_REQUESTS.md` or exhausted fix rounds it pauses in `needs-you` with the integration worktree path; fix there and run `relay team resume [id]`, then `relay team finish [id] --merge` when done (`ls`, `status`, `diff`, `clean` also available). Minimal `plan.json` schema:
  ```json
  { "summary": "...", "parallel": 3, "check": "go test ./...", "frozen": ["go.mod", "internal/shared/**"],
    "tasks": [{ "id": "api", "title": "API", "description": "...", "owns": ["internal/api/**"], "reads": ["internal/shared/**"], "depends_on": [], "check": "go test ./internal/api/...", "model": "pi:hydrogen" }] }
  ```
  (`frozen`, `parallel`, `check`, `reads`, `depends_on`, `model` are optional; `id` ≤ 20 chars `[a-z0-9_-]`; `owns` globs must be pairwise disjoint and disjoint from `frozen`.)
- `relay kill <handle>... | --all` — terminate active session(s).
- `relay` (interactive) — Bubble Tea TUI to configure models/efforts/aliases, attach to live sessions (`a`), prune (`p`), or kill (`x`).
