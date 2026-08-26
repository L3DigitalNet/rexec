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
	"log/slog"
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
	// holder records whether this handle published a sidecar, so Release
	// removes exactly what its own acquisition wrote. Acquire publishes
	// none, and must therefore not delete one.
	holder bool
}

// Acquire takes the exclusive advisory lock at path, creating any missing
// parent directories first (the lock directory, e.g. ~/.cache/rexec/locks/,
// may not exist yet on first run).
//
// If wait is true, Acquire blocks until the lock is available or ctx is
// done, in which case it returns ctx.Err(). If wait is false, Acquire
// returns ErrBusy immediately when another process holds the lock, without
// blocking (spec §12.2 --no-wait).
//
// Acquire publishes no holder sidecar, so a lock it holds reads back as
// ErrHolderUnknown rather than as a named invocation. Any rexec path a user
// can wait behind must therefore use AcquireNotify; Acquire remains for
// callers with no identity to publish.
func Acquire(ctx context.Context, path string, wait bool) (*Lock, error) {
	return acquire(ctx, path, wait, Holder{}, false, nil)
}

// AcquireNotify is Acquire plus the two things a queued invocation needs:
// the holder identity this acquisition publishes for the next waiter, and a
// hook for the only fact a caller cannot observe from outside — that the
// lock was already held and this invocation is about to block on it.
//
// onWait, when non-nil, is called exactly once, after the immediate attempt
// has failed and before the blocking wait begins, and never at all when the
// lock is taken without waiting or when wait is false. It receives the
// current holder as [ReadHolder] reports it, with ok=false when the lock is
// held by something that published no readable sidecar; the caller decides
// how to word a notice it cannot attribute. It must not block, because the
// wait does not start until it returns.
//
// Publishing the holder is part of acquisition rather than a separate call
// the caller makes afterwards: a caller that forgot it would leave the next
// waiter unable to name who it is queued behind, which is the failure this
// whole mechanism exists to remove. The sidecar is written after the lock is
// held and removed by Release; a failed write is ignored, because a lost
// diagnostic must never fail a run that legitimately owns the workspace.
//
// holder identity is deliberately NOT written into the lock file itself, for
// the reason stated in the package comment: content outlives its writer, so
// a reader could not tell a live holder's id from one left behind by a
// crashed process. See holder.go for how the sidecar avoids that trap.
func AcquireNotify(ctx context.Context, path string, wait bool, holder Holder, onWait func(Holder, bool)) (*Lock, error) {
	return acquire(ctx, path, wait, holder, true, onWait)
}

// acquire is the single implementation behind Acquire and AcquireNotify.
// publish selects whether the holder sidecar is written and, through
// Lock.holder, whether Release removes one.
func acquire(ctx context.Context, path string, wait bool, holder Holder, publish bool, onWait func(Holder, bool)) (*Lock, error) {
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
		return held(fl, path, holder, publish), nil
	}
	if !wait {
		return nil, ErrBusy
	}
	if onWait != nil {
		// Read before the wait starts, so the notice describes the holder
		// this invocation is actually queued behind rather than whichever
		// one happens to be running when the wait ends.
		current, ok, _ := ReadHolder(path)
		onWait(current, ok)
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
	return held(fl, path, holder, publish), nil
}

// held wraps a taken flock and publishes its holder sidecar.
//
// The sidecar write is best-effort by contract: the lock is already held when
// this runs, so failing here would abandon a workspace this invocation is
// entitled to, to protect a diagnostic. The error is logged by the caller's
// standard library logger rather than returned, and Lock.holder stays true so
// Release still cleans up a partially published generation.
func held(fl *flock.Flock, path string, holder Holder, publish bool) *Lock {
	if publish {
		// Acquisition is the only safe moment to evict a stale sidecar: the
		// lock is held here, so no other holder can be mid-publish. ReadHolder
		// deliberately does not do it (see holder.go), which leaves this as
		// the sole cleanup point. The removal is not redundant with the
		// rename below — if writeHolder fails, a leftover record from a
		// crashed predecessor would otherwise be read as describing us.
		_ = os.Remove(holderPath(path))
		if err := writeHolder(path, holder); err != nil {
			slog.Debug("publishing lock holder", "path", path, "error", err)
		}
	}
	return &Lock{fl: fl, holder: publish}
}

// Release releases the lock. It is safe to call more than once and safe to
// call on a nil *Lock (both are no-ops), so callers may unconditionally
// defer Release without tracking whether Acquire succeeded.
func (l *Lock) Release() error {
	if l == nil || l.fl == nil {
		return nil
	}
	if l.holder {
		// Removed BEFORE the unlock: after it, a queued invocation can take
		// the lock and publish its own sidecar within microseconds, and this
		// cleanup would delete the new holder's record instead of ours.
		// A failure here is survivable — readers never attribute a sidecar
		// to a free lock, and the next AcquireNotify removes the leftover.
		_ = os.Remove(holderPath(l.fl.Path()))
	}
	if err := l.fl.Unlock(); err != nil {
		return fmt.Errorf("lock: release %q: %w", l.fl.Path(), err)
	}
	return nil
}
