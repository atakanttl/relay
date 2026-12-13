package race

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/atakanttl/relay/internal/backend"
	"github.com/atakanttl/relay/internal/state"
)

// maxCommitSubjectRunes bounds the task excerpt used in the leftovers commit message.
const maxCommitSubjectRunes = 100

// SessionKiller terminates a relay session by name.
type SessionKiller func(name string) error

// PickPlan describes what picking an entry will do. It is computed (and its
// preconditions verified) before anything is modified.
type PickPlan struct {
	RaceID string
	Winner EntryRecord
	Losers []EntryRecord
	Merge  bool
}

// PickOpts configures Pick.
type PickOpts struct {
	Merge       bool
	KillSession SessionKiller // defaults to backend.Kill
}

// PickResult reports what Pick did.
type PickResult struct {
	RaceID             string
	Winner             EntryRecord
	CommittedLeftovers bool
	DiscardedLosers    []string
	Merged             bool
	BranchKept         string
	Warnings           []string
}

// CleanResult reports what Clean did.
type CleanResult struct {
	RaceID           string
	KilledSessions   []string
	RemovedWorktrees []string
	DeletedBranches  []string
	Warnings         []string
}

// PlanPick resolves the winner, lists the losers and, for merge picks,
// verifies the main checkout can take the merge. It modifies nothing.
func PlanPick(rec *RaceRecord, entryQuery string, merge bool) (*PickPlan, error) {
	if rec == nil {
		return nil, errors.New("nil race record")
	}
	_, w, err := FindEntry(rec, entryQuery)
	if err != nil {
		return nil, err
	}
	winner := *w
	if winner.Branch == "" && winner.Worktree == "" {
		return nil, fmt.Errorf("entry %s has no worktree or branch to keep (status %q%s); pick a different entry",
			winner.Entry, winner.Status, errSuffix(winner.Error))
	}
	if strings.HasPrefix(winner.Branch, "-") {
		return nil, fmt.Errorf("entry %s has an invalid branch name %q", winner.Entry, winner.Branch)
	}
	if merge {
		if winner.Branch == "" {
			return nil, fmt.Errorf("entry %s has no recorded branch to merge", winner.Entry)
		}
		if err := checkMergePreconditions(rec); err != nil {
			return nil, err
		}
	}
	plan := &PickPlan{RaceID: rec.ID, Winner: winner, Merge: merge}
	for i := range rec.Entries {
		if rec.Entries[i].Entry == winner.Entry {
			continue
		}
		plan.Losers = append(plan.Losers, rec.Entries[i])
	}
	return plan, nil
}

func errSuffix(msg string) string {
	if msg = strings.TrimSpace(msg); msg == "" {
		return ""
	}
	return ": " + msg
}

// checkMergePreconditions requires rec.Repo to be on rec.BaseBranch with a clean tree.
func checkMergePreconditions(rec *RaceRecord) error {
	if rec.Repo == "" {
		return errors.New("cannot merge: race record has no repository path")
	}
	if fi, err := os.Stat(rec.Repo); err != nil || !fi.IsDir() {
		return fmt.Errorf("cannot merge: repository %s does not exist", rec.Repo)
	}
	if rec.BaseBranch == "" || rec.BaseBranch == "HEAD" {
		return fmt.Errorf("cannot merge: race %s started from a detached HEAD, so there is no branch to merge into (merge branch manually)", rec.ID)
	}
	out, err := git(rec.Repo, "symbolic-ref", "--short", "-q", "HEAD")
	cur := strings.TrimSpace(out)
	if err != nil || cur == "" {
		return fmt.Errorf("cannot merge: %s has a detached HEAD; check out %s first", rec.Repo, rec.BaseBranch)
	}
	if cur != rec.BaseBranch {
		return fmt.Errorf("cannot merge: %s is on branch %q but race %s started from %q; check out %s first",
			rec.Repo, cur, rec.ID, rec.BaseBranch, rec.BaseBranch)
	}
	status, err := GitStatus(rec.Repo)
	if err != nil {
		return fmt.Errorf("cannot merge: %w", err)
	}
	if status != "" {
		return fmt.Errorf("cannot merge: %s has uncommitted changes; commit or stash them first", rec.Repo)
	}
	return nil
}

// Pick keeps the winner's branch (optionally merging it into the base branch)
// and discards every other entry. Merge preconditions are verified before
// anything is modified.
func Pick(rec *RaceRecord, entryQuery string, opts PickOpts) (*PickResult, error) {
	plan, err := PlanPick(rec, entryQuery, opts.Merge)
	if err != nil {
		return nil, err
	}
	killFn := opts.KillSession
	if killFn == nil {
		killFn = backend.Kill
	}
	winner := plan.Winner
	res := &PickResult{RaceID: rec.ID, Winner: winner}

	// Make sure there is a branch to keep before destroying anything.
	tip, err := resolveWinnerTip(rec, &winner)
	if err != nil {
		return nil, err
	}
	res.Winner = winner

	// Step 1: commit leftovers so nothing is lost.
	if winner.Worktree != "" && dirExists(winner.Worktree) {
		status, err := GitStatus(winner.Worktree)
		if err != nil {
			return nil, fmt.Errorf("inspect winner worktree: %w", err)
		}
		if status != "" {
			if _, err := git(winner.Worktree, "add", "-A"); err != nil {
				return nil, fmt.Errorf("stage winner changes: %w", err)
			}
			msg := fmt.Sprintf("race %s: %s — %s", rec.ID, winner.Entry, firstLine(rec.Task, maxCommitSubjectRunes))
			if strings.TrimSpace(rec.Task) == "" {
				msg = fmt.Sprintf("race %s: %s", rec.ID, winner.Entry)
			}
			if _, err := git(winner.Worktree, "commit", "-q", "--no-verify", "-m", msg); err != nil {
				return nil, fmt.Errorf("commit winner changes: %w", err)
			}
			res.CommittedLeftovers = true
			if sha, err := revParse(rec.Repo, "refs/heads/"+winner.Branch); err == nil {
				tip = sha
			}
		}
	}

	// Step 2: discard losers.
	for _, l := range plan.Losers {
		protected := []string{winner.Branch, rec.BaseBranch}
		_, _, _, warns := discardEntry(rec, l, killFn, protected)
		res.Warnings = append(res.Warnings, warns...)
		res.DiscardedLosers = append(res.DiscardedLosers, l.Entry)
	}

	// Step 3: tear down the winner but keep its branch. The tip is captured
	// first because backend.Kill deletes branches with no commits ahead of base.
	if err := killFn(winner.Session); err != nil && !errors.Is(err, state.ErrNotFound) {
		res.Warnings = append(res.Warnings, fmt.Sprintf("kill session %s: %v", winner.Session, err))
	}
	if winner.Worktree != "" && dirExists(winner.Worktree) && !samePath(winner.Worktree, rec.Repo) {
		if _, err := git(rec.Repo, "worktree", "remove", "--force", winner.Worktree); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("remove worktree %s: %v", winner.Worktree, err))
		}
	}
	_, _ = git(rec.Repo, "worktree", "prune")
	if !branchExists(rec.Repo, winner.Branch) {
		if _, err := git(rec.Repo, "branch", winner.Branch, tip); err != nil {
			return res, fmt.Errorf("winner branch %s was removed and could not be recreated at %s: %w", winner.Branch, tip, err)
		}
		res.Warnings = append(res.Warnings, fmt.Sprintf("recreated branch %s at %s", winner.Branch, shortSHA(tip)))
	}

	// Step 4: record, then optionally merge.
	rec.Winner = winner.Entry
	now := time.Now()
	rec.PickedAt = &now
	if err := SaveRecord(rec); err != nil {
		return res, fmt.Errorf("save race record: %w", err)
	}
	res.BranchKept = winner.Branch
	if !opts.Merge {
		return res, nil
	}

	if _, err := git(rec.Repo, "merge", "--no-ff", "--no-edit", winner.Branch); err != nil {
		_, _ = git(rec.Repo, "merge", "--abort") // errors if no merge is in progress
		if serr := SaveRecord(rec); serr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("save race record: %v", serr))
		}
		return res, fmt.Errorf("merge %s into %s failed (merge aborted; branch %s kept): %w",
			winner.Branch, rec.BaseBranch, winner.Branch, err)
	}
	res.Merged = true
	return res, nil
}

// resolveWinnerTip makes sure winner.Branch exists and returns its tip SHA.
// A missing branch is recreated from the worktree's HEAD (or the base commit
// when there is no worktree). It runs before anything is discarded.
func resolveWinnerTip(rec *RaceRecord, winner *EntryRecord) (string, error) {
	if winner.Branch == "" && winner.Worktree != "" && dirExists(winner.Worktree) {
		out, err := git(winner.Worktree, "symbolic-ref", "--short", "-q", "HEAD")
		if b := strings.TrimSpace(out); err == nil && b != "" {
			winner.Branch = b
		}
	}
	if winner.Branch == "" {
		return "", fmt.Errorf("entry %s has no branch to keep (its worktree has a detached HEAD)", winner.Entry)
	}
	if sha, err := revParse(rec.Repo, "refs/heads/"+winner.Branch); err == nil {
		return sha, nil
	}
	var sha string
	if winner.Worktree != "" && dirExists(winner.Worktree) {
		if s, err := revParse(winner.Worktree, "HEAD"); err == nil {
			sha = s
		}
	}
	if sha == "" && rec.BaseCommit != "" {
		if s, err := revParse(rec.Repo, rec.BaseCommit+"^{commit}"); err == nil {
			sha = s
		}
	}
	if sha == "" {
		return "", fmt.Errorf("branch %s of entry %s does not exist and cannot be recreated", winner.Branch, winner.Entry)
	}
	if _, err := git(rec.Repo, "branch", winner.Branch, sha); err != nil {
		return "", fmt.Errorf("recreate branch %s: %w", winner.Branch, err)
	}
	return sha, nil
}

// Clean kills every entry's session and force-removes every worktree and
// branch of the race. The race record itself is kept as history.
func Clean(rec *RaceRecord, killSession SessionKiller) (*CleanResult, error) {
	if rec == nil {
		return nil, errors.New("nil race record")
	}
	if killSession == nil {
		killSession = backend.Kill
	}
	res := &CleanResult{RaceID: rec.ID}
	for _, e := range rec.Entries {
		killed, wt, br, warns := discardEntry(rec, e, killSession, []string{rec.BaseBranch})
		if killed {
			res.KilledSessions = append(res.KilledSessions, e.Session)
		}
		if wt {
			res.RemovedWorktrees = append(res.RemovedWorktrees, e.Worktree)
		}
		if br {
			res.DeletedBranches = append(res.DeletedBranches, e.Branch)
		}
		res.Warnings = append(res.Warnings, warns...)
	}
	return res, nil
}

// discardEntry kills the entry's session, force-removes its worktree and
// force-deletes its branch (unless the branch is protected). Failures are
// returned as warnings so one stuck entry cannot block the rest.
func discardEntry(rec *RaceRecord, e EntryRecord, kill SessionKiller, protectedBranches []string) (killed, removedWT, deletedBranch bool, warns []string) {
	if e.Session != "" {
		if err := kill(e.Session); err == nil {
			killed = true
		} else if !errors.Is(err, state.ErrNotFound) {
			warns = append(warns, fmt.Sprintf("kill session %s: %v", e.Session, err))
		}
	}
	if e.Worktree != "" && dirExists(e.Worktree) && !samePath(e.Worktree, rec.Repo) {
		if _, err := git(rec.Repo, "worktree", "remove", "--force", e.Worktree); err != nil {
			warns = append(warns, fmt.Sprintf("remove worktree %s: %v", e.Worktree, err))
		} else {
			removedWT = true
		}
	}
	_, _ = git(rec.Repo, "worktree", "prune")
	if e.Branch != "" && !strings.HasPrefix(e.Branch, "-") && branchExists(rec.Repo, e.Branch) {
		for _, p := range protectedBranches {
			if p != "" && p == e.Branch {
				return
			}
		}
		if _, err := git(rec.Repo, "branch", "-D", e.Branch); err != nil {
			warns = append(warns, fmt.Sprintf("delete branch %s: %v", e.Branch, err))
		} else {
			deletedBranch = true
		}
	}
	return
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func samePath(a, b string) bool {
	if ra, err := filepath.EvalSymlinks(a); err == nil {
		a = ra
	}
	if rb, err := filepath.EvalSymlinks(b); err == nil {
		b = rb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func branchExists(repo, branch string) bool {
	if branch == "" {
		return false
	}
	_, err := git(repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

func revParse(dir, rev string) (string, error) {
	out, err := git(dir, "rev-parse", "--verify", rev)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// firstLine returns the first non-empty line of s, trimmed and cut to at most
// max runes (with an ellipsis when cut).
func firstLine(s string, max int) string {
	line := ""
	for _, l := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			line = t
			break
		}
	}
	if utf8.RuneCountInString(line) <= max {
		return line
	}
	r := []rune(line)
	return strings.TrimSpace(string(r[:max])) + "…"
}
