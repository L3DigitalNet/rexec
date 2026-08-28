//go:build unix

package main

import "golang.org/x/sys/unix"

// isTerminal is a real isatty(3): only the terminal driver answers a terminal
// ioctl, and every other descriptor fails it with ENOTTY.
//
// The mode-bit test it replaced (os.ModeCharDevice) accepted every character
// device, so /dev/null read as a terminal — which made `rexec reclaim
// </dev/null` print a confirmation prompt, hit EOF, decline, and exit 0 instead
// of refusing an unattended removal with the exit 2 that both --help and
// docs/usage.md promise (M9). Any error, including a closed or non-tty
// descriptor, means "not a terminal", which is the direction that refuses
// rather than prompts.
//
// TIOCGPGRP is the probe rather than TCGETS because it is exposed for every
// GOOS this build tag covers, including the darwin release target where the
// termios request has a different name; internal/exec's foregroundTerminal
// asks the same question the same way.
func isTerminal(fd uintptr) bool {
	_, err := unix.IoctlGetInt(int(fd), unix.TIOCGPGRP)
	return err == nil
}
