//go:build unix

package main

import (
	osexec "os/exec"
	"syscall"
)

// isolateProbeProcessGroup puts a doctor probe (doctor_reach.go) in its own
// process group and makes cancellation signal that whole group.
//
// os/exec's default Cancel kills only the direct child. A probe such as
// `tailscale status` or `ssh -G` can leave a descendant holding the inherited
// stdout pipe, and Output() then blocks reading that pipe long after the
// deadline that was supposed to bound it — the probe's timeout would stop
// being a bound on the doctor run (Codex review M6). Signalling the group
// reaches those descendants.
//
// SIGKILL rather than SIGTERM: these probes are read-only and have no cleanup
// worth waiting for, and the caller is a diagnostic decorating a failure the
// operator is already waiting on. The command's WaitDelay is the second half
// of the bound — it closes the output plumbing even if some process survives
// the signal.
func isolateProbeProcessGroup(cmd *osexec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// The child is its own group leader, so its pid doubles as the pgid.
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
