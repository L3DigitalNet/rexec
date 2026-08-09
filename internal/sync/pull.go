package sync

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"

	"github.com/L3DigitalNet/remote-execution/internal/exec"
	"github.com/L3DigitalNet/remote-execution/internal/safety"
)

// pullDirPerm is the mode for parent directories created to receive an
// artifact. Artifacts may be build outputs the developer has not asked to
// share, so the directories rexec creates for them are owner-only.
const pullDirPerm fs.FileMode = 0o700

// PullError reports that one requested artifact could not be retrieved.
//
// Retrieval failures are reported per path and separately from the remote
// command's own outcome (spec §18.7): a failed pull must never be silently
// discarded, and it must never be mistaken for the command having failed.
type PullError struct {
	// Path is the artifact path as the caller requested it, before validation.
	Path string

	// Err is the underlying validation, filesystem, or rsync failure.
	Err error
}

func (e *PullError) Error() string {
	return fmt.Sprintf("sync: pull %q: %v", e.Path, e.Err)
}

func (e *PullError) Unwrap() error { return e.Err }

// Pull copies the requested artifacts from the remote worktree back to the
// local tree, after the remote command has completed (spec §13).
//
// destRoot is the local directory the relative paths resolve against; an empty
// destRoot means the Syncer's LocalRoot. Each path is validated with
// [safety.ValidateRelativeArtifact] first, so an absolute path or one traversing
// above the workspace is rejected before it reaches rsync (spec §13.1).
//
// Every requested path is attempted even after an earlier one fails, and all
// failures are returned joined, because a partial retrieval that reports only
// its first problem would leave the developer believing the rest arrived. The
// returned error, when non-nil, wraps one *PullError per failed path.
//
// Unlike the push direction this transfer does not delete: the local tree is
// authoritative (D1), so a pull adds and overwrites but never removes.
func (s *Syncer) Pull(ctx context.Context, relPaths []string, destRoot string) error {
	if destRoot == "" {
		destRoot = s.LocalRoot
	}

	var failures []error
	for _, requested := range relPaths {
		if err := s.pullOne(ctx, requested, destRoot); err != nil {
			failures = append(failures, &PullError{Path: requested, Err: err})
		}
	}
	return errors.Join(failures...)
}

func (s *Syncer) pullOne(ctx context.Context, requested, destRoot string) error {
	rel, err := safety.ValidateRelativeArtifact(requested)
	if err != nil {
		return err
	}

	// The remote worktree is a POSIX path regardless of the local platform, so
	// it is joined with path, not filepath.
	source := remoteSpec(s.Host, path.Join(s.RemoteWorktree, rel))

	localTarget := filepath.Join(destRoot, filepath.FromSlash(rel))
	parent := filepath.Dir(localTarget)
	if err := os.MkdirAll(parent, pullDirPerm); err != nil {
		return fmt.Errorf("create %s: %w", parent, err)
	}

	// rsync is handed the parent directory, not the target itself; see
	// BuildPullArgs for why that is the only file/directory-agnostic form.
	argv := BuildPullArgs(s.rsyncPath(), source, withTrailingSlash(parent))
	_, code, err := s.run(ctx, exec.Cmd{Argv: argv, Stderr: s.Stderr})
	if err != nil {
		return err
	}
	// A partial transfer (23/24) is tolerated during convergence but not here:
	// the caller asked for this artifact, and half of it is not it.
	if code != 0 {
		return &RsyncError{Argv: argv, Code: code}
	}
	return nil
}
