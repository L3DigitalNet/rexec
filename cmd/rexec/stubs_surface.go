// Placeholder implementations for the status, routing and history
// subcommands registered by the cli-surface leg. Each engineer leg listed
// below owns replacing its stub with the real behavior; this file exists so
// the parser, help text and docs have something to dispatch to in the
// meantime. Replaced by:
//   - status-lock leg replaces cmdStatus
//   - routing-cmd leg replaces cmdRouting
//   - history-cmd leg replaces cmdHistory
package main

import (
	"context"
	"fmt"
	"os"
)

func cmdStatus(_ context.Context, _ targetInvocation) (int, error) {
	fmt.Fprintln(os.Stderr, "rexec: status is not implemented yet")
	return 0, nil
}

func cmdRouting(_ context.Context, _ targetInvocation) (int, error) {
	fmt.Fprintln(os.Stderr, "rexec: routing is not implemented yet")
	return 0, nil
}

func cmdHistory(_ context.Context, _ targetInvocation) (int, error) {
	fmt.Fprintln(os.Stderr, "rexec: history is not implemented yet")
	return 0, nil
}
