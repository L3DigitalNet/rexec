// Package workspace discovers the local repository that a rexec invocation
// operates on and derives the stable identity used to name its remote
// mirror directory and cache directory.
//
// Identity is derived, not stored: re-running Discover and ID against the
// same repository root on the same source host always yields the same
// workspace ID, so the remote layout under
// ~/.local/state/rexec/workspaces/<source-host>/<workspace-id>/ is
// reproducible across invocations without a local state file.
package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Workspace identifies the local repository an invocation operates from.
type Workspace struct {
	// Root is the canonical absolute path to the repository's top level
	// (symlinks resolved), as returned by Discover.
	Root string
	// RelDir is the caller's working directory relative to Root, using "."
	// when the caller is at the repository root. It is joined onto the
	// remote worktree path to reproduce the caller's relative position
	// remotely (spec §8).
	RelDir string
}

// Discover locates the Git repository containing cwd and records cwd's
// position relative to its root.
//
// The root is canonicalized (absolute path with symlinks resolved) so that
// ID computation is stable regardless of which symlinked path the caller
// used to reach the repository. Discover fails with a clear error when cwd
// is not inside a Git repository, since rexec has no synchronization root
// to work from in that case (spec §8).
func Discover(cwd string) (Workspace, error) {
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		return Workspace{}, fmt.Errorf("workspace: resolve absolute path for %q: %w", cwd, err)
	}

	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	cmd.Dir = absCwd
	out, err := cmd.Output()
	if err != nil {
		return Workspace{}, fmt.Errorf("workspace: %q is not inside a Git repository (git rev-parse --show-toplevel failed): %w", absCwd, err)
	}

	rawRoot := strings.TrimSuffix(string(out), "\n")
	if rawRoot == "" {
		return Workspace{}, fmt.Errorf("workspace: git rev-parse --show-toplevel returned an empty path for %q", absCwd)
	}

	canonicalRoot, err := canonicalize(rawRoot)
	if err != nil {
		return Workspace{}, fmt.Errorf("workspace: canonicalize repository root %q: %w", rawRoot, err)
	}

	canonicalCwd, err := canonicalize(absCwd)
	if err != nil {
		return Workspace{}, fmt.Errorf("workspace: canonicalize working directory %q: %w", absCwd, err)
	}

	relDir, err := filepath.Rel(canonicalRoot, canonicalCwd)
	if err != nil {
		return Workspace{}, fmt.Errorf("workspace: compute %q relative to repository root %q: %w", canonicalCwd, canonicalRoot, err)
	}
	if relDir == ".." || strings.HasPrefix(relDir, ".."+string(filepath.Separator)) {
		return Workspace{}, fmt.Errorf("workspace: working directory %q is outside repository root %q", canonicalCwd, canonicalRoot)
	}

	return Workspace{Root: canonicalRoot, RelDir: relDir}, nil
}

// canonicalize resolves p to an absolute, symlink-free path so that
// different local paths reaching the same repository (e.g. via a symlinked
// parent directory) canonicalize to an identical workspace_key input.
func canonicalize(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return resolved, nil
}

// Canonicalize resolves p to an absolute, symlink-free path.
//
// It is the exported form of the canonicalization every identity input passes
// through, and it exists so that internal/sync canonicalizes the Git common
// directory by *calling* the repository root's canonicalizer rather than by
// reimplementing it (FR-029, D-004). Two parallel implementations would drift,
// and a drifted one silently keys a symlinked and a real path to two different
// context references, which costs exactly the sharing the reference exists for.
func Canonicalize(p string) (string, error) { return canonicalize(p) }

// SanitizeHostname returns a path-safe token derived from h (spec §7.2):
// lowercased, keeping only [a-z0-9.-] and replacing every other rune with
// "-". This keeps the sanitized hostname usable as a single path segment on
// both the local and remote filesystems.
func SanitizeHostname(h string) string {
	lower := strings.ToLower(h)
	var b strings.Builder
	b.Grow(len(lower))
	for _, r := range lower {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	return b.String()
}

// ID computes the stable workspace identifier for a repository rooted at
// canonicalRoot, as executed from the raw sourceHostname (spec §7.1, §27.9).
//
// The format is fixed by the spec and by remote paths already laid out
// under it: workspace_key = sourceHostname + NUL + canonicalRoot, hashed with
// SHA-256, keeping the first 12 lowercase hex characters (6 bytes) of the
// digest. The ID is "<repo-basename>-<hash>". basename alone is not unique
// (spec §7.1): the hash guards against collisions between repositories that
// share a basename, multiple clones of one repository, or the same
// repository executed from different source hosts. Callers must pass the raw
// hostname rather than the path-safe form returned by SanitizeHostname: the
// sanitizer is intentionally many-to-one and therefore unsuitable as identity
// input. The key layout and hash prefix length are persistent path contracts.
func ID(sourceHostname, canonicalRoot string) string {
	key := sourceHostname + "\x00" + canonicalRoot
	sum := sha256.Sum256([]byte(key))
	hash := hex.EncodeToString(sum[:])[:12]
	base := filepath.Base(canonicalRoot)
	return base + "-" + hash
}

// NestedWorktrees returns the linked `git worktree` checkouts that live
// strictly below root, as root-relative slash-separated paths with a
// trailing slash (e.g. ".claude/worktrees/leg-a/"), sorted for determinism.
//
// A linked worktree outside the repository root is already its own workspace:
// it has its own canonical root, hence its own workspace ID, mirror and lock
// (FR-007). One created *inside* the root is the inverse problem — it is an
// ordinary directory to rsync, so a sibling worktree's entire checkout is
// mirrored as content of the parent workspace, where it churns under
// convergence and can strand stale directories in the mirror (issue #11, fleet
// usage review 2026-08-26 rec 11). Callers use this list to withhold them.
//
// Discovery is fail-closed: a `git worktree list` that cannot answer — an old
// Git, an unreadable administrative directory, a repository mid-reconfiguration
// — returns an error naming the Git failure, and the invocation must stop
// before the remote command starts (FR-021, OQ-003). Degrading to "no
// exclusions" was rejected: it silently reinstates the leak this function
// exists to prevent, mirroring a sibling worktree's whole checkout into the
// parent workspace at exactly the moment nobody is watching for it (issue #11).
//
// The root is canonicalized here as well as in [Discover], even though callers
// normally pass Discover's output: every reported worktree path is resolved
// before the containment test, and comparing a resolved path against an
// unresolved root would classify a nested worktree as external and silently
// reinstate the leak.
func NestedWorktrees(root string) ([]string, error) {
	canonicalRoot, err := canonicalize(root)
	if err != nil {
		return nil, fmt.Errorf("workspace: canonicalize repository root %q for worktree discovery: %w", root, err)
	}

	cmd := exec.Command("git", "-C", canonicalRoot, "worktree", "list", "--porcelain", "-z") // #nosec G204 -- canonicalRoot is a resolved local path, passed as an argument rather than through a shell.
	out, err := cmd.Output()
	if err != nil {
		// Git writes the actual reason to standard error, which Output captures
		// in an *exec.ExitError but drops from its Error() text; without it the
		// user sees only "exit status 128" for anything from a corrupt
		// administrative file to a Git too old for --porcelain -z.
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return nil, fmt.Errorf("workspace: git worktree list in %q failed: %w: %s", canonicalRoot, err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return nil, fmt.Errorf("workspace: git worktree list in %q failed: %w", canonicalRoot, err)
	}

	var nested []string
	// With -z every attribute is its own NUL-terminated field, so a worktree
	// path containing a newline or a quote arrives verbatim. The non-z
	// porcelain form C-quotes such paths, which would need unquoting here and
	// would silently mis-anchor an exclude if it were skipped.
	for field := range strings.SplitSeq(string(out), "\x00") {
		path, ok := strings.CutPrefix(field, "worktree ")
		if !ok {
			continue
		}
		rel, ok, err := relativeUnder(canonicalRoot, path)
		if err != nil {
			return nil, fmt.Errorf("workspace: locate linked worktree %q reported by git in %q: %w", path, canonicalRoot, err)
		}
		if !ok {
			continue
		}
		nested = append(nested, rel)
	}
	slices.Sort(nested)
	return slices.Compact(nested), nil
}

// relativeUnder canonicalizes worktreePath and reports its path relative to
// canonicalRoot, with a trailing slash, when it lies strictly below the root.
//
// The main checkout (equal to the root) and every worktree outside the root
// report false without an error: neither can be mirrored as content of this
// workspace.
//
// A path that has been deleted is the one resolution failure treated as
// "not nested" rather than as an error. `git worktree list` keeps reporting
// prunable entries after their directory is gone, and a directory that does not
// exist cannot reach the mirror — failing the invocation over one would make
// every run in a repository with a stale worktree entry unrunnable. Every other
// resolution failure (a permission denied on a path component, an ELOOP) is
// returned, because it leaves containment genuinely unknown, and an unknown
// containment must stop the run rather than default to "synchronize it"
// (FR-021, OQ-003).
func relativeUnder(canonicalRoot, worktreePath string) (string, bool, error) {
	canonical, err := canonicalize(worktreePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	rel, err := filepath.Rel(canonicalRoot, canonical)
	if err != nil {
		return "", false, err
	}
	if rel == "." || rel == "" {
		return "", false, nil
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false, nil
	}
	return filepath.ToSlash(rel) + "/", true, nil
}
