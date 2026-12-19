package main

import (
	"context"
	"fmt"
	"os"

	"github.com/L3DigitalNet/rexec/internal/sync"
)

func cmdPreview(ctx context.Context, _ targetInvocation) (int, error) {
	rc, err := newRunContext()
	if err != nil {
		return statusClientOrCancelled, err
	}
	s, err := sync.NewRoot(rc.root, rc.ws.Root, "", nil)
	if err != nil {
		return statusClientOrCancelled, err
	}
	s.Stderr = os.Stderr
	paths, err := s.Preview(ctx)
	if err != nil {
		return statusClientOrCancelled, err
	}
	git := "disabled"
	if rc.root.Sync.GitContext {
		git = "ENABLED (Git objects and history transfer separately and are absent from this list)"
	}
	if _, err := fmt.Printf("SSH destination: %q\nGit context: %s\n"+
		"Local preview only. Previously synced files may remain on the worker.\n"+
		"Eligible paths:\n%s", rc.root.Remote.Host, git, paths); err != nil {
		return statusClientOrCancelled, err
	}
	return 0, nil
}
