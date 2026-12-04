//go:build unix

package exec

import (
	"io"
	"os"
	osexec "os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

type descriptorReader interface {
	Fd() uintptr
}

// foregroundTerminal reports whether stdin is a terminal currently owned by
// the caller's process group. Such a child must share the group to preserve
// normal interactive reads; non-terminal and background-terminal descriptors
// can safely use an isolated process group.
func foregroundTerminal(stdin io.Reader) bool {
	fdReader, ok := stdin.(descriptorReader)
	if !ok {
		return false
	}
	foregroundGroup, err := unix.IoctlGetInt(int(fdReader.Fd()), unix.TIOCGPGRP)
	return err == nil && foregroundGroup == syscall.Getpgrp()
}

// setProcessGroup places the child in its own process group when isolate is
// true, so that cancellation can reach the whole tree (ssh and the processes it
// spawns) rather than only the direct child.
func setProcessGroup(cmd *osexec.Cmd, isolate bool) {
	if !isolate {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// setNewSession makes the child the leader of a new session, and so of a new
// process group whose id is its pid, and on Linux arms the parent-death
// signal. It replaces setProcessGroup's rule for StartDetached's one child.
//
// Setpgid is cleared rather than combined: os/exec applies setsid before
// setpgid in the forked child, and setpgid on a session leader fails with
// EPERM, which would turn every detached start into a start failure. setsid
// alone already gives the child its own group, which leadsProcessGroup
// recognizes so cancellation still reaches the whole tree.
func setNewSession(cmd *osexec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = false
	cmd.SysProcAttr.Setsid = true
	setParentDeathSignal(cmd.SysProcAttr)
}

// leadsProcessGroup reports whether the child was started as the leader of its
// own process group, by setProcessGroup or setNewSession, so its pid doubles
// as a pgid that contains none of the caller's processes.
func leadsProcessGroup(cmd *osexec.Cmd) bool {
	return cmd.SysProcAttr != nil && (cmd.SysProcAttr.Setpgid || cmd.SysProcAttr.Setsid)
}

// terminate asks the cancelled child to exit. When the child leads its own
// process group the signal goes to the group (negative pid); otherwise only the
// child itself is signalled, because a negative pid would reach the caller's own
// process group. On Linux, waitCommand retains the unreaped group leader until
// escalation finishes; other platforms retain os/exec's leader-only WaitDelay.
func terminate(cmd *osexec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if leadsProcessGroup(cmd) {
		// The child is its own group leader, so its pid doubles as the pgid.
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	return cmd.Process.Signal(syscall.SIGTERM)
}

// exitCode reports the child's exit status, mapping death by signal onto the
// shell's 128+N convention rather than the -1 that ProcessState.ExitCode gives
// for signalled processes.
func exitCode(err *osexec.ExitError) int {
	if sig, ok := signalOf(err); ok {
		if s, ok := sig.(syscall.Signal); ok {
			return 128 + int(s)
		}
	}
	return err.ExitCode()
}

// signalOf reports the signal that killed the child, if one did.
func signalOf(err *osexec.ExitError) (os.Signal, bool) {
	if status, ok := err.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return status.Signal(), true
	}
	return nil, false
}
