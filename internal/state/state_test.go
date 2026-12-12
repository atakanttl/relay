package state

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestPutNewAndConcurrentUpdates(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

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
	dupErr := PutNew(&Session{Name: "sess-00", Brand: "pi"})
	if dupErr == nil {
		t.Fatalf("expected error on duplicate PutNew, got nil")
	}

	// Delete removes cleanly.
	if err := Delete("sess-00"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	// UpdateExisting must NOT resurrect a deleted session.
	if _, err := UpdateExisting("sess-00", func(s *Session) { s.LastOutput = "ghost" }); err == nil {
		t.Fatalf("expected UpdateExisting on deleted session to return ErrNotFound")
	}
	st, err = Load()
	if err != nil {
		t.Fatalf("Load after delete: %v", err)
	}
	if len(st.Sessions) != workers-1 {
		t.Fatalf("got %d sessions after delete, want %d", len(st.Sessions), workers-1)
	}
}
