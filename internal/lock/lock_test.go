package lock

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestAcquire_CreatesParentDirs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "locks", "workspace.lock")

	l, err := Acquire(context.Background(), path, false)
	if err != nil {
		t.Fatalf("Acquire() error: %v", err)
	}
	defer func() {
		if err := l.Release(); err != nil {
			t.Errorf("Release() error: %v", err)
		}
	}()
}

// TestAcquire_MutualExclusion proves the lock is a real cross-process
// primitive rather than an in-process flag: two independent *Lock handles
// backed by two separate flock.Flock file descriptors on the same path must
// not both succeed with wait=false (spec §12.1, AC-10).
func TestAcquire_MutualExclusion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "workspace.lock")

	first, err := Acquire(context.Background(), path, false)
	if err != nil {
		t.Fatalf("first Acquire() error: %v", err)
	}
	defer func() {
		if err := first.Release(); err != nil {
			t.Errorf("first Release() error: %v", err)
		}
	}()

	_, err = Acquire(context.Background(), path, false)
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("second Acquire() error = %v, want ErrBusy", err)
	}
}

func TestAcquire_ReleaseThenReacquire(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "workspace.lock")

	first, err := Acquire(context.Background(), path, false)
	if err != nil {
		t.Fatalf("first Acquire() error: %v", err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("Release() error: %v", err)
	}
	// Release must be safe to call more than once.
	if err := first.Release(); err != nil {
		t.Fatalf("second Release() error: %v", err)
	}

	second, err := Acquire(context.Background(), path, false)
	if err != nil {
		t.Fatalf("Acquire() after release error: %v", err)
	}
	if err := second.Release(); err != nil {
		t.Errorf("Release() error: %v", err)
	}
}

func TestRelease_NilLockIsNoOp(t *testing.T) {
	var l *Lock
	if err := l.Release(); err != nil {
		t.Fatalf("Release() on nil *Lock = %v, want nil", err)
	}
}

// TestAcquire_WaitBlocksUntilReleased proves wait=true actually blocks
// rather than failing fast: it starts a second Acquire in a goroutine while
// the first holder still has the lock, releases the first holder shortly
// after, and checks the waiter only completes afterward.
func TestAcquire_WaitBlocksUntilReleased(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "workspace.lock")

	first, err := Acquire(context.Background(), path, false)
	if err != nil {
		t.Fatalf("first Acquire() error: %v", err)
	}

	type result struct {
		l   *Lock
		err error
	}
	done := make(chan result, 1)
	go func() {
		l, err := Acquire(context.Background(), path, true)
		done <- result{l, err}
	}()

	// Give the waiter a chance to start polling before releasing; this is
	// a scheduling nicety, not a correctness requirement (the waiter would
	// still succeed even without it).
	time.Sleep(50 * time.Millisecond)

	select {
	case r := <-done:
		if r.l != nil {
			_ = r.l.Release()
		}
		t.Fatalf("waiting Acquire() returned before the first holder released (err=%v)", r.err)
	default:
	}

	if err := first.Release(); err != nil {
		t.Fatalf("first Release() error: %v", err)
	}

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("waiting Acquire() error: %v", r.err)
		}
		if err := r.l.Release(); err != nil {
			t.Errorf("waiter Release() error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting Acquire() did not complete after the lock was released")
	}
}

// TestAcquire_WaitRespectsContextCancellation proves a waiting Acquire
// returns promptly when its context is cancelled instead of blocking
// forever behind a held lock.
func TestAcquire_WaitRespectsContextCancellation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "workspace.lock")

	first, err := Acquire(context.Background(), path, false)
	if err != nil {
		t.Fatalf("first Acquire() error: %v", err)
	}
	defer func() {
		if err := first.Release(); err != nil {
			t.Errorf("first Release() error: %v", err)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err = Acquire(ctx, path, true)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("Acquire() with wait=true succeeded despite the lock being held and the context expiring")
	}
	if elapsed > 5*time.Second {
		t.Fatalf("Acquire() took %v to respect context cancellation, want well under 5s", elapsed)
	}
}
