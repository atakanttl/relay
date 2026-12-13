package race

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func setupState(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	return filepath.Join(dir, "relay")
}

func TestPathsAndValidate(t *testing.T) {
	base := setupState(t)
	d, err := Dir()
	if err != nil || d != filepath.Join(base, "races") {
		t.Fatalf("Dir = %q, %v", d, err)
	}
	p, err := RecordPath("r7f3")
	if err != nil || p != filepath.Join(base, "races", "r7f3.json") {
		t.Fatalf("RecordPath = %q, %v", p, err)
	}
	for _, bad := range []string{"", "../x", "A", "a/b", strings.Repeat("a", 33)} {
		if _, err := RecordPath(bad); err == nil {
			t.Errorf("RecordPath(%q) should fail", bad)
		}
		if ValidateID(bad) == nil {
			t.Errorf("ValidateID(%q) should fail", bad)
		}
	}
}

func TestCheckLogRelPath(t *testing.T) {
	cases := map[string]string{
		"codex:astra":                 "races/r1/codex-astra.check.log",
		"Claude:Sonnet":               "races/r1/claude-sonnet.check.log",
		"pi:anthropic/claude--x":      "races/r1/pi-anthropic-claude-x.check.log",
		"::weird::":                   "races/r1/weird.check.log",
		"a_b-c":                       "races/r1/a_b-c.check.log",
		"???":                         "races/r1/entry.check.log",
		"../../etc/passwd":            "races/r1/etc-passwd.check.log",
		"codex:gpt-6.3-astra":         "races/r1/codex-gpt-6-3-astra.check.log",
		"  spaced entry  ":            "races/r1/spaced-entry.check.log",
		"unicode-é":                   "races/r1/unicode.check.log",
		"UPPER_lower:Mixed.Case/path": "races/r1/upper_lower-mixed-case-path.check.log",
	}
	for in, want := range cases {
		if got := CheckLogRelPath("r1", in); got != want {
			t.Errorf("CheckLogRelPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveLogPath(t *testing.T) {
	base := setupState(t)
	got, err := ResolveLogPath("races/r1/a.check.log")
	if err != nil || got != filepath.Join(base, "races", "r1", "a.check.log") {
		t.Fatalf("got %q, %v", got, err)
	}
	abs := filepath.Join(t.TempDir(), "x.log")
	if got, err := ResolveLogPath(abs); err != nil || got != abs {
		t.Fatalf("absolute: got %q, %v", got, err)
	}
	if _, err := ResolveLogPath("../outside.log"); err == nil {
		t.Error("expected escape error")
	}
	if _, err := ResolveLogPath(""); err == nil {
		t.Error("expected empty error")
	}
}

func TestGenerateID(t *testing.T) {
	setupState(t)
	re := regexp.MustCompile(`^r[0-9a-f]{3}$`)
	for i := 0; i < 20; i++ {
		id, err := GenerateID()
		if err != nil {
			t.Fatal(err)
		}
		if !re.MatchString(id) {
			t.Fatalf("bad id %q", id)
		}
		if err := ValidateID(id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGenerateIDAvoidsExistingRecords(t *testing.T) {
	setupState(t)
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		id, err := GenerateID()
		if err != nil {
			t.Fatal(err)
		}
		if seen[id] {
			t.Fatalf("GenerateID returned existing id %q", id)
		}
		seen[id] = true
		if err := SaveRecord(&RaceRecord{ID: id, CreatedAt: time.Now(), Status: StatusRunning}); err != nil {
			t.Fatal(err)
		}
	}
}

func sampleRecord(id string, created time.Time) *RaceRecord {
	picked := created.Add(time.Hour)
	return &RaceRecord{
		ID: id, Task: "Fix flaky test", Repo: "/tmp/repo", BaseBranch: "main", BaseCommit: "abc1234",
		Check: "go test ./...", CreatedAt: created, Status: StatusDone, Winner: "codex:astra", PickedAt: &picked,
		MainRepoWarning: "main checkout changed",
		Entries: []EntryRecord{{
			Entry: "codex:astra", Session: id + "-codex-astra", Brand: "codex", Model: "gpt-6.3-astra", Effort: "high",
			Worktree: "/tmp/repo-relay-x", Branch: "relay/" + id + "-codex-astra", Status: StatusDone,
			DurationMs: 125000, InputTokens: 140000, OutputTokens: 9000, CostUSD: 1.5,
			Diff:  &DiffStat{Files: 1, Insertions: 6, Deletions: 2},
			Check: &CheckResult{ExitCode: 0, DurationMs: 3800, Log: "races/" + id + "/codex-astra.check.log"}, FinalMessage: "done",
		}, {
			Entry: "pi", Session: id + "-pi", Brand: "pi", Model: "m", Status: StatusError, Error: "boom",
		}},
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	setupState(t)
	created := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	rec := sampleRecord("r7f3", created)
	if err := SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	p, _ := RecordPath("r7f3")
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("file perm = %v", st.Mode().Perm())
	}
	dst, _ := os.Stat(filepath.Dir(p))
	if dst.Mode().Perm() != 0o700 {
		t.Errorf("dir perm = %v", dst.Mode().Perm())
	}
	ents, _ := os.ReadDir(filepath.Dir(p))
	if len(ents) != 1 {
		t.Errorf("temp files left behind: %v", ents)
	}

	got, err := LoadRecord("r7f3")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != rec.ID || got.Task != rec.Task || got.Check != rec.Check || !got.CreatedAt.Equal(created) ||
		got.PickedAt == nil || !got.PickedAt.Equal(*rec.PickedAt) || got.Winner != "codex:astra" ||
		got.MainRepoWarning != rec.MainRepoWarning || len(got.Entries) != 2 {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	e := got.Entries[0]
	if e.Diff == nil || *e.Diff != *rec.Entries[0].Diff || e.Check == nil || *e.Check != *rec.Entries[0].Check ||
		e.CostUSD != 1.5 || e.InputTokens != 140000 || e.Effort != "high" {
		t.Fatalf("entry mismatch: %+v", e)
	}

	// Overwrite works.
	rec.Status = StatusRunning
	if err := SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if got, _ := LoadRecord("r7f3"); got.Status != StatusRunning {
		t.Errorf("status = %q", got.Status)
	}
}

func TestSaveRecordOmitEmpty(t *testing.T) {
	setupState(t)
	rec := &RaceRecord{ID: "r1", CreatedAt: time.Now(), Status: StatusRunning, Entries: []EntryRecord{{Entry: "pi", Session: "r1-pi", Brand: "pi", Model: "m", Status: StatusRunning}}}
	if err := SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	p, _ := RecordPath("r1")
	data, _ := os.ReadFile(p)
	for _, key := range []string{`"check"`, `"winner"`, `"picked_at"`, `"main_repo_warning"`, `"effort"`, `"worktree"`, `"diff"`, `"duration_ms"`, `"error"`} {
		if strings.Contains(string(data), key) {
			t.Errorf("expected %s omitted:\n%s", key, data)
		}
	}
}

func TestSaveRecordValidation(t *testing.T) {
	setupState(t)
	if err := SaveRecord(nil); err == nil {
		t.Error("nil record should fail")
	}
	if err := SaveRecord(&RaceRecord{ID: "../evil"}); err == nil {
		t.Error("bad id should fail")
	}
}

func TestLoadRecordMissingAndInvalid(t *testing.T) {
	setupState(t)
	if _, err := LoadRecord("nope"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("want ErrNotExist, got %v", err)
	}
	if _, err := LoadRecord("../x"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Errorf("want validation error, got %v", err)
	}
	p, _ := RecordPath("bad")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	_ = os.WriteFile(p, []byte("{not json"), 0o600)
	if _, err := LoadRecord("bad"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Errorf("want parse error, got %v", err)
	}
}

func TestListRecords(t *testing.T) {
	setupState(t)
	recs, err := ListRecords()
	if err != nil || recs == nil || len(recs) != 0 {
		t.Fatalf("empty list: %v %v", recs, err)
	}

	now := time.Now().UTC()
	for id, off := range map[string]time.Duration{"old": -48 * time.Hour, "mid": -time.Hour, "new": 0} {
		if err := SaveRecord(sampleRecord(id, now.Add(off))); err != nil {
			t.Fatal(err)
		}
	}
	// Noise: log dir, non-json, corrupt json, invalid id.
	dir, _ := Dir()
	_ = os.MkdirAll(filepath.Join(dir, "new"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "corrupt.json"), []byte("{"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "BAD.json"), []byte("{}"), 0o600)

	recs, err = ListRecords()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range recs {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, ",") != "new,mid,old" {
		t.Fatalf("order = %v", ids)
	}
}

func TestFindEntry(t *testing.T) {
	rec := &RaceRecord{ID: "r1", Entries: []EntryRecord{
		{Entry: "claude:sonnet", Session: "r1-claude-sonnet", Brand: "claude"},
		{Entry: "codex:astra", Session: "r1-codex-astra", Brand: "codex"},
		{Entry: "codex:luna", Session: "r1-codex-luna", Brand: "codex"},
		{Entry: "pi", Session: "r1-pi", Brand: "pi"},
	}}
	for query, want := range map[string]int{
		"claude:sonnet": 0, "r1-codex-luna": 2, "codex:astra": 1, "claude": 0, "pi": 3, " pi ": 3,
	} {
		i, e, err := FindEntry(rec, query)
		if err != nil || i != want || e != &rec.Entries[want] {
			t.Errorf("FindEntry(%q) = %d, %v, %v; want %d", query, i, e, err, want)
		}
	}
	if _, _, err := FindEntry(rec, "codex"); err == nil || !strings.Contains(err.Error(), "ambiguous") ||
		!strings.Contains(err.Error(), "codex:astra") || !strings.Contains(err.Error(), "codex:luna") {
		t.Errorf("ambiguous error = %v", err)
	}
	if _, _, err := FindEntry(rec, "agy"); err == nil || !strings.Contains(err.Error(), "no entry") {
		t.Errorf("missing error = %v", err)
	}
	if _, _, err := FindEntry(rec, ""); err == nil {
		t.Error("empty query should fail")
	}
	if _, _, err := FindEntry(nil, "x"); err == nil {
		t.Error("nil record should fail")
	}
}
