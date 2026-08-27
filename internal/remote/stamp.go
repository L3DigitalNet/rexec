package remote

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/safety"
	"github.com/L3DigitalNet/remote-execution/internal/shell"
)

// WorkspaceStampName is the empty file whose mtime records when a workspace was
// last opened for a run or a sync.
//
// Cross-file contract: it is written here by [Client.EnsureWorkspace] and read
// by the `reclaim` listing script in cmd/rexec/reclaim.go, which treats a
// workspace carrying it as having a `stamp` idle signal and falls back to a
// subtree scan when it is absent. Renaming it in one place silently downgrades
// every workspace to the expensive fallback rather than failing, so both ends
// must move together.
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
// The stamp write is deliberately best effort. A workspace whose stamp cannot
// be written is still reclaimable through the subtree fallback, and refusing to
// run a caller's command because a zero-byte marker could not be touched would
// trade a cheap degradation for an outage. The directory creation is not best
// effort: without it synchronization has nowhere to write.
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
		" && { " + shell.QuoteCommand([]string{"touch", "--", stamp}) + " || :; }"
	return c.runControl(ctx, "workspace", cmd)
}
