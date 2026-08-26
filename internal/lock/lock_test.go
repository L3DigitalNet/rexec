package lock

import (
	"context"
	"errors"
	"os"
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

// TestAcquire_MkdirAllFails covers the "create lock directory" error path:
// the lock directory does not exist yet and its parent lacks write
// permission, so os.MkdirAll cannot create it. Skipped when running as
// root, since root bypasses Unix permission bits.
func TestAcquire_MkdirAllFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: permission bits do not block directory creation")
	}
	parent := t.TempDir()
	readonlyParent := filepath.Join(parent, "ro")
	if err := os.Mkdir(readonlyParent, 0o500); err != nil { // #nosec G302 -- deliberately read-only+exec, no write bit, to force MkdirAll to fail.
		t.Fatalf("Mkdir: %v", err)
	}
	defer func() { _ = os.Chmod(readonlyParent, 0o700) }() // #nosec G302 -- restoring the write bit for t.TempDir() cleanup, not a production permission.

	// The lock's directory ("ro/sub") does not exist yet, and readonlyParent
	// lacks the write bit, so MkdirAll fails creating "sub" inside it.
	path := filepath.Join(readonlyParent, "sub", "workspace.lock")

	_, err := Acquire(context.Background(), path, false)
	if err == nil {
		t.Fatal("Acquire() with an unwritable lock-directory parent: expected error, got nil")
	}
}

// TestAcquire_TryLockOpenFails covers TryLock's own error path (distinct
// from the MkdirAll path above): the lock directory already exists, so
// MkdirAll is a no-op, but the directory lacks write permission, so flock
// cannot create/open the lock file itself. Skipped when running as root.
func TestAcquire_TryLockOpenFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: permission bits do not block file creation")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil { // #nosec G302 -- deliberately read-only+exec, no write bit, to force flock's file-create to fail.
		t.Fatalf("Chmod: %v", err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }() // #nosec G302 -- restoring the write bit for t.TempDir() cleanup, not a production permission.

	path := filepath.Join(dir, "workspace.lock")

	_, err := Acquire(context.Background(), path, false)
	if err == nil {
		t.Fatal("Acquire() with an unwritable lock directory: expected error, got nil")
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

// AcquireNotify's hook is the only signal a caller has that it joined a queue,
// so its firing must track contention exactly: once when the lock was held and
// this call is about to block, never when the lock was free.
func TestAcquireNotify_HookFiresOnceOnlyWhenContended(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "workspace.lock")

	var uncontended int
	free, err := AcquireNotify(context.Background(), path, true, testHolder("uncontended"), func(Holder, bool) { uncontended++ })
	if err != nil {
		t.Fatalf("uncontended AcquireNotify() error: %v", err)
	}
	if uncontended != 0 {
		t.Errorf("hook fired %d time(s) for an uncontended acquisition, want 0", uncontended)
	}

	waits := make(chan observed, 8)
	done := make(chan error, 1)
	go func() {
		l, err := AcquireNotify(context.Background(), path, true, testHolder("waiter"), func(h Holder, ok bool) { waits <- observed{h, ok} })
		if l != nil {
			_ = l.Release()
		}
		done <- err
	}()

	select {
	case seen := <-waits:
		// The hook must name the holder it is queued behind, not the identity
		// the waiter will publish once it wins the lock.
		if !seen.ok || seen.holder.InvocationID != "uncontended" {
			t.Errorf("hook saw holder %+v (ok=%t), want the uncontended holder", seen.holder, seen.ok)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting AcquireNotify() never reported that it was blocking")
	}
	if err := free.Release(); err != nil {
		t.Fatalf("Release() error: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("waiting AcquireNotify() error: %v", err)
	}
	// The wait polls until the lock frees; the notification must not repeat
	// per poll, or a long queue would flood the caller's stderr.
	if extra := len(waits); extra != 0 {
		t.Errorf("hook fired %d extra time(s) while waiting, want exactly one notification", extra)
	}
}

// --no-wait must stay fail-fast: the hook describes waiting, and there is no
// waiting to describe when the caller refused to queue.
func TestAcquireNotify_HookIsSilentWithoutWait(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "workspace.lock")

	held, err := Acquire(context.Background(), path, false)
	if err != nil {
		t.Fatalf("first Acquire() error: %v", err)
	}
	defer func() { _ = held.Release() }()

	fired := false
	if _, err := AcquireNotify(context.Background(), path, false, testHolder("nowait"), func(Holder, bool) { fired = true }); !errors.Is(err, ErrBusy) {
		t.Fatalf("AcquireNotify() error = %v, want ErrBusy", err)
	}
	if fired {
		t.Error("the hook fired for a --no-wait acquisition, which never waits")
	}
}
