package team

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/atakanttl/relay/internal/state"
)

// ErrRunnerAlreadyActive is returned by AcquireRunnerLock when another runner
// already holds the run's lock (§11: one runner per run).
var ErrRunnerAlreadyActive = errors.New("team runner already active for this run")

// atomicWriteFile writes data to path atomically: a temp file in the same
// directory (0600) is fully written and synced, then renamed over the target.
// Parent directories are created 0700. Readers never observe a partial file.
func atomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

// writeJSONFile marshals v indented and writes it atomically.
func writeJSONFile(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return atomicWriteFile(path, data)
}

// SaveRun atomically writes run to <runDir>/run.json (0600 in a 0700 dir).
// Written by the runner only (§11).
func SaveRun(run *RunState) error {
	if run == nil {
		return errors.New("nil run state")
	}
	dir, err := RunDir(run.ID)
	if err != nil {
		return err
	}
	return writeJSONFile(filepath.Join(dir, "run.json"), run)
}

// LoadRun reads a run's run.json. A missing run wraps os.ErrNotExist.
func LoadRun(id string) (*RunState, error) {
	dir, err := RunDir(id)
	if err != nil {
		return nil, err
	}
	return loadRunFile(filepath.Join(dir, "run.json"), id)
}

func loadRunFile(p, id string) (*RunState, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("team run %q not found: %w", id, os.ErrNotExist)
		}
		return nil, err
	}
	var run RunState
	if err := json.Unmarshal(data, &run); err != nil {
		return nil, fmt.Errorf("parse run state %s: %w", p, err)
	}
	return &run, nil
}

// SavePlan atomically writes plan to <runDir>/plan.json (§8).
func SavePlan(id string, plan *Plan) error {
	if plan == nil {
		return errors.New("nil plan")
	}
	dir, err := RunDir(id)
	if err != nil {
		return err
	}
	return writeJSONFile(filepath.Join(dir, "plan.json"), plan)
}

// LoadPlan reads a run's plan.json. A missing plan wraps os.ErrNotExist.
func LoadPlan(id string) (*Plan, error) {
	dir, err := RunDir(id)
	if err != nil {
		return nil, err
	}
	p := filepath.Join(dir, "plan.json")
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("plan for run %q not found: %w", id, os.ErrNotExist)
		}
		return nil, err
	}
	var plan Plan
	if err := json.Unmarshal(data, &plan); err != nil {
		return nil, fmt.Errorf("parse plan %s: %w", p, err)
	}
	return &plan, nil
}

// SaveSpec snapshots spec content to <runDir>/spec.md (0600) and returns its
// path (§7.1).
func SaveSpec(id, content string) (string, error) {
	dir, err := RunDir(id)
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "spec.md")
	if err := atomicWriteFile(p, []byte(content)); err != nil {
		return "", err
	}
	return p, nil
}

// LoadSpecContent reads a run's snapshotted spec. Missing wraps os.ErrNotExist.
func LoadSpecContent(id string) (string, error) {
	dir, err := RunDir(id)
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "spec.md")
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("spec for run %q not found: %w", id, os.ErrNotExist)
		}
		return "", err
	}
	return string(data), nil
}

// SaveBrief writes a generated worker brief to <runDir>/briefs/<taskID>.md
// (§7.5) and returns its path.
func SaveBrief(id, taskID, content string) (string, error) {
	if err := state.ValidateName(taskID); err != nil {
		return "", fmt.Errorf("invalid task id %q for brief: %w", taskID, err)
	}
	dir, err := RunDir(id)
	if err != nil {
		return "", err
	}
	briefs := filepath.Join(dir, "briefs")
	if err := os.MkdirAll(briefs, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(briefs, taskID+".md")
	if err := atomicWriteFile(p, []byte(content)); err != nil {
		return "", err
	}
	return p, nil
}

// CheckLogPath returns <runDir>/logs/<name>.check.log for check output (§11).
func CheckLogPath(id, name string) (string, error) {
	if err := state.ValidateName(name); err != nil {
		return "", fmt.Errorf("invalid check log name %q: %w", name, err)
	}
	dir, err := RunDir(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "logs", name+".check.log"), nil
}

// ListRuns returns all readable runs, newest CreatedAt first. A missing teams
// directory yields an empty slice. Unreadable or corrupt run directories are
// skipped so one bad run cannot hide the rest of the history.
func ListRuns() ([]*RunState, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []*RunState{}, nil
		}
		return nil, err
	}
	out := make([]*RunState, 0, len(ents))
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		run, err := loadRunFile(filepath.Join(dir, e.Name(), "run.json"), e.Name())
		if err != nil {
			continue
		}
		out = append(out, run)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// LatestRunForRepo returns the newest run whose Repo matches repoRoot after
// symlink resolution on both sides. No match wraps os.ErrNotExist.
func LatestRunForRepo(repoRoot string) (*RunState, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return nil, errors.New("empty repository path")
	}
	runs, err := ListRuns()
	if err != nil {
		return nil, err
	}
	target := resolvePath(repoRoot)
	for _, run := range runs {
		if run.Repo == "" {
			continue
		}
		if resolvePath(run.Repo) == target {
			return run, nil
		}
	}
	return nil, fmt.Errorf("no team run found for repo %s: %w", repoRoot, os.ErrNotExist)
}

// resolvePath cleans p and resolves symlinks when the path exists.
func resolvePath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(r)
	}
	return filepath.Clean(p)
}

// RunnerLock is an advisory exclusive lock ensuring one runner process per run
// (§11). The lock file is kept stable (never unlinked while held) so
// concurrent probes always flock the same inode.
type RunnerLock struct {
	path string
	file *os.File
}

func runnerLockPath(id string) (string, error) {
	dir, err := RunDir(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "runner.lock"), nil
}

// AcquireRunnerLock takes the run's exclusive lock non-blockingly
// (LOCK_EX|LOCK_NB). It returns an error wrapping ErrRunnerAlreadyActive
// when another runner holds it.
func AcquireRunnerLock(id string) (*RunnerLock, error) {
	p, err := runnerLockPath(id)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open runner lock %s: %w", p, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("team run %s: %w", id, ErrRunnerAlreadyActive)
		}
		return nil, fmt.Errorf("lock %s: %w", p, err)
	}
	return &RunnerLock{path: p, file: f}, nil
}

// Release unlocks and closes the lock. It is safe to call more than once.
func (l *RunnerLock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	unlockErr := syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	closeErr := l.file.Close()
	l.file = nil
	if unlockErr != nil {
		return fmt.Errorf("unlock runner lock %s: %w", l.path, unlockErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close runner lock %s: %w", l.path, closeErr)
	}
	return nil
}

// IsRunnerAlive reports whether a runner currently holds the run's lock: it
// probes LOCK_EX|LOCK_NB and immediately unlocks when the probe succeeds
// (meaning no runner is alive).
func IsRunnerAlive(id string) bool {
	p, err := runnerLockPath(id)
	if err != nil {
		return false
	}
	f, err := os.OpenFile(p, os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		// The probe could not take the lock: treat the runner as alive.
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}
