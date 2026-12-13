package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
	modelsync "github.com/atakanttl/relay/internal/sync"
	"github.com/atakanttl/relay/internal/tui"
)

const maxPromptBytes = 10 * 1024 * 1024 // 10 MiB safety cap

// exitStillRunning is the exit code when a wait/turn timed out but the agent is still running.
const exitStillRunning = 124

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "relay: %v\n", err)
		if errors.Is(err, backend.ErrStillRunning) {
			os.Exit(exitStillRunning)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		return tui.Run(cfg)
	}

	// Commands that do NOT require config.json to be valid (recovery commands always work!).
	switch args[0] {
	case "help", "-h", "--help":
		printHelp()
		return nil
	case "read":
		return cmdRead(args[1:])
	case "ls", "list":
		return cmdList(args[1:])
	case "prune":
		return cmdPrune(args[1:])
	case "kill", "rm":
		return cmdKill(args[1:])
	case "kill-all", "killall":
		return cmdKillAll(args[1:])
	case "race":
		return cmdRace(args[1:])
	case "team":
		// Loads config itself, only for the subcommands that need it, so
		// ls/status/clean keep working with a broken config.json.
		return cmdTeam(args[1:])
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	switch args[0] {
	case "tui":
		return tui.Run(cfg)
	case "spawn":
		return cmdSpawn(cfg, args[1:])
	case "send":
		return cmdSend(cfg, args[1:])
	case "wait":
		return cmdWait(cfg, args[1:])
	case "attach":
		return cmdAttach(cfg, args[1:])
	case "models":
		return cmdModels(cfg, args[1:])
	case "effort":
		return cmdEffort(cfg, args[1:])
	case "sync":
		return cmdSync(cfg, args[1:])
	case "config":
		return cmdConfig(cfg, args[1:])
	default:
		printHelp()
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func isStdinTTY() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return true
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("input exceeds maximum allowed size of %d MiB", limit/(1024*1024))
	}
	return data, nil
}

func prependContextFile(prompt, path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return prompt, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read --context-file %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	data, err := readLimited(f, maxPromptBytes)
	if err != nil {
		return "", fmt.Errorf("read --context-file %s: %w", path, err)
	}
	ctxText := strings.TrimSpace(string(data))
	if ctxText == "" {
		return prompt, nil
	}
	return fmt.Sprintf("<context file=%q>\n%s\n</context>\n\n%s", path, ctxText, prompt), nil
}

func resolvePrompt(args []string, useStdin bool, stdin io.Reader, isTTY func() bool) (string, error) {
	if useStdin && len(args) > 0 && !(len(args) == 1 && args[0] == "-") {
		return "", fmt.Errorf("cannot combine --stdin with positional prompt arguments")
	}
	readFromStdin := useStdin || (len(args) == 1 && args[0] == "-") || (len(args) == 0 && !isTTY())
	var raw string
	if readFromStdin {
		data, err := readLimited(stdin, maxPromptBytes)
		if err != nil {
			return "", fmt.Errorf("read prompt from stdin: %w", err)
		}
		raw = string(data)
	} else {
		raw = strings.Join(args, " ")
	}
	prompt := strings.TrimSpace(raw)
	if prompt == "" {
		return "", fmt.Errorf("prompt is empty (provide prompt text, `-`, or pipe via stdin)")
	}
	return prompt, nil
}

// reorderFlags hoists known flags before positional arguments, rejects unknown flag-like
// tokens before "--" (so misspelled flags like `--worktre` never silently become prompt text),
// and consumes the first "--" separator cleanly.
func reorderFlags(args []string, valueFlags, boolFlags map[string]bool) ([]string, error) {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			name := strings.TrimLeft(a, "-")
			hasEq := strings.Contains(name, "=")
			if hasEq {
				name = name[:strings.IndexByte(name, '=')]
			}
			if valueFlags[name] {
				flags = append(flags, a)
				if !hasEq {
					if i+1 >= len(args) {
						return nil, fmt.Errorf("flag %s requires a value", a)
					}
					i++
					flags = append(flags, args[i])
				}
				continue
			}
			if boolFlags[name] {
				flags = append(flags, a)
				continue
			}
			return nil, fmt.Errorf("unknown flag %q (use `--` before prompt text starting with '-')", a)
		}
		positional = append(positional, a)
	}
	if len(positional) > 0 {
		// Insert "--" before positional args so flag.FlagSet never tries to re-parse prompt tokens starting with "-".
		out := make([]string, 0, len(flags)+1+len(positional))
		out = append(out, flags...)
		out = append(out, "--")
		out = append(out, positional...)
		return out, nil
	}
	return flags, nil
}

func cmdSpawn(cfg *config.Config, args []string) error {
	reordered, err := reorderFlags(args,
		map[string]bool{"m": true, "model": true, "e": true, "effort": true, "n": true, "name": true, "C": true, "cwd": true, "b": true, "backend": true, "f": true, "context-file": true, "t": true, "timeout": true},
		map[string]bool{"bg": true, "worktree": true, "stdin": true, "json": true, "h": true, "help": true},
	)
	if err != nil {
		return err
	}

	fs := flag.NewFlagSet("spawn", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	modelFlag := fs.String("model", "", "Model ID or alias")
	fs.StringVar(modelFlag, "m", "", "Model ID or alias")
	effortFlag := fs.String("effort", "", "Reasoning/thinking effort level")
	fs.StringVar(effortFlag, "e", "", "Reasoning/thinking effort level")
	nameFlag := fs.String("name", "", "Custom session name")
	fs.StringVar(nameFlag, "n", "", "Custom session name")
	cwdFlag := fs.String("cwd", "", "Working directory")
	fs.StringVar(cwdFlag, "C", "", "Working directory")
	backendFlag := fs.String("backend", "auto", "Backend: auto, hc, or headless")
	fs.StringVar(backendFlag, "b", "auto", "Backend: auto, hc, or headless")
	bgFlag := fs.Bool("bg", false, "Run in background without waiting for first turn (hc only)")
	worktreeFlag := fs.Bool("worktree", false, "Create an isolated git worktree for this session")
	contextFileFlag := fs.String("context-file", "", "Prepend a context/brief file to the prompt")
	fs.StringVar(contextFileFlag, "f", "", "Prepend a context/brief file to the prompt")
	timeoutFlag := fs.Int("timeout", 0, "Timeout in seconds")
	fs.IntVar(timeoutFlag, "t", 0, "Timeout in seconds")
	stdinFlag := fs.Bool("stdin", false, "Read prompt from stdin")
	jsonFlag := fs.Bool("json", false, "Output JSON")

	if err := fs.Parse(reordered); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: relay spawn <agent> [flags] [prompt...]")
	}
	brandArg := rest[0]
	rest = rest[1:]

	brand, err := config.NormalizeBrand(brandArg)
	if err != nil {
		return err
	}
	model, err := cfg.ResolveModel(brand, *modelFlag)
	if err != nil {
		return err
	}
	prompt, err := resolvePrompt(rest, *stdinFlag, os.Stdin, isStdinTTY)
	if err != nil {
		return err
	}
	prompt, err = prependContextFile(prompt, *contextFileFlag)
	if err != nil {
		return err
	}

	res, err := backend.Spawn(cfg, backend.SpawnOpts{
		Brand:    brand,
		Model:    model,
		Effort:   *effortFlag,
		Name:     *nameFlag,
		CWD:      *cwdFlag,
		Prompt:   prompt,
		Backend:  *backendFlag,
		BG:       *bgFlag,
		Worktree: *worktreeFlag,
		Timeout:  *timeoutFlag,
	})
	if err != nil {
		if res != nil && res.Session != nil {
			fmt.Fprintf(os.Stderr, "relay: session handle %q was created (inspect with `relay ls` / `relay read %s` or clean up with `relay kill %s`)\n", res.Session.Name, res.Session.Name, res.Session.Name)
		}
		return err
	}

	if *jsonFlag {
		return printJSON(res)
	}
	printTurnResult(res)
	if st, stErr := state.Load(); stErr == nil {
		otherAlive := 0
		for _, s := range st.Sessions {
			if s.Name != res.Session.Name && s.Status != "exited" {
				otherAlive++
			}
		}
		if otherAlive >= 3 {
			fmt.Fprintf(os.Stderr, "relay: note: %d other session(s) still alive — run `relay ls` or `relay prune --stale 1h`\n", otherAlive)
		}
	}
	return nil
}

func cmdSend(cfg *config.Config, args []string) error {
	reordered, err := reorderFlags(args,
		map[string]bool{"f": true, "context-file": true, "t": true, "timeout": true},
		map[string]bool{"bg": true, "stdin": true, "json": true, "h": true, "help": true},
	)
	if err != nil {
		return err
	}

	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	bgFlag := fs.Bool("bg", false, "Send without waiting for reply (hc only)")
	contextFileFlag := fs.String("context-file", "", "Prepend a context/brief file to the prompt")
	fs.StringVar(contextFileFlag, "f", "", "Prepend a context/brief file to the prompt")
	timeoutFlag := fs.Int("timeout", 0, "Timeout in seconds")
	fs.IntVar(timeoutFlag, "t", 0, "Timeout in seconds")
	stdinFlag := fs.Bool("stdin", false, "Read prompt from stdin")
	jsonFlag := fs.Bool("json", false, "Output JSON")

	if err := fs.Parse(reordered); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: relay send <name> [flags] [prompt...]")
	}
	name := rest[0]
	rest = rest[1:]

	prompt, err := resolvePrompt(rest, *stdinFlag, os.Stdin, isStdinTTY)
	if err != nil {
		return err
	}
	prompt, err = prependContextFile(prompt, *contextFileFlag)
	if err != nil {
		return err
	}

	res, err := backend.Send(cfg, backend.SendOpts{
		Name:    name,
		Prompt:  prompt,
		BG:      *bgFlag,
		Timeout: *timeoutFlag,
	})
	if err != nil {
		return err
	}

	if *jsonFlag {
		return printJSON(res)
	}
	printTurnResult(res)
	return nil
}

func cmdWait(cfg *config.Config, args []string) error {
	reordered, err := reorderFlags(args,
		map[string]bool{"t": true, "timeout": true},
		map[string]bool{"all": true, "any": true, "json": true, "h": true, "help": true},
	)
	if err != nil {
		return err
	}

	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	allFlag := fs.Bool("all", false, "Wait for all active hc sessions spawned by this terminal")
	anyFlag := fs.Bool("any", false, "Wait for the next active hc session spawned by this terminal")
	timeoutFlag := fs.Int("timeout", 0, "Timeout in seconds")
	fs.IntVar(timeoutFlag, "t", 0, "Timeout in seconds")
	jsonFlag := fs.Bool("json", false, "Output JSON")

	if err := fs.Parse(reordered); err != nil {
		return err
	}
	rest := fs.Args()
	if *allFlag && *anyFlag {
		return fmt.Errorf("cannot specify both --all and --any")
	}
	if (*allFlag || *anyFlag) && len(rest) > 0 {
		return fmt.Errorf("cannot combine --all/--any with session name %q", rest[0])
	}

	if *allFlag {
		results, err := backend.WaitAll(cfg, *timeoutFlag)
		if *jsonFlag {
			if jerr := printJSON(results); jerr != nil {
				return jerr
			}
			return err
		}
		if len(results) == 0 && err == nil {
			fmt.Println("No active sessions to wait for.")
			return nil
		}
		for i, r := range results {
			if i > 0 {
				fmt.Println()
			}
			printTurnResult(r)
		}
		return err
	}

	if *anyFlag {
		results, err := backend.WaitAny(cfg, *timeoutFlag)
		if *jsonFlag {
			if jerr := printJSON(results); jerr != nil {
				return jerr
			}
			return err
		}
		if len(results) == 0 && err == nil {
			fmt.Println("No running child sessions to wait for.")
			return nil
		}
		for i, r := range results {
			if i > 0 {
				fmt.Println()
			}
			printTurnResult(r)
		}
		return err
	}

	if len(rest) != 1 {
		return fmt.Errorf("usage: relay wait [flags] <name> | --all | --any")
	}
	out, sess, err := backend.Wait(cfg, rest[0], *timeoutFlag)
	if err != nil {
		return err
	}
	res := &backend.TurnResult{
		Session: sess,
		Output:  out,
	}
	if *jsonFlag {
		return printJSON(res)
	}
	printTurnResult(res)
	return nil
}

func cmdRead(args []string) error {
	reordered, err := reorderFlags(args,
		map[string]bool{"n": true, "lines": true},
		map[string]bool{"raw": true, "json": true, "h": true, "help": true},
	)
	if err != nil {
		return err
	}

	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	linesFlag := fs.Int("lines", 100, "Number of lines to read")
	fs.IntVar(linesFlag, "n", 100, "Number of lines to read")
	rawFlag := fs.Bool("raw", false, "Print raw terminal output without cleaning or header")
	jsonFlag := fs.Bool("json", false, "Output JSON")

	if err := fs.Parse(reordered); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) != 1 {
		return fmt.Errorf("usage: relay read <name> [flags]")
	}
	name := rest[0]

	if *rawFlag {
		sess, err := state.Get(name)
		if err != nil {
			return err
		}
		lines := *linesFlag
		if lines <= 0 {
			lines = 100
		}
		var out string
		if sess.Backend == "hc" && sess.TerminalID != "" {
			rawBytes, cmdErr := exec.Command("hc", "read", "--lines", strconv.Itoa(lines), sess.TerminalID).CombinedOutput()
			if cmdErr == nil {
				out = string(rawBytes)
			} else {
				out, sess, err = backend.Read(name, lines)
				if err != nil && out == "" {
					return err
				}
			}
		} else {
			out, sess, err = backend.Read(name, lines)
			if err != nil {
				return err
			}
		}
		if *jsonFlag {
			return printJSON(&backend.TurnResult{Session: sess, Output: out})
		}
		fmt.Print(out)
		if out != "" && !strings.HasSuffix(out, "\n") {
			fmt.Println()
		}
		return nil
	}

	out, sess, err := backend.Read(name, *linesFlag)
	if err != nil && out == "" {
		return err
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "relay: note: %v\n", err)
	}
	res := &backend.TurnResult{
		Session: sess,
		Output:  out,
	}
	if *jsonFlag {
		return printJSON(res)
	}
	printTurnResult(res)
	return nil
}

func cmdAttach(cfg *config.Config, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: relay attach <name>")
	}
	return backend.Attach(cfg, args[0])
}

func cmdList(args []string) error {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonFlag := fs.Bool("json", false, "Output JSON")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: relay ls [--json]")
	}

	sessions, err := backend.Reconcile()
	if err != nil {
		return err
	}
	if *jsonFlag {
		return printJSON(sessions)
	}
	if len(sessions) == 0 {
		fmt.Println("No sessions.")
		return nil
	}

	for _, s := range sessions {
		status := s.Status
		if status == "" {
			status = "-"
		}
		if s.Activity == "busy" || s.Activity == "starting" || s.Activity == "blocked" || s.Activity == "attached" {
			status = status + "/" + s.Activity
		}
		parts := []string{
			status,
			s.Brand + "/" + s.Model,
			s.Backend,
			fmt.Sprintf("turns:%d", s.Turns),
		}
		if stats := formatSessionStats(s); stats != "" {
			parts = append(parts, stats)
		}
		if idle := formatIdleAge(s); idle != "" {
			parts = append(parts, idle)
		}
		if s.WorktreeBranch != "" {
			parts = append(parts, "wt:"+s.WorktreeBranch)
		}
		fmt.Printf("%-14s [%s]\n", s.Name, strings.Join(parts, " | "))
	}
	return nil
}

func formatIdleAge(s *state.Session) string {
	if s == nil || s.Activity == "busy" || s.Activity == "starting" || s.Activity == "blocked" || s.Activity == "attached" {
		return ""
	}
	ref := s.LastTurnAt
	if ref.IsZero() {
		ref = s.CreatedAt
	}
	if ref.IsZero() {
		return ""
	}
	d := time.Since(ref)
	if d < time.Minute {
		return ""
	}
	if d < time.Hour {
		return fmt.Sprintf("idle:%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("idle:%dh", int(d.Hours()))
}

func cmdPrune(args []string) error {
	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	staleFlag := fs.String("stale", "", "Also kill and prune idle sessions older than this positive duration (e.g. 30m, 2h)")
	jsonFlag := fs.Bool("json", false, "Output JSON")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("`relay prune` is global and takes no session name arguments (use `relay kill %s` for a single session)", fs.Arg(0))
	}

	var maxIdle time.Duration
	if strings.TrimSpace(*staleFlag) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(*staleFlag))
		if err != nil || d <= 0 {
			return fmt.Errorf("invalid --stale duration %q (must be positive, e.g. 30m, 2h)", *staleFlag)
		}
		maxIdle = d
	}

	results, err := backend.PruneOlderThan(maxIdle)
	if *jsonFlag {
		if jerr := printJSON(map[string]any{"pruned": results}); jerr != nil {
			return jerr
		}
		return err
	}
	if len(results) == 0 && err == nil {
		if maxIdle > 0 {
			fmt.Printf("No exited or stale (>= %s) sessions to prune.\n", maxIdle)
		} else {
			fmt.Println("No exited sessions to prune.")
		}
		return nil
	}
	printKillResults(results)
	return err
}

func printKillResults(results []*backend.KillResult) {
	for _, info := range results {
		fmt.Printf("Killed %s\n", info.Name)
		if info.WorktreeRemoved {
			if info.WorktreeBranch != "" {
				fmt.Printf("  worktree removed (%s)\n", info.WorktreeBranch)
			} else {
				fmt.Println("  worktree removed")
			}
		} else if info.WorktreeKept {
			fmt.Printf("  worktree kept: branch %s at %s\n", info.WorktreeBranch, info.WorktreePath)
		}
		if info.Note != "" {
			fmt.Printf("  note: %s\n", info.Note)
		}
	}
}

func cmdKill(args []string) error {
	reordered, err := reorderFlags(args,
		nil,
		map[string]bool{"all": true, "json": true, "h": true, "help": true},
	)
	if err != nil {
		return err
	}

	fs := flag.NewFlagSet("kill", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	allFlag := fs.Bool("all", false, "Kill all active sessions across all projects")
	jsonFlag := fs.Bool("json", false, "Output JSON")

	if err := fs.Parse(reordered); err != nil {
		return err
	}
	rest := fs.Args()
	if *allFlag && len(rest) > 0 {
		return fmt.Errorf("cannot combine --all with session names (%s)", strings.Join(rest, ", "))
	}
	if *allFlag {
		results, kerr := backend.KillAll()
		if *jsonFlag {
			if jerr := printJSON(results); jerr != nil {
				return jerr
			}
			return kerr
		}
		if len(results) == 0 && kerr == nil {
			fmt.Println("No sessions to kill.")
			return nil
		}
		printKillResults(results)
		return kerr
	}

	if len(rest) < 1 {
		return fmt.Errorf("usage: relay kill [--all] <name>...")
	}

	var results []*backend.KillResult
	var errs []string
	for _, name := range rest {
		info, kerr := backend.KillWithInfo(name)
		if kerr != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", name, kerr))
			continue
		}
		results = append(results, info)
	}
	if *jsonFlag {
		if jerr := printJSON(results); jerr != nil {
			return jerr
		}
	} else {
		printKillResults(results)
	}
	if len(errs) > 0 {
		return fmt.Errorf("failed to kill: %s", strings.Join(errs, "; "))
	}
	return nil
}

func cmdKillAll(args []string) error {
	fs := flag.NewFlagSet("kill-all", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonFlag := fs.Bool("json", false, "Output JSON")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("`relay kill-all` takes no session name arguments (use `relay kill %s` for specific sessions)", fs.Arg(0))
	}
	results, kerr := backend.KillAll()
	if *jsonFlag {
		if jerr := printJSON(results); jerr != nil {
			return jerr
		}
		return kerr
	}
	if len(results) == 0 && kerr == nil {
		fmt.Println("No sessions to kill.")
		return nil
	}
	printKillResults(results)
	return kerr
}

func cmdModels(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	allFlag := fs.Bool("all", false, "Show every synced model (default: active defaults, efforts, and aliases only)")
	fs.BoolVar(allFlag, "a", false, "Show every synced model")
	jsonFlag := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: relay models [--all] [--json]")
	}
	if *jsonFlag {
		if *allFlag {
			return printJSON(cfg.Brands)
		}
		summary := map[string]any{}
		for _, k := range cfg.OrderedBrands() {
			b := cfg.Brands[k]
			summary[k] = map[string]any{
				"default":       b.Default,
				"effort":        cfg.ResolveEffort(k, b.Default, ""),
				"aliases":       b.Aliases,
				"model_efforts": b.ModelEfforts,
			}
		}
		return printJSON(summary)
	}
	for _, k := range cfg.OrderedBrands() {
		b := cfg.Brands[k]
		effort := ""
		if eff := cfg.ResolveEffort(k, b.Default, ""); eff != "" {
			effort = fmt.Sprintf(" [effort:%s]", eff)
		}
		fmt.Printf("%-10s %s%s\n", k, b.Default, effort)
		if len(b.Aliases) > 0 {
			akeys := make([]string, 0, len(b.Aliases))
			for a := range b.Aliases {
				akeys = append(akeys, a)
			}
			sort.Strings(akeys)
			pairs := make([]string, 0, len(akeys))
			for _, a := range akeys {
				pairs = append(pairs, fmt.Sprintf("%s→%s", a, b.Aliases[a]))
			}
			fmt.Printf("           aliases: %s\n", strings.Join(pairs, ", "))
		}
		if len(b.ModelEfforts) > 0 {
			var effPairs []string
			for mdl, eff := range b.ModelEfforts {
				effPairs = append(effPairs, mdl+"="+eff)
			}
			sort.Strings(effPairs)
			fmt.Printf("           efforts: %s\n", strings.Join(effPairs, ", "))
		}
		if *allFlag {
			for _, m := range b.Models {
				marker := "  "
				if m == b.Default {
					marker = "* "
				}
				eff := cfg.ResolveEffort(k, m, "")
				if eff != "" {
					fmt.Printf("           %s%s [effort:%s]\n", marker, m, eff)
				} else {
					fmt.Printf("           %s%s\n", marker, m)
				}
			}
		}
	}
	return nil
}

func cmdEffort(_ *config.Config, args []string) error {
	if len(args) != 3 {
		return fmt.Errorf("usage: relay effort <agent> <model|alias> <level|none>")
	}
	brand, err := config.NormalizeBrand(args[0])
	if err != nil {
		return err
	}

	var model, savedLevel string
	var cleared bool
	_, err = config.Update(func(live *config.Config) error {
		var rerr error
		model, rerr = live.ResolveModel(brand, args[1])
		if rerr != nil {
			return rerr
		}
		level := strings.ToLower(strings.TrimSpace(args[2]))
		switch level {
		case "none", "default", "clear":
			live.SetModelEffort(brand, model, "")
			cleared = true
			return nil
		}
		valid, verr := live.ValidateEffort(brand, model, level)
		if verr != nil {
			return verr
		}
		live.SetModelEffort(brand, model, valid)
		savedLevel = valid
		return nil
	})
	if err != nil {
		return err
	}
	if cleared {
		fmt.Printf("Cleared effort for %s/%s (using CLI default)\n", brand, model)
		return nil
	}
	fmt.Printf("Set %s/%s effort → %s\n", brand, model, savedLevel)
	return nil
}

func cmdSync(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonFlag := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: relay sync [--json]")
	}
	results, _, saveErr := modelsync.All(cfg)
	if *jsonFlag {
		if jerr := printJSON(results); jerr != nil {
			return jerr
		}
		return saveErr
	}
	succeeded := 0
	for _, r := range results {
		if r.Err != nil {
			fmt.Printf("%-10s skipped (%s): %v\n", r.Brand, r.Source, r.Err)
			continue
		}
		succeeded++
		fmt.Printf("%-10s synced %d models (+%d new) from %s\n", r.Brand, r.Count, r.Added, r.Source)
	}
	if saveErr != nil {
		return fmt.Errorf("save synced config: %w", saveErr)
	}
	if succeeded == 0 && len(results) > 0 {
		return fmt.Errorf("all model sync sources failed")
	}
	return nil
}

func cmdConfig(cfg *config.Config, args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("usage: relay config")
	}
	return printJSON(cfg)
}

func formatDurationMs(ms int64) string {
	if ms <= 0 {
		return ""
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if ms < 60000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
	}
	d := time.Duration(ms) * time.Millisecond
	return d.Round(time.Second).String()
}

func formatSessionStats(s *state.Session) string {
	if s == nil {
		return ""
	}
	var parts []string
	if s.LastDurationMs > 0 {
		dur := formatDurationMs(s.LastDurationMs)
		if s.TotalDurationMs > s.LastDurationMs {
			dur += "/" + formatDurationMs(s.TotalDurationMs)
		}
		parts = append(parts, dur)
	} else if s.TotalDurationMs > 0 {
		parts = append(parts, formatDurationMs(s.TotalDurationMs))
	}
	if s.InputTokens > 0 || s.OutputTokens > 0 {
		parts = append(parts, fmt.Sprintf("tok:%d/%d", s.InputTokens, s.OutputTokens))
	}
	if s.CostUSD > 0 {
		parts = append(parts, fmt.Sprintf("$%.3f", s.CostUSD))
	}
	return strings.Join(parts, " ")
}

func printTurnResult(res *backend.TurnResult) {
	if res == nil {
		return
	}
	if res.Session != nil {
		s := res.Session
		parts := []string{
			s.Name,
			s.Brand + "/" + s.Model,
			s.Backend,
			fmt.Sprintf("turn %d", s.Turns),
		}
		if res.Running {
			parts = append(parts, "running")
		}
		if s.LastDurationMs > 0 {
			parts = append(parts, formatDurationMs(s.LastDurationMs))
		}
		if s.WorktreeBranch != "" {
			parts = append(parts, "wt:"+s.WorktreeBranch)
		}
		fmt.Printf("[%s]\n", strings.Join(parts, " | "))
	}
	if res.Output != "" {
		fmt.Println(backend.SanitizeDisplayText(res.Output))
	} else if res.Running && res.Session != nil {
		fmt.Printf("(running in background; use `relay wait %s` or `relay read %s`)\n", res.Session.Name, res.Session.Name)
	}
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printHelp() {
	fmt.Print(`relay — spawn and converse with persistent coding subagents

Usage:
  relay                                   Launch interactive TUI
  relay spawn [flags] <agent> [prompt...] Spawn a new subagent session
  relay send [flags] <name> [prompt...]   Send a follow-up prompt to a session
  relay wait [flags] <name>               Wait for a session's current turn
  relay wait --all [flags]                Wait for all active hc sessions of this terminal
  relay wait --any [flags]                Wait for the next finished hc session of this terminal
  relay read [flags] <name>               Read a session's latest output
  relay attach <name>                     Attach to a session (hc: ctrl+q detach · headless: interactive resume)
  relay ls [--json]                       List sessions with live status & stats
  relay prune [--stale 2h] [--json]       Globally remove exited (and optionally idle) sessions
  relay kill [--json] <name>... | --all   Terminate session(s) (--all is global across all projects)
  relay kill-all [--json]                 Globally terminate all sessions
  relay models [--all] [--json]           List active defaults, aliases, and efforts (--all for full list)
  relay effort <agent> <model> <level>    Set or clear (none/default/clear) per-model effort
  relay sync [--json]                     Sync available models from installed CLIs
  relay config                            Print current configuration
  relay tui                               Launch interactive TUI
  relay help                              Show this help

` + raceHelp + `
` + teamHelpShort + `
Agents:
  pi, codex, claude, agy (gemini), opencode

Spawn flags:
  -m, --model <id|alias>   Model ID or configured alias
  -e, --effort <level>     Reasoning/thinking effort level
  -n, --name <name>        Custom session name (1-32 lowercase [a-z0-9_-])
  -C, --cwd <dir>          Working directory
  -b, --backend <mode>     Backend: auto, hc, or headless (default: auto)
      --bg                 Return immediately without waiting (hc backend only)
      --worktree           Create an isolated git worktree (requires ≥1 commit)
  -f, --context-file <p>   Prepend a context/brief file to the prompt
  -t, --timeout <sec>      Turn timeout in seconds
      --stdin              Read prompt from stdin (also supports '-' or piped stdin)
      --json               Output JSON

Send flags:
      --bg                 Return immediately without waiting (hc backend only)
  -f, --context-file <p>   Prepend a context/brief file to the prompt
  -t, --timeout <sec>      Turn timeout in seconds
      --stdin              Read prompt from stdin (also supports '-' or piped stdin)
      --json               Output JSON

Wait flags:
      --all                Wait for all active hc sessions spawned by this terminal
      --any                Wait for the next active hc session spawned by this terminal
  -t, --timeout <sec>      Give up after <sec> seconds (default: wait until done)
      --json               Output JSON
  --any returns already-finished, not-yet-returned children first, then blocks.

Exit codes:
  124                      Timed out; the agent is still running (wait again)

Read flags:
  -n, --lines <n>          Number of lines to read (default: 100)
      --raw                Print raw terminal output without cleaning or header
      --json               Output JSON
`)
}
