package backend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

func stubCfg(brand, bin string) *config.Config {
	return &config.Config{
		DefaultTimeout: 60,
		Brands: map[string]config.BrandConfig{
			brand: {Command: bin, Default: "m1", EffortLevels: []string{"low", "high"}},
		},
	}
}

func writeStub(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSpawnContextCancelTerminatesOnlyThatWorker(t *testing.T) {
	dir := isolateBackendTestEnv(t)
	t.Setenv("RELAY_DEPTH", "0")
	pidFile := filepath.Join(dir, "pid")
	slow := writeStub(t, dir, "slow-pi", `echo $$ > "`+pidFile+`"; exec sleep 30`+"\n")
	fast := writeStub(t, dir, "fast-pi", "sleep 1; echo done\n")

	ctx, cancel := context.WithCancel(context.Background())
	slowErr := make(chan error, 1)
	go func() {
		_, err := SpawnContext(ctx, stubCfg("pi", slow), SpawnOpts{Brand: "pi", Model: "m1", Name: "slow", CWD: dir, Prompt: "x", Backend: "headless"})
		slowErr <- err
	}()
	fastErr := make(chan error, 1)
	go func() {
		_, err := SpawnContext(context.Background(), stubCfg("pi", fast), SpawnOpts{Brand: "pi", Model: "m1", Name: "fast", CWD: dir, Prompt: "x", Backend: "headless"})
		fastErr <- err
	}()

	var pid int
	for i := 0; i < 100 && pid == 0; i++ {
		if raw, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("slow stub never started")
	}
	cancel()
	select {
	case err := <-slowErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled spawn did not return")
	}
	if err := <-fastErr; err != nil {
		t.Fatalf("sibling worker affected by cancel: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("worker process %d still alive after cancel", pid)
	}
}

func TestSendContextModelSwitchHeadless(t *testing.T) {
	dir := isolateBackendTestEnv(t)
	t.Setenv("RELAY_DEPTH", "0")
	argsFile := filepath.Join(dir, "args")
	bin := writeStub(t, dir, "pi", `echo "$@" >> "`+argsFile+`"; echo reply`+"\n")
	cfg := stubCfg("pi", bin)
	b := cfg.Brands["pi"]
	b.Aliases = map[string]string{"big": "m2"}
	cfg.Brands["pi"] = b

	res, err := Spawn(cfg, SpawnOpts{Brand: "pi", Model: "m1", Name: "sw", CWD: dir, Prompt: "hello", Backend: "headless"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Session.TranscriptPath == "" {
		t.Fatal("headless pi should allocate a transcript path")
	}
	if _, err := SendContext(context.Background(), cfg, SendOpts{Name: "sw", Prompt: "again", Model: "big", Effort: "high"}); err != nil {
		t.Fatal(err)
	}
	got, _ := state.Get("sw")
	if got.Model != "m2" || got.Effort != "high" {
		t.Fatalf("session not updated: model=%q effort=%q", got.Model, got.Effort)
	}
	raw, _ := os.ReadFile(argsFile)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "--model m1") || !strings.Contains(lines[1], "--model m2") ||
		!strings.Contains(lines[1], "--session "+got.TranscriptPath) {
		t.Fatalf("unexpected args: %q", lines)
	}
	if _, err := SendContext(context.Background(), cfg, SendOpts{Name: "sw", Prompt: "x", Effort: "bogus"}); err == nil {
		t.Fatal("expected invalid effort to be rejected")
	}
}

func hcStub(t *testing.T, dir, sendBody string) string {
	t.Helper()
	log := filepath.Join(dir, "hc.log")
	writeStub(t, dir, "hc", `echo "$@" >> "`+log+`"
case "$1" in
run) echo '{"address":"t9"}';;
read) echo ready;;
send) `+sendBody+`;;
wait) echo '{"ended":true,"reason":"idle"}';;
esac
exit 0
`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestSpawnNoParentHC(t *testing.T) {
	for _, noParent := range []bool{false, true} {
		dir := isolateBackendTestEnv(t)
		t.Setenv("RELAY_DEPTH", "0")
		t.Setenv("HC_TERMINAL_ID", "t-parent")
		hcStub(t, dir, "echo '{}'")
		cfg := stubCfg("codex", "codex")
		name := "np-" + strconv.FormatBool(noParent)
		res, err := Spawn(cfg, SpawnOpts{Brand: "codex", Model: "m1", Name: name, CWD: dir, Prompt: "x", Backend: "hc", BG: true, NoParent: noParent})
		if err != nil {
			t.Fatal(err)
		}
		if noParent && res.Session.ParentTerminalID != "" {
			t.Fatalf("NoParent should clear parent, got %q", res.Session.ParentTerminalID)
		}
		if !noParent && res.Session.ParentTerminalID != "t-parent" {
			t.Fatalf("expected parent t-parent, got %q", res.Session.ParentTerminalID)
		}
	}
}

func TestSendContextCancelHCInterrupts(t *testing.T) {
	dir := isolateBackendTestEnv(t)
	t.Setenv("RELAY_DEPTH", "0")
	log := hcStub(t, dir, "sleep 30")
	now := time.Now()
	if err := state.Put(&state.Session{Name: "hcs", Generation: state.NewGeneration(), Brand: "codex", Model: "m1", Backend: "hc",
		TerminalID: "t9", Status: "alive", Activity: "idle", CWD: dir, CreatedAt: now, LastTurnAt: now}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := SendContext(ctx, stubCfg("codex", "codex"), SendOpts{Name: "hcs", Prompt: "x", Timeout: 60})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want deadline exceeded, got %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("cancel was not prompt")
	}
	raw, _ := os.ReadFile(log)
	if !strings.Contains(string(raw), "keys t9 escape") || !strings.Contains(string(raw), "keys t9 ctrl+c") {
		t.Fatalf("expected interrupt keys, log:\n%s", raw)
	}
}
