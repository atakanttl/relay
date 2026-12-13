// Package race implements the domain logic for `relay race`: race records,
// agent spec parsing, scoreboard ordering and git/check measurement.
package race

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/state"
)

// Race and entry statuses.
const (
	StatusRunning = "running"
	StatusDone    = "done"
	StatusError   = "error"
	StatusTimeout = "timeout"
)

// RaceRecord is the persisted description of one race (design doc §5.4).
type RaceRecord struct {
	ID              string        `json:"id"`
	Task            string        `json:"task"`
	Repo            string        `json:"repo"`
	BaseBranch      string        `json:"base_branch"`
	BaseCommit      string        `json:"base_commit"`
	Check           string        `json:"check,omitempty"`
	CreatedAt       time.Time     `json:"created_at"`
	Status          string        `json:"status"` // "running" or "done"
	Winner          string        `json:"winner,omitempty"`
	PickedAt        *time.Time    `json:"picked_at,omitempty"`
	MainRepoWarning string        `json:"main_repo_warning,omitempty"`
	Entries         []EntryRecord `json:"entries"`
}

// EntryRecord is one agent's run within a race.
type EntryRecord struct {
	Entry        string       `json:"entry"`
	Session      string       `json:"session"`
	Brand        string       `json:"brand"`
	Model        string       `json:"model"`
	Effort       string       `json:"effort,omitempty"`
	Worktree     string       `json:"worktree,omitempty"`
	Branch       string       `json:"branch,omitempty"`
	Status       string       `json:"status"` // "running", "done", "error" or "timeout"
	Error        string       `json:"error,omitempty"`
	DurationMs   int64        `json:"duration_ms,omitempty"`
	InputTokens  int          `json:"input_tokens,omitempty"`
	OutputTokens int          `json:"output_tokens,omitempty"`
	CostUSD      float64      `json:"cost_usd,omitempty"`
	Diff         *DiffStat    `json:"diff,omitempty"`
	Check        *CheckResult `json:"check,omitempty"`
	FinalMessage string       `json:"final_message,omitempty"`
}

// DiffStat summarises changes relative to the race base commit.
type DiffStat struct {
	Files      int `json:"files"`
	Insertions int `json:"insertions"`
	Deletions  int `json:"deletions"`
}

// CheckResult is the outcome of the user's check command in an entry's worktree.
type CheckResult struct {
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	Log        string `json:"log,omitempty"` // path relative to state.Dir() (or absolute)
}

// Dir returns the directory holding race records: <state.Dir()>/races.
func Dir() (string, error) {
	base, err := state.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "races"), nil
}

// ValidateID checks a race id against the session-name grammar.
func ValidateID(id string) error {
	return state.ValidateName(id)
}

// RecordPath returns <state.Dir()>/races/<id>.json for a valid id.
func RecordPath(id string) (string, error) {
	if err := ValidateID(id); err != nil {
		return "", err
	}
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, id+".json"), nil
}

var (
	unsafeEntryRe = regexp.MustCompile(`[^a-z0-9_-]`)
	multiDashRe   = regexp.MustCompile(`-{2,}`)
)

// CheckLogRelPath returns the state-relative check log path for an entry:
// races/<id>/<safeEntry>.check.log.
func CheckLogRelPath(id, entry string) string {
	safe := unsafeEntryRe.ReplaceAllString(strings.ToLower(entry), "-")
	safe = multiDashRe.ReplaceAllString(safe, "-")
	safe = strings.Trim(safe, "-")
	if safe == "" {
		safe = "entry"
	}
	return filepath.ToSlash(filepath.Join("races", id, safe+".check.log"))
}

// ResolveLogPath resolves a record log path relative to state.Dir().
// Absolute paths are returned as-is.
func ResolveLogPath(rel string) (string, error) {
	if rel == "" {
		return "", errors.New("empty log path")
	}
	if filepath.IsAbs(rel) {
		return rel, nil
	}
	base, err := state.Dir()
	if err != nil {
		return "", err
	}
	full := filepath.Join(base, filepath.FromSlash(rel))
	if r, err := filepath.Rel(base, full); err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("log path %q escapes the relay state directory", rel)
	}
	return full, nil
}

// GenerateID returns "r" + 3 random lowercase hex characters that does not
// collide with an existing record file.
func GenerateID() (string, error) {
	for attempt := 0; attempt < 64; attempt++ {
		var b [2]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		id := "r" + hex.EncodeToString(b[:])[:3]
		p, err := RecordPath(id)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
			return id, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", errors.New("could not generate a unique race id (too many existing races; pass --name)")
}

// SaveRecord atomically writes rec to its record file (0600, in a 0700 dir).
func SaveRecord(rec *RaceRecord) error {
	if rec == nil {
		return errors.New("nil race record")
	}
	p, err := RecordPath(rec.ID)
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, "."+rec.ID+".*.tmp")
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
	if err := os.Rename(tmpName, p); err != nil {
		cleanup()
		return err
	}
	return nil
}

// LoadRecord reads a race record. A missing record wraps os.ErrNotExist.
func LoadRecord(id string) (*RaceRecord, error) {
	p, err := RecordPath(id)
	if err != nil {
		return nil, err
	}
	return loadRecordFile(p, id)
}

func loadRecordFile(p, id string) (*RaceRecord, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("race %q not found: %w", id, os.ErrNotExist)
		}
		return nil, err
	}
	var rec RaceRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("parse race record %s: %w", p, err)
	}
	return &rec, nil
}

// ListRecords returns all race records, newest CreatedAt first. A missing
// races directory yields an empty slice. Unreadable or malformed record files
// are skipped so one bad file cannot hide the rest of the history.
func ListRecords() ([]*RaceRecord, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []*RaceRecord{}, nil
		}
		return nil, err
	}
	out := make([]*RaceRecord, 0, len(ents))
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if ValidateID(id) != nil {
			continue
		}
		rec, err := loadRecordFile(filepath.Join(dir, name), id)
		if err != nil {
			continue
		}
		out = append(out, rec)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// FindEntry locates an entry by exact Entry, exact Session, or an unambiguous
// Brand. It returns the entry's index and a pointer into rec.Entries.
func FindEntry(rec *RaceRecord, query string) (int, *EntryRecord, error) {
	if rec == nil {
		return -1, nil, errors.New("nil race record")
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return -1, nil, errors.New("empty entry name")
	}
	for i := range rec.Entries {
		if rec.Entries[i].Entry == q || rec.Entries[i].Session == q {
			return i, &rec.Entries[i], nil
		}
	}
	var matches []int
	for i := range rec.Entries {
		if rec.Entries[i].Brand == q {
			matches = append(matches, i)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], &rec.Entries[matches[0]], nil
	case 0:
		names := make([]string, len(rec.Entries))
		for i, e := range rec.Entries {
			names[i] = e.Entry
		}
		return -1, nil, fmt.Errorf("race %s has no entry %q (entries: %s)", rec.ID, q, strings.Join(names, ", "))
	default:
		names := make([]string, len(matches))
		for i, idx := range matches {
			names[i] = rec.Entries[idx].Entry
		}
		return -1, nil, fmt.Errorf("entry %q is ambiguous in race %s (matches: %s)", q, rec.ID, strings.Join(names, ", "))
	}
}
