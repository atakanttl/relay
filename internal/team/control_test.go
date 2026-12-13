package team

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func boolPtr(b bool) *bool { return &b }

func TestAppendAndReadEvents(t *testing.T) {
	testStateHome(t)
	id := "t4k2"

	// No events yet: empty slice, no error.
	evs, err := ReadEvents(id)
	if err != nil {
		t.Fatalf("ReadEvents on empty run: %v", err)
	}
	if len(evs) != 0 {
		t.Fatalf("ReadEvents = %d events, want 0", len(evs))
	}

	// Zero timestamp gets filled in.
	if err := AppendEvent(id, Event{Kind: "phase", Message: "planning"}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	// Incremental reads: offset advances past complete lines only.
	first, off, err := ReadEventsFrom(id, 0)
	if err != nil {
		t.Fatalf("ReadEventsFrom: %v", err)
	}
	if len(first) != 1 || first[0].Message != "planning" {
		t.Fatalf("first read = %+v, want only the planning event", first)
	}
	if first[0].Timestamp.IsZero() {
		t.Error("AppendEvent should set Timestamp when zero")
	}
	if off <= 0 {
		t.Fatalf("offset after first line = %d, want > 0", off)
	}

	// Explicit timestamp is preserved.
	ts := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	if err := AppendEvent(id, Event{Kind: "phase", Message: "building", Timestamp: ts}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}

	evs, err = ReadEvents(id)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	if len(evs) != 2 {
		t.Fatalf("ReadEvents = %d events, want 2", len(evs))
	}
	if !evs[1].Timestamp.Equal(ts) {
		t.Errorf("explicit Timestamp = %v, want %v", evs[1].Timestamp, ts)
	}

	rest, off2, err := ReadEventsFrom(id, off)
	if err != nil {
		t.Fatalf("ReadEventsFrom: %v", err)
	}
	if len(rest) != 1 || rest[0].Message != "building" {
		t.Fatalf("second read = %+v, want only the building event", rest)
	}
	if off2 <= off {
		t.Errorf("offset should advance: %d -> %d", off, off2)
	}
	// Offset at EOF: empty, no error.
	tail, _, err := ReadEventsFrom(id, off2)
	if err != nil || len(tail) != 0 {
		t.Errorf("read at EOF = (%v, %d), want empty and nil", err, len(tail))
	}

	// Invalid run id and negative offset are errors.
	if _, _, err := ReadEventsFrom("BAD", 0); err == nil {
		t.Error("invalid run id should be rejected")
	}
	if _, _, err := ReadEventsFrom(id, -1); err == nil {
		t.Error("negative offset should be rejected")
	}
}

func TestEventsFilePermissions(t *testing.T) {
	base := testStateHome(t)
	id := "t4k2"
	if err := AppendEvent(id, Event{Kind: "info", Message: "hi"}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	p := filepath.Join(teamsDir(base), id, "events.jsonl")
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("events.jsonl mode = %o, want 0600", got)
	}
}

func TestReadEventsTornTail(t *testing.T) {
	testStateHome(t)
	id := "torn"
	p, err := eventsPath(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	line1 := `{"kind":"a","message":"one"}` + "\n"
	if err := os.WriteFile(p, []byte(line1+`{"kind":"b","mes`), 0o600); err != nil {
		t.Fatal(err)
	}

	evs, off, err := ReadEventsFrom(id, 0)
	if err != nil {
		t.Fatalf("ReadEventsFrom: %v", err)
	}
	if len(evs) != 1 || evs[0].Message != "one" {
		t.Fatalf("torn tail read = %+v, want only the complete event", evs)
	}
	if off != int64(len(line1)) {
		t.Errorf("offset = %d, want %d (before the torn line)", off, len(line1))
	}

	// A recovering writer completes the line; the earlier offset picks it up.
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`sage":"two"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	evs, off2, err := ReadEventsFrom(id, off)
	if err != nil {
		t.Fatalf("ReadEventsFrom after completion: %v", err)
	}
	if len(evs) != 1 || evs[0].Message != "two" {
		t.Fatalf("completed line read = %+v, want the second event", evs)
	}
	if off2 <= off {
		t.Errorf("offset should advance past the completed line: %d -> %d", off, off2)
	}
}

func TestReadEventsCorruptLine(t *testing.T) {
	testStateHome(t)
	id := "corrupt"
	p, err := eventsPath(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadEventsFrom(id, 0); err == nil {
		t.Fatal("corrupt complete line should be a parse error")
	}
}

func TestFollowEvents(t *testing.T) {
	testStateHome(t)
	id := "t4k2"
	for i := 0; i < 3; i++ {
		if err := AppendEvent(id, Event{Kind: "info", Message: "m"}); err != nil {
			t.Fatal(err)
		}
	}

	// onEvent returning false stops following with a nil error.
	var got []Event
	err := FollowEvents(context.Background(), id, 0, func(ev Event) bool {
		got = append(got, ev)
		return len(got) < 3
	})
	if err != nil {
		t.Fatalf("FollowEvents: %v", err)
	}
	if len(got) != 3 {
		t.Errorf("followed %d events, want 3", len(got))
	}

	// A cancelled context stops following with the context error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = FollowEvents(ctx, id, 0, func(ev Event) bool { return true })
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled FollowEvents = %v, want context.Canceled", err)
	}

	// Events appended while following are picked up on the next poll.
	id2 := "tliv"
	gotCh := make(chan Event, 4)
	followErr := make(chan error, 1)
	liveCtx, liveCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer liveCancel()
	go func() {
		followErr <- FollowEvents(liveCtx, id2, 0, func(ev Event) bool {
			gotCh <- ev
			return false
		})
	}()
	time.Sleep(50 * time.Millisecond)
	if err := AppendEvent(id2, Event{Kind: "info", Message: "live"}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-gotCh:
		if ev.Message != "live" {
			t.Errorf("live event = %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("follow did not pick up the live event")
	}
	if err := <-followErr; err != nil {
		t.Errorf("live FollowEvents = %v, want nil", err)
	}

	if err := FollowEvents(context.Background(), id, 0, nil); err == nil {
		t.Error("nil onEvent should be rejected")
	}
}

func TestSendControlAndReadControl(t *testing.T) {
	testStateHome(t)
	id := "t4k2"

	// Missing control file: empty, no error.
	cmds, off, err := ReadControlFrom(id, 0)
	if err != nil {
		t.Fatalf("ReadControlFrom on empty run: %v", err)
	}
	if len(cmds) != 0 || off != 0 {
		t.Fatalf("ReadControlFrom = (%d, %d), want empty and 0", len(cmds), off)
	}

	// Empty ID gets generated; timestamp gets set.
	cid1, err := SendControl(id, ControlCmd{Action: CmdApprove})
	if err != nil {
		t.Fatalf("SendControl: %v", err)
	}
	if cid1 == "" {
		t.Fatal("SendControl should generate a command ID")
	}
	cmds, off1, err := ReadControlFrom(id, 0)
	if err != nil {
		t.Fatalf("ReadControlFrom: %v", err)
	}
	if len(cmds) != 1 {
		t.Fatalf("commands = %d, want 1", len(cmds))
	}
	if cmds[0].ID != cid1 || cmds[0].Action != CmdApprove {
		t.Errorf("command = %+v, want ID %q action %q", cmds[0], cid1, CmdApprove)
	}
	if cmds[0].Timestamp.IsZero() {
		t.Error("SendControl should set Timestamp when zero")
	}

	// A preset ID is preserved; incremental reads see only new commands.
	fixed := "cmd-fixed-1"
	cid2, err := SendControl(id, ControlCmd{ID: fixed, Action: CmdSwap, Target: "cli", Model: "pi:hydrogen"})
	if err != nil {
		t.Fatalf("SendControl: %v", err)
	}
	if cid2 != fixed {
		t.Errorf("SendControl returned %q, want preset %q", cid2, fixed)
	}
	cmds, off2, err := ReadControlFrom(id, off1)
	if err != nil {
		t.Fatalf("ReadControlFrom: %v", err)
	}
	if len(cmds) != 1 || cmds[0].ID != fixed || cmds[0].Target != "cli" || cmds[0].Model != "pi:hydrogen" {
		t.Fatalf("incremental read = %+v, want only the swap command", cmds)
	}
	if off2 <= off1 {
		t.Errorf("offset should advance: %d -> %d", off1, off2)
	}

	if _, err := SendControl("BAD", ControlCmd{Action: CmdApprove}); err == nil {
		t.Error("invalid run id should be rejected")
	}
}

func TestControlFilePermissions(t *testing.T) {
	base := testStateHome(t)
	id := "t4k2"
	if _, err := SendControl(id, ControlCmd{Action: CmdPause}); err != nil {
		t.Fatalf("SendControl: %v", err)
	}
	p := filepath.Join(teamsDir(base), id, "control.jsonl")
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("control.jsonl mode = %o, want 0600", got)
	}
}

func TestWaitForControlAck(t *testing.T) {
	testStateHome(t)

	t.Run("ack already present", func(t *testing.T) {
		id := "t4k2"
		cid, err := SendControl(id, ControlCmd{Action: CmdApprove})
		if err != nil {
			t.Fatal(err)
		}
		// A decoy for another command must be skipped.
		if err := AppendEvent(id, Event{Kind: "control_ack", CmdID: "other", Message: "not yours"}); err != nil {
			t.Fatal(err)
		}
		if err := AppendEvent(id, Event{Kind: "control_ack", CmdID: cid, OK: boolPtr(true), Message: "approved"}); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		ev, err := WaitForControlAck(ctx, id, cid, 0)
		if err != nil {
			t.Fatalf("WaitForControlAck: %v", err)
		}
		if ev.CmdID != cid || ev.OK == nil || !*ev.OK || ev.Message != "approved" {
			t.Errorf("ack event = %+v, want the approve ack", ev)
		}
	})

	t.Run("ack arrives while waiting", func(t *testing.T) {
		id := "tabc"
		cid, err := SendControl(id, ControlCmd{Action: CmdStop})
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			time.Sleep(100 * time.Millisecond)
			_ = AppendEvent(id, Event{Kind: "control_ack", CmdID: cid, Message: "stopped"})
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		ev, err := WaitForControlAck(ctx, id, cid, 0)
		if err != nil {
			t.Fatalf("WaitForControlAck: %v", err)
		}
		if ev.CmdID != cid {
			t.Errorf("ack event CmdID = %q, want %q", ev.CmdID, cid)
		}
	})

	t.Run("no ack before deadline", func(t *testing.T) {
		id := "t9z8"
		cid, err := SendControl(id, ControlCmd{Action: CmdResume})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		_, err = WaitForControlAck(ctx, id, cid, 0)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded, got %v", err)
		}
	})

	t.Run("empty command id", func(t *testing.T) {
		if _, err := WaitForControlAck(context.Background(), "t4k2", "", 0); err == nil {
			t.Fatal("empty command id should be rejected")
		}
	})
}

func TestDeliverControl(t *testing.T) {
	testStateHome(t)

	origEnsure := deliverEnsureRunner
	t.Cleanup(func() { deliverEnsureRunner = origEnsure })

	t.Run("ensures runner and waits for ack", func(t *testing.T) {
		id := "t7d1"
		if err := SaveRun(&RunState{ID: id, Phase: PhaseReview}); err != nil {
			t.Fatal(err)
		}
		ensured := false
		deliverEnsureRunner = func(runID string) error {
			ensured = runID == id
			return nil
		}

		// Simulate runner reading control.jsonl and writing an ack.
		done := make(chan struct{})
		go func() {
			defer close(done)
			for range 40 {
				cmds, _, err := ReadControlFrom(id, 0)
				if err == nil && len(cmds) > 0 {
					ok := true
					_ = AppendEvent(id, Event{Kind: "control_ack", CmdID: cmds[0].ID, OK: &ok, Message: "approved"})
					return
				}
				time.Sleep(15 * time.Millisecond)
			}
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		ack, err := DeliverControl(ctx, id, ControlCmd{Action: CmdApprove})
		<-done
		if err != nil {
			t.Fatalf("DeliverControl: %v", err)
		}
		if !ensured {
			t.Fatal("expected deliverEnsureRunner to be called")
		}
		if ack.Message != "approved" {
			t.Fatalf("ack = %+v", ack)
		}
	})

	t.Run("surfaces rejected ack as error", func(t *testing.T) {
		id := "t7d2"
		if err := SaveRun(&RunState{ID: id, Phase: PhaseBuilding}); err != nil {
			t.Fatal(err)
		}
		deliverEnsureRunner = func(string) error { return nil }
		go func() {
			for range 40 {
				cmds, _, err := ReadControlFrom(id, 0)
				if err == nil && len(cmds) > 0 {
					ok := false
					_ = AppendEvent(id, Event{Kind: "control_ack", CmdID: cmds[0].ID, OK: &ok, Message: "invalid phase"})
					return
				}
				time.Sleep(15 * time.Millisecond)
			}
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := DeliverControl(ctx, id, ControlCmd{Action: CmdApprove}); err == nil || !strings.Contains(err.Error(), "invalid phase") {
			t.Fatalf("expected rejection error, got %v", err)
		}
	})

	t.Run("stops dead runner cleanly without restarting", func(t *testing.T) {
		id := "t7d3"
		if err := SaveRun(&RunState{ID: id, Phase: PhasePaused}); err != nil {
			t.Fatal(err)
		}
		deliverEnsureRunner = func(string) error {
			return errors.New("should not restart runner on stop")
		}
		if _, err := DeliverControl(context.Background(), id, ControlCmd{Action: CmdStop}); err != nil {
			t.Fatalf("DeliverControl(stop): %v", err)
		}
		got, err := LoadRun(id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Phase != PhaseStopped {
			t.Fatalf("phase = %q, want %q", got.Phase, PhaseStopped)
		}
	})
}
