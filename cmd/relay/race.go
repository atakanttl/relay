package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/race"
	"github.com/atakanttl/relay/internal/state"
)

const defaultCheckTimeout = 10 * time.Minute

func cmdRace(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: relay race --agents <list> [flags] [prompt... | - | -f brief.md]")
	}
	var err error
	switch args[0] {
	case "ls", "show", "diff", "pick", "clean":
		err = raceCommand(args[0], args[1:])
	case "help":
		err = startRace([]string{"--help"})
	default:
		err = startRace(args)
	}
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

// Derive the two flag sets from the registrations so aliases and flags after
// positional arguments follow the same rules.
func parseRaceFlags(fs *flag.FlagSet, args []string) error {
	values, switches := map[string]bool{}, map[string]bool{"h": true, "help": true}
	fs.VisitAll(func(f *flag.Flag) {
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			switches[f.Name] = true
		} else {
			values[f.Name] = true
		}
	})
	reordered, err := reorderFlags(args, values, switches)
	if err != nil {
		return err
	}
	if len(reordered) > 0 && (reordered[0] == "-h" || reordered[0] == "--help") {
		fs.SetOutput(os.Stdout)
	}
	return fs.Parse(reordered)
}

func parseRaceTimeout(raw string) (int, error) {
	value := strings.TrimSpace(raw)
	if _, err := strconv.Atoi(value); err == nil {
		value += "s"
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid --timeout %q (use a positive duration or integer seconds)", raw)
	}
	// The backend takes whole seconds. Never shorten a fractional timeout.
	seconds := (d-1)/time.Second + 1
	if seconds > (1<<63-1)/time.Second || int64(int(seconds)) != int64(seconds) {
		return 0, fmt.Errorf("--timeout %q is too large", raw)
	}
	return int(seconds), nil
}

func startRace(args []string) error {
	var opts race.RunOpts
	fs := flag.NewFlagSet("race", flag.ContinueOnError)
	fs.StringVar(&opts.Agents, "agents", "", "Comma-separated brand[:model] list (required)")
	fs.StringVar(&opts.Check, "check", "", "Shell command to check each result")
	fs.DurationVar(&opts.CheckTimeout, "check-timeout", defaultCheckTimeout, "Timeout per check")
	fs.BoolVar(&opts.CheckParallel, "check-parallel", false, "Run checks concurrently")
	timeout := fs.String("timeout", "30m", "Turn timeout per agent (duration or seconds)")
	fs.StringVar(timeout, "t", "30m", "Alias for --timeout")
	fs.StringVar(&opts.Effort, "effort", "", "Effort level for supported agents")
	fs.StringVar(&opts.Effort, "e", "", "Alias for --effort")
	fs.StringVar(&opts.ID, "name", "", "Custom race ID")
	fs.StringVar(&opts.ID, "n", "", "Alias for --name")
	file := fs.String("context-file", "", "Prepend a context file to the prompt")
	fs.StringVar(file, "f", "", "Alias for --context-file")
	stdin := fs.Bool("stdin", false, "Read prompt from stdin")
	fs.StringVar(&opts.Backend, "backend", "auto", "Backend: auto, hc, headless")
	fs.StringVar(&opts.Backend, "b", "auto", "Alias for --backend")
	yes := fs.Bool("yes", false, "Start from HEAD even with uncommitted changes")
	fs.BoolVar(yes, "y", false, "Alias for --yes")
	jsonFlag := fs.Bool("json", false, "Output JSON")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), raceHelp)
		fmt.Fprintln(fs.Output(), "\nExample: relay race --agents pi,codex --check 'go test ./...' 'Fix bug'\n\nRun flags:")
		fs.PrintDefaults()
	}
	if err := parseRaceFlags(fs, args); err != nil {
		return err
	}
	if strings.TrimSpace(opts.Agents) == "" {
		if fs.NArg() > 0 && fs.Arg(0) != "-" {
			return fmt.Errorf("unknown race subcommand %q (use --agents to start a race)", fs.Arg(0))
		}
		return errors.New("relay race requires --agents <brand[:model],...>")
	}
	var err error
	if opts.TimeoutSec, err = parseRaceTimeout(*timeout); err != nil {
		return err
	}
	if opts.CheckTimeout <= 0 {
		return errors.New("--check-timeout must be positive")
	}
	if opts.Backend, err = backend.DetectBackend(opts.Backend); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if opts.ID == "" {
		opts.ID, err = race.GenerateID()
		if err != nil {
			return err
		}
	} else {
		path, err := race.RecordPath(opts.ID)
		if err != nil {
			return err
		}
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("race %q already exists", opts.ID)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	specs, err := race.ParseAgents(cfg, opts.ID, opts.Agents, opts.Effort)
	if err != nil {
		return err
	}
	if *file != "" && !*stdin && fs.NArg() == 0 {
		// A brief can stand alone or be followed by a piped prompt.
		if !isStdinTTY() {
			data, err := readLimited(os.Stdin, maxPromptBytes)
			if err != nil {
				return fmt.Errorf("read prompt from stdin: %w", err)
			}
			opts.Task = strings.TrimSpace(string(data))
		}
	} else {
		opts.Task, err = resolvePrompt(fs.Args(), *stdin, os.Stdin, isStdinTTY)
		if err != nil {
			return err
		}
	}
	opts.Task, err = prependContextFile(opts.Task, *file)
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	repo, err := race.InspectRepo(cwd)
	if err != nil {
		return err
	}
	opts.Repo = repo
	if repo.Status != "" && !*yes {
		fmt.Fprintln(os.Stderr, "Warning: the main checkout has uncommitted changes. Agents start from HEAD without those changes.")
		if err := confirmRace("Start the race?"); err != nil {
			return err
		}
	}
	if !*jsonFlag {
		printRaceHeader(opts.ID, repo.Root, repo.Commit, repo.Branch, len(specs), opts.Check)
		opts.OnProgress = func(entry, status string) {
			fmt.Printf("  %s  %s\n", backend.SanitizeDisplayText(entry), status)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rec, err := race.Run(ctx, cfg, opts)
	if err != nil {
		return raceError(opts.ID, err)
	}
	return raceScoreboard(rec, *jsonFlag)
}

func raceError(id string, err error) error {
	if errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "Race interrupted. Persistent sessions stay alive. Use 'relay race show %s' to reattach and collect results once they finish. Headless turns may have stopped.\n", id)
	}
	return err
}

func confirmRace(question string) error {
	if !isStdinTTY() {
		return errors.New("cannot confirm on non-TTY stdin (pass --yes to proceed)")
	}
	fmt.Fprintf(os.Stderr, "%s [y/N] ", question)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return fmt.Errorf("cannot read confirmation (pass --yes to proceed): %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	default:
		return errors.New("cancelled")
	}
}

func raceCommand(command string, args []string) error {
	fs := flag.NewFlagSet("race "+command, flag.ContinueOnError)
	var jsonFlag, yes, merge bool
	if command != "diff" {
		fs.BoolVar(&jsonFlag, "json", false, "Output JSON")
	}
	if command == "pick" || command == "clean" {
		fs.BoolVar(&yes, "yes", false, "Skip confirmation")
		fs.BoolVar(&yes, "y", false, "Alias for --yes")
	}
	if command == "pick" {
		fs.BoolVar(&merge, "merge", false, "Merge the winner into the original branch")
	}
	fs.Usage = func() { fmt.Fprint(fs.Output(), raceHelp) }
	if err := parseRaceFlags(fs, args); err != nil {
		return err
	}
	n := fs.NArg()
	switch command {
	case "ls":
		if n != 0 {
			return errors.New("usage: relay race ls [--json]")
		}
		return listRaces(jsonFlag)
	case "show":
		if n < 1 || n > 2 {
			return errors.New("usage: relay race show <id> [entry] [--json]")
		}
	case "diff", "pick":
		if n != 2 {
			return fmt.Errorf("usage: relay race %s <id> <entry>", command)
		}
	case "clean":
		if n != 1 {
			return errors.New("usage: relay race clean <id> [--yes] [--json]")
		}
	}
	rec, err := race.LoadRecord(fs.Arg(0))
	if err != nil {
		return err
	}
	if rec.Status == race.StatusRunning && (command == "clean" || command == "pick") {
		if err := lookupRaceWorktrees(rec); err != nil {
			return err
		}
	}
	switch command {
	case "pick":
		return pickRace(rec, fs.Arg(1), merge, yes, jsonFlag)
	case "clean":
		return cleanRace(rec, yes, jsonFlag)
	case "show":
		if rec.Status == race.StatusRunning {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if _, err := race.Refresh(ctx, rec, defaultCheckTimeout); err != nil {
				return raceError(rec.ID, err)
			}
		}
		if n == 1 {
			if !jsonFlag {
				printRaceHeader(rec.ID, rec.Repo, rec.BaseCommit, rec.BaseBranch, len(rec.Entries), rec.Check)
			}
			return raceScoreboard(rec, jsonFlag)
		}
	}
	_, entry, err := race.FindEntry(rec, fs.Arg(1))
	if err != nil {
		return err
	}
	if command == "diff" {
		return raceDiff(rec, entry)
	}
	if jsonFlag {
		return printJSON(entry)
	}
	printRaceEntry(rec, entry)
	return nil
}

const raceHelp = `Races:
  relay race --agents <list> [flags] [prompt...]  Compare agents in separate worktrees
  relay race ls [--json]                         List past races and winners
  relay race show <id> [entry] [--json]          Show scores or inspect one entry
  relay race diff <id> <entry>                   Print changes against the race base
  relay race pick <id> <entry> [--merge] [--yes] Keep one branch and discard the rest
  relay race clean <id> [--yes]                  Remove all entries and keep the record
  relay race help                                Show race flags and examples
`

func listRaces(jsonFlag bool) error {
	records, err := race.ListRecords()
	if err != nil {
		return err
	}
	if jsonFlag {
		return printJSON(records)
	}
	if len(records) == 0 {
		fmt.Println("No races yet.")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tDATE\tSTATUS\tWINNER\tENTRIES\tTASK")
	totals := map[string]int{}
	wins := map[string]map[string]int{}
	for _, rec := range records {
		task, _, _ := strings.Cut(strings.TrimSpace(rec.Task), "\n")
		if r := []rune(task); len(r) > 80 {
			task = string(r[:79]) + "…"
		}
		var names []string
		for _, e := range rec.Entries {
			names = append(names, raceValue(e.Entry))
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", rec.ID, rec.CreatedAt.Local().Format(time.DateOnly),
			rec.Status, raceValue(rec.Winner), strings.Join(names, ","), backend.SanitizeDisplayText(task))
		if rec.Winner != "" {
			totals[rec.Repo]++
			if wins[rec.Repo] == nil {
				wins[rec.Repo] = map[string]int{}
			}
			wins[rec.Repo][rec.Winner]++
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	var summary []string
	for repo, counts := range wins {
		for winner, count := range counts {
			summary = append(summary, fmt.Sprintf("%s won %d of %d races in %s", winner, count, totals[repo], repo))
		}
	}
	sort.Strings(summary)
	for _, line := range summary {
		fmt.Println(backend.SanitizeDisplayText(line))
	}
	return nil
}

func printRaceHeader(id, repo, commit, branch string, n int, check string) {
	header := fmt.Sprintf("race %s · %s @ %.7s (%s) · %d agents", id, repo, commit, branch, n)
	if check != "" {
		header += " · check: " + check
	}
	fmt.Println(backend.SanitizeDisplayText(header))
}

func raceValue(s string) string {
	if s == "" {
		return "—"
	}
	return backend.SanitizeDisplayText(s)
}

func raceTokens(in, out int) string {
	if in == 0 && out == 0 {
		return "—"
	}
	format := func(n int) string {
		if n < 1000 {
			return strconv.Itoa(n)
		}
		return fmt.Sprintf("%.0fk", float64(n)/1000)
	}
	return format(in) + " / " + format(out)
}

func raceDiffSummary(d *race.DiffStat) string {
	if d == nil {
		return "—"
	}
	if d.Files == 0 {
		return "0 files"
	}
	unit := "files"
	if d.Files == 1 {
		unit = "file"
	}
	return fmt.Sprintf("%d %s  +%d -%d", d.Files, unit, d.Insertions, d.Deletions)
}

func raceCheck(c *race.CheckResult) string {
	switch {
	case c == nil:
		return "—"
	case c.TimedOut:
		return "✗ timeout"
	case c.ExitCode != 0:
		return fmt.Sprintf("✗ exit %d", c.ExitCode)
	default:
		return strings.TrimSpace("✓ pass " + formatDurationMs(c.DurationMs))
	}
}

func raceScoreboard(rec *race.RaceRecord, jsonFlag bool) error {
	if rec.MainRepoWarning != "" {
		fmt.Fprintln(os.Stderr, "Warning:", backend.SanitizeDisplayText(rec.MainRepoWarning))
	}
	if jsonFlag {
		return printJSON(rec)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "\nENTRY\tSTATUS\tCHECK\tTIME\tTOKENS in/out\tDIFF")
	for _, e := range rec.Entries {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", raceValue(e.Entry), e.Status,
			raceCheck(e.Check), raceValue(formatDurationMs(e.DurationMs)),
			raceTokens(e.InputTokens, e.OutputTokens), raceDiffSummary(e.Diff))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	fmt.Println("\nOrdered by: check result, then diff size, then time.")
	if rec.Winner != "" {
		fmt.Println("Winner:", raceValue(rec.Winner))
	} else if len(rec.Entries) > 0 {
		fmt.Printf("Next:  relay race show %s [entry]   ·   relay race pick %s %s [--merge]\n", rec.ID, rec.ID, raceValue(rec.Entries[0].Entry))
	}
	return nil
}

func hasRaceWorktree(e *race.EntryRecord) bool {
	info, err := os.Stat(e.Worktree)
	return err == nil && info.IsDir()
}

func printRaceEntry(rec *race.RaceRecord, e *race.EntryRecord) {
	fmt.Printf("Race: %s\nEntry: %s\nBrand: %s\nModel: %s\nEffort: %s\nSession: %s\nBranch: %s\nWorktree: %s\n",
		rec.ID, raceValue(e.Entry), e.Brand, raceValue(e.Model), raceValue(e.Effort), e.Session, raceValue(e.Branch), raceValue(e.Worktree))
	fmt.Printf("Status: %s\nTime: %s\nTokens in/out: %d / %d\nCost: $%.4f\nCheck: %s\nDiff: %s\n",
		e.Status, raceValue(formatDurationMs(e.DurationMs)), e.InputTokens, e.OutputTokens, e.CostUSD, raceCheck(e.Check), raceDiffSummary(e.Diff))
	if e.Error != "" {
		fmt.Println("Error:", backend.SanitizeDisplayText(e.Error))
	}
	if hasRaceWorktree(e) {
		stat, err := race.DiffStatText(e.Worktree, rec.BaseCommit)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Warning: diff stat:", err)
		} else {
			fmt.Print(backend.SanitizeDisplayText(stat))
		}
	}
	if e.Check != nil && e.Check.Log != "" {
		path, err := race.ResolveLogPath(e.Check.Log)
		var tail string
		if err == nil {
			tail, err = race.TailFile(path, 20)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "Warning: check log:", err)
		} else {
			fmt.Printf("\nCheck output (last 20 lines):\n%s\n", backend.SanitizeDisplayText(tail))
		}
	}
	fmt.Printf("\nFinal message:\n%s\n", raceValue(e.FinalMessage))
}

func raceDiff(rec *race.RaceRecord, e *race.EntryRecord) error {
	if hasRaceWorktree(e) {
		diff, err := race.DiffFull(e.Worktree, rec.BaseCommit)
		if err != nil {
			return err
		}
		_, err = fmt.Print(diff)
		return err
	}
	if e.Branch == "" || rec.BaseCommit == "" || strings.HasPrefix(rec.BaseCommit, "-") {
		return fmt.Errorf("no worktree or branch diff available for %s", e.Entry)
	}
	cmd := backend.GitCmd(rec.Repo, "diff", rec.BaseCommit+"..."+e.Branch)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

// Interrupted runs only record paths for completed entries. Include the
// others in the discard plan without starting any pending checks.
func lookupRaceWorktrees(rec *race.RaceRecord) error {
	sessions, err := state.Load()
	if err != nil {
		return err
	}
	for i := range rec.Entries {
		e := &rec.Entries[i]
		if e.Status != race.StatusRunning || e.Worktree != "" {
			continue
		}
		s := sessions.Sessions[e.Session]
		if s != nil && s.WorktreeRepo == rec.Repo && s.WorktreeBaseCommit == rec.BaseCommit {
			e.Worktree, e.Branch = s.WorktreePath, s.WorktreeBranch
		}
	}
	return nil
}

func confirmDiscard(entries []race.EntryRecord, question string) error {
	fmt.Fprintln(os.Stderr, "The following sessions will be killed and their worktrees and branches force-removed:")
	for _, e := range entries {
		fmt.Fprintf(os.Stderr, "  %s  session: %s  worktree: %s  branch: %s\n",
			raceValue(e.Entry), e.Session, raceValue(e.Worktree), raceValue(e.Branch))
	}
	return confirmRace(question)
}

func pickRace(rec *race.RaceRecord, query string, merge, yes, jsonFlag bool) error {
	plan, err := race.PlanPick(rec, query, merge)
	if err != nil {
		return err
	}
	if len(plan.Losers) > 0 && !yes {
		if err := confirmDiscard(plan.Losers, "Discard these losers?"); err != nil {
			return err
		}
	}
	result, err := race.Pick(rec, query, race.PickOpts{Merge: merge})
	if result == nil {
		return err
	}
	if jsonFlag {
		return errors.Join(err, printJSON(result))
	}
	for _, warning := range result.Warnings {
		fmt.Fprintln(os.Stderr, "Warning:", backend.SanitizeDisplayText(warning))
	}
	if result.CommittedLeftovers {
		fmt.Println("Committed leftover changes on", result.Winner.Branch)
	}
	if len(result.DiscardedLosers) > 0 {
		fmt.Println("Discarded losers:", backend.SanitizeDisplayText(strings.Join(result.DiscardedLosers, ", ")))
	}
	if err != nil {
		return err
	}
	fmt.Println("Winner:", raceValue(result.Winner.Entry))
	if result.Merged {
		fmt.Printf("Merged %s into %s.\n", result.BranchKept, rec.BaseBranch)
	} else {
		fmt.Printf("Kept %s. To merge: git merge --no-ff %s\n", result.BranchKept, result.BranchKept)
	}
	return nil
}

func cleanRace(rec *race.RaceRecord, yes, jsonFlag bool) error {
	if !yes {
		if err := confirmDiscard(rec.Entries, "Clean this race?"); err != nil {
			return err
		}
	}
	result, err := race.Clean(rec, nil)
	if err != nil {
		return err
	}
	if jsonFlag {
		return printJSON(result)
	}
	for _, warning := range result.Warnings {
		fmt.Fprintln(os.Stderr, "Warning:", backend.SanitizeDisplayText(warning))
	}
	// Killing an unchanged session may already have removed its worktree
	// and branch before Clean counts the remaining removals.
	fmt.Printf("Worktree and branch cleanup finished for %d entries. Killed %d sessions. Kept race record %s.\n",
		len(rec.Entries), len(result.KilledSessions), rec.ID)
	return nil
}
