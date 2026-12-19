package remote

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/L3DigitalNet/rexec/internal/safety"
	"github.com/L3DigitalNet/rexec/internal/shell"
)

// WorkspaceStampName is the empty file whose mtime records when a workspace was
// last opened for a run or a sync.
//
// Cross-file contract: it is written here by [Client.EnsureWorkspace] and read
// by both `reclaim` scripts in cmd/rexec/reclaim.go — the listing script treats
// a workspace carrying it as having a `stamp` idle signal and falls back to a
// subtree scan when it is absent, and the removal script re-stats it and takes
// an exclusive `flock` on it to prove no run holds the workspace. Renaming it
// in one place silently downgrades every workspace to the expensive fallback
// and disarms the lock probe rather than failing, so all ends must move
// together.
//
// It lives beside the mirror rather than inside it, because rsync owns the
// mirror's contents and would delete a file the local tree does not have.
const WorkspaceStampName = "last-used"

// EnsureWorkspace prepares a workspace for synchronization: it creates the
// mirror directory and refreshes the workspace's last-used stamp in one round
// trip.
//
// The stamp exists because a workspace's own directory mtime does not change
// when synchronization writes deeper in the tree, so age reaping that trusted
// it would destroy mirrors that are actively in use (issue #14). Recording the
// moment of use here costs nothing: this control op already runs before every
// run and every sync.
//
// Both halves are mandatory, and the stamp deliberately stopped being best
// effort. A workspace whose stamp cannot be refreshed keeps whatever mtime it
// last had, so `rexec reclaim` reads a stale timestamp as proof of idleness and
// removes a mirror that is in use right now; the subtree fallback does not save
// it, because that fallback only applies when the stamp file is *absent*. The
// failure is also the one the reclamation lease depends on: the wrapper holds a
// shared lock on this same file for the run's lifetime, so a stamp that cannot
// be written is a workspace that cannot be protected. Failing the invocation
// here is loud and recoverable; a silently unrefreshed stamp is neither.
//
// Run and sync refresh the stamp while [Client.StartExclusionHolder] holds
// the workspace open. Only the holder can bootstrap a workspace because
// creation, exclusion-object publication and lock acquisition must share
// the same arbitration window (FR-031). The Git-context reference reuses
// this operation directly because it has no exclusion object.
func (c *Client) EnsureWorkspace(ctx context.Context, workspace, worktree string) error {
	if strings.TrimSpace(workspace) == "" || strings.TrimSpace(worktree) == "" {
		return &Error{
			Kind: ClientFailure,
			Op:   "workspace",
			Host: c.Host,
			Err:  errors.New("remote: empty workspace or worktree path"),
		}
	}
	// The stamp is only ever placed inside the workspace the worktree belongs
	// to; proving the containment here means the joined path below cannot be
	// steered outside the workspaces root by a malformed caller path.
	if _, err := safety.ValidateUnderRoot(workspace, worktree); err != nil {
		return &Error{Kind: ClientFailure, Op: "workspace", Host: c.Host, Err: err}
	}
	stamp := path.Join(workspace, WorkspaceStampName)
	cmd := shell.QuoteCommand([]string{"mkdir", "-p", "--", worktree}) +
		" && " + shell.QuoteCommand([]string{"touch", "--", stamp})
	err := c.runControl(ctx, "workspace", cmd)
	if KindOf(err) == ControlFailure {
		// The exclusion holder already occupies one SSH session. A separate
		// doctor probe can succeed even when sshd refuses this second one.
		return fmt.Errorf("%w. Check the SSH connection. If standalone SSH works, verify that sshd allows at least three sessions per connection (MaxSessions)", err)
	}
	return err
}
