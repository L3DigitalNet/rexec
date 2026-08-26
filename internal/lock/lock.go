// Package lock provides the cross-process advisory file lock that
// serializes rexec invocations against a single workspace mirror (spec
// §12, §27.10). It wraps github.com/gofrs/flock's OS-backed flock(2)/fcntl
// locking rather than a create-if-not-exists sentinel file, because a
// sentinel left behind by a crashed process would otherwise be
// indistinguishable from a live lock.
package lock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
)

// ErrBusy is returned by Acquire when wait is false and another process
// already holds the lock.
var ErrBusy = errors.New("lock: workspace is busy")

// pollInterval bounds how long a waiting Acquire can block past ctx
// cancellation before it notices; flock has no native blocking-with-context
// primitive on all platforms, so TryLockContext polls at this interval.
const pollInterval = 100 * time.Millisecond

// Lock represents a held advisory lock on a single file path. The zero
// value is not usable; obtain one from Acquire.
type Lock struct {
	fl *flock.Flock
}

// Acquire takes the exclusive advisory lock at path, creating any missing
// parent directories first (the lock directory, e.g. ~/.cache/rexec/locks/,
// may not exist yet on first run).
//
// If wait is true, Acquire blocks until the lock is available or ctx is
// done, in which case it returns ctx.Err(). If wait is false, Acquire
// returns ErrBusy immediately when another process holds the lock, without
// blocking (spec §12.2 --no-wait).
func Acquire(ctx context.Context, path string, wait bool) (*Lock, error) {
	return AcquireNotify(ctx, path, wait, nil)
}

// AcquireNotify is Acquire with a hook for the only fact a caller cannot
// observe from outside: that the lock was already held and this invocation
// is about to block on it. onWait, when non-nil, is called exactly once,
// after the immediate attempt has failed and before the blocking wait
// begins, and never at all when the lock is taken without waiting or when
// wait is false. It exists so a queued invocation can announce itself once
// instead of sitting silent for the holder's whole run; it must not block,
// because the wait does not start until it returns.
//
// The lock file itself carries no holder identity, so a notification can
// name the path but not who holds it. Recording a PID or invocation id in
// the file content was rejected for the reason stated in the package
// comment: content outlives its writer, so a reader could not tell a live
// holder's id from one left behind by a crashed process, which is exactly
// the sentinel-file ambiguity flock avoids.
func AcquireNotify(ctx context.Context, path string, wait bool, onWait func()) (*Lock, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("lock: create lock directory %q: %w", dir, err)
		}
	}

	fl := flock.New(path)

	// The immediate attempt runs in both modes: with wait=false it is the
	// whole operation, and with wait=true it is what distinguishes an
	// uncontended acquisition (no notification) from a real queue. flock is
	// re-attempted below by TryLockContext, so this costs nothing extra on
	// the contended path.
	locked, err := fl.TryLock()
	if err != nil {
		return nil, fmt.Errorf("lock: try-lock %q: %w", path, err)
	}
	if locked {
		return &Lock{fl: fl}, nil
	}
	if !wait {
		return nil, ErrBusy
	}
	if onWait != nil {
		onWait()
	}

	locked, err = fl.TryLockContext(ctx, pollInterval)
	if err != nil {
		// TryLockContext surfaces ctx's error (e.g. context.Canceled or
		// context.DeadlineExceeded) once no more retries can be made.
		return nil, fmt.Errorf("lock: wait for %q: %w", path, err)
	}
	if !locked {
		// Defensive: TryLockContext should only return locked=false
		// alongside a non-nil error, but guard against relying on that.
		return nil, fmt.Errorf("lock: wait for %q: %w", path, ctx.Err())
	}
	return &Lock{fl: fl}, nil
}

// Release releases the lock. It is safe to call more than once and safe to
// call on a nil *Lock (both are no-ops), so callers may unconditionally
// defer Release without tracking whether Acquire succeeded.
func (l *Lock) Release() error {
	if l == nil || l.fl == nil {
		return nil
	}
	if err := l.fl.Unlock(); err != nil {
		return fmt.Errorf("lock: release %q: %w", l.fl.Path(), err)
	}
	return nil
}
