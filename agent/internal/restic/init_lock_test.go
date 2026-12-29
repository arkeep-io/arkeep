package restic

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestKeyedLocks(t *testing.T) {
	k := keyedLocks{held: make(map[string]chan struct{})}
	unlock, err := k.lock(context.Background(), "repo-a")
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}

	// Another key is independent.
	unlockB, err := k.lock(context.Background(), "repo-b")
	if err != nil {
		t.Fatalf("lock of another key: %v", err)
	}
	unlockB()

	// The same key waits, and gives up when its context ends.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := k.lock(ctx, "repo-a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock of a held key = %v, want context.DeadlineExceeded", err)
	}

	// Released, it can be taken again.
	unlock()
	again, err := k.lock(context.Background(), "repo-a")
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	again()
}
