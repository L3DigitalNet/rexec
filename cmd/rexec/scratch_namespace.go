package main

import (
	"github.com/L3DigitalNet/rexec/internal/remote"
	"github.com/L3DigitalNet/rexec/internal/worker"
)

// scratchGravePrefix names a compact scratch namespace that has been renamed
// out of the token grammar for deletion. Cross-file contract: it must keep the
// `.reclaim-` prefix, because [reclaimWorkspacesScript]'s leftover sweep of the
// scratch root selects exactly `.reclaim-scratch-*`, and a grave nothing sweeps
// would occupy the volume forever.
const scratchGravePrefix = ".reclaim-scratch-"

// scratchNamespaceRemoveFunctions is the single removal of a compact scratch
// namespace, shared by `reclaim`, `clean --all` and `clean --cache` so that the
// three can never disagree on the collision fence or the deletion order.
//
//	rexec_remove_scratch_namespace SCRATCHROOT TOKEN IDENTITY
//
// Status 0 means the namespace is gone -- removed now, or already absent.
// Status 1 means it was refused (not a plain directory, or its full-identity
// marker is missing, a symlink, or names another identity -- a truncated-token
// collision, retained rather than adopted) or that its deletion failed. The
// caller holds the workspace custody that excludes every run of IDENTITY for
// the whole call; this function takes no lock of its own.
//
// Rename first, delete second (bug 024). The released form ran `rm -rf` on the
// namespace in place, and rm unlinks the `.owner` marker as early as anything
// else in the tree: a delete that then failed part-way -- on a read-only
// directory, on the worker -- left a namespace without its marker, which the fence
// above refuses on every later run. One partial failure wedged the workspace
// permanently, the "unusable, never unremovable" outcome D-009 forbids. Renaming
// the verified namespace to a grave first makes the namespace vanish atomically
// together with its marker: a later run of IDENTITY builds a fresh namespace
// rather than inheriting a half-deleted one, and a grave whose deletion failed
// is condemned, unmarked by design, and swept by the next `reclaim`.
//
// Deleting the marker last was the rejected alternative: it keeps the fence
// satisfiable, but a later run of the same identity would then pass the fence
// and adopt a half-deleted namespace as its TMPDIR parent, and a death between
// the marker's unlink and the final rmdir still orphans an unmarked directory.
//
// `mv -T` rather than plain `mv`: the grave name is predictable, the scratch
// root is writable by the requested command, and a plain mv onto a planted
// symlink-to-directory would move the namespace INTO the link's target, outside
// the scratch root, and then report it removed. With -T the rename replaces
// such a link instead, and an existing non-empty directory (a stale grave from
// a reused pid) fails the rename, which is reported as a failure and cleared by
// the next sweep. `$$` is the invoking shell's pid even inside the callers'
// custody subshells, so graves of concurrent removers never share a name.
//
// Success is decided by the grave's absence, never by rm's status, for the
// reason [reclaimWorkspacesScript] gives for its workspace graves: a concurrent
// sweep can win the deletion and leave this rm reporting a failure for a tree
// that is gone.
//
// Requirements: GNU coreutils `mv` (for -T; the rename is atomic because the
// grave is a sibling in the same directory) plus everything
// [remote.RemoveTreeShellFunctions] requires, which is embedded here and must
// not be embedded again by the caller.
const scratchNamespaceRemoveFunctions = remote.RemoveTreeShellFunctions + `rexec_remove_scratch_namespace() {
  rexec_ns="$1/$2"
  if [ ! -e "$rexec_ns" ] && [ ! -L "$rexec_ns" ]; then return 0; fi
  [ -d "$rexec_ns" ] && [ ! -L "$rexec_ns" ] || return 1
  [ -f "$rexec_ns/` + worker.ScratchOwnerFileName + `" ] && [ ! -L "$rexec_ns/` + worker.ScratchOwnerFileName + `" ] || return 1
  [ "$(cat -- "$rexec_ns/` + worker.ScratchOwnerFileName + `" 2>/dev/null)" = "$3" ] || return 1
  rexec_ns_grave="$1/` + scratchGravePrefix + `$2.$$"
  mv -T -- "$rexec_ns" "$rexec_ns_grave" || return 1
  rexec_remove_tree "$rexec_ns_grave" || :
  [ ! -e "$rexec_ns_grave" ] && [ ! -L "$rexec_ns_grave" ]
}
`
