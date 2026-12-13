package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/race"
	"github.com/atakanttl/relay/internal/team"
)

const teamHelpShort = `Team (plan.json wave runner — parallel worktrees, ownership checks, merges, quota handover):
  relay team <plan.json> --workers <list>  Run waves from plan.json (caller acts as lead)
  relay team resume [id]                   Resume after fixing a needs-you / Ctrl+C pause
  relay team ls|status|diff [id]           Inspect runs, tasks, and diffs
  relay team finish [id] [--merge] | clean Merge or discard a team run
`

const teamHelp = `Team (caller supplies plan.json; relay runs parallel worktree waves, merges & tests):
  relay team <plan.json> --workers <list>  Start a run from plan.json (shorthand for 'run')
  relay team resume [id] [flags]           Resume after fixing integration worktree or Ctrl+C
  relay team ls [--json]                   List team runs
  relay team status [id] [--json]          Show phase, task table, holds, and tokens
  relay team diff [id] [task]              Show integrated (or per-task) diff vs base
  relay team finish [id] [--merge]         Clean up worktrees; --merge merges into base branch
  relay team clean [id] [--yes]            Stop sessions and remove all worktrees and branches

Run / resume flags:
      --workers <list>     Comma-separated brand[:model[@effort]] worker pool
      --check "<cmd>"      Override global check run after each wave merge
      --parallel N         Max workers running at once (default: plan.parallel or 3)
      --fix-rounds N       Fix rounds per task/wave before needs-you (default: 2)
  -b, --backend <mode>     auto, hc, or headless
      --json               Print run state as JSON
  [id] defaults to the latest run in the current repo.
`

func cmdTeam(args []string) error {
	if len(args) == 0 {
		fmt.Print(teamHelp)
		return errors.New("usage: relay team <plan.json | run | resume | ls | status | diff | finish | clean> [flags]")
	}
	var err error
	switch args[0] {
	case "run", "start":
		err = teamRun(args[1:])
	case "resume":
		err = teamResume(args[1:])
	case "ls":
		err = teamLs(args[1:])
	case "status":
		err = teamStatus(args[1:])
	case "diff":
		err = teamDiff(args[1:])
	case "finish":
		err = teamFinish(args[1:])
	case "clean":
		err = teamClean(args[1:])
	case "help", "-h", "--help":
		fmt.Print(teamHelp)
	default:
		err = teamRun(args)
	}
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func splitList(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func teamRun(args []string) error {
	var opts team.RunOpts
	var workersRaw string
	var jsonOut bool
	fs := flag.NewFlagSet("team", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&opts.PlanFile, "plan", "", "Path to plan.json")
	fs.StringVar(&opts.PlanFile, "p", "", "Alias for --plan")
	fs.StringVar(&workersRaw, "workers", "", "Comma-separated brand[:model[@effort]] list")
	fs.StringVar(&opts.Check, "check", "", "Override global check command")
	fs.IntVar(&opts.Parallel, "parallel", 0, "Max concurrent workers")
	fs.IntVar(&opts.FixRounds, "fix-rounds", 0, "Fix rounds before needs-you")
	fs.StringVar(&opts.Backend, "backend", "auto", "auto, hc, or headless")
	fs.StringVar(&opts.Backend, "b", "auto", "Alias for --backend")
	fs.BoolVar(&jsonOut, "json", false, "Output run state as JSON")
	fs.Usage = func() { fmt.Fprint(fs.Output(), teamHelp) }
	if err := parseRaceFlags(fs, args); err != nil {
		return err
	}
	if opts.PlanFile == "" && fs.NArg() > 0 {
		opts.PlanFile = fs.Arg(0)
	}
	if opts.PlanFile == "" {
		return errors.New("usage: relay team <plan.json> --workers <brand[:model],...>")
	}
	opts.Workers = splitList(workersRaw)

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if !jsonOut {
		opts.OnProgress = printTeamProgress
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	run, err := team.Start(ctx, cfg, opts)
	if err != nil {
		if errors.Is(err, context.Canceled) && run != nil {
			fmt.Fprintf(os.Stderr, "\nInterrupted. State saved — continue with `relay team resume %s`.\n", run.ID)
			return nil
		}
		return err
	}
	if jsonOut {
		return printJSON(run)
	}
	printTeamResult(run)
	return nil
}

func teamResume(args []string) error {
	var opts team.RunOpts
	var workersRaw string
	var jsonOut bool
	fs := flag.NewFlagSet("team resume", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&workersRaw, "workers", "", "Override worker pool")
	fs.StringVar(&opts.Check, "check", "", "Override global check command")
	fs.IntVar(&opts.Parallel, "parallel", 0, "Override max concurrent workers")
	fs.IntVar(&opts.FixRounds, "fix-rounds", 0, "Override fix rounds")
	fs.BoolVar(&jsonOut, "json", false, "Output run state as JSON")
	if err := parseRaceFlags(fs, args); err != nil {
		return err
	}
	id, err := resolveTeamRunID(fs.Args())
	if err != nil {
		return err
	}
	opts.Workers = splitList(workersRaw)

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if !jsonOut {
		opts.OnProgress = printTeamProgress
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	run, err := team.Resume(ctx, cfg, id, opts)
	if err != nil {
		if errors.Is(err, context.Canceled) && run != nil {
			fmt.Fprintf(os.Stderr, "\nInterrupted. Continue with `relay team resume %s`.\n", run.ID)
			return nil
		}
		return err
	}
	if jsonOut {
		return printJSON(run)
	}
	printTeamResult(run)
	return nil
}

func printTeamProgress(taskID, msg string) {
	ts := time.Now().Format("15:04:05")
	if taskID != "" {
		fmt.Printf("[%s] %s: %s\n", ts, taskID, backend.SanitizeDisplayText(msg))
		return
	}
	fmt.Printf("[%s] %s\n", ts, backend.SanitizeDisplayText(msg))
}

func printTeamResult(run *team.RunState) {
	fmt.Printf("\nteam %s · %s (%s)\n", run.ID, run.Phase, run.IntegrationBranch)
	switch run.Phase {
	case team.PhaseDone:
		fmt.Printf("  Inspect: relay team diff %s\n  Merge:   relay team finish %s --merge\n", run.ID, run.ID)
	case team.PhaseNeedsYou:
		fmt.Printf("  Worktree: %s\n  Reason:   %s\n  Continue: relay team resume %s\n",
			run.IntegrationWorktree, backend.SanitizeDisplayText(run.NeedsYouReason), run.ID)
	}
}

func resolveTeamRunID(pos []string) (string, error) {
	if len(pos) > 0 && strings.TrimSpace(pos[0]) != "" {
		id := strings.TrimSpace(pos[0])
		if err := team.ValidateID(id); err != nil {
			return "", err
		}
		return id, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	repoRoot := wd
	if info, err := race.InspectRepo(wd); err == nil {
		repoRoot = info.Root
	}
	r, err := team.LatestRunForRepo(repoRoot)
	if err != nil {
		return "", err
	}
	return r.ID, nil
}

func teamLs(args []string) error {
	var jsonOut bool
	fs := flag.NewFlagSet("team ls", flag.ContinueOnError)
	fs.BoolVar(&jsonOut, "json", false, "Output JSON")
	if err := parseRaceFlags(fs, args); err != nil {
		return err
	}
	runs, err := team.ListRuns()
	if err != nil {
		return err
	}
	if jsonOut {
		return printJSON(runs)
	}
	if len(runs) == 0 {
		fmt.Println("No team runs.")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tREPO\tPHASE\tWAVE\tTASKS")
	for _, r := range runs {
		merged := 0
		for _, ts := range r.Tasks {
			if ts.Status == team.TaskMerged {
				merged++
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d/%d\t%d/%d merged\n",
			r.ID, filepath.Base(r.Repo), r.Phase, r.CurrentWave, r.TotalWaves, merged, len(r.Tasks))
	}
	return tw.Flush()
}

func teamStatus(args []string) error {
	var jsonOut bool
	fs := flag.NewFlagSet("team status", flag.ContinueOnError)
	fs.BoolVar(&jsonOut, "json", false, "Output JSON")
	if err := parseRaceFlags(fs, args); err != nil {
		return err
	}
	id, err := resolveTeamRunID(fs.Args())
	if err != nil {
		return err
	}
	run, err := team.LoadRun(id)
	if err != nil {
		return err
	}
	if jsonOut {
		return printJSON(run)
	}

	commit := run.BaseCommit
	if len(commit) > 7 {
		commit = commit[:7]
	}
	fmt.Printf("team %s · %s @ %s → %s\n", run.ID, filepath.Base(run.Repo), commit, run.IntegrationBranch)
	fmt.Printf("  phase:       %s (wave %d/%d)\n", run.Phase, run.CurrentWave, run.TotalWaves)
	fmt.Printf("  worktree:    %s\n", run.IntegrationWorktree)
	if run.NeedsYouReason != "" {
		fmt.Printf("  needs-you:   %s\n", backend.SanitizeDisplayText(run.NeedsYouReason))
	}
	if run.MainRepoWarning != "" {
		fmt.Printf("  warning:     %s\n", run.MainRepoWarning)
	}

	tasks := make([]*team.TaskState, 0, len(run.Tasks))
	var totalIn, totalOut int
	for _, ts := range run.Tasks {
		tasks = append(tasks, ts)
		totalIn += ts.InputTokens
		totalOut += ts.OutputTokens
	}
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].Wave != tasks[j].Wave {
			return tasks[i].Wave < tasks[j].Wave
		}
		return tasks[i].ID < tasks[j].ID
	})
	if totalIn > 0 || totalOut > 0 {
		fmt.Printf("  tokens:      %d in / %d out\n", totalIn, totalOut)
	}

	fmt.Println()
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TASK\tWAVE\tMODEL\tSTATUS\tFIX\tDIFF\tCHECK")
	for _, ts := range tasks {
		model := ts.Model.Spec
		if ts.SwitchedFrom != "" {
			model = ts.SwitchedFrom + " → " + model
		}
		diffStr := "–"
		if ts.Diff != nil {
			diffStr = fmt.Sprintf("+%d/-%d", ts.Diff.Insertions, ts.Diff.Deletions)
		}
		chkStr := "–"
		if ts.Check != nil {
			if ts.Check.ExitCode == 0 && !ts.Check.TimedOut {
				chkStr = "✓"
			} else {
				chkStr = "✗"
			}
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%d\t%s\t%s\n",
			ts.ID, ts.Wave, model, ts.Status, ts.FixRounds, diffStr, chkStr)
	}
	_ = tw.Flush()

	if len(run.Holds) > 0 {
		fmt.Println("\nActive holds:")
		for k, h := range run.Holds {
			fmt.Printf("  %s until %s (%s)\n", k, h.Until.Local().Format("15:04"), h.Reason)
		}
	}
	return nil
}

func teamDiff(args []string) error {
	fs := flag.NewFlagSet("team diff", flag.ContinueOnError)
	if err := parseRaceFlags(fs, args); err != nil {
		return err
	}
	var id, taskID string
	rest := fs.Args()
	switch len(rest) {
	case 0:
		var err error
		if id, err = resolveTeamRunID(nil); err != nil {
			return err
		}
	case 1:
		if _, err := team.LoadRun(rest[0]); err == nil {
			id = rest[0]
		} else {
			if id, err = resolveTeamRunID(nil); err != nil {
				return err
			}
			taskID = rest[0]
		}
	default:
		id, taskID = rest[0], rest[1]
	}
	run, err := team.LoadRun(id)
	if err != nil {
		return err
	}
	diff, err := team.RunDiff(run, taskID)
	if err != nil {
		return err
	}
	fmt.Print(diff)
	return nil
}

func teamFinish(args []string) error {
	var merge bool
	fs := flag.NewFlagSet("team finish", flag.ContinueOnError)
	fs.BoolVar(&merge, "merge", false, "Merge integration branch into base branch (--no-ff)")
	if err := parseRaceFlags(fs, args); err != nil {
		return err
	}
	id, err := resolveTeamRunID(fs.Args())
	if err != nil {
		return err
	}
	run, err := team.LoadRun(id)
	if err != nil {
		return err
	}
	if err := team.FinishRun(run, merge, backend.Kill); err != nil {
		return err
	}
	if merge {
		fmt.Printf("team %s: merged %s into %s and cleaned up worktrees.\n", run.ID, run.IntegrationBranch, run.BaseBranch)
	} else {
		fmt.Printf("team %s: kept branch %s and cleaned up worktrees.\n", run.ID, run.IntegrationBranch)
	}
	return nil
}

func teamClean(args []string) error {
	var yes bool
	fs := flag.NewFlagSet("team clean", flag.ContinueOnError)
	fs.BoolVar(&yes, "yes", false, "Skip confirmation")
	fs.BoolVar(&yes, "y", false, "Alias for --yes")
	if err := parseRaceFlags(fs, args); err != nil {
		return err
	}
	id, err := resolveTeamRunID(fs.Args())
	if err != nil {
		return err
	}
	run, err := team.LoadRun(id)
	if err != nil {
		return err
	}
	if !yes {
		if !isStdinTTY() {
			return errors.New("refusing to clean without --yes on non-interactive stdin")
		}
		fmt.Printf("Clean team %s (kill sessions, remove worktrees and branch %s)? [y/N] ", run.ID, run.IntegrationBranch)
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "y") {
			fmt.Println("Canceled.")
			return nil
		}
	}
	warns := team.CleanRun(run, backend.Kill)
	for _, w := range warns {
		fmt.Fprintf(os.Stderr, "relay: warning: %s\n", w)
	}
	fmt.Printf("team %s cleaned.\n", run.ID)
	return nil
}
