package main

import (
	"context"
	"fmt"
	"os"
	"text/tabwriter"
)

// cmdRouting prints the repository's declared [routing] classification: which
// commands its own configuration says belong on the worker, and which must
// stay local, each with its recorded reason.
//
// This is a report, not a gate — config.Routing is descriptive only (see its
// doc comment in internal/config/root.go), so this command matches nothing
// against the requested command and never changes rexec's own routing
// decision. It exists so the classification an operator wrote down is
// greppable output instead of institutional memory.
func cmdRouting(_ context.Context, _ targetInvocation) (int, error) {
	rc, err := newRunContext()
	if err != nil {
		return statusClientOrCancelled, err
	}

	remote := rc.root.Routing.Remote
	local := rc.root.Routing.Local
	if len(remote) == 0 && len(local) == 0 {
		fmt.Println("no routing declared")
		return 0, nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	if len(remote) > 0 {
		if _, err := fmt.Fprintln(w, "remote"); err != nil {
			return statusClientOrCancelled, err
		}
		for _, rule := range remote {
			if _, err := fmt.Fprintf(w, "  %s\t%s\n", rule.Command, rule.Reason); err != nil {
				return statusClientOrCancelled, err
			}
		}
	}
	if len(local) > 0 {
		if _, err := fmt.Fprintln(w, "local"); err != nil {
			return statusClientOrCancelled, err
		}
		for _, rule := range local {
			if _, err := fmt.Fprintf(w, "  %s\t%s\n", rule.Command, rule.Reason); err != nil {
				return statusClientOrCancelled, err
			}
		}
	}
	if err := w.Flush(); err != nil {
		return statusClientOrCancelled, err
	}
	return 0, nil
}
