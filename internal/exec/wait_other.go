//go:build !linux

package exec

import (
	"context"
	osexec "os/exec"
	"sync/atomic"
)

// The supported runtime is Linux. Other distribution targets retain the
// existing os/exec lifecycle rather than claiming unverified group ownership.
func prepareCommand(_ *osexec.Cmd) ([]outputStream, error) { return nil, nil }

func waitCommand(_ context.Context, cmd *osexec.Cmd, _ *atomic.Bool, _ []outputStream) error {
	return cmd.Wait()
}
