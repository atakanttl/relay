package main

import (
	"encoding/json"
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

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "relay: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	if len(args) == 0 {
		return tui.Run(cfg)
	}

	switch args[0] {
	case "tui":
		return tui.Run(cfg)
	case "help", "-h", "--help":
		printHelp()
		return nil
	case "spawn":
		return cmdSpawn(cfg, args[1:])
	case "send":
		return cmdSend(cfg, args[1:])
	case "wait":
		return cmdWait(cfg, args[1:])
	case "read":
		return cmdRead(args[1:])
	case "attach":
		return cmdAttach(cfg, args[1:])
	case "ls", "list":
		return cmdList(args[1:])
	case "prune":
		return cmdPrune(args[1:])
	case "kill", "rm":
		return cmdKill(args[1:])
	case "kill-all", "killall":
		return cmdKillAll(args[1:])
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

func prependContextFile(prompt, path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return prompt, nil
	}
	data, err := os.ReadFile(path)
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
	readFromStdin := useStdin || (len(args) == 1 && args[0] == "-") || (len(args) == 0 && !isTTY())
	var raw string
	if readFromStdin {
		data, err := io.ReadAll(stdin)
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

// reorderFlags hoists known flags that appear after positional args (up to "--")
// so commands like `relay spawn claude "task" -m haiku` work as expected instead of
// silently embedding `-m haiku` in the prompt.
func reorderFlags(args []string, valueFlags, boolFlags map[string]bool) []string {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i:]...)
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
				if !hasEq && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
				continue
			}
			if boolFlags[name] {
				flags = append(flags, a)
				continue
			}
		}
		positional = append(positional, a)
	}
	return append(flags, positional...)
}

func cmdSpawn(cfg *config.Config, args []string) error {
	args = reorderFlags(args,
		map[string]bool{"m": true, "model": true, "e": true, "effort": true, "n": true, "name": true, "C": true, "cwd": true, "b": true, "backend": true, "f": true, "context-file": true, "t": true, "timeout": true},
		map[string]bool{"bg": true, "worktree": true, "stdin": true, "json": true},
	)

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

	if err := fs.Parse(args); err != nil {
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
	args = reorderFlags(args,
		map[string]bool{"f": true, "context-file": true, "t": true, "timeout": true},
		map[string]bool{"bg": true, "stdin": true, "json": true},
	)

	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	bgFlag := fs.Bool("bg", false, "Send without waiting for reply (hc only)")
	contextFileFlag := fs.String("context-file", "", "Prepend a context/brief file to the prompt")
	fs.StringVar(contextFileFlag, "f", "", "Prepend a context/brief file to the prompt")
	timeoutFlag := fs.Int("timeout", 0, "Timeout in seconds")
	fs.IntVar(timeoutFlag, "t", 0, "Timeout in seconds")
	stdinFlag := fs.Bool("stdin", false, "Read prompt from stdin")
	jsonFlag := fs.Bool("json", false, "Output JSON")

	if err := fs.Parse(args); err != nil {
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
	var name string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name = args[0]
		args = args[1:]
	}

	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	allFlag := fs.Bool("all", false, "Wait for all active sessions")
	anyFlag := fs.Bool("any", false, "Wait for the next active session to finish")
	timeoutFlag := fs.Int("timeout", 0, "Timeout in seconds")
	fs.IntVar(timeoutFlag, "t", 0, "Timeout in seconds")
	jsonFlag := fs.Bool("json", false, "Output JSON")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if *allFlag && *anyFlag {
		return fmt.Errorf("cannot specify both --all and --any")
	}

	if *allFlag {
		results, err := backend.WaitAll(cfg, *timeoutFlag)
		if err != nil {
			return err
		}
		if *jsonFlag {
			return printJSON(results)
		}
		if len(results) == 0 {
			fmt.Println("No active sessions to wait for.")
			return nil
		}
		for i, r := range results {
			if i > 0 {
				fmt.Println()
			}
			printTurnResult(r)
		}
		return nil
	}

	if *anyFlag {
		results, err := backend.WaitAny(cfg, *timeoutFlag)
		if err != nil {
			return err
		}
		if *jsonFlag {
			return printJSON(results)
		}
		if len(results) == 0 {
			fmt.Println("No active sessions to wait for.")
			return nil
		}
		for i, r := range results {
			if i > 0 {
				fmt.Println()
			}
			printTurnResult(r)
		}
		return nil
	}

	rest := fs.Args()
	if name == "" {
		if len(rest) < 1 {
			return fmt.Errorf("usage: relay wait [flags] <name> | --all | --any")
		}
		name = rest[0]
	}
	out, sess, err := backend.Wait(cfg, name, *timeoutFlag)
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
	var name string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name = args[0]
		args = args[1:]
	}

	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	linesFlag := fs.Int("lines", 100, "Number of lines to read")
	fs.IntVar(linesFlag, "n", 100, "Number of lines to read")
	rawFlag := fs.Bool("raw", false, "Print raw terminal output without cleaning or header")
	jsonFlag := fs.Bool("json", false, "Output JSON")

	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if name == "" {
		if len(rest) < 1 {
			return fmt.Errorf("usage: relay read <name> [flags]")
		}
		name = rest[0]
	}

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
				if err != nil {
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

func cmdAttach(cfg *config.Config, args []string) error {
	if len(args) < 1 {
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
	if s == nil {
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
	staleFlag := fs.String("stale", "", "Also kill and prune sessions idle for at least this duration (e.g. 30m, 2h)")
	jsonFlag := fs.Bool("json", false, "Output JSON")

	if err := fs.Parse(args); err != nil {
		return err
	}

	var maxIdle time.Duration
	if strings.TrimSpace(*staleFlag) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(*staleFlag))
		if err != nil {
			return fmt.Errorf("invalid --stale duration %q (examples: 30m, 2h): %w", *staleFlag, err)
		}
		maxIdle = d
	}

	pruned, err := backend.PruneOlderThan(maxIdle)
	if err != nil {
		return err
	}
	if *jsonFlag {
		return printJSON(map[string]any{"pruned": pruned})
	}
	if len(pruned) == 0 {
		if maxIdle > 0 {
			fmt.Printf("No exited or stale (>= %s) sessions to prune.\n", maxIdle)
		} else {
			fmt.Println("No exited sessions to prune.")
		}
		return nil
	}
	fmt.Printf("Pruned %d session(s):\n", len(pruned))
	for _, name := range pruned {
		fmt.Printf("  - %s\n", name)
	}
	return nil
}

func cmdKill(args []string) error {
	fs := flag.NewFlagSet("kill", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	allFlag := fs.Bool("all", false, "Kill all active sessions")
	jsonFlag := fs.Bool("json", false, "Output JSON")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if *allFlag {
		killed, err := backend.KillAll()
		if err != nil {
			return err
		}
		if *jsonFlag {
			return printJSON(map[string]any{"killed": killed})
		}
		if len(killed) == 0 {
			fmt.Println("No sessions to kill.")
			return nil
		}
		fmt.Printf("Killed %d session(s): %s\n", len(killed), strings.Join(killed, ", "))
		return nil
	}

	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: relay kill [--all] <name>...")
	}

	var results []*backend.KillResult
	var errs []string
	for _, name := range rest {
		info, err := backend.KillWithInfo(name)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		results = append(results, info)
	}
	if *jsonFlag {
		if len(results) == 1 && len(errs) == 0 {
			_ = printJSON(results[0])
		} else {
			_ = printJSON(results)
		}
	} else {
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
	killed, err := backend.KillAll()
	if err != nil {
		return err
	}
	if *jsonFlag {
		return printJSON(map[string]any{"killed": killed})
	}
	if len(killed) == 0 {
		fmt.Println("No sessions to kill.")
		return nil
	}
	fmt.Printf("Killed %d session(s): %s\n", len(killed), strings.Join(killed, ", "))
	return nil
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
	if *jsonFlag {
		return printJSON(cfg.Brands)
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

func cmdEffort(cfg *config.Config, args []string) error {
	if len(args) != 3 {
		return fmt.Errorf("usage: relay effort <agent> <model|alias> <level|none>")
	}
	brand, err := config.NormalizeBrand(args[0])
	if err != nil {
		return err
	}
	model, err := cfg.ResolveModel(brand, args[1])
	if err != nil {
		return err
	}
	level := strings.ToLower(strings.TrimSpace(args[2]))
	switch level {
	case "none", "default", "clear":
		cfg.SetModelEffort(brand, model, "")
		if err := config.Save(cfg); err != nil {
			return err
		}
		fmt.Printf("Cleared effort for %s/%s (using CLI default)\n", brand, model)
		return nil
	}

	supported := cfg.SupportedEfforts(brand, model)
	if len(supported) == 0 {
		return fmt.Errorf("%s/%s does not support effort levels", brand, model)
	}
	valid := false
	for _, s := range supported {
		if strings.EqualFold(s, level) {
			level = s
			valid = true
			break
		}
	}
	if !valid {
		return fmt.Errorf("invalid effort %q for %s/%s (supported: %s)", args[2], brand, model, strings.Join(supported, ", "))
	}
	cfg.SetModelEffort(brand, model, level)
	if err := config.Save(cfg); err != nil {
		return err
	}
	fmt.Printf("Set %s/%s effort → %s\n", brand, model, level)
	return nil
}

func cmdSync(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonFlag := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	results := modelsync.All(cfg)
	if *jsonFlag {
		return printJSON(results)
	}
	for _, r := range results {
		if r.Err != nil {
			fmt.Printf("%-10s error: %v\n", r.Brand, r.Err)
		} else {
			fmt.Printf("%-10s %d models (+%d new) from %s\n", r.Brand, r.Count, r.Added, r.Source)
		}
	}
	return nil
}

func cmdConfig(cfg *config.Config, args []string) error {
	p, err := config.Path()
	if err == nil {
		fmt.Fprintf(os.Stderr, "# %s\n", p)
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
		fmt.Println(res.Output)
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
  relay wait --all [flags]                Wait for all active sessions
  relay wait --any [flags]                Wait for the next active session to finish
  relay read [flags] <name>               Read a session's latest output
  relay attach <name>                     Attach to a session (hc: ctrl+q to detach; headless: interactive resume)
  relay ls [--json]                       List sessions with live status & stats
  relay prune [--stale 2h] [--json]       Remove exited (and optionally stale) sessions from state
  relay kill [--json] <name>... | --all   Terminate session(s) (and clean up worktree)
  relay kill-all [--json]                 Terminate all sessions
  relay models [--all] [--json]           List active defaults, aliases, and efforts (--all for full list)
  relay effort <agent> <model> <level>    Set or clear (none/default/clear) per-model effort
  relay sync [--json]                     Sync available models from installed CLIs
  relay config                            Print current configuration
  relay tui                               Launch interactive TUI
  relay help                              Show this help

Agents:
  pi, codex, claude, agy (gemini), opencode

Spawn flags:
  -m, --model <id|alias>   Model ID or configured alias
  -e, --effort <level>     Reasoning/thinking effort level
  -n, --name <name>        Custom session name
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
      --all                Wait for all active hc sessions
      --any                Wait for the next active hc session to finish
  -t, --timeout <sec>      Wait timeout in seconds
      --json               Output JSON

Read flags:
  -n, --lines <n>          Number of lines to read (default: 100)
      --raw                Print raw terminal output without cleaning or header
      --json               Output JSON
`)
}
