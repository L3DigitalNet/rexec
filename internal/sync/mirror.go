// Mirror repair: the half of convergence control that deals with content the
// *mirror* is holding on to, as opposed to content the local tree keeps
// changing.
//
// The distinction is the whole point of this file. Both conditions look
// identical from rsync's report — a pass that keeps reporting work to do — but
// they have opposite causes and opposite remedies. Local churn is the
// developer's editor or agent writing during the transfer, and the answer is an
// exclude rule. Mirror divergence is a directory or file the worker copy cannot
// reconcile on its own: an orphan directory rsync refuses to delete, or a path
// re-itemized every pass while the local file underneath it never moves.
// Reporting the second as the first sent developers hunting a nonexistent
// editor race (issues #9, #10, #11).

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

	"github.com/L3DigitalNet/rexec/internal/safety"
)

// ErrMirrorDiverged reports that the remote mirror held content the transfer
// could not reconcile, and that rexec's own recovery did not clear it, so the
// remote command was not started.
//
// It is the sentinel only; Converge returns a *MirrorError wrapping it so the
// diagnostic names the paths. Match with errors.Is, never by message text. It
// is deliberately *not* ErrUnstableTree: the local tree was quiescent, and the
// exclude-rule advice that error carries would be wrong here.
var ErrMirrorDiverged = errors.New("the remote mirror kept content that could not be reconciled; remote execution was not started")

// maxRecoveryRemovals bounds one recovery's removal list. Recovery hands paths
// to `rm -rf` on the worker, so the list stays small enough to read in the
// remote stderr transcript it prints.
//
// Exceeding it cancels the removal entirely rather than truncating it (spec
// 0.7 FR-026, D-012): a divergence spanning more than this many distinct paths
// is a broken mirror, and deleting an arbitrary first 50 of it would be a large
// destructive operation that still leaves the mirror broken. `rexec clean`
// replaces the workspace wholesale, which is the honest remedy at that scale.
//
// EC-015 counts *stuck* paths, so the bound is applied to the deduplicated
// stuck set before `.git`, `.rexec` and malformed entries are filtered out (see
// Converge). Applying it after filtering would let a 200-path divergence order
// a removal as long as enough of it happened to be protected — the opposite of
// what the bound is for.
const maxRecoveryRemovals = 50

// MirrorError is the diagnostic form of [ErrMirrorDiverged]: it names the paths
// the mirror held and states that they did not change locally, which is the
// fact that tells the reader this is not their editor's doing.
type MirrorError struct {
	// Passes is the number of itemized convergence passes that ran.
	Passes int

	// Paths are the stuck and undeletable paths observed, deduplicated in
	// first-seen order and bounded at format time like UnstableTreeError's.
	Paths []string

	// RemovalErr is set when the recovery removal itself failed, in which case
	// the paths were never retried. It is reported in the message rather than
	// unwrapped: callers classify on ErrMirrorDiverged, and exposing the
	// transport error underneath would let a caller reclassify a mirror defect
	// as a remote-availability failure.
	RemovalErr error
}

func (e *MirrorError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "the remote mirror kept content that could not be reconciled across %d passes", e.Passes)
	if len(e.Paths) > 0 {
		shown := e.Paths
		extra := 0
		if len(shown) > maxReportedChurnPaths {
			extra = len(shown) - maxReportedChurnPaths
			shown = shown[:maxReportedChurnPaths]
		}
		fmt.Fprintf(&b, " (paths: %s", strings.Join(shown, ", "))
		if extra > 0 {
			fmt.Fprintf(&b, ", and %d more", extra)
		}
		b.WriteString(")")
	}
	b.WriteString("; these paths did not change locally, so this is the worker's copy rather than local churn")
	if e.RemovalErr != nil {
		fmt.Fprintf(&b, ", and removing them from the worker failed: %v", e.RemovalErr)
	}
	b.WriteString(". Remote execution was not started; run `rexec clean` to discard the workspace and synchronize again")
	return b.String()
}

// Unwrap keeps errors.Is(err, ErrMirrorDiverged) true for the exit-status
// classification in cmd/rexec/policy.go.
func (e *MirrorError) Unwrap() error { return ErrMirrorDiverged }

// undeletableMarker is the tail rsync's free-text refusal shares in both the
// bare and the "cannot" form ("cannot delete non-empty directory: pkg"). rsync
// writes it to the same stream the itemize report uses, with no flag field, so
// it is parsed here and never counted as a change.
const undeletableMarker = "delete non-empty directory: "

// UndeletablePaths extracts the root-relative paths of the directories rsync
// reported it could not delete.
//
// These lines are the visible symptom of issue #10: a directory removed locally
// whose only remaining mirror content is excluded stays non-empty forever, so
// rsync prints this on every pass with exit status 0. Counting the line as a
// change made the run burn its whole pass budget and fail as tree instability;
// the path in it is instead the recovery target.
//
// The marker is required at the very start of the line, because these paths end
// up as arguments to a removal. rsync writes the refusal as a whole line; a
// tracked file whose *name* contains the phrase would otherwise be reported as
// an itemize entry and hand recovery a path the developer still wants.
//
// Everything after the marker is the displayed path, decoded from rsync's
// byte escapes. The marker's trailing space is the protocol separator and
// the only whitespace stripped.
// Trimming further was a defect — a leading or trailing space is a legal
// filename byte, so a refusal for " dir" or "dir " would have been answered by
// removing the unrelated "dir" instead.
func UndeletablePaths(out string) []string {
	var paths []string
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimRight(line, "\r")
		rel, ok := strings.CutPrefix(line, undeletableMarker)
		if !ok {
			rel, ok = strings.CutPrefix(line, "cannot "+undeletableMarker)
		}
		if !ok {
			continue
		}
		if rel != "" {
			paths = append(paths, decodeRsyncPath(rel))
		}
	}
	return paths
}

// localRecord is the local-filesystem identity of one itemized path, recorded
// so the next pass can tell "this path moved again" from "this path is being
// reported again while nothing local changed".
//
// The modification time is kept as UnixNano rather than a time.Time so two
// records compare with == regardless of the location pointer os.Lstat happens
// to attach.
type localRecord struct {
	exists  bool
	mode    os.FileMode
	size    int64
	modUnix int64

	// deleting marks an entry rsync reported as `*deleting`. It is what makes
	// "absent locally on both passes" meaningful: for a deletion that is the
	// expected local state, while for an ordinary transfer entry an absent
	// local file means the report and the filesystem disagree — a race, not a
	// stuck mirror — and must not be diagnosed at all.
	deleting bool
}

// snapshotLocal records the local state of the itemized paths of one pass.
//
// A path with no local counterpart is recorded as absent rather than skipped:
// that is the normal shape of a `*deleting` entry, and "absent on both passes"
// is exactly the evidence that a deletion the mirror keeps re-reporting is the
// mirror's problem.
//
// The paths come from rsync and are root-relative POSIX paths; anything that is
// absolute or escapes the root is dropped rather than probed, so a malformed
// report can never make rexec stat outside the repository.
//
// Every itemized path is probed, with no cap on the report size. A cap was
// tried and rejected: it created a blind spot exactly where the diagnosis
// matters, because a path stuck beyond the cutoff is never compared across
// passes and the run is then misreported as local churn — the very confusion
// issues #9 and #10 were about. The cost is one lstat per itemized entry, which
// is negligible beside the rsync pass that produced the entry in the first
// place: rsync already stat-ed the whole tree to write the report.
func (s *Syncer) snapshotLocal(paths []string, deleting map[string]struct{}) map[string]localRecord {
	if len(paths) == 0 {
		return nil
	}
	snap := make(map[string]localRecord, len(paths))
	for _, p := range paths {
		rel, ok := cleanMirrorRel(p)
		if !ok {
			continue
		}
		_, isDeletion := deleting[p]
		local := filepath.Join(s.LocalRoot, filepath.FromSlash(rel))
		info, err := os.Lstat(local)
		if err != nil {
			snap[p] = localRecord{deleting: isDeletion}
			continue
		}
		snap[p] = localRecord{
			exists:   true,
			mode:     info.Mode(),
			size:     info.Size(),
			modUnix:  info.ModTime().UnixNano(),
			deleting: isDeletion,
		}
	}
	return snap
}

// stuckPaths returns the paths a pass itemized that the previous pass also
// itemized while their local state stayed identical.
//
// Identical local state across two consecutive reports is the discriminator: if
// the local file had moved, rsync's quick check would be reacting to a
// different size or timestamp than last time. Same local state and the same
// report twice means the receiver is not converging on the sender — a poisoned
// or unwritable mirror copy — not that the source is moving.
//
// An entry with no local file is only evidence when it is a `*deleting` entry,
// where absence is precisely the point: the mirror is being told to delete
// something it keeps not deleting. For a transfer entry, a missing local file
// means rsync listed a path that is no longer there, which is the vanished-source
// race the convergence loop already absorbs.
func stuckPaths(prev, cur map[string]localRecord, curPaths []string) []string {
	if len(prev) == 0 || len(cur) == 0 {
		return nil
	}
	var stuck []string
	for _, p := range curPaths {
		before, seen := prev[p]
		now, probed := cur[p]
		if !seen || !probed || before != now {
			continue
		}
		if !now.exists && !now.deleting {
			continue
		}
		stuck = append(stuck, p)
	}
	return stuck
}

// cleanMirrorRel normalizes one itemized or reported path into a root-relative
// POSIX path, reporting whether it is usable at all.
//
// rsync writes directories with a trailing slash and always reports relative to
// the transfer root. A path that is absolute, empty, "." or traverses upward is
// rejected: it cannot have come from a well-formed report, and every consumer
// here either stats or deletes what it is given.
//
// Whitespace is never trimmed. Leading and trailing spaces are legal filename
// bytes, and this function's output is both an lstat target and an `rm -rf`
// target: normalizing " dir" to "dir" would silently retarget recovery at a
// different file. The parsers upstream ([UndeletablePaths] and the itemize
// parser in sync.go) strip exactly their protocol separator and hand the rest
// over unchanged, so anything left here is path bytes.
func cleanMirrorRel(p string) (string, bool) {
	rel := strings.TrimSuffix(p, "/")
	if rel == "" || path.IsAbs(rel) {
		return "", false
	}
	rel = path.Clean(rel)
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return rel, true
}

// removableTargets filters candidate paths down to the ones recovery is allowed
// to delete from the mirror, deduplicated in first-seen order.
//
// It applies no size bound of its own. [maxRecoveryRemovals] documents why the
// bound belongs to the caller's *unfiltered* candidate set instead; a caller
// that hands over more candidates than the bound permits must never reach this
// function.
//
// An empty result for a non-empty candidate list is not "nothing to do": it
// means every reported path was protected or malformed, which the caller has to
// report as an unrepairable divergence rather than as success (FR-027).
//
// `.git` and `.rexec` are refused at every depth even though the exclusion list
// already means the mirror should not contain them: this is the last gate
// before `rm -rf` on a path that came out of parsed program output, and with
// `[sync] git_context` enabled the mirror's `.git` is a real materialized
// directory the remote gates read. Removing it mid-run would break the
// invocation in a way that looks like a Git failure on the worker.
func removableTargets(candidates []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		rel, ok := cleanMirrorRel(candidate)
		if !ok {
			continue
		}
		if isProtectedMirrorPath(rel) {
			continue
		}
		if _, dup := seen[rel]; dup {
			continue
		}
		seen[rel] = struct{}{}
		out = append(out, rel)
	}
	return out
}

// protectedMirrorPaths are the mirror subtrees recovery never removes. They are
// matched as whole path components, so a repository directory called
// `.gitignore-fixtures` is not caught by the `.git` rule.
var protectedMirrorPaths = []string{".git", ".rexec"}

func isProtectedMirrorPath(rel string) bool {
	for _, protected := range protectedMirrorPaths {
		if rel == protected || strings.HasPrefix(rel, protected+"/") {
			return true
		}
	}
	return false
}

// canRepairMirror reports whether this Syncer has any way to delete a path from
// the mirror. A hosted Syncer with no RemoveRemote hook has none — recovery and
// the nested-worktree purge are then silently skipped, which is the pre-existing
// behaviour and keeps a caller that has not wired the hook working exactly as
// before.
func (s *Syncer) canRepairMirror() bool {
	return s.RemoveRemote != nil || s.Host == ""
}

// removeFromMirror deletes root-relative paths from the remote worktree.
//
// The hook is preferred whenever it is set, including in local mode, so a
// caller can always observe or intercept what rexec removes. Local mode without
// a hook removes directly, under the same containment guarantee the remote path
// performs, mirroring how Pull resolves a local-mode artifact itself instead of
// requiring a remote resolver.
//
// Containment here is enforced by the kernel, not by string comparison. Removal
// goes through an [os.Root] opened on the mirror, so every component of every
// relative path is resolved inside it and a symlink at any component is refused
// rather than followed. safety.ValidateUnderRoot is retained ahead of it for
// the rejections it owns — an absolute path, traversal, a blank component, the
// mirror root itself — but it is lexical by construction and documents that it
// cannot see a symlink: with only that check, a reported "link/subdir" where
// <mirror>/link points outside the mirror would have deleted the external
// target. This is `rm -rf` on a path parsed out of rsync's output, so the
// filesystem must enforce the boundary. The remote half of this contract is the
// realpath check in internal/remote/ops.go (removeUnderRootTarget); both ends
// must keep refusing an escape, and neither may be relaxed alone.
func (s *Syncer) removeFromMirror(ctx context.Context, rels []string) error {
	if len(rels) == 0 {
		return nil
	}
	if s.RemoveRemote != nil {
		return s.RemoveRemote(ctx, s.RemoteWorktree, rels)
	}
	if s.Host != "" {
		return errors.New("sync: no mirror removal hook for a hosted worker")
	}
	root, err := os.OpenRoot(s.RemoteWorktree)
	if err != nil {
		// A mirror that does not exist holds nothing to remove: the nested
		// worktree purge runs before the first transfer has created it. The
		// remote script makes the same judgement in removeUnderRootPrelude,
		// and treating it as an error there would fail every cold run.
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("sync: open the mirror root %q: %w", s.RemoteWorktree, err)
	}
	// Closing the root only releases the directory handle; the removals below
	// report their own failures, so there is no outcome left for it to carry.
	defer func() { _ = root.Close() }()
	for _, rel := range rels {
		if _, err := safety.ValidateUnderRoot(s.RemoteWorktree, rel); err != nil {
			return fmt.Errorf("sync: remove %q from the mirror: %w", rel, err)
		}
		if err := root.RemoveAll(filepath.FromSlash(rel)); err != nil {
			return fmt.Errorf("sync: remove %q from the mirror: %w", rel, err)
		}
	}
	return nil
}

// purgeNestedWorktrees removes the registered nested worktree paths from the
// mirror before the first transfer.
//
// The hide rule alone is not enough. rsync only deletes what it descends into,
// so a nested worktree whose *parent* directory is itself excluded by the
// developer's own configuration is never scanned, and a copy mirrored before
// the rules existed would survive every future run untouched (issue #11). The
// purge is unconditional rather than conditional on the path existing: probing
// first would cost a second round trip to learn something the removal already
// handles idempotently.
//
// A purge failure aborts the run instead of degrading to a warning: continuing
// would execute the remote command against a tree that still contains a sibling
// checkout, which is the exact contamination the rule exists to prevent.
func (s *Syncer) purgeNestedWorktrees(ctx context.Context) error {
	if len(s.NestedWorktrees) == 0 || !s.canRepairMirror() {
		return nil
	}
	rels := nestedWorktreeRels(s.NestedWorktrees)
	// Bound the registered set, not the filtered one, for the same reason
	// Converge does: the limit is on how much of the mirror one operation may
	// delete, and filtering first would let an arbitrarily large registration
	// through whenever enough of it was discarded.
	if len(rels) > maxRecoveryRemovals {
		return fmt.Errorf(
			"sync: purge nested worktrees from the mirror: more than %d nested worktrees are registered;"+
				" run `rexec clean` and synchronize again", maxRecoveryRemovals)
	}
	targets := removableTargets(rels)
	if len(targets) == 0 {
		return nil
	}
	if err := s.removeFromMirror(ctx, targets); err != nil {
		return fmt.Errorf("sync: purge nested worktrees from the mirror: %w", err)
	}
	return nil
}
