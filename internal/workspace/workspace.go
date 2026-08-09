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
	"fmt"
	"os/exec"
	"path/filepath"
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

	rawRoot := strings.TrimSpace(string(out))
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
