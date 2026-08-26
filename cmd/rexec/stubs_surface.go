// Placeholder implementation for the status subcommand registered by the
// cli-surface leg. The status-lock leg owns replacing cmdStatus with the real
// behavior; this file exists so the parser, help text and docs have something
// to dispatch to in the meantime, and it is deleted with the last stub.
//
// cmdRouting was replaced by the routing-cmd leg (routing.go) and cmdHistory
// by the history-cmd leg (history.go).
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
