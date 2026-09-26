//go:build unix

package lock

import (
	"os"

	"golang.org/x/sys/unix"
)

// Nonblocking open prevents irregular metadata from stalling status before
// descriptor validation. No-follow keeps attribution on the sidecar itself.
func openSidecar(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}
