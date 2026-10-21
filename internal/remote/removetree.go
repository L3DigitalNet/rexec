package remote

// RemoveTreeShellFunctions is the POSIX shell text every worker-side removal
// embeds so it can delete a tree containing directories that lack the owner
// write bit (bug 024).
//
// The problem it closes: `rm -rf`, run as the owner, cannot unlink an entry
// inside a directory the owner may not write, and ordinary worker content is
// full of them. Go's module cache publishes every directory 0555 and test
// fixtures leave `dr-xr-xr-x` trees behind, so before this every removal path
// -- reclaim's graves and leftover sweep, scratch namespaces, `clean`, install
// residue, the run wrapper's TMPDIR cleanup and the client's RemoveUnderRoot
// family -- failed on such a tree and kept failing on every retry.
//
// Contract:
//
//	rexec_make_tree_writable DIR -- adds the owner write bit (and read and
//	    search where those are missing too) to every DIRECTORY at or below
//	    DIR. Never fails; a directory it cannot change is left for the
//	    following rm to report. A DIR that is a symlink or not a directory is
//	    left untouched.
//	rexec_remove_tree PATH -- `rm -rf -- PATH`, and only when that fails, one
//	    rexec_make_tree_writable pass and a second `rm -rf`. The status is the
//	    final rm's, and only the final rm's diagnostics reach stderr, so a tree
//	    that needed the repair is not reported as an error.
//
// Why rm first and the repair only on failure: the repair walks the whole tree,
// and the common case -- a tree with nothing read-only in it -- would pay that
// walk on every removal for nothing. A failed rm has already deleted what it
// could, so the repair walk afterwards is over what is left.
//
// Containment, which is why the repair is a `find` rather than the obvious
// `chmod -R u+w`:
//
//   - Directories only. A regular file can be hard-linked to a file outside
//     the tree -- the account that owns the tree can link any file it owns into
//     it -- and a mode change is a change to the shared inode, so `chmod -R`
//     would alter files the removal never owned. Directories cannot be
//     hard-linked, and unlinking a file needs write permission on its
//     directory, never on the file, so directories are all the removal needs.
//   - `find -P` never follows a symlink, and `-type d` is decided by lstat, so
//     neither the walk nor the chmod is ever pointed at a link's target by the
//     tree's own contents. The DIR guard refuses a symlinked start point for
//     the same reason: `-P` would not follow it, but rm then unlinks only the
//     link, and nothing below it is this removal's to repair.
//   - The non-searchable branch runs `-exec ... \;` rather than `+` on purpose:
//     GNU find evaluates a directory's actions in preorder, before it reads the
//     directory, so a 0000 or 0200 directory is made searchable in time for the
//     walk to descend into it. Batched with `+`, the chmod would run after find
//     had already failed to read it, and anything nested below it would survive
//     until a later run. The common case (0555, searchable but not writable)
//     stays batched.
//
// RESIDUAL, deliberate: chmod receives a pathname, so a concurrent process that
// replaces a directory, or one of its ancestors, with a symlink between find's
// lstat and the chmod redirects that chmod to the link's target. The only party
// that can stage that race is code running as the account that owns the tree,
// which can already chmod every file the account owns, and the redirected
// operation only ADDS owner permission bits to a directory -- it removes and
// deletes nothing. The rm that follows is GNU rm, which does not follow
// symlinks during traversal, so the removal itself still cannot leave the tree.
// Closing even the chmod window would need descriptor-relative fchmodat from a
// held directory descriptor, which no POSIX shell utility offers.
//
// Requirements: GNU findutils `find` (`-P`, symbolic `-perm -u=...`, and
// preorder evaluation of `-exec ... \;`) and GNU coreutils `rm` and `chmod`, all
// part of the Debian worker baseline the compatibility probe validates and
// already required by the scripts that embed this.
//
// Callers embed it textually and must not define either name themselves. It
// uses no positional parameter beyond $1 and no variable of its own, so it is
// safe under `set -u` and cannot clobber a caller's state.
const RemoveTreeShellFunctions = `rexec_make_tree_writable() {
  [ -d "$1" ] && [ ! -L "$1" ] || return 0
  find -P "$1" -type d \( ! -perm -u=rx -exec chmod u+rwx -- {} \; -o ! -perm -u=w -exec chmod u+w -- {} + \) >/dev/null 2>&1
  return 0
}
rexec_remove_tree() {
  rm -rf -- "$1" 2>/dev/null && return 0
  rexec_make_tree_writable "$1"
  rm -rf -- "$1"
}
`
