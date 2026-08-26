package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/lock"
)

// `rexec status`: who holds this workspace, answered entirely from local state.
//
// It exists because the queue was previously observable only by reading
// process tables: one invocation holds a workspace at a time, and a waiting
// caller had no way to ask who it was behind (2026-08-26 fleet usage review,
// Finding 3 and recommendation 12).
//
// Two properties are contractual (FR-022, IR-006). It contacts no worker and
// starts no SSH process, so it stays answerable when the worker is down, adds
// no connection latency to a question about a local lock file, and cannot be
// the command that wakes a sleeping host. And it never blocks on the lock —
// the holder probe is internal/lock's non-blocking try and nothing else, so it
// stays answerable precisely when the workspace is busy, which is the only
// time anyone asks.
//
// The worker's mirror path is deliberately NOT reported here: `rexec path`
// already prints it and is the command that pays the round trip for it.
// Printing it from status would either duplicate that round trip or force a
// locally derived guess that can disagree with the worker's own answer.

// cmdStatus prints the workspace identity, lock path and lock holder, one
// field per line in a fixed order.
//
// The field order is stable for scripting: workspace, lock, holder. Only a
// repository or configuration failure exits non-zero, because that is the one
// failure that leaves nothing true to print.
func cmdStatus(_ context.Context, _ targetInvocation) (int, error) {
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
