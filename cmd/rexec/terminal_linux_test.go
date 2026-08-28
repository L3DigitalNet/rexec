//go:build linux

package main

import (
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// The regression this pins is the whole reason isTerminal probes TCGETS: a pty
// slave opened with O_NOCTTY is a genuine terminal that the test process has
// not adopted as its controlling terminal, and the TIOCGPGRP probe that came
// first answered ENOTTY for it. Under that probe an operator running `rexec
// reclaim` from a terminal the process had not claimed would be told standard
// input is not a terminal and be refused with exit 2 until they passed --yes.
//
// `go test` gives the test binary no controlling terminal of its own in most
// harnesses, so this case is not merely theoretical for rexec's own suite.
func TestIsTerminalAcceptsANonControllingPTYSlave(t *testing.T) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pty available: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })

	// TIOCSPTLCK(0) is unlockpt(3): the slave cannot be opened until the lock
	// is cleared, and TIOCGPTN is ptsname(3) without the libc string buffer.
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Skipf("unlockpt: %v", err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Skipf("ptsname: %v", err)
	}

	name := fmt.Sprintf("/dev/pts/%d", n)
	slave, err := os.OpenFile(name, os.O_RDWR|unix.O_NOCTTY, 0) // #nosec G304 -- the path is built from the kernel's own pty number.
	if err != nil {
		t.Skipf("open %s: %v", name, err)
	}
	t.Cleanup(func() { _ = slave.Close() })

	if !isTerminal(slave.Fd()) {
		t.Errorf("isTerminal(%s) = false, want true: a pty slave is a terminal even when it is not this process's controlling terminal", name)
	}
}
