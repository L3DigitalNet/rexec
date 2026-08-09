//go:build !unix

package exec

import (
	osexec "os/exec"
)

// setProcessGroup is a no-op on platforms without POSIX process groups;
// cancellation there reaches only the direct child.
func setProcessGroup(_ *osexec.Cmd, _ bool) {}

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
