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
// local tree, after the remote command has completed (spec §13, FR-041).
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
// The retrieval runs in four ordered stages (plan D-010, D-011):
//
//  1. One resolution of every valid path — a single [ResolveRemotePathsFunc]
//     round trip when hosted, the same containment check locally otherwise.
//  2. Per path, before any transfer: the destination-parent and destination
//     symlink checks, and the refusal of a renamed file over a local
//     directory. A path failing here is never transferred.
//  3. One shared rsync for every direct path, followed — only if it failed
//     for a reason other than cancellation — by the attribution pass.
//  4. Each aliased path by its own per-path transfer, in request order.
//
// Every requested path is attempted even after an earlier one fails, and all
// failures are returned joined, because a partial retrieval that reports only
// its first problem would leave the developer believing the rest arrived. The
// returned error, when non-nil, wraps exactly one *PullError per failed path.
// A resolution answer that breaks the [ResolveRemotePathsFunc] contract fails
// every path. Cancelling ctx — which is also how cmd/rexec aborts a retrieval
// whose protected span was lost (ERR-013) — ends the retrieval: every path not
// yet confirmed gets its own error and no further transfer starts.
//
// Unlike the push direction this transfer does not delete: the local tree is
// authoritative (D1), so a pull adds and overwrites but never removes. A
// partial transfer (rsync 23/24) is a failure of the path it affects, and the
// bytes it already wrote stay in place for the caller to inspect (FR-013).
func (s *Syncer) Pull(ctx context.Context, relPaths []string, destRoot string) error {
	if destRoot == "" {
		destRoot = s.LocalRoot
	}

	requests := make([]*pullRequest, len(relPaths))
	var valid []*pullRequest
	for i, requested := range relPaths {
		r := &pullRequest{requested: requested}
		requests[i] = r
		if r.rel, r.err = safety.ValidateRelativeArtifact(requested); r.err == nil {
			valid = append(valid, r)
		}
	}

	root := s.resolvePullSources(ctx, valid)
	markOverlappingRequests(valid)
	var direct, aliased []*pullRequest
	for _, r := range valid {
		if r.err != nil {
			continue
		}
		if r.err = r.prepare(destRoot); r.err != nil {
			continue
		}
		if r.aliased {
			aliased = append(aliased, r)
		} else {
			direct = append(direct, r)
		}
	}

	s.pullShared(ctx, root, destRoot, direct)
	for _, r := range aliased {
		r.err = s.pullPerPath(ctx, r)
	}

	var failures []error
	for _, r := range requests {
		if r.err != nil {
			failures = append(failures, &PullError{Path: r.requested, Err: r.err})
		}
	}
	return errors.Join(failures...)
}

// pullRequest is one requested path's state through Pull. err is the path's
// first failure; once set, no later stage touches the path.
type pullRequest struct {
	requested   string // as the caller wrote it; the PullError path
	rel         string // validated, cleaned, slash-separated
	canonical   string // resolved source path, strictly below the canonical root
	isDir       bool   // the resolved source's type
	aliased     bool   // D-011: excluded from the shared transfer
	localTarget string
	parent      string
	err         error
}

// renamed reports whether canonicalization changed the final component, the
// one case where the per-path parent pairing would write the canonical name
// instead of the requested one.
func (r *pullRequest) renamed() bool {
	return path.Base(r.canonical) != path.Base(r.rel)
}

// prepare runs the per-path local checks every transfer form relies on. It
// runs for every path before any transfer starts (FR-041), so a local defect
// in one path's destination can never be discovered half-way through a batch.
func (r *pullRequest) prepare(destRoot string) error {
	r.localTarget = filepath.Join(destRoot, filepath.FromSlash(r.rel))
	parent, err := preparePullDestination(destRoot, r.localTarget)
	if err != nil {
		return err
	}
	r.parent = parent
	if !r.renamed() || r.isDir {
		return nil
	}
	// A renamed file gets an exact destination, so rsync would replace a
	// local directory of that name rather than write inside it.
	if info, statErr := os.Lstat(r.localTarget); statErr == nil && info.IsDir() {
		return fmt.Errorf("artifact file destination %s is a directory", r.localTarget)
	} else if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return fmt.Errorf("inspect artifact file destination %s: %w", r.localTarget, statErr)
	}
	return nil
}

// markOverlappingRequests applies D-011's overlap rule: a request equal to,
// a component-wise prefix of, or prefixed by another request is aliased.
//
// It compares every validated request, including ones that already failed:
// excluding too much only routes a path to the per-path form, which is always
// correct, while a shared transfer carrying two overlapping entries would make
// the final local bytes depend on rsync's internal ordering instead of the
// request order the per-path implementation honored (EC-041). Lexical
// comparison is exact because local destinations are always the requested
// paths and a symlinked local parent is refused in prepare.
func markOverlappingRequests(valid []*pullRequest) {
	for i, a := range valid {
		for j, b := range valid {
			if i != j && (a.rel == b.rel || strings.HasPrefix(a.rel, b.rel+"/") || strings.HasPrefix(b.rel, a.rel+"/")) {
				a.aliased = true
			}
		}
	}
}

// pullShared transfers every direct path in one rsync (D-010) and, when that
// transfer fails for any reason but cancellation, runs the attribution pass.
//
// Direct paths are exactly those whose canonical path is the canonical root
// plus the requested path and which overlap no other request, because only
// then does a --files-from entry relative to the canonical root land where
// the per-path transfer would have put it (spec D-024). A renamed or
// ancestor-aliased path listed by its canonical name would land at that name
// instead of the requested one, and listed by its requested name the sender
// would follow the symlink resolution already pinned — sending a renamed
// final component as a link rather than its target — so those paths stay on
// the per-path form.
//
// The attribution pass exists because rsync returns one exit status for the
// whole list and cannot say which entry failed: re-transferring each path of
// the failed batch individually, at most once, gives every path exactly its
// own success or its own PullError (EC-043). Parsing rsync's error text to
// attribute the failure instead was rejected as locale- and
// version-dependent. The pass is skipped once ctx is cancelled — caller
// cancellation and span loss both arrive that way — because retrying then
// would either fail instantly or run a transfer the protected span no longer
// covers; every path keeps the shared failure as its own error instead.
func (s *Syncer) pullShared(ctx context.Context, root, destRoot string, direct []*pullRequest) {
	if len(direct) == 0 {
		return
	}
	var list strings.Builder
	for _, r := range direct {
		list.WriteString(r.rel)
		list.WriteByte(0)
	}
	argv := BuildSharedPullArgs(s.rsyncPath(), remoteSpec(s.Host, withTrailingSlash(root)), withTrailingSlash(destRoot), s.RemoteShell)
	err := s.runPull(ctx, exec.Cmd{Argv: argv, Stdin: strings.NewReader(list.String()), Stderr: s.Stderr})
	if err == nil {
		return
	}
	if ctx.Err() != nil {
		for _, r := range direct {
			r.err = err
		}
		return
	}
	for _, r := range direct {
		r.err = s.pullPerPath(ctx, r)
	}
}

// pullPerPath transfers one resolved path in the released per-path form.
//
// Normally the canonical source pairs with the local parent directory; when
// canonicalization renamed the final component the destination is instead
// the exact requested path, type-aware from the resolution's IsDir, so no
// further type round trip is needed (see [BuildPullArgs]).
func (s *Syncer) pullPerPath(ctx context.Context, r *pullRequest) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("artifact retrieval cancelled before this path was transferred: %w", err)
	}
	source := remoteSpec(s.Host, r.canonical)
	destination := withTrailingSlash(r.parent)
	if r.renamed() {
		destination = r.localTarget
		if r.isDir {
			source = withTrailingSlash(source)
			destination = withTrailingSlash(r.localTarget)
		}
	}
	argv := BuildPullArgs(s.rsyncPath(), source, destination, s.RemoteShell)
	return s.runPull(ctx, exec.Cmd{Argv: argv, Stderr: s.Stderr})
}

// runPull runs one retrieval rsync. A partial transfer (23/24) is tolerated
// during convergence but not here: the caller asked for this artifact, and
// half of it is not it.
func (s *Syncer) runPull(ctx context.Context, c exec.Cmd) error {
	_, code, err := s.runProgress(ctx, c, "artifact-pull")
	if err != nil {
		return err
	}
	if code != 0 {
		return &RsyncError{Argv: c.Argv, Code: code}
	}
	return nil
}

// resolvePullSources resolves every valid request and returns the canonical
// root, recording each path's canonical source, type, and rename-or-ancestor
// alias, or its own failure. A failure of the resolution as a whole is
// recorded on every path.
func (s *Syncer) resolvePullSources(ctx context.Context, valid []*pullRequest) string {
	if len(valid) == 0 {
		return ""
	}
	if s.Host == "" {
		return resolveLocalPullSources(s.RemoteWorktree, valid)
	}
	if s.ResolveRemotePaths == nil {
		failAll(valid, errors.New("remote artifact resolver is required for hosted pulls"))
		return ""
	}
	rels := make([]string, len(valid))
	for i, r := range valid {
		rels[i] = r.rel
	}
	res, err := s.ResolveRemotePaths(ctx, s.RemoteWorktree, rels)
	if err == nil {
		err = checkPullResolution(res, len(rels))
	}
	if err != nil {
		failAll(valid, fmt.Errorf("resolve remote artifacts: %w", err))
		return ""
	}
	for i, r := range valid {
		record := res.Paths[i]
		if record.Err != nil {
			r.err = fmt.Errorf("resolve remote artifact: %w", record.Err)
			continue
		}
		r.canonical, r.isDir = record.Canonical, record.IsDir
		r.aliased = record.Canonical != path.Join(res.Root, r.rel)
	}
	return res.Root
}

// checkPullResolution enforces the [ResolveRemotePathsFunc] contract on an
// answer. Every resolved canonical path becomes an rsync source, and the root
// becomes the shared transfer's source, so an answer that miscounts its
// records or places a path outside its own root is rejected whole rather
// than trusted for the records that look right: records carry no identity,
// and one out of place would pull one path's bytes into another's name.
func checkPullResolution(res PullResolution, want int) error {
	if len(res.Paths) != want {
		return fmt.Errorf("resolver returned %d records for %d paths", len(res.Paths), want)
	}
	rootChecked := false
	for i, record := range res.Paths {
		if record.Err != nil {
			continue
		}
		if !rootChecked {
			if !path.IsAbs(res.Root) || path.Clean(res.Root) != res.Root {
				return fmt.Errorf("resolver returned non-canonical root %q", res.Root)
			}
			rootChecked = true
		}
		below, inside := strings.CutPrefix(record.Canonical, strings.TrimSuffix(res.Root, "/")+"/")
		if !inside || below == "" || path.Clean(record.Canonical) != record.Canonical {
			return fmt.Errorf("resolver returned path %q for record %d, not canonical below %q", record.Canonical, i+1, res.Root)
		}
	}
	return nil
}

// resolveLocalPullSources is local mode's equivalent of the hosted batch
// resolver: the same containment rule on the local filesystem.
func resolveLocalPullSources(remoteWorktree string, valid []*pullRequest) string {
	root, err := filepath.EvalSymlinks(remoteWorktree)
	if err != nil {
		failAll(valid, fmt.Errorf("resolve artifact root %s: %w", remoteWorktree, err))
		return ""
	}
	for _, r := range valid {
		requested := filepath.Join(root, filepath.FromSlash(r.rel))
		candidate, err := filepath.EvalSymlinks(requested)
		if err != nil {
			r.err = fmt.Errorf("resolve artifact %s: %w", r.rel, err)
			continue
		}
		inside, err := filepath.Rel(root, candidate)
		if err != nil {
			r.err = fmt.Errorf("resolve artifact %s relative to root: %w", r.rel, err)
			continue
		}
		if inside == "." || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
			r.err = fmt.Errorf("artifact %q resolves outside remote worktree: %w", r.rel, safety.ErrEscapesRoot)
			continue
		}
		info, err := os.Stat(candidate)
		if err != nil {
			r.err = fmt.Errorf("inspect artifact %s: %w", candidate, err)
			continue
		}
		r.canonical, r.isDir = candidate, info.IsDir()
		r.aliased = candidate != requested
	}
	return root
}

func failAll(requests []*pullRequest, err error) {
	for _, r := range requests {
		r.err = err
	}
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
