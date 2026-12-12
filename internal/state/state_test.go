package state

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func isolateStateEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	return dir
}

func TestPutNewAndConcurrentUpdates(t *testing.T) {
	isolateStateEnv(t)

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sess := &Session{
				Name:      fmt.Sprintf("sess-%02d", idx),
				Brand:     "pi",
				Model:     "haiku",
				Backend:   "hc",
				Status:    "alive",
				CreatedAt: time.Now(),
			}
			if err := PutNew(sess); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("unexpected concurrent PutNew error: %v", err)
	}

	st, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(st.Sessions) != workers {
		t.Fatalf("got %d sessions, want %d (lost update under concurrency)", len(st.Sessions), workers)
	}

	// Duplicate PutNew must fail atomically.
	dupErr := PutNew(&Session{Name: "sess-00", Brand: "pi", Backend: "hc"})
	if dupErr == nil {
		t.Fatalf("expected error on duplicate PutNew, got nil")
	}

	// Delete removes cleanly.
	if err := Delete("sess-00"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	// UpdateExisting must NOT resurrect a deleted session.
	if _, err := UpdateExisting("sess-00", func(s *Session) { s.LastOutput = "ghost" }); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on UpdateExisting, got %v", err)
	}
}

func TestGenerationGuardsRecycledName(t *testing.T) {
	isolateStateEnv(t)

	oldSess := &Session{Name: "demo", Brand: "pi", Backend: "headless", Status: "alive"}
	if err := PutNew(oldSess); err != nil {
		t.Fatal(err)
	}
	oldGen := oldSess.Generation
	if err := Delete("demo"); err != nil {
		t.Fatal(err)
	}

	newSess := &Session{Name: "demo", Brand: "claude", Backend: "headless", Status: "alive"}
	if err := PutNew(newSess); err != nil {
		t.Fatal(err)
	}

	// Stale process holding oldGen must not mutate or delete the replacement.
	if _, err := UpdateGeneration("demo", oldGen, func(s *Session) { s.LastOutput = "stale" }); !errors.Is(err, ErrGenerationMismatch) {
		t.Fatalf("expected ErrGenerationMismatch on UpdateGeneration, got %v", err)
	}
	if err := DeleteGeneration("demo", oldGen); !errors.Is(err, ErrGenerationMismatch) {
		t.Fatalf("expected ErrGenerationMismatch on DeleteGeneration, got %v", err)
	}
	got, err := Get("demo")
	if err != nil || got.Brand != "claude" {
		t.Fatalf("replacement corrupted: got %+v, err=%v", got, err)
	}
}

func TestValidateNameAndCorruptStore(t *testing.T) {
	isolateStateEnv(t)

	for _, bad := range []string{"", "../probe", "Review.A", "a/b", "-lead"} {
		if err := ValidateName(bad); err == nil {
			t.Fatalf("ValidateName(%q) expected error", bad)
		}
	}
	if err := WithSessionLock(context.Background(), "../escape", func() error { return nil }); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("expected ErrInvalidName for traversal lock name, got %v", err)
	}

	// Corrupt JSON with null session entry must fail cleanly without panicking.
	p, err := Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"sessions":{"broken":null}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Fatalf("expected error loading null session entry")
	}
}
