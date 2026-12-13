package team

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func atomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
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
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

// SaveRun writes run.json atomically.
func SaveRun(run *RunState) error {
	if run == nil {
		return errors.New("nil run state")
	}
	dir, err := RunDir(run.ID)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(run, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(filepath.Join(dir, "run.json"), append(data, '\n'))
}

// LoadRun reads run.json for the given run ID.
func LoadRun(id string) (*RunState, error) {
	dir, err := RunDir(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		return nil, err
	}
	var run RunState
	if err := json.Unmarshal(data, &run); err != nil {
		return nil, fmt.Errorf("parse run %s: %w", id, err)
	}
	if run.Tasks == nil {
		run.Tasks = map[string]*TaskState{}
	}
	if run.Holds == nil {
		run.Holds = map[string]Hold{}
	}
	return &run, nil
}

// SavePlan writes plan.json atomically in the run directory.
func SavePlan(id string, plan *Plan) error {
	if plan == nil {
		return errors.New("nil plan")
	}
	dir, err := RunDir(id)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(filepath.Join(dir, "plan.json"), append(data, '\n'))
}

// LoadPlan reads plan.json for the given run ID.
func LoadPlan(id string) (*Plan, error) {
	dir, err := RunDir(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "plan.json"))
	if err != nil {
		return nil, err
	}
	return ParsePlan(data)
}

// CheckLogPath returns <runDir>/logs/<name>.check.log.
func CheckLogPath(id, name string) (string, error) {
	dir, err := RunDir(id)
	if err != nil {
		return "", err
	}
	safe := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, strings.ToLower(name))
	if safe == "" {
		safe = "check"
	}
	return filepath.Join(dir, "logs", safe+".check.log"), nil
}

// ListRuns returns all valid saved runs sorted newest CreatedAt first.
func ListRuns() ([]*RunState, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var runs []*RunState
	for _, e := range entries {
		if !e.IsDir() || ValidateID(e.Name()) != nil {
			continue
		}
		if r, err := LoadRun(e.Name()); err == nil {
			runs = append(runs, r)
		}
	}
	sort.Slice(runs, func(i, j int) bool {
		if !runs[i].CreatedAt.Equal(runs[j].CreatedAt) {
			return runs[i].CreatedAt.After(runs[j].CreatedAt)
		}
		return runs[i].ID > runs[j].ID
	})
	return runs, nil
}

func resolveRealPath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return filepath.Clean(p)
}

// LatestRunForRepo returns the newest team run associated with repoRoot.
func LatestRunForRepo(repoRoot string) (*RunState, error) {
	want := resolveRealPath(repoRoot)
	runs, err := ListRuns()
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		if resolveRealPath(r.Repo) == want {
			return r, nil
		}
	}
	return nil, fmt.Errorf("no team runs found for %s", repoRoot)
}
