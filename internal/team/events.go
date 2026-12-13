package team

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// followPollInterval is how often event/control tailers re-read the JSONL
// files. Variable so tests can shorten it.
var followPollInterval = 200 * time.Millisecond

// eventsPath returns <runDir>/events.jsonl for a valid run ID.
func eventsPath(id string) (string, error) {
	dir, err := RunDir(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "events.jsonl"), nil
}

// appendJSONLine appends v as one JSON line to p with O_CREATE|O_APPEND|O_WRONLY,
// mode 0600. The single Write call makes each line atomic for readers.
func appendJSONLine(p string, v any) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal %s record: %w", filepath.Base(p), err)
	}
	data = append(data, '\n')
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open %s: %w", p, err)
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("append %s: %w", p, err)
	}
	_ = f.Chmod(0o600) // a pre-existing file may have looser permissions
	return nil
}

// readJSONLines reads complete JSON lines of type T from p starting at byte
// offset, returning the records and the offset just past the last complete
// line consumed. A torn trailing line (crash mid-write) is skipped without
// advancing the offset, so it is picked up once completed. A missing file
// yields an empty slice and the unchanged offset.
func readJSONLines[T any](p string, offset int64) ([]T, int64, error) {
	if offset < 0 {
		return nil, 0, fmt.Errorf("read %s: negative offset %d", p, offset)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return make([]T, 0), offset, nil
		}
		return nil, 0, err
	}
	if offset >= int64(len(data)) {
		return make([]T, 0), offset, nil
	}
	rest := data[offset:]
	out := make([]T, 0, 8)
	for len(rest) > 0 {
		idx := bytes.IndexByte(rest, '\n')
		if idx < 0 {
			break // torn trailing line: skip without advancing the offset
		}
		line := bytes.TrimSpace(rest[:idx])
		rest = rest[idx+1:]
		if len(line) == 0 {
			continue
		}
		var v T
		if err := json.Unmarshal(line, &v); err != nil {
			return nil, 0, fmt.Errorf("parse %s: %w", p, err)
		}
		out = append(out, v)
	}
	next := offset + int64(len(data[offset:])-len(rest))
	return out, next, nil
}

// AppendEvent appends ev as one JSON line to <runDir>/events.jsonl (0600),
// setting Timestamp when zero (§11).
func AppendEvent(id string, ev Event) error {
	p, err := eventsPath(id)
	if err != nil {
		return err
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	return appendJSONLine(p, ev)
}

// ReadEvents returns all events of a run (an empty slice when none yet).
func ReadEvents(id string) ([]Event, error) {
	evs, _, err := ReadEventsFrom(id, 0)
	return evs, err
}

// ReadEventsFrom reads events from byte offset onward, returning the events
// and the new offset (just past the last complete line). See readJSONLines
// for torn-tail and missing-file behavior.
func ReadEventsFrom(id string, offset int64) ([]Event, int64, error) {
	p, err := eventsPath(id)
	if err != nil {
		return nil, 0, err
	}
	return readJSONLines[Event](p, offset)
}

// FollowEvents tails events.jsonl from startOffset, invoking onEvent for each
// event, until ctx is cancelled (returns ctx's error) or onEvent returns false
// (returns nil). It polls every followPollInterval.
func FollowEvents(ctx context.Context, id string, startOffset int64, onEvent func(Event) bool) error {
	if onEvent == nil {
		return errors.New("nil onEvent callback")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	offset := startOffset
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		evs, next, err := ReadEventsFrom(id, offset)
		if err != nil {
			return err
		}
		offset = next
		for _, ev := range evs {
			if !onEvent(ev) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(followPollInterval):
		}
	}
}
