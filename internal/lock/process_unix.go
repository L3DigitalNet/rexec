//go:build unix

package lock

import (
	"errors"
	"syscall"
)

// pidAlive reports whether a process with this pid currently exists.
//
// Signal 0 performs the permission and existence checks without delivering
// anything, so this observes the process table without disturbing it. EPERM
// counts as alive: the process exists, it merely belongs to another user —
// which is the right answer here, because the question is "does the recorded
// holder still exist", not "may we signal it".
//
// A pid can be recycled, so a true answer is evidence and not proof. That is
// acceptable for the one caller (ReadHolder's best-effort attribution) because
// the check is only ever used to withhold a claim, never to strengthen one
// beyond what the lock itself proves.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
