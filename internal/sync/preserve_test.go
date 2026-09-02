package sync

import (
	"context"
	"errors"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/exec"
)

func TestPreserveCleanupHostedModeRequiresContainmentVerifier(t *testing.T) {
	t.Parallel()

	runs := 0
	s := &Syncer{
		Host:           "worker",
		LocalRoot:      t.TempDir(),
		RemoteWorktree: "/srv/rexec/workspaces/repo/worktree",
		Preserve:       []string{"build/go-verify.stamp"},
		Run: func(context.Context, exec.Cmd) (string, int, error) {
			runs++
			return "", 0, nil
		},
	}

	_, err := s.cleanupPreservedPaths(t.Context())
	if err == nil {
		t.Fatal("cleanupPreservedPaths succeeded without a hosted containment verifier")
	}
	if runs != 0 {
		t.Fatalf("rsync ran %d times before containment refusal", runs)
	}
}

func TestPreserveCleanupVerifiesEveryHostedDestination(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("refuse destination")
	verified := 0
	runs := 0
	const remoteWorktree = "/srv/rexec/workspaces/repo/worktree"
	s := &Syncer{
		Host:           "worker",
		LocalRoot:      t.TempDir(),
		RemoteWorktree: remoteWorktree,
		Preserve:       []string{"build/go-verify.stamp"},
		VerifyRemotePath: func(_ context.Context, root, target string) error {
			verified++
			if root != remoteWorktree {
				t.Errorf("verification root = %q, want %q", root, remoteWorktree)
			}
			if target != remoteWorktree+"/build" {
				t.Errorf("verification target = %q, want %q", target, remoteWorktree+"/build")
			}
			return wantErr
		},
		Run: func(context.Context, exec.Cmd) (string, int, error) {
			runs++
			return "", 0, nil
		},
	}

	_, err := s.cleanupPreservedPaths(t.Context())
	if !errors.Is(err, wantErr) {
		t.Fatalf("cleanupPreservedPaths error = %v, want %v", err, wantErr)
	}
	if verified != 1 {
		t.Fatalf("containment verifier called %d times, want 1", verified)
	}
	if runs != 0 {
		t.Fatalf("rsync ran %d times after containment refusal", runs)
	}
}
