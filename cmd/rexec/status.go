package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/lock"
)

// `rexec status`: who holds this workspace, and where its mirror is.
//
// It exists because the queue was previously observable only by reading
// process tables: one invocation holds a workspace at a time, and a waiting
// caller had no way to ask who it was behind (2026-08-26 fleet usage review,
// Finding 3 and recommendation 12).
//
// Two properties are contractual. It never blocks on the lock — the holder
// probe is internal/lock's non-blocking try and nothing else, so `rexec status`
// stays answerable precisely when the workspace is busy, which is the only time
// anyone asks. And it exits 0 even when the worker is unreachable: a status
// report that fails because the machine it reports on is down inverts its own
// purpose, so the mirror line degrades to a stated reason and the local facts
// are still printed.

// cmdStatus prints the workspace identity, lock path, lock holder and worker
// mirror path, one field per line in a fixed order.
//
// The field order is stable for scripting: workspace, lock, holder, mirror.
// Only a repository or configuration failure exits non-zero, because that is
// the one failure that leaves nothing true to print.
func cmdStatus(ctx context.Context, _ targetInvocation) (int, error) {
	rc, err := newRunContext()
	if err != nil {
		return statusClientOrCancelled, err
	}

	fmt.Printf("workspace %s\n", rc.workspaceID)

	lockFile, err := rc.lockPath()
	if err != nil {
		return statusClientOrCancelled, err
	}
	fmt.Printf("lock %s\n", lockFile)
	fmt.Printf("holder %s\n", holderLine(lockFile))

	// Resolved through openWorker, the same round trip `rexec path` pays, so
	// both commands report one worker-owned value rather than two locally
	// derived guesses that can disagree (IR-004).
	view, err := rc.openWorker(ctx)
	if err != nil {
		fmt.Printf("mirror unavailable: %s\n", singleLine(err.Error()))
		return 0, nil
	}
	fmt.Printf("mirror %s\n", view.worktree)
	return 0, nil
}

// holderLine renders the holder field's value.
//
// "free" is printed only when the lock was proven free by a successful
// try-lock. A lock that is held but unidentifiable prints as held: claiming
// "free" for a busy workspace would send the reader hunting a phantom.
func holderLine(lockFile string) string {
	holder, ok, err := lock.ReadHolder(lockFile)
	switch {
	case ok:
		line := fmt.Sprintf("%s pid %d since %s %s",
			holder.InvocationID, holder.PID, holder.StartedAt, holder.Subcommand)
		if len(holder.Argv) > 0 {
			line += " " + strings.Join(holder.Argv, " ")
		}
		return line
	case errors.Is(err, lock.ErrHolderUnknown):
		return "held by an unidentified invocation"
	case err != nil:
		return fmt.Sprintf("unavailable: %s", singleLine(err.Error()))
	default:
		return "free"
	}
}

// singleLine flattens a diagnostic so one field never spans two output lines
// and breaks the one-field-per-line contract a caller parses against.
func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
