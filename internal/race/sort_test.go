package race

import (
	"strings"
	"testing"
)

func order(es []EntryRecord) string {
	var n []string
	for _, e := range es {
		n = append(n, e.Entry)
	}
	return strings.Join(n, ",")
}

func pass() *CheckResult    { return &CheckResult{ExitCode: 0} }
func fail() *CheckResult    { return &CheckResult{ExitCode: 1} }
func timeout() *CheckResult { return &CheckResult{ExitCode: -1, TimedOut: true} }

func TestSortCheckRank(t *testing.T) {
	es := []EntryRecord{
		{Entry: "none", Status: StatusDone},
		{Entry: "fail", Status: StatusDone, Check: fail()},
		{Entry: "timedout", Status: StatusDone, Check: timeout()},
		{Entry: "pass", Status: StatusDone, Check: pass()},
	}
	SortEntries(es)
	if got := order(es); got != "pass,fail,timedout,none" {
		t.Fatalf("order = %s", got)
	}
	// A timed-out check with exit 0 is still not a pass.
	if checkRank(&EntryRecord{Check: &CheckResult{ExitCode: 0, TimedOut: true}}) != 1 {
		t.Error("timed out exit 0 must rank as failed")
	}
}

func TestSortCheckBeatsStatusAndDiff(t *testing.T) {
	es := []EntryRecord{
		{Entry: "done-nocheck-small", Status: StatusDone, Diff: &DiffStat{1, 1, 0}, DurationMs: 1},
		{Entry: "timeout-pass", Status: StatusTimeout, Check: pass(), Diff: &DiffStat{9, 900, 9}, DurationMs: 99999},
	}
	SortEntries(es)
	if got := order(es); got != "timeout-pass,done-nocheck-small" {
		t.Fatalf("order = %s", got)
	}
}

func TestSortStatusRank(t *testing.T) {
	es := []EntryRecord{
		{Entry: "other", Status: StatusRunning},
		{Entry: "error", Status: StatusError},
		{Entry: "timeout", Status: StatusTimeout},
		{Entry: "done", Status: StatusDone},
	}
	SortEntries(es)
	if got := order(es); got != "done,timeout,error,other" {
		t.Fatalf("order = %s", got)
	}
}

func TestSortStatusBeatsDiff(t *testing.T) {
	es := []EntryRecord{
		{Entry: "err-small", Status: StatusError, Check: fail(), Diff: &DiffStat{1, 1, 1}},
		{Entry: "done-big", Status: StatusDone, Check: fail(), Diff: &DiffStat{10, 500, 500}},
	}
	SortEntries(es)
	if got := order(es); got != "done-big,err-small" {
		t.Fatalf("order = %s", got)
	}
}

func TestSortDiffSize(t *testing.T) {
	es := []EntryRecord{
		{Entry: "nodiff", Status: StatusDone},
		{Entry: "big", Status: StatusDone, Diff: &DiffStat{5, 120, 33}},
		{Entry: "small", Status: StatusDone, Diff: &DiffStat{1, 6, 2}},
		{Entry: "mid-more-files", Status: StatusDone, Diff: &DiffStat{4, 20, 10}},
		{Entry: "mid-fewer-files", Status: StatusDone, Diff: &DiffStat{2, 25, 5}},
	}
	SortEntries(es)
	if got := order(es); got != "small,mid-fewer-files,mid-more-files,big,nodiff" {
		t.Fatalf("order = %s", got)
	}
}

func TestSortDuration(t *testing.T) {
	d := &DiffStat{1, 1, 1}
	es := []EntryRecord{
		{Entry: "zero", Status: StatusDone, Diff: d, DurationMs: 0},
		{Entry: "slow", Status: StatusDone, Diff: d, DurationMs: 9000},
		{Entry: "neg", Status: StatusDone, Diff: d, DurationMs: -5},
		{Entry: "fast", Status: StatusDone, Diff: d, DurationMs: 1000},
	}
	SortEntries(es)
	got := order(es)
	if !strings.HasPrefix(got, "fast,slow,") {
		t.Fatalf("order = %s", got)
	}
}

func TestSortStableOnFullTie(t *testing.T) {
	es := []EntryRecord{{Entry: "a"}, {Entry: "b"}, {Entry: "c"}}
	SortEntries(es)
	if got := order(es); got != "a,b,c" {
		t.Fatalf("order = %s", got)
	}
	SortEntries(nil)
	SortEntries([]EntryRecord{})
}

func TestSortDesignExample(t *testing.T) {
	es := []EntryRecord{
		{Entry: "pi:hydrogen", Status: StatusDone, Check: fail(), Diff: &DiffStat{5, 120, 33}, DurationMs: 280000},
		{Entry: "claude:sonnet", Status: StatusDone, Check: pass(), Diff: &DiffStat{3, 41, 12}, DurationMs: 192000},
		{Entry: "codex:astra", Status: StatusDone, Check: pass(), Diff: &DiffStat{1, 6, 2}, DurationMs: 125000},
	}
	SortEntries(es)
	if got := order(es); got != "codex:astra,claude:sonnet,pi:hydrogen" {
		t.Fatalf("order = %s", got)
	}
}
