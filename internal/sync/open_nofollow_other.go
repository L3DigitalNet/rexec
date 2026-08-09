//go:build !unix

package sync

import (
	"fmt"
	"io/fs"
	"os"
)

// openNoFollow fails closed where the platform cannot atomically refuse links.
// rexec's supported release platforms use the Unix implementation.
func openNoFollow(path string) (*os.File, error) {
	_, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("open %s: atomic no-follow open unavailable: %w", path, fs.ErrPermission)
}
