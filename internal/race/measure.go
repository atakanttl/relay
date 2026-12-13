package race

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/atakanttl/relay/internal/backend"
)

// checkKillGrace is how long a timed-out check's process group gets after
// SIGTERM before SIGKILL. Variable so tests can shorten it.
var checkKillGrace = 2 * time.Second

// RepoInfo describes the main checkout at race start.
type RepoInfo struct {
	Root        string
	Branch      string // "HEAD" when detached
	Commit      string // full SHA of HEAD
	ShortCommit string // first 7 characters of Commit
	Status      string // `git status --porcelain` output (trailing newlines trimmed)
}

// git runs a git command (repo-override env stripped, C locale so output is
// parseable) and returns stdout. stderr is folded into the error.
func git(dir string, args ...string) (string, error) {
	return gitWithEnv(dir, nil, args...)
}

func gitWithEnv(dir string, extraEnv []string, args ...string) (string, error) {
	cmd := backend.GitCmd(dir, args...)
	cmd.Env = append(cmd.Env, "LC_ALL=C")
	cmd.Env = append(cmd.Env, extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return stdout.String(), fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return stdout.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return stdout.String(), nil
}

// InspectRepo verifies cwd is inside a git repo with at least one commit and
// reports its root, branch, HEAD and working-tree status.
func InspectRepo(cwd string) (*RepoInfo, error) {
	root, err := git(cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("relay race requires a git repository (%s is not in one): %w", cwd, err)
	}
	root = strings.TrimSpace(root)
	if root == "" {
		return nil, fmt.Errorf("could not determine git root for %s", cwd)
	}
	commit, err := git(root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, fmt.Errorf("relay race requires at least one commit in %s (make an initial commit first): %w", root, err)
	}
	commit = strings.TrimSpace(commit)

	branch := "HEAD"
	if out, err := git(root, "symbolic-ref", "--short", "-q", "HEAD"); err == nil {
		if b := strings.TrimSpace(out); b != "" {
			branch = b
		}
	}
	status, err := GitStatus(root)
	if err != nil {
		return nil, err
	}
	short := commit
	if len(short) > 7 {
		short = short[:7]
	}
	return &RepoInfo{Root: root, Branch: branch, Commit: commit, ShortCommit: short, Status: status}, nil
}

// GitStatus returns `git status --porcelain` for dir with trailing newlines
// trimmed (leading spaces are significant and preserved).
func GitStatus(dir string) (string, error) {
	out, err := git(dir, "status", "--porcelain")
	if err != nil {
		return "", err
	}
	return strings.TrimRight(out, "\n"), nil
}

func checkBase(baseCommit string) error {
	if strings.TrimSpace(baseCommit) == "" {
		return errors.New("empty base commit")
	}
	if strings.HasPrefix(baseCommit, "-") {
		return fmt.Errorf("invalid base commit %q", baseCommit)
	}
	return nil
}

// diffOut runs `git diff <flags> <base> --` including untracked files without
// mutating the worktree's real git index (uses a temporary copy of GIT_INDEX_FILE).
func diffOut(worktree, baseCommit string, flags ...string) (string, error) {
	if err := checkBase(baseCommit); err != nil {
		return "", err
	}
	idxOut, err := git(worktree, "rev-parse", "--git-path", "index")
	if err != nil {
		return "", err
	}
	realIdx := strings.TrimSpace(idxOut)
	if !filepath.IsAbs(realIdx) {
		realIdx = filepath.Join(worktree, realIdx)
	}
	tmp, err := os.CreateTemp("", "relay-index-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	data, readErr := os.ReadFile(realIdx)
	if readErr == nil {
		if _, werr := tmp.Write(data); werr != nil {
			_ = tmp.Close()
			return "", werr
		}
		if cerr := tmp.Close(); cerr != nil {
			return "", cerr
		}
	} else if errors.Is(readErr, os.ErrNotExist) {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	} else {
		_ = tmp.Close()
		return "", readErr
	}

	idxEnv := []string{"GIT_INDEX_FILE=" + tmpPath}
	if _, err := gitWithEnv(worktree, idxEnv, "add", "-A", "--intent-to-add"); err != nil {
		return "", err
	}
	args := append([]string{"diff", "--no-color", "--no-ext-diff"}, flags...)
	args = append(args, baseCommit, "--")
	return gitWithEnv(worktree, idxEnv, args...)
}

var (
	shortFilesRe = regexp.MustCompile(`(\d+) files? changed`)
	shortInsRe   = regexp.MustCompile(`(\d+) insertions?\(\+\)`)
	shortDelRe   = regexp.MustCompile(`(\d+) deletions?\(-\)`)
)

// MeasureDiff reports files/insertions/deletions of worktree versus baseCommit,
// covering commits, uncommitted changes and untracked files.
func MeasureDiff(worktree, baseCommit string) (*DiffStat, error) {
	out, err := diffOut(worktree, baseCommit, "--shortstat")
	if err != nil {
		return nil, err
	}
	return parseShortstat(out), nil
}

func parseShortstat(s string) *DiffStat {
	d := &DiffStat{}
	num := func(re *regexp.Regexp) int {
		if m := re.FindStringSubmatch(s); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n
		}
		return 0
	}
	d.Files, d.Insertions, d.Deletions = num(shortFilesRe), num(shortInsRe), num(shortDelRe)
	return d
}

// DiffStatText returns `git diff --stat <baseCommit>` output for the worktree.
func DiffStatText(worktree, baseCommit string) (string, error) {
	return diffOut(worktree, baseCommit, "--stat")
}

// DiffFull returns the complete `git diff <baseCommit>` for the worktree.
func DiffFull(worktree, baseCommit string) (string, error) {
	return diffOut(worktree, baseCommit)
}

// RunCheck runs `sh -c checkCmd` in worktree, writing combined stdout+stderr to
// logAbsPath. On timeout (timeout > 0) the whole process group gets SIGTERM,
// then SIGKILL after a short grace period, and TimedOut is set. If ctx is
// cancelled the group is killed and ctx's error is returned.
func RunCheck(ctx context.Context, worktree, checkCmd string, timeout time.Duration, logAbsPath string) (*CheckResult, error) {
	if strings.TrimSpace(checkCmd) == "" {
		return nil, errors.New("empty check command")
	}
	if err := os.MkdirAll(filepath.Dir(logAbsPath), 0o700); err != nil {
		return nil, err
	}
	logf, err := os.OpenFile(logAbsPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	defer logf.Close()
	_ = logf.Chmod(0o600) // file may have pre-existed with looser permissions

	runCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	cmd := exec.Command("sh", "-c", checkCmd)
	cmd.Dir = worktree
	cmd.Env = backend.CleanGitEnv(os.Environ())
	cmd.Stdin = nil
	// Same *os.File for both streams: no copy goroutines, so Wait can't hang on
	// grandchildren that inherit the descriptors, and output stays interleaved.
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start check: %w", err)
	}
	pgid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	res := &CheckResult{}
	var waitErr error
	select {
	case waitErr = <-done:
	case <-runCtx.Done():
		exited := false
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		select {
		case waitErr = <-done:
			exited = true
		case <-time.After(checkKillGrace):
		}
		// Always SIGKILL the group: the leader may have exited on SIGTERM while
		// children that ignore it survive.
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		if !exited {
			select {
			case waitErr = <-done:
			case <-time.After(5 * time.Second):
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		res.TimedOut = true
	}
	res.DurationMs = time.Since(start).Milliseconds()

	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode() // -1 if killed by a signal
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			return nil, fmt.Errorf("run check: %w", waitErr)
		}
	}
	if res.TimedOut && res.ExitCode == 0 {
		res.ExitCode = -1
	}
	return res, nil
}

// TailFile returns the last `lines` lines of the file at path (without a
// trailing newline). It reads backwards so large logs stay cheap.
func TailFile(path string, lines int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if lines <= 0 {
		return "", nil
	}
	st, err := f.Stat()
	if err != nil {
		return "", err
	}

	const chunk = 8192
	var buf []byte
	pos := st.Size()
	for pos > 0 {
		n := int64(chunk)
		if n > pos {
			n = pos
		}
		pos -= n
		b := make([]byte, n)
		if _, err := f.ReadAt(b, pos); err != nil {
			return "", err
		}
		buf = append(b, buf...)
		if bytes.Count(bytes.TrimRight(buf, "\n"), []byte("\n")) >= lines {
			break
		}
	}
	t := bytes.TrimRight(buf, "\n")
	if bytes.Count(t, []byte("\n")) >= lines {
		idx := len(t)
		for i := 0; i < lines; i++ {
			idx = bytes.LastIndexByte(t[:idx], '\n')
		}
		t = t[idx+1:]
	}
	return string(t), nil
}
