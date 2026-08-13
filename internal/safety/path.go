// Package safety validates remote (POSIX) paths before they are used in
// destructive operations or artifact transfers.
//
// Remote paths are always POSIX paths regardless of the local operating system,
// so this package uses "path" and never "path/filepath" (spec §27.11). Its job
// is containment: a resolved target must sit strictly below a configured rexec
// root before any `rm -rf`, artifact pull, or similar operation is built from
// it (spec §13.1, §24).
//
// Containment here is purely lexical. It cannot detect a remote symlink that
// points outside the root; callers performing destructive work must not follow
// symlinks out of the validated subtree.
package safety

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// Validation failures. Callers may match these with [errors.Is]; the returned
// errors wrap them with the offending path for diagnostics.
var (
	// ErrEmptyPath reports a missing root or target. It exists so that an
	// unset identifier can never expand into an operation on the root itself
	// (spec §24).
	ErrEmptyPath = errors.New("empty path")

	// ErrNotAbsolute reports a root that is not an absolute POSIX path.
	ErrNotAbsolute = errors.New("path is not absolute")

	// ErrUnsafeRoot reports a root that is too broad to contain anything
	// safely, such as "/".
	ErrUnsafeRoot = errors.New("unsafe root")

	// ErrInvalidPath reports a syntactically unusable path component, such as
	// an embedded NUL or a whitespace-only component.
	ErrInvalidPath = errors.New("invalid path")

	// ErrEscapesRoot reports a target that resolves outside its root, or onto
	// the root itself.
	ErrEscapesRoot = errors.New("path escapes root")

	// ErrGitMetadata reports an artifact request that names the repository's
	// Git metadata directory. See [ValidateRelativeArtifact] for why that is a
	// rejection rather than a transfer.
	ErrGitMetadata = errors.New("git metadata is never retrievable")
)

// gitDirName is the metadata directory [ValidateRelativeArtifact] refuses to
// retrieve, matched case-insensitively.
//
// Case folding is not paranoia: on the case-insensitive filesystems macOS ships
// by default, a pull of ".GIT" lands on the very same local directory as ".git",
// so an exact-match guard would be bypassed by changing one letter. Git itself
// treats the two as the same path on those filesystems for exactly this reason.
const gitDirName = ".git"

// ValidateUnderRoot resolves target against root and returns the cleaned
// absolute remote path, or an error if the result is not strictly below root.
//
// target may be absolute or relative to root. Traversal is rejected after
// resolution rather than by scanning for "..", so indirect forms such as
// "a/../../b" are caught. The result is strictly below root: a target that
// resolves to root itself is rejected, because callers use this to guard
// destructive operations (spec §27.11).
func ValidateUnderRoot(root, target string) (string, error) {
	cleanRoot, err := validateRoot(root)
	if err != nil {
		return "", err
	}
	if target == "" {
		return "", fmt.Errorf("target: %w", ErrEmptyPath)
	}
	if err := checkComponents(target); err != nil {
		return "", err
	}

	var resolved string
	if path.IsAbs(target) {
		resolved = path.Clean(target)
	} else {
		resolved = path.Join(cleanRoot, target)
	}

	if !isStrictlyUnder(cleanRoot, resolved) {
		return "", fmt.Errorf("%q is not inside %q: %w", target, cleanRoot, ErrEscapesRoot)
	}
	return resolved, nil
}

// ValidateRelativeArtifact returns the cleaned relative form of p, rejecting
// absolute paths, any path that traverses above its base directory, and any
// path rooted at the Git metadata directory.
//
// Artifact paths are always interpreted relative to the remote workspace, so an
// absolute path is a specification error rather than a path to be resolved
// (spec §13.1).
//
// This is the sole validator for every `--pull` argument — cmd/rexec rejects
// early so the diagnostic names the flag, and internal/sync revalidates at
// transfer time so no caller can reach rsync without passing here. Any policy
// about what may be retrieved therefore belongs in this function rather than at
// one of the call sites, where the other two would silently not enforce it.
//
// The `.git` rejection is what makes the read-only claim about the materialized
// Git context true (see internal/sync/gitcontext.go and `rexec help
// git-context`). Without it `rexec --pull .git` would rsync the worker's HEAD,
// index, refs and objects recursively over the local repository's own metadata
// — overwrite semantics, no excludes — so a worker-side commit, reset or `git
// gc` would rewrite local history that only the local repository is
// authoritative for. It is unconditional rather than tied to the
// `[sync].git_context` opt-in: the guarantee is stated without qualification,
// and a rule that switched off with a configuration key would be one migration
// away from being false again.
func ValidateRelativeArtifact(p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("artifact path: %w", ErrEmptyPath)
	}
	if path.IsAbs(p) {
		return "", fmt.Errorf("artifact path %q must be relative: %w", p, ErrEscapesRoot)
	}
	if err := checkComponents(p); err != nil {
		return "", err
	}

	cleaned := path.Clean(p)
	// Clean collapses interior traversal, so anything still leading with ".."
	// escapes the base; "." means the path named the base directory itself,
	// which is not a retrievable artifact.
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("artifact path %q traverses above its base: %w", p, ErrEscapesRoot)
	}
	if cleaned == "." {
		return "", fmt.Errorf("artifact path %q resolves to its base directory: %w", p, ErrEscapesRoot)
	}
	// Only the leading component is checked, because that is the whole of what
	// is reachable: the mirror's Git metadata lives at exactly <mirror>/.git,
	// and synchronization excludes `.git` at every depth, so no nested Git
	// directory exists on the worker for a deeper component to name.
	leading, _, _ := strings.Cut(cleaned, "/")
	if strings.EqualFold(leading, gitDirName) {
		return "", fmt.Errorf(
			"artifact path %q is inside %s: the local repository is authoritative for history, refs and the index, "+
				"and the worker's copy is a disposable context that is rebuilt on every synchronization: %w",
			p, gitDirName, ErrGitMetadata)
	}
	return cleaned, nil
}

func validateRoot(root string) (string, error) {
	if root == "" {
		return "", fmt.Errorf("root: %w", ErrEmptyPath)
	}
	if err := checkComponents(root); err != nil {
		return "", err
	}
	if !path.IsAbs(root) {
		return "", fmt.Errorf("root %q: %w", root, ErrNotAbsolute)
	}
	cleanRoot := path.Clean(root)
	if cleanRoot == "/" {
		return "", fmt.Errorf("root %q: %w", root, ErrUnsafeRoot)
	}
	return cleanRoot, nil
}

// checkComponents rejects bytes and components that a remote shell, rsync, or
// filesystem would treat surprisingly: NUL cannot survive a syscall, and a
// whitespace-only component is almost always a quoting or templating bug rather
// than a real directory name.
func checkComponents(p string) error {
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("path %q contains NUL: %w", p, ErrInvalidPath)
	}
	for component := range strings.SplitSeq(p, "/") {
		if component == "" {
			continue
		}
		if strings.TrimSpace(component) == "" {
			return fmt.Errorf("path %q has a blank component: %w", p, ErrInvalidPath)
		}
	}
	return nil
}

// isStrictlyUnder reports whether the cleaned absolute path child lies below
// the cleaned absolute path root, excluding root itself. Comparison is on
// component boundaries so that "/srv/rexec-evil" is not treated as inside
// "/srv/rexec".
func isStrictlyUnder(root, child string) bool {
	return strings.HasPrefix(child, root+"/")
}
