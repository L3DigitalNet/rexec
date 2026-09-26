//go:build !unix

package lock

import "os"

func openSidecar(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrHolderUnknown
	}
	return os.Open(path)
}
