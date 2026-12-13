package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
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

const teamHelpShort = `Team (lead plans, workers build in parallel worktrees, relay integrates):
  relay team "<prompt>" | <spec.md> | -   Start a run (or --plan plan.json --lead self; see relay team help)
  relay team ls|status|attach [id]        List runs / show one / follow live events (Ctrl+C detaches)
  relay team approve|pause|resume|stop [id]  Control a run; also send-lead, assign, swap, workers
  relay team diff|finish|clean [id]       Inspect, merge (finish --merge) or discard a run
`

const teamHelp = `Team (a lead plans, workers build in parallel worktrees, relay integrates):
  relay team "<prompt>"                   Start a run from an inline prompt (no spec file needed)
  relay team <file.md>                    Start from a spec file; -f <file> "<notes>" adds extra notes
  relay team - < brief.txt                Start from stdin
  relay team start --plan plan.json --lead self --workers all --yes   Caller-as-lead (no Lead spawned)
  relay team ls [--json]                  List runs
  relay team status|attach [id]           Show a run / follow its live events (Ctrl+C detaches)
  relay team approve [id]                 Pass the plan (or contract-review) checkpoint
  relay team send-lead [id] "<notes>"     Ask the lead for contract changes
  relay team assign [id] --workers <l> [--large <l>]   Reassign models at the checkpoint
  relay team swap [id] <task|lead|reviewer> <model>    Switch a model now
  relay team workers [id] <list>          Change the worker pool for unstarted tasks
  relay team pause|resume|stop [id]       Control a run
  relay team diff [id] [task]             Show integrated (or per-task) changes
  relay team finish [id] [--merge]        Wrap up; --merge merges into the base branch
  relay team clean [id] [--yes]           Stop everything and remove worktrees and branches

Team start flags:
  -f, --file <path>        Spec/context file (combinable with a prompt or stdin)
  -p, --plan <path>        Pre-written plan.json (skips planning; spec becomes optional)
  -t, --preset <name>      Saved team preset
      --lead <list>        Lead model(s), comma list = fallback order, or 'self' (caller acts as lead)
      --workers <list>     Worker pool: models, 'all', '-<brand|model>' exclusions
      --large <list>       Pool for tasks marked size: large
      --reviewer <list>    Optional final reviewer
      --check "<cmd>"      Global check after each wave merge
      --parallel N         Workers running at once
      --on-limit <mode>    switch (default), wait, or stop on quota limits
      --fix-rounds N       Fix rounds per task before escalating
      --review-contract    Add a checkpoint after the lead writes the contract
      --yes                Skip the plan checkpoint
      --bg                 Start and return instead of following progress
  -b, --backend <mode>     auto, hc, or headless
      --json               Print the new run as JSON and return (implies --bg)
  [id] defaults to the latest run in the current repo.
`

// Seams so tests can drive the runner in-process instead of re-executing the test binary.
var (
	launchRunner = team.LaunchRunnerProcess
	ensureRunner = team.EnsureRunner
	// controlAckTimeout bounds how long control commands wait for the runner's ack.
	controlAckTimeout = 5 * time.Second
	// liveCheckInterval is how often a follower verifies the runner is still alive.
	liveCheckInterval = time.Second
)

var teamSubcommands = []string{
	"start", "_runner", "ls", "status", "attach", "approve", "send-lead", "assign",
	"swap", "workers", "pause", "resume", "stop", "finish", "clean", "diff", "help",
}

func isTeamSubcommand(s string) bool { return slices.Contains(teamSubcommands, s) }

func cmdTeam(args []string) error {
	if len(args) == 0 {
		fmt.Print(teamHelp)
		return errors.New("usage: relay team <prompt | file | - | subcommand> [flags]")
	}
	sub, rest := args[0], args[1:]
	var err error
	switch {
	case !isTeamSubcommand(sub):
		err = teamStart(args)
	case sub == "start":
		err = teamStart(rest)
	case sub == "_runner":
		err = teamRunner(rest)
	case sub == "help":
		fmt.Print(teamHelp)
	case sub == "ls":
		err = teamLs(rest)
	case sub == "status":
		err = teamStatus(rest)
	case sub == "attach":
		err = teamAttach(rest)
	case sub == "approve", sub == "pause", sub == "resume", sub == "stop":
		err = teamSimpleControl(sub, rest)
	case sub == "send-lead":
		err = teamSendLead(rest)
	case sub == "assign":
		err = teamAssign(rest)
	case sub == "swap":
		err = teamSwap(rest)
	case sub == "workers":
		err = teamWorkers(rest)
	case sub == "diff":
		err = teamDiff(rest)
	case sub == "finish":
		err = teamFinish(rest)
	case sub == "clean":
		err = teamClean(rest)
	}
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

// ---- start ----

func splitList(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

type teamStartFlags struct {
	opts team.StartOpts
	bg   bool
	json bool
}

// parseTeamStart parses `relay team start` arguments. Positional resolution:
// `-` (stdin) → an existing regular file (spec file) → inline prompt. A file
// is only recognized for a single positional argument, so an unquoted
// multi-word prompt never turns into a file lookup.
func parseTeamStart(args []string, stdin io.Reader, stdinIsTTY func() bool) (*teamStartFlags, error) {
	out := &teamStartFlags{}
	o := &out.opts
	fs := flag.NewFlagSet("team", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var lead, workers, large, reviewer string
	fs.StringVar(&o.SpecFile, "file", "", "Spec/context file")
	fs.StringVar(&o.SpecFile, "f", "", "Alias for --file")
	fs.StringVar(&o.PlanFile, "plan", "", "Pre-written plan.json (skips planning)")
	fs.StringVar(&o.PlanFile, "p", "", "Alias for --plan")
	fs.StringVar(&o.Preset, "preset", "", "Saved team preset")
	fs.StringVar(&o.Preset, "t", "", "Alias for --preset")
	fs.StringVar(&lead, "lead", "", "Lead model list or 'self'")
	fs.StringVar(&workers, "workers", "", "Worker pool")
	fs.StringVar(&large, "large", "", "Pool for large tasks")
	fs.StringVar(&reviewer, "reviewer", "", "Final reviewer")
	fs.StringVar(&o.Check, "check", "", "Global check command")
	fs.IntVar(&o.Parallel, "parallel", 0, "Workers at once")
	fs.StringVar(&o.OnLimit, "on-limit", "", "switch, wait or stop")
	fs.IntVar(&o.FixRounds, "fix-rounds", 0, "Fix rounds per task")
	fs.BoolVar(&o.ReviewContract, "review-contract", false, "Review the contract before workers start")
	fs.BoolVar(&o.AutoApprove, "yes", false, "Skip the plan checkpoint")
	fs.BoolVar(&out.bg, "bg", false, "Return immediately")
	fs.StringVar(&o.Backend, "backend", "auto", "auto, hc or headless")
	fs.StringVar(&o.Backend, "b", "auto", "Alias for --backend")
	fs.BoolVar(&out.json, "json", false, "Output JSON")
	fs.Usage = func() { fmt.Fprint(fs.Output(), teamHelp) }
	if err := parseRaceFlags(fs, args); err != nil {
		return nil, err
	}
	o.Lead, o.Workers, o.Large, o.Reviewer = splitList(lead), splitList(workers), splitList(large), splitList(reviewer)
	if o.Parallel < 0 || o.FixRounds < 0 {
		return nil, errors.New("--parallel and --fix-rounds must not be negative")
	}

	rest := fs.Args()
	readStdin := false
	switch {
	case len(rest) == 1 && rest[0] == "-":
		readStdin = true
	case len(rest) == 1 && o.SpecFile == "":
		if fi, err := os.Stat(rest[0]); err == nil && fi.Mode().IsRegular() {
			o.SpecFile = rest[0]
		} else {
			o.Prompt = rest[0]
		}
	case len(rest) > 0:
		o.Prompt = strings.Join(rest, " ")
	case o.SpecFile == "" && o.PlanFile == "" && !stdinIsTTY():
		readStdin = true
	}
	if readStdin {
		data, err := readLimited(stdin, maxPromptBytes)
		if err != nil {
			return nil, fmt.Errorf("read prompt from stdin: %w", err)
		}
		o.StdinData = string(data)
	}
	if o.PlanFile == "" && o.SpecFile == "" && strings.TrimSpace(o.Prompt) == "" && strings.TrimSpace(o.StdinData) == "" {
		return nil, errors.New(`usage: relay team "<prompt>" | <spec-file> | - | --plan <plan.json> [flags]   (see relay team help)`)
	}
	return out, nil
}

func teamStart(args []string) error {
	sf, err := parseTeamStart(args, os.Stdin, isStdinTTY)
	if err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	opts := sf.opts
	run, _, err := team.InitRun(cfg, opts)
	if err != nil {
		return err
	}
	if sf.json {
		sf.bg = true
	} else if err := printTeamSummary(cfg, opts, run); err != nil {
		return err
	}
	offset := eventsOffset(run.ID)
	if err := launchRunner(run.ID); err != nil {
		return fmt.Errorf("team %s was created but its runner did not start: %w (retry with `relay team resume %s`)", run.ID, err, run.ID)
	}
	if sf.json {
		return printJSON(run)
	}
	if sf.bg {
		fmt.Printf("team %s started in the background.\n  relay team status %s · relay team attach %s\n", run.ID, run.ID, run.ID)
		return nil
	}
	return followTeam(run.ID, offset)
}

func eventsOffset(id string) int64 {
	_, off, _ := team.ReadEventsFrom(id, 0)
	return off
}

func shortPath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && (p == home || strings.HasPrefix(p, home+string(os.PathSeparator))) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}

func printTeamSummary(cfg *config.Config, opts team.StartOpts, run *team.RunState) error {
	_, lead, workers, large, reviewer, err := team.ResolveEffectiveConfig(cfg, opts)
	if err != nil {
		return err
	}
	commit := run.BaseCommit
	if len(commit) > 7 {
		commit = commit[:7]
	}
	fmt.Println(backend.SanitizeDisplayText(fmt.Sprintf("team %s · %s @ %s (%s)", run.ID, shortPath(run.Repo), commit, run.BaseBranch)))
	row := func(role string, refs []team.ModelRef) {
		for i, m := range refs {
			label := ""
			if i == 0 {
				label = role
			}
			effort := ""
			if m.Effort != "" {
				effort = " [" + m.Effort + "]"
			}
			fmt.Println(backend.SanitizeDisplayText(fmt.Sprintf("  %-8s %-18s → %s%s   plan: %s", label, m.Spec, m.Model, effort, m.PlanKey)))
		}
	}
	if run.Config.LeadSelf {
		fmt.Println(backend.SanitizeDisplayText(fmt.Sprintf("  %-8s %-18s (calling agent; requests/escalations pause in needs-you)", "lead", "self")))
	} else {
		row("lead", lead)
	}
	row("workers", workers)
	if !slices.EqualFunc(large, workers, func(a, b team.ModelRef) bool { return a.Spec == b.Spec }) {
		row("large", large)
	}
	row("reviewer", reviewer)
	return nil
}

// ---- following events ----

func printTeamEvent(ev team.Event) {
	ts := ev.Timestamp.Local().Format("15:04:05")
	who := ""
	if ev.TaskID != "" {
		who = " [" + ev.TaskID + "]"
	}
	msg := ev.Message
	if ev.Kind == "control_ack" && ev.OK != nil && !*ev.OK {
		msg = "rejected: " + msg
	}
	fmt.Println(backend.SanitizeDisplayText(fmt.Sprintf("%s %-8s%s %s", ts, ev.Kind, who, msg)))
}

func isTeamStopPhase(phase string) bool {
	switch phase {
	case team.PhaseDone, team.PhaseStopped, team.PhaseReview, team.PhaseContractReview, team.PhaseNeedsYou:
		return true
	}
	return false
}

func printTeamHint(id string, run *team.RunState) {
	switch run.Phase {
	case team.PhaseReview:
		fmt.Printf("\nPlan ready for review.\n  relay team status %s       inspect tasks and model assignments\n  relay team assign %s --workers <list>   reassign models\n  relay team approve %s      start building\n", id, id, id)
	case team.PhaseContractReview:
		fmt.Printf("\nContract written — read it before workers build on it.\n  relay team diff %s contract\n  relay team approve %s            continue\n  relay team send-lead %s \"<notes>\"   ask the lead for changes\n", id, id, id)
	case team.PhaseNeedsYou:
		fmt.Printf("\nRun needs you: %s\n  relay team status %s · relay team swap %s <task|lead> <model> · relay team resume %s\n", backend.SanitizeDisplayText(run.NeedsYouReason), id, id, id)
	case team.PhaseDone:
		fmt.Printf("\nRun %s is done. Integration branch: %s\n  relay team diff %s\n  relay team finish %s --merge   merge into %s and clean up\n", id, run.IntegrationBranch, id, id, run.BaseBranch)
	case team.PhaseStopped:
		fmt.Printf("\nRun %s is stopped.\n  relay team clean %s   remove worktrees and branches\n", id, id)
	}
}

// followTeam streams events from startOffset until the run reaches a phase that
// needs the user (or ends). Ctrl+C detaches; the runner keeps going.
func followTeam(id string, startOffset int64) error {
	run, err := team.LoadRun(id)
	if err != nil {
		return err
	}
	if isTeamStopPhase(run.Phase) {
		// Show what happened since startOffset, then the next steps.
		evs, _, _ := team.ReadEventsFrom(id, startOffset)
		for _, ev := range evs {
			printTeamEvent(ev)
		}
		printTeamHint(id, run)
		return nil
	}
	sig, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()
	ctx, cancel := context.WithCancelCause(sig)
	defer cancel(nil)

	var died int
	go func() {
		tick := time.NewTicker(liveCheckInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			cur, err := team.LoadRun(id)
			if err != nil {
				continue
			}
			if cur.Phase != team.PhaseDone && cur.Phase != team.PhaseStopped && !team.IsRunnerAlive(id) {
				if died++; died >= 2 {
					cancel(fmt.Errorf("runner for team %s is not running (see runner.log in its state dir); restart it with `relay team resume %s`", id, id))
					return
				}
			} else {
				died = 0
			}
		}
	}()

	var reached string
	err = team.FollowEvents(ctx, id, startOffset, func(ev team.Event) bool {
		printTeamEvent(ev)
		if ev.Kind == "phase" && isTeamStopPhase(ev.Message) {
			reached = ev.Message
			return false
		}
		return true
	})
	if reached != "" {
		if cur, lerr := team.LoadRun(id); lerr == nil {
			printTeamHint(id, cur)
		}
		return nil
	}
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	if errors.Is(err, context.Canceled) {
		fmt.Printf("\nDetached. Team %s keeps running in the background.\n  relay team status %s · relay team attach %s\n", id, id, id)
		return nil
	}
	return err
}

// ---- runner ----

func teamRunner(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: relay team _runner <id>")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = team.Run(ctx, cfg, args[0], team.RunnerDeps{})
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// ---- run resolution ----

// resolveTeamRun loads the run with the given id, or the latest run of the
// repository containing the current directory when id is empty.
func resolveTeamRun(id string) (*team.RunState, error) {
	if id != "" {
		return team.LoadRun(id)
	}
	repo, err := race.InspectRepo(".")
	if err != nil {
		return nil, errors.New("not inside a git repository with commits: pass a run id (see `relay team ls`)")
	}
	run, err := team.LatestRunForRepo(repo.Root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no team run for this repository (see `relay team ls`): %w", err)
		}
		return nil, err
	}
	return run, nil
}

// splitIDArgs treats the first of exactly max positional arguments as the run
// id when all max are present; with max-1 the id is omitted.
func splitIDArgs(rest []string, max int, usage string) (id string, args []string, err error) {
	switch len(rest) {
	case max:
		return rest[0], rest[1:], nil
	case max - 1:
		return "", rest, nil
	}
	return "", nil, errors.New("usage: " + usage)
}

func parseTeamFlags(name string, args []string, setup func(fs *flag.FlagSet)) ([]string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	setup(fs)
	if err := parseRaceFlags(fs, args); err != nil {
		return nil, err
	}
	return fs.Args(), nil
}

// ---- ls / status ----

func teamWaiting(run *team.RunState) string {
	switch run.Phase {
	case team.PhaseReview:
		return "plan approval"
	case team.PhaseContractReview:
		return "contract review"
	case team.PhaseNeedsYou:
		return "needs you"
	case team.PhasePaused:
		return "paused"
	case team.PhaseWaitingQuota:
		var until time.Time
		for _, h := range run.Holds {
			if until.IsZero() || h.Until.Before(until) {
				until = h.Until
			}
		}
		if until.IsZero() {
			return "quota"
		}
		return "quota until " + until.Local().Format("15:04")
	case team.PhaseDone, team.PhaseStopped:
		return "-"
	}
	if !team.IsRunnerAlive(run.ID) {
		return "runner down"
	}
	return "-"
}

func teamProgress(run *team.RunState) (merged, total int) {
	for _, ts := range run.Tasks {
		total++
		if ts.Status == team.TaskMerged {
			merged++
		}
	}
	return
}

func teamWave(run *team.RunState) string {
	if run.TotalWaves == 0 {
		return "-"
	}
	return fmt.Sprintf("%d/%d", run.CurrentWave, run.TotalWaves)
}

func teamLs(args []string) error {
	var jsonFlag bool
	rest, err := parseTeamFlags("team ls", args, func(fs *flag.FlagSet) { fs.BoolVar(&jsonFlag, "json", false, "Output JSON") })
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return errors.New("usage: relay team ls [--json]")
	}
	runs, err := team.ListRuns()
	if err != nil {
		return err
	}
	if jsonFlag {
		if runs == nil {
			runs = []*team.RunState{}
		}
		return printJSON(runs)
	}
	if len(runs) == 0 {
		fmt.Println("No team runs.")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tREPO\tPHASE\tWAVE\tTASKS\tWAITING")
	for _, run := range runs {
		merged, total := teamProgress(run)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d/%d\t%s\n", run.ID, backend.SanitizeDisplayText(shortPath(run.Repo)), run.Phase, teamWave(run), merged, total, teamWaiting(run))
	}
	return tw.Flush()
}

func formatTeamModel(m team.ModelRef) string {
	s := m.Spec
	if s == "" {
		s = m.Brand + ":" + m.Model
	}
	if m.Effort != "" && !strings.Contains(s, "@") {
		s += " [" + m.Effort + "]"
	}
	return s
}

func teamStatus(args []string) error {
	var jsonFlag bool
	rest, err := parseTeamFlags("team status", args, func(fs *flag.FlagSet) { fs.BoolVar(&jsonFlag, "json", false, "Output JSON") })
	if err != nil {
		return err
	}
	if len(rest) > 1 {
		return errors.New("usage: relay team status [id] [--json]")
	}
	id := ""
	if len(rest) == 1 {
		id = rest[0]
	}
	run, err := resolveTeamRun(id)
	if err != nil {
		return err
	}
	events, _ := team.ReadEvents(run.ID)
	if len(events) > 10 {
		events = events[len(events)-10:]
	}
	if jsonFlag {
		return printJSON(map[string]any{"run": run, "runner_alive": team.IsRunnerAlive(run.ID), "events": events})
	}
	merged, total := teamProgress(run)
	fmt.Println(backend.SanitizeDisplayText(fmt.Sprintf("team %s · %s @ %.7s (%s) · backend %s", run.ID, shortPath(run.Repo), run.BaseCommit, run.BaseBranch, run.Backend)))
	phase := run.Phase
	if w := teamWaiting(run); w != "-" {
		phase += " (" + w + ")"
	}
	fmt.Printf("phase:       %s · wave %s · tasks %d/%d merged\n", phase, teamWave(run), merged, total)
	if run.NeedsYouReason != "" {
		fmt.Println(backend.SanitizeDisplayText("needs you:   " + run.NeedsYouReason))
	}
	fmt.Printf("integration: %s\n", run.IntegrationBranch)
	fmt.Printf("lead:        %s  tokens %s\n", formatTeamModel(run.LeadModel), raceTokens(run.LeadInputTokens, run.LeadOutputTokens))
	if run.ReviewerModel != nil {
		fmt.Printf("reviewer:    %s\n", formatTeamModel(*run.ReviewerModel))
	}
	if len(run.Tasks) > 0 {
		tasks := make([]*team.TaskState, 0, len(run.Tasks))
		for _, ts := range run.Tasks {
			tasks = append(tasks, ts)
		}
		sort.Slice(tasks, func(i, j int) bool {
			if tasks[i].Wave != tasks[j].Wave {
				return tasks[i].Wave < tasks[j].Wave
			}
			return tasks[i].ID < tasks[j].ID
		})
		fmt.Println()
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "TASK\tWAVE\tMODEL\tSTATUS\tFIX\tDIFF\tCHECK\tTOKENS")
		for _, ts := range tasks {
			fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%d\t%s\t%s\t%s\n", ts.ID, ts.Wave, formatTeamModel(ts.Model), ts.Status,
				ts.FixRounds, raceDiffSummary(ts.Diff), raceCheck(ts.Check), raceTokens(ts.InputTokens, ts.OutputTokens))
		}
		_ = tw.Flush()
	}
	if len(run.Holds) > 0 {
		fmt.Println("\nholds:")
		keys := make([]string, 0, len(run.Holds))
		for k := range run.Holds {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			h := run.Holds[k]
			fmt.Println(backend.SanitizeDisplayText(fmt.Sprintf("  %s until %s %s", k, h.Until.Local().Format("15:04"), h.Reason)))
		}
	}
	if len(events) > 0 {
		fmt.Println("\nrecent events:")
		for _, ev := range events {
			fmt.Print("  ")
			printTeamEvent(ev)
		}
	}
	return nil
}

func teamAttach(args []string) error {
	if len(args) > 1 {
		return errors.New("usage: relay team attach [id]")
	}
	id := ""
	if len(args) == 1 {
		id = args[0]
	}
	run, err := resolveTeamRun(id)
	if err != nil {
		return err
	}
	evs, offset, err := team.ReadEventsFrom(run.ID, 0)
	if err != nil {
		return err
	}
	if len(evs) > 20 {
		evs = evs[len(evs)-20:]
	}
	for _, ev := range evs {
		printTeamEvent(ev)
	}
	return followTeam(run.ID, offset)
}

// ---- control commands ----

func isTeamTerminal(phase string) bool { return phase == team.PhaseDone || phase == team.PhaseStopped }

// sendTeamControl delivers cmd to the run's runner (restarting it if needed)
// and waits for its ack, turning a rejection into an error.
func sendTeamControl(run *team.RunState, cmd team.ControlCmd) error {
	id := run.ID
	if latest, err := team.LoadRun(id); err == nil {
		run = latest
	}
	if isTeamTerminal(run.Phase) {
		if cmd.Action == team.CmdStop {
			fmt.Printf("team %s is already %s.\n", id, run.Phase)
			return nil
		}
		return fmt.Errorf("team %s is %s; cannot %s", id, run.Phase, cmd.Action)
	}
	if cmd.Action == team.CmdStop && !team.IsRunnerAlive(id) {
		now := time.Now().UTC()
		run.Phase, run.FinishedAt, run.UpdatedAt = team.PhaseStopped, &now, now
		if err := team.SaveRun(run); err != nil {
			return err
		}
		_ = team.AppendEvent(id, team.Event{Timestamp: now, Kind: "phase", Message: team.PhaseStopped})
		fmt.Printf("team %s stopped (its runner was not running).\n", id)
		return nil
	}
	if err := ensureRunner(id); err != nil {
		return fmt.Errorf("start runner for team %s: %w", id, err)
	}
	offset := eventsOffset(id)
	cmdID, err := team.SendControl(id, cmd)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), controlAckTimeout)
	defer cancel()
	ack, err := team.WaitForControlAck(ctx, id, cmdID, offset)
	if err != nil {
		return fmt.Errorf("runner did not respond: %w", err)
	}
	if ack.OK != nil && !*ack.OK {
		return errors.New(ack.Message)
	}
	fmt.Printf("team %s: %s\n", id, backend.SanitizeDisplayText(ack.Message))
	return nil
}

func controlRun(id string, cmd team.ControlCmd) error {
	run, err := resolveTeamRun(id)
	if err != nil {
		return err
	}
	return sendTeamControl(run, cmd)
}

func teamSimpleControl(action string, args []string) error {
	if len(args) > 1 {
		return fmt.Errorf("usage: relay team %s [id]", action)
	}
	id := ""
	if len(args) == 1 {
		id = args[0]
	}
	return controlRun(id, team.ControlCmd{Action: action})
}

func teamSendLead(args []string) error {
	id, rest, err := splitIDArgs(args, 2, `relay team send-lead [id] "<notes>"`)
	if err != nil {
		return err
	}
	notes := strings.TrimSpace(rest[0])
	if notes == "-" {
		data, err := readLimited(os.Stdin, maxPromptBytes)
		if err != nil {
			return err
		}
		notes = strings.TrimSpace(string(data))
	}
	if notes == "" {
		return errors.New("notes are empty")
	}
	return controlRun(id, team.ControlCmd{Action: team.CmdSendLead, Message: notes})
}

func teamAssign(args []string) error {
	var workers, large string
	rest, err := parseTeamFlags("team assign", args, func(fs *flag.FlagSet) {
		fs.StringVar(&workers, "workers", "", "Worker pool")
		fs.StringVar(&large, "large", "", "Pool for large tasks")
	})
	if err != nil {
		return err
	}
	if len(rest) > 1 || (workers == "" && large == "") {
		return errors.New("usage: relay team assign [id] --workers <list> [--large <list>]")
	}
	id := ""
	if len(rest) == 1 {
		id = rest[0]
	}
	return controlRun(id, team.ControlCmd{Action: team.CmdAssign, Workers: splitList(workers), Large: splitList(large)})
}

func teamSwap(args []string) error {
	id, rest, err := splitIDArgs(args, 3, "relay team swap [id] <task|lead|reviewer> <model>")
	if err != nil {
		return err
	}
	return controlRun(id, team.ControlCmd{Action: team.CmdSwap, Target: rest[0], Model: rest[1]})
}

func teamWorkers(args []string) error {
	id, rest, err := splitIDArgs(args, 2, "relay team workers [id] <list>")
	if err != nil {
		return err
	}
	list := splitList(rest[0])
	if len(list) == 0 {
		return errors.New("worker list is empty")
	}
	return controlRun(id, team.ControlCmd{Action: team.CmdWorkers, Workers: list})
}

// ---- diff / finish / clean ----

func teamDiff(args []string) error {
	if len(args) > 2 {
		return errors.New("usage: relay team diff [id] [task]")
	}
	var id, task string
	switch len(args) {
	case 1:
		// A lone argument is a run ID when such a run exists, otherwise a task of the latest run.
		if _, err := team.LoadRun(args[0]); err == nil {
			id = args[0]
		} else {
			task = args[0]
		}
	case 2:
		id, task = args[0], args[1]
	}
	run, err := resolveTeamRun(id)
	if err != nil {
		return err
	}
	out, err := team.RunDiff(run, task)
	if err != nil {
		return err
	}
	fmt.Print(out)
	if out != "" && !strings.HasSuffix(out, "\n") {
		fmt.Println()
	}
	return nil
}

func teamFinish(args []string) error {
	var merge bool
	rest, err := parseTeamFlags("team finish", args, func(fs *flag.FlagSet) { fs.BoolVar(&merge, "merge", false, "Merge into the base branch") })
	if err != nil {
		return err
	}
	if len(rest) > 1 {
		return errors.New("usage: relay team finish [id] [--merge]")
	}
	id := ""
	if len(rest) == 1 {
		id = rest[0]
	}
	run, err := resolveTeamRun(id)
	if err != nil {
		return err
	}
	if run.Phase != team.PhaseDone && run.Phase != team.PhaseStopped {
		return fmt.Errorf("team %s is %s; wait until it is done (or `relay team stop %s` first)", run.ID, run.Phase, run.ID)
	}
	if err := team.FinishRun(run, merge, backend.Kill); err != nil {
		return err
	}
	if merge {
		fmt.Printf("team %s finished: merged %s into %s; worktrees and branch removed.\n", run.ID, run.IntegrationBranch, run.BaseBranch)
	} else {
		fmt.Printf("team %s finished. Branch %s kept; merge it with `git merge %s` or rerun `relay team finish %s --merge`.\n", run.ID, run.IntegrationBranch, run.IntegrationBranch, run.ID)
	}
	return nil
}

func teamClean(args []string) error {
	var yes bool
	rest, err := parseTeamFlags("team clean", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&yes, "yes", false, "Skip confirmation")
		fs.BoolVar(&yes, "y", false, "Alias for --yes")
	})
	if err != nil {
		return err
	}
	if len(rest) > 1 {
		return errors.New("usage: relay team clean [id] [--yes]")
	}
	id := ""
	if len(rest) == 1 {
		id = rest[0]
	}
	run, err := resolveTeamRun(id)
	if err != nil {
		return err
	}
	if !yes {
		if err := confirmRace(fmt.Sprintf("Stop team %s and remove its worktrees and branches (%s)?", run.ID, filepath.Base(run.IntegrationBranch))); err != nil {
			return err
		}
	}
	for _, w := range team.CleanRun(run, backend.Kill) {
		fmt.Fprintln(os.Stderr, "Warning:", backend.SanitizeDisplayText(w))
	}
	fmt.Printf("team %s cleaned: sessions stopped, worktrees and branches removed.\n", run.ID)
	return nil
}
