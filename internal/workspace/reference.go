package workspace

import (
	"crypto/sha256"
	"encoding/hex"
)

// The context-reference identity (FR-029): the name of the shared, per-worker
// entry that holds one repository's deduplicated Git object store, which every
// workspace of that repository hardlinks its objects from.
//
// It is a second identity in the same namespace as [ID]: both render a single
// path segment that the worker joins onto its workspaces root, so a reference
// must satisfy the same segment grammar and is listed, dated and removed by
// `rexec reclaim` as an ordinary entry. What differs is what is hashed and how
// the result is rendered, and both differences are load bearing — see
// [roleContextReference] and [referenceStem].

const (
	// roleContextReference discriminates the reference key from the workspace
	// key inside the hash.
	//
	// Without it the two roles hash the same bytes whenever a repository root
	// equals another repository's Git common directory — the systematic case,
	// not a contrived one: a bare clone at /srv/x.git is a repository root for
	// one caller and the common directory of a worktree for another, so one
	// hash would name both, and a workspace mirror and an object-store
	// reference would collide on the worker.
	//
	// It is a compile-time constant and never derived from input, and it is a
	// persistent path contract once released: changing its value renames every
	// reference, which orphans the existing ones. That is non-destructive
	// (each workspace keeps its own hardlinks) but wasteful — the orphans
	// survive until `rexec reclaim` ages them out as ordinary idle entries.
	roleContextReference = "git-context-reference"

	// referenceStem occupies the basename position that [ID] fills with the
	// repository's directory name.
	//
	// It is constant for correctness, not for tidiness. The common directory of
	// an ordinary checkout is literally `.git`, so interpolating its basename
	// the way ID interpolates the repository basename would render
	// `.git-{12-hex}` — a name the released segment grammar
	// `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$` rejects, leaving the reference
	// uncreatable by internal/worker's Layout.WorkspacePath and invisible to
	// `reclaim`'s identically shaped listing filter. A constant stem also makes
	// every reference name basename-independent, so no hostile common-directory
	// name (non-ASCII, traversal-like, overlong) can reach the worker at all.
	referenceStem = "git-context"
)

// ReferenceID computes the identifier of the shared Git-context reference for
// the repository whose canonical Git common directory is canonicalCommonDir, as
// executed from the raw sourceHostname (FR-029).
//
// The key is sourceHostname + NUL + roleContextReference + NUL +
// canonicalCommonDir, hashed with SHA-256 and truncated to the same 12 hex
// characters [ID] keeps, and the rendered name is "git-context-<hash>". Callers
// must pass an already-canonical absolute common directory — [Canonicalize]'s
// output, as [DiscoverGitContext] produces it — because this function does no
// canonicalization of its own and a symlinked spelling would derive a second
// reference for one repository and defeat the sharing it exists to create.
//
// Like [ID] this takes the raw hostname rather than [SanitizeHostname]'s
// output: the sanitizer is deliberately many-to-one and unsuitable as identity
// input.
func ReferenceID(sourceHostname, canonicalCommonDir string) string {
	key := sourceHostname + "\x00" + roleContextReference + "\x00" + canonicalCommonDir
	sum := sha256.Sum256([]byte(key))
	return referenceStem + "-" + hex.EncodeToString(sum[:])[:12]
}
