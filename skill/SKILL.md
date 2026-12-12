---
name: relay
description: Spawn and converse with on-demand persistent coding subagents across Pi (any configured model/provider), Codex, Claude Code, Antigravity/Gemini, and OpenCode Go via the `relay` CLI. Use whenever the user asks to spawn, call, or delegate to a different agent brand than the current harness (e.g. "spawn an opencode / claude / codex / gemini / pi subagent"), OR when running in Pi (which has no built-in subagents) and the user asks to spawn a subagent or switch models. If running in a harness with native subagents (Claude Code, Codex, Antigravity) and the user does NOT name a different brand, DO NOT use this skill — use native subagents instead.
---

# Relay — On-Demand Cross-Agent Subagents

`relay` spawns persistent subagents across **Pi** (`pi` — any provider/model configured in Pi), **Codex** (`codex`), **Claude Code** (`claude`), **Antigravity/Gemini** (`agy`), and **OpenCode Go** (`opencode`). It automatically uses Herdr (`hc`) when inside Herdr and falls back to resumable headless CLI sessions outside Herdr (e.g. Antigravity Desktop).

## 1. Routing Rule (Strict)
- **Same brand / no brand specified (in Claude Code, Codex, Antigravity):** Do **NOT** use `relay`. Continue with your harness's native subagent process.
- **In Pi (no native subagents):** Use `relay spawn pi -m <alias|provider/model>` when the user wants a subagent on another model without switching CLIs, or `relay spawn <brand>` if they ask for another brand's CLI explicitly.
- **Different brand explicitly named:** ALWAYS use the `relay` CLI via your shell/bash tool (`relay spawn <brand> ...`). You DO have access to Codex, Claude Code, OpenCode Go, Antigravity/Gemini, and Pi through `relay`.

## 2. Lifecycle: Keep Alive Until Done
Never kill-and-respawn on a bad answer, and **do NOT auto-kill a subagent immediately after spawning it** unless the user explicitly asked you to kill it (or you have fully verified a multi-step coding task). Always tell the user the live session handle name so it isn't forgotten:

1. **Spawn** (stays alive after returning):
   ```sh
   relay spawn <brand> [-m <alias|model>] [--name <handle>] [--cwd <dir>] [--worktree] [-f <context-file>] [--bg] "<task>"
   ```
   - Brands: `pi`, `codex`, `claude`, `agy` (or `gemini`), `opencode`.
   - For long/multi-line prompts, pass `-` (or pipe stdin) to avoid shell quoting issues, or `-f <file>` to prepend a brief/context file.
   - Pass `--worktree` when spawning parallel subagents that edit code in the same git repo (requires at least one git commit).
   - **Herdr (`hc`) only:** Use `--bg` to launch multiple subagents in parallel, then `relay wait --any` or `relay wait --all`. Outside Herdr (headless backend), `spawn` runs synchronously.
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
- `relay effort <brand> <model|alias> <level|none>` — set or clear per-model effort.
- `relay sync` — fetch the latest model lists from installed CLIs/caches.
- `relay ls` — list sessions with live `alive`/`exited` status, duration, idle age, tokens/cost, and worktree branch.
- `relay prune [--stale 2h]` — clean up exited sessions (and optionally kill/prune forgotten sessions idle longer than `--stale`).
- `relay read <handle> [--raw]` — read latest output.
- `relay wait <handle> | --any | --all` — wait for `--bg` session(s) to finish and return trimmed replies.
- `relay kill <handle>... | --all` — terminate active session(s).
- `relay` (interactive) — Bubble Tea TUI to configure models/efforts/aliases, attach to live sessions (`a`), prune (`p`), or kill (`x`).
