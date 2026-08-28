//go:build linux

package main

import "golang.org/x/sys/unix"

// isTerminal is a real isatty(3): only the terminal driver answers TCGETS, and
// every other descriptor fails it with ENOTTY.
//
// The mode-bit test it replaced (os.ModeCharDevice) accepted every character
// device, so /dev/null read as a terminal — which made `rexec reclaim
// </dev/null` print a confirmation prompt, hit EOF, decline, and exit 0 instead
// of refusing an unattended removal with the exit 2 that both --help and
// docs/usage.md promise (M9). Any error, including a closed or non-tty
// descriptor, means "not a terminal", which is the direction that refuses
// rather than prompts.
//
// TCGETS rather than TIOCGPGRP, which was the first attempt: TIOCGPGRP asks for
// the foreground process group of the *controlling* terminal and fails with
// ENOTTY on a perfectly good tty that this process has not adopted as its
// controlling terminal — a pty slave opened with O_NOCTTY, or any tty in a
// session whose controlling terminal is a different device. That reports
// "not a terminal" for a descriptor an operator is sitting at, which suppresses
// the reclaim prompt and demands --yes for no reason. TCGETS asks only "is
// there a line discipline behind this fd", which is the question isatty(3)
// itself asks. internal/exec's foregroundTerminal still uses TIOCGPGRP, and
// correctly so: it needs the controlling-terminal relationship, not merely a
// tty.
func isTerminal(fd uintptr) bool {
	_, err := unix.IoctlGetTermios(int(fd), unix.TCGETS)
	return err == nil
}
