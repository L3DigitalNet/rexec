//go:build darwin

package main

import "golang.org/x/sys/unix"

// isTerminal is a real isatty(3) for the darwin release target; see
// terminal_linux.go for why the probe is the termios request rather than
// TIOCGPGRP. The request is spelled TIOCGETA here because that is the name the
// BSD terminal driver gives the same call.
func isTerminal(fd uintptr) bool {
	_, err := unix.IoctlGetTermios(int(fd), unix.TIOCGETA)
	return err == nil
}
