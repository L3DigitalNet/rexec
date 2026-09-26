package sync

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/L3DigitalNet/rexec/internal/exec"
	"github.com/L3DigitalNet/rexec/internal/safety"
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
// [safety.ValidateRelativeArtifact] first, so an absolute path, one traversing
// above the workspace, or one rooted at `.git` is rejected before it reaches
// rsync (spec §13.1, FR-015).
//
// The revalidation here is deliberate duplication: cmd/rexec already rejects a
// bad `--pull` at parse time so the diagnostic can name the flag, but this is
// the last gate before an rsync that overwrites local files, and a future
// caller that skipped the parse-time check must not be able to reach it.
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

	sourcePath, err := s.resolvePullSource(ctx, rel)
	if err != nil {
		return err
	}
	source := remoteSpec(s.Host, sourcePath)

	localTarget := filepath.Join(destRoot, filepath.FromSlash(rel))
	parent, err := preparePullDestination(destRoot, localTarget)
	if err != nil {
		return err
	}

	destination := withTrailingSlash(parent)
	if path.Base(sourcePath) != path.Base(rel) {
		// A canonicalized symlink can change the basename. The parent-only
		// pairing would then silently write the canonical name instead of the
		// requested name, so this case needs an exact, type-aware destination.
		isDir, typeErr := s.pullSourceIsDir(ctx, rel, sourcePath)
		if typeErr != nil {
			return typeErr
		}
		destination = localTarget
		if isDir {
			source = withTrailingSlash(source)
			destination = withTrailingSlash(localTarget)
		} else if info, statErr := os.Lstat(localTarget); statErr == nil && info.IsDir() {
			return fmt.Errorf("artifact file destination %s is a directory", localTarget)
		} else if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
			return fmt.Errorf("inspect artifact file destination %s: %w", localTarget, statErr)
		}
	}
	argv := BuildPullArgs(s.rsyncPath(), source, destination, s.RemoteShell)
	_, code, err := s.runProgress(ctx, exec.Cmd{Argv: argv, Stderr: s.Stderr}, "artifact-pull")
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

func (s *Syncer) pullSourceIsDir(ctx context.Context, relative, canonical string) (bool, error) {
	if s.Host != "" {
		if s.RemoteArtifactIsDir == nil {
			return false, errors.New("remote artifact type resolver is required for renamed pulls")
		}
		return s.RemoteArtifactIsDir(ctx, s.RemoteWorktree, relative)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return false, fmt.Errorf("inspect artifact %s: %w", canonical, err)
	}
	return info.IsDir(), nil
}

func (s *Syncer) resolvePullSource(ctx context.Context, rel string) (string, error) {
	if s.Host != "" {
		if s.ResolveRemotePath == nil {
			return "", errors.New("remote artifact resolver is required for hosted pulls")
		}
		resolved, err := s.ResolveRemotePath(ctx, s.RemoteWorktree, rel)
		if err != nil {
			return "", fmt.Errorf("resolve remote artifact: %w", err)
		}
		if !path.IsAbs(resolved) {
			return "", fmt.Errorf("remote artifact resolver returned non-absolute path %q", resolved)
		}
		return path.Clean(resolved), nil
	}

	root, err := filepath.EvalSymlinks(s.RemoteWorktree)
	if err != nil {
		return "", fmt.Errorf("resolve artifact root %s: %w", s.RemoteWorktree, err)
	}
	candidate, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "", fmt.Errorf("resolve artifact %s: %w", rel, err)
	}
	inside, err := filepath.Rel(root, candidate)
	if err != nil {
		return "", fmt.Errorf("resolve artifact %s relative to root: %w", rel, err)
	}
	if inside == "." || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("artifact %q resolves outside remote worktree: %w", rel, safety.ErrEscapesRoot)
	}
	return candidate, nil
}

// preparePullDestination creates the artifact's parent without traversing a
// symlink below destRoot. A repository-controlled parent symlink must not turn
// a pull into a write outside the repository.
func preparePullDestination(destRoot, localTarget string) (string, error) {
	if err := os.MkdirAll(destRoot, pullDirPerm); err != nil {
		return "", fmt.Errorf("create artifact root %s: %w", destRoot, err)
	}
	root, err := os.OpenRoot(destRoot)
	if err != nil {
		return "", fmt.Errorf("open artifact root %s: %w", destRoot, err)
	}
	defer func() { _ = root.Close() }()

	relTarget, err := filepath.Rel(destRoot, localTarget)
	if err != nil {
		return "", fmt.Errorf("resolve artifact destination: %w", err)
	}
	parentRel := filepath.Dir(relTarget)
	if parentRel != "." {
		current := ""
		for component := range strings.SplitSeq(parentRel, string(filepath.Separator)) {
			current = filepath.Join(current, component)
			info, statErr := root.Lstat(current)
			switch {
			case statErr == nil && info.Mode()&os.ModeSymlink != 0:
				return "", fmt.Errorf("artifact destination parent %s is a symbolic link", filepath.Join(destRoot, current))
			case statErr == nil && !info.IsDir():
				return "", fmt.Errorf("artifact destination parent %s is not a directory", filepath.Join(destRoot, current))
			case statErr == nil:
				continue
			case !errors.Is(statErr, fs.ErrNotExist):
				return "", fmt.Errorf("inspect artifact destination parent %s: %w", filepath.Join(destRoot, current), statErr)
			}
			if mkdirErr := root.Mkdir(current, pullDirPerm); mkdirErr != nil {
				return "", fmt.Errorf("create artifact destination parent %s: %w", filepath.Join(destRoot, current), mkdirErr)
			}
		}
	}

	if info, statErr := root.Lstat(relTarget); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("artifact destination %s is a symbolic link", localTarget)
	} else if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return "", fmt.Errorf("inspect artifact destination %s: %w", localTarget, statErr)
	}
	return filepath.Dir(localTarget), nil
}
