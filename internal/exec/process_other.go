//go:build !unix

package exec

import (
	"io"
	"os"
	osexec "os/exec"
)

// foregroundTerminal is false where this package has no portable job-control
// support; setProcessGroup is a no-op on those platforms anyway.
func foregroundTerminal(_ io.Reader) bool { return false }

// setProcessGroup is a no-op on platforms without POSIX process groups;
// cancellation there reaches only the direct child.
func setProcessGroup(_ *osexec.Cmd, _ bool) {}

// setNewSession is a no-op without POSIX sessions: StartDetached there starts
// an ordinary child with neither a new session nor a parent-death signal.
func setNewSession(_ *osexec.Cmd) {}

// terminate kills the cancelled child. Without process groups there is no
// portable way to reach its descendants.
func terminate(cmd *osexec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

// exitCode reports the child's exit status.
func exitCode(err *osexec.ExitError) int { return err.ExitCode() }

// signalOf always reports "not signalled": without POSIX wait statuses there is
// no portable way to tell a signal death from an ordinary exit.
func signalOf(_ *osexec.ExitError) (os.Signal, bool) { return nil, false }
