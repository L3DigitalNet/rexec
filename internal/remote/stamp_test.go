package remote

import (
	"context"
	"strings"
	"testing"
)

// The stamp is what `rexec reclaim` dates a workspace by, so a touch that
// silently failed left the mirror carrying whatever mtime it last had — and a
// stale mtime is indistinguishable from genuine idleness, which is how a
// workspace in active use gets reclaimed. Both halves of the command must
// therefore be mandatory, and the failure must reach the caller.
func TestEnsureWorkspaceFailsWhenTheStampCannotBeWritten(t *testing.T) {
	f := &fakeRunner{responses: []response{{code: 1, stderr: "touch: Permission denied"}}}
	err := testClient(f).EnsureWorkspace(context.Background(),
		"/srv/rexec/workspaces/repo-a1b2c3", "/srv/rexec/workspaces/repo-a1b2c3/worktree")
	if err == nil {
		t.Fatal("EnsureWorkspace succeeded despite a failed stamp write, want an error")
	}

	cmd := f.lastRemoteCommand(t)
	if strings.Contains(cmd, "|| :") {
		t.Errorf("the stamp write is still best effort: %q", cmd)
	}
	// Quoted as internal/shell renders every non-inert argument.
	for _, want := range []string{"mkdir '-p' '--'", "touch '--'", "/" + WorkspaceStampName} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command %q does not contain %q", cmd, want)
		}
	}
}

// The containment check runs before any command string exists: the stamp is
// only ever placed in the workspace the worktree belongs to.
func TestEnsureWorkspaceRefusesAWorktreeOutsideItsWorkspace(t *testing.T) {
	f := &fakeRunner{}
	err := testClient(f).EnsureWorkspace(context.Background(),
		"/srv/rexec/workspaces/repo-a1b2c3", "/srv/rexec/workspaces/other/worktree")
	if err == nil {
		t.Fatal("EnsureWorkspace accepted a worktree outside its workspace")
	}
	if len(f.calls) != 0 {
		t.Errorf("a command was built for a refused path: %q", f.calls[0].Argv)
	}
}

func TestWorkspaceSessionFailureSuggestsCheckingMaxSessions(t *testing.T) {
	f := &fakeRunner{responses: []response{{code: 255, stderr: "private banner"}}}
	err := testClient(f).EnsureWorkspace(context.Background(),
		"/srv/rexec/workspaces/repo", "/srv/rexec/workspaces/repo/worktree")
	if KindOf(err) != ControlFailure || !strings.Contains(err.Error(), "MaxSessions") ||
		!strings.Contains(err.Error(), "ssh exited 255") || strings.Contains(err.Error(), "private banner") {
		t.Errorf("workspace failure = %v, want a classified SSH failure with a safe session-limit hint", err)
	}
}
