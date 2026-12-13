package team

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/atakanttl/relay/internal/state"
)

// controlPath returns <runDir>/control.jsonl for a valid run ID.
func controlPath(id string) (string, error) {
	dir, err := RunDir(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "control.jsonl"), nil
}

// SendControl appends cmd as one JSON line to <runDir>/control.jsonl (§11),
// generating cmd.ID when empty (via state.NewGeneration) and setting Timestamp
// when zero. It returns the command ID clients should wait on.
func SendControl(id string, cmd ControlCmd) (string, error) {
	p, err := controlPath(id)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(cmd.ID) == "" {
		cmd.ID = state.NewGeneration()
	}
	if cmd.Timestamp.IsZero() {
		cmd.Timestamp = time.Now().UTC()
	}
	if err := appendJSONLine(p, cmd); err != nil {
		return "", err
	}
	return cmd.ID, nil
}

// ReadControlFrom reads control commands from byte offset onward, returning
// the commands and the new offset (just past the last complete line). A
// missing file yields an empty slice and the unchanged offset.
func ReadControlFrom(id string, offset int64) ([]ControlCmd, int64, error) {
	p, err := controlPath(id)
	if err != nil {
		return nil, 0, err
	}
	return readJSONLines[ControlCmd](p, offset)
}

// WaitForControlAck tails events.jsonl (from startOffset) until an event with
// CmdID == cmdID arrives, and returns it. When ctx expires first it returns an
// error wrapping ctx's cause. A final sweep catches an ack written
// concurrently with the deadline.
func WaitForControlAck(ctx context.Context, id, cmdID string, startOffset int64) (Event, error) {
	if strings.TrimSpace(cmdID) == "" {
		return Event{}, errors.New("empty control command id")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	offset := startOffset
	for {
		evs, next, err := ReadEventsFrom(id, offset)
		if err != nil {
			return Event{}, err
		}
		offset = next
		for _, ev := range evs {
			if ev.CmdID == cmdID {
				return ev, nil
			}
		}
		if ctx.Err() == nil {
			select {
			case <-ctx.Done():
			case <-time.After(followPollInterval):
			}
		}
		if err := ctx.Err(); err != nil {
			// One final read: the ack may have landed with the deadline.
			evs, _, rerr := ReadEventsFrom(id, offset)
			if rerr != nil {
				return Event{}, fmt.Errorf("no ack event for control command %s: %w", cmdID, err)
			}
			for _, ev := range evs {
				if ev.CmdID == cmdID {
					return ev, nil
				}
			}
			return Event{}, fmt.Errorf("no ack event for control command %s: %w", cmdID, err)
		}
	}
}
