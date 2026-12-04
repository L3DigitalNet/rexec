//go:build !linux

package exec

import (
	"context"
	osexec "os/exec"
	"sync/atomic"
	"syscall"
)

// The supported runtime is Linux. Other distribution targets retain the
// existing os/exec lifecycle rather than claiming unverified group ownership.
func prepareCommand(_ *osexec.Cmd) ([]outputStream, error) { return nil, nil }

// setParentDeathSignal is a no-op: only Linux has a parent-death signal, and
// other targets are build-only (NFR-005).
func setParentDeathSignal(_ *syscall.SysProcAttr) {}

func waitCommand(_ context.Context, cmd *osexec.Cmd, _ *atomic.Bool, _ []outputStream) error {
	return cmd.Wait()
}
