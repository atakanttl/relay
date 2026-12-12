package backend

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/atakanttl/relay/internal/state"
)

func intp(n int) *int { return &n }

func TestReconcileHCDoneStatusEndsBusy(t *testing.T) {
	st := &state.Store{Sessions: map[string]*state.Session{
		"done":     {Name: "done", Backend: "hc", TerminalID: "t1", Activity: "busy"},
		"notyet":   {Name: "notyet", Backend: "hc", TerminalID: "t2", Activity: "busy", HCTurnBase: 1},
		"followup": {Name: "followup", Backend: "hc", TerminalID: "t3", Activity: "busy", HCTurnBase: 1},
		"blocked":  {Name: "blocked", Backend: "hc", TerminalID: "t4", Activity: "busy"},
		"unblock":  {Name: "unblock", Backend: "hc", TerminalID: "t5", Activity: "blocked"},
		"noturn":   {Name: "noturn", Backend: "hc", TerminalID: "t6", Activity: "busy"},
		"attached": {Name: "attached", Backend: "hc", TerminalID: "t7", Activity: "attached"},
	}}
	terms := []hcTerminal{
		{Address: "t1", State: "live", Status: "done", Turn: intp(1)},
		{Address: "t2", State: "live", Status: "done", Turn: intp(1)}, // follow-up sent, hc not working yet
		{Address: "t3", State: "live", Status: "done", Turn: intp(2)},
		{Address: "t4", State: "live", Status: "blocked", Turn: intp(0)},
		{Address: "t5", State: "live", Status: "idle", Turn: intp(0)},
		{Address: "t6", State: "live", Status: "done"},
		{Address: "t7", State: "live", Status: "working", Turn: intp(3)},
	}
	reconcileStore(st, terms, true)

	want := map[string]string{
		"done":     "idle",
		"notyet":   "busy",
		"followup": "idle",
		"blocked":  "blocked",
		"unblock":  "idle",
		"noturn":   "idle",
		"attached": "attached",
	}
	for name, act := range want {
		if got := st.Sessions[name].Activity; got != act {
			t.Errorf("%s activity = %q, want %q", name, got, act)
		}
	}
}

func TestValidateHCSendWaitNestedTimeout(t *testing.T) {
	raw := []byte(`{"started":true,"status":"done","turn":4,"wait":{"ended":false,"reason":"timeout","status":"working","turn":4}}`)
	if err := validateHCWaitJSON(raw); !errors.Is(err, ErrStillRunning) {
		t.Fatalf("nested send --wait timeout: err = %v, want ErrStillRunning", err)
	}
	ok := []byte(`{"started":true,"status":"done","turn":3,"wait":{"ended":true,"reason":"status","status":"done","turn":4}}`)
	if err := validateHCWaitJSON(ok); err != nil {
		t.Fatalf("nested send --wait done: %v", err)
	}
}

// installMockHC writes a fake `hc` whose `ls` output comes from $dir/ls.json. `wait` returns
// a timeout for the first $dir/timeouts calls, then swaps in $dir/ls.after.json (if present)
// and prints $dir/wait.json. `read` echoes a reply naming the terminal.
func installMockHC(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
D="` + dir + `"
case "$1" in
ls) cat "$D/ls.json" ;;
read) for a in "$@"; do last="$a"; done; echo "reply from $last" ;;
wait)
  n=$(cat "$D/waitcount" 2>/dev/null || echo 0); n=$((n+1)); echo "$n" > "$D/waitcount"
  lim=$(cat "$D/timeouts" 2>/dev/null || echo 0)
  if [ "$n" -le "$lim" ]; then echo '{"ended":false,"reason":"timeout","status":null}'; exit 0; fi
  [ -f "$D/ls.after.json" ] && cp "$D/ls.after.json" "$D/ls.json"
  cat "$D/wait.json" 2>/dev/null || echo '{"ended":true,"reason":"children"}'
  ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "hc"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func writeMockFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mockWaitCount(dir string) int {
	raw, err := os.ReadFile(filepath.Join(dir, "waitcount"))
	if err != nil {
		return 0
	}
	n := 0
	for _, c := range strings.TrimSpace(string(raw)) {
		n = n*10 + int(c-'0')
	}
	return n
}

func TestWaitAnyReturnsAlreadyFinishedChildThenBlocks(t *testing.T) {
	isolateBackendTestEnv(t)
	dir := installMockHC(t)
	t.Setenv("HC_TERMINAL_ID", "t-parent")

	for _, s := range []*state.Session{
		{Name: "child-a", Generation: "ga", Brand: "opencode", Backend: "hc", Status: "alive", Activity: "busy", TerminalID: "ta", ParentTerminalID: "t-parent", CreatedAt: time.Now()},
		{Name: "child-b", Generation: "gb", Brand: "opencode", Backend: "hc", Status: "alive", Activity: "busy", TerminalID: "tb", ParentTerminalID: "t-parent", CreatedAt: time.Now()},
		{Name: "other", Generation: "go", Brand: "opencode", Backend: "hc", Status: "alive", Activity: "busy", TerminalID: "tc", ParentTerminalID: "t-elsewhere", CreatedAt: time.Now()},
	} {
		if err := state.Put(s); err != nil {
			t.Fatal(err)
		}
	}
	writeMockFile(t, dir, "ls.json", `{"terminals":[
		{"address":"ta","state":"live","status":"done","turn":1,"parent":"t-parent"},
		{"address":"tb","state":"live","status":"working","turn":0,"parent":"t-parent"},
		{"address":"tc","state":"live","status":"done","turn":1,"parent":"t-elsewhere"}]}`)

	// 1) child-a already finished: returned immediately, without calling hc wait.
	res, err := WaitAny(nil, 0)
	if err != nil {
		t.Fatalf("WaitAny #1: %v", err)
	}
	if len(res) != 1 || res[0].Session.Name != "child-a" || res[0].Output != "reply from ta" {
		t.Fatalf("WaitAny #1 = %+v, want child-a", res)
	}
	if res[0].Session.HCTurnConsumed != 1 || res[0].Session.Activity != "idle" {
		t.Fatalf("child-a consumed=%d activity=%q, want 1/idle", res[0].Session.HCTurnConsumed, res[0].Session.Activity)
	}
	if n := mockWaitCount(dir); n != 0 {
		t.Fatalf("hc wait called %d times, want 0", n)
	}

	// 2) Only child-b is left: block through two hc wait timeouts until it finishes.
	writeMockFile(t, dir, "timeouts", "2")
	writeMockFile(t, dir, "ls.after.json", `{"terminals":[
		{"address":"ta","state":"live","status":"done","turn":1,"parent":"t-parent"},
		{"address":"tb","state":"live","status":"done","turn":1,"parent":"t-parent"}]}`)
	res, err = WaitAny(nil, 0)
	if err != nil {
		t.Fatalf("WaitAny #2: %v", err)
	}
	if len(res) != 1 || res[0].Session.Name != "child-b" {
		t.Fatalf("WaitAny #2 = %+v, want child-b", res)
	}
	if n := mockWaitCount(dir); n != 3 {
		t.Fatalf("hc wait called %d times, want 3 (2 timeouts + 1 done)", n)
	}

	// 3) Everything consumed: nothing to wait for.
	res, err = WaitAny(nil, 0)
	if err != nil || len(res) != 0 {
		t.Fatalf("WaitAny #3 = (%+v, %v), want (nil, nil)", res, err)
	}
}

func TestWaitAnyTimeoutIsStillRunning(t *testing.T) {
	isolateBackendTestEnv(t)
	dir := installMockHC(t)
	t.Setenv("HC_TERMINAL_ID", "t-parent")
	if err := state.Put(&state.Session{Name: "slow", Brand: "opencode", Backend: "hc", Status: "alive", Activity: "busy", TerminalID: "ts", ParentTerminalID: "t-parent", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	writeMockFile(t, dir, "ls.json", `{"terminals":[{"address":"ts","state":"live","status":"working","turn":0}]}`)
	writeMockFile(t, dir, "timeouts", "1000")

	_, err := WaitAny(nil, 1)
	if !errors.Is(err, ErrStillRunning) || !strings.Contains(err.Error(), "slow") {
		t.Fatalf("err = %v, want ErrStillRunning naming slow", err)
	}
}

func TestWaitLoopsOverHCTimeouts(t *testing.T) {
	isolateBackendTestEnv(t)
	dir := installMockHC(t)
	if err := state.Put(&state.Session{Name: "long", Generation: "g", Brand: "opencode", Backend: "hc", Status: "alive", Activity: "busy", TerminalID: "tl", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	writeMockFile(t, dir, "timeouts", "2")
	writeMockFile(t, dir, "wait.json", `{"ended":true,"reason":"status","status":"done","terminal":"tl","turn":1}`)

	out, sess, err := Wait(nil, "long", 0)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if out != "reply from tl" || sess.Activity != "idle" || sess.HCTurnConsumed != 1 {
		t.Fatalf("Wait = (%q, activity=%q, consumed=%d)", out, sess.Activity, sess.HCTurnConsumed)
	}
	if n := mockWaitCount(dir); n != 3 {
		t.Fatalf("hc wait called %d times, want 3", n)
	}

	// With an explicit timeout that expires, the error is ErrStillRunning.
	writeMockFile(t, dir, "waitcount", "0")
	writeMockFile(t, dir, "timeouts", "1000")
	if _, _, err := Wait(nil, "long", 1); !errors.Is(err, ErrStillRunning) {
		t.Fatalf("Wait with timeout: err = %v, want ErrStillRunning", err)
	}
}
