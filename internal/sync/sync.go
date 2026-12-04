// Package sync mirrors the authoritative local repository onto the remote
// execution worktree with rsync, and pulls declared artifacts back.
//
// This package is the authority boundary of rexec. Three properties are load
// bearing and every change here must preserve them:
//
//   - Excludes decide what leaves the workstation. `.git` and the record
//     directory are mandatory, and the configured patterns are how a developer
//     keeps secrets local. A dropped pattern is a disclosure, not a cosmetic
//     bug. Two exclusion authorities exist during the v0.2 transition:
//     [BuildRootExcludes] is the schema-1 authority and never reads
//     `.rexecignore`, while [BuildExcludes] is the v0.1 assembly the management
//     subcommands still use. Both draw their non-overridable rules — including
//     the linked worktrees nested inside the repository — from one seam, so
//     `rexec run` and `rexec sync` cannot mirror different trees. What leaves
//     is decided by the pattern list; how each pattern is enforced on the
//     *receiver* is decided by its filter-rule kind in filter.go, and the two
//     must not be conflated — an exclusion that also protects the worker's
//     copy is what made the mirror unrepairable in issues #10 and #11.
//   - Deletion semantics keep the mirror a mirror. Without --delete a file
//     removed locally survives remotely and silently participates in the remote
//     build (spec §9.6, AC-02).
//   - Convergence keeps the remote command off a torn tree. Editors and coding
//     agents write while rsync runs, so execution starts only after a pass that
//     reports no changes (spec §9.7, AC-16/AC-17).
//   - The opt-in Git context in gitcontext.go is the one transfer that does not
//     originate in the working tree, and it is governed by an allow-list rather
//     than by the exclusion list above. Its own file states why.
//
// Per spec §27.5 the system rsync binary owns delta transfer and deletion; this
// package owns argument construction, exclude assembly, convergence control,
// exit-status interpretation, and diagnostics.
package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	stdsync "sync"
	"unicode"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/exec"
)

// DefaultRsyncPath is the rsync executable used when a Syncer does not name
// one. It is resolved through PATH by internal/exec.
const DefaultRsyncPath = "rsync"

// DefaultMaxPasses is the convergence-pass budget applied when MaxPasses is not
// set to a positive value (spec §9.7: three convergence passes after the
// initial transfer).
const DefaultMaxPasses = 3

// ErrUnstableTree reports that the local tree kept changing through every
// permitted convergence pass, so the remote command was not started
// (spec §9.7, §18.3, AC-17).
//
// It is the sentinel only. Converge returns an *UnstableTreeError wrapping it,
// so the diagnostic a user sees names the churning paths; match with
// errors.Is, never by comparing message text.
//
// The wording deliberately departs from the spec's original "local source tree
// changed continuously": "source tree" sent readers to `git status`, which
// reports clean because the churn is nearly always untracked caches, generated
// files, or editor metadata rather than tracked source (fleet usage review
// 2026-08-26, rec 4; issues #9 and #10).
var ErrUnstableTree = errors.New("the working tree kept changing under synchronization; remote execution was not started")

// maxReportedChurnPaths bounds the paths named in an UnstableTreeError message.
// The list is a lead for an exclude rule, not an inventory: a churning cache
// directory can itemize thousands of entries, and a diagnostic that scrolls the
// terminal is read less carefully than one that fits on a couple of lines.
const maxReportedChurnPaths = 10

// UnstableTreeError is the diagnostic form of [ErrUnstableTree]: it carries the
// paths rsync itemized on the passes it gave up on, so the reader has something
// concrete to exclude.
//
// Paths come from the last two convergence passes rather than all of them. A
// path that moved on the final passes is still moving; one that moved only at
// the start of the run has already settled and would be a false lead.
type UnstableTreeError struct {
	// Passes is the number of convergence passes that all reported changes,
	// i.e. the exhausted budget.
	Passes int

	// Paths are the itemized paths retained from the final passes, deduplicated
	// in first-seen order. It may be empty: a pass can report churn through a
	// vanished-source exit status alone, with nothing itemized.
	Paths []string
}

func (e *UnstableTreeError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "the working tree kept changing under synchronization across %d passes", e.Passes)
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
	b.WriteString("; remote execution was not started." +
		" Untracked caches, build output, or editor metadata are the usual cause;" +
		" filter them with [sync] exclude in .rexec.toml")
	return b.String()
}

// Unwrap keeps errors.Is(err, ErrUnstableTree) true for the classification in
// cmd/rexec/policy.go, which maps tree instability to its own exit status.
func (e *UnstableTreeError) Unwrap() error { return ErrUnstableTree }

// RunFunc executes one rsync invocation and returns its captured standard
// output, its exit code, and an error that is non-nil only when the process
// never ran or was cancelled.
//
// This mirrors [exec.Output] so tests can substitute scripted rsync behavior.
// Production progress streams through a parser while retaining non-progress
// output for convergence with CR framing normalized to LF; injected runners
// return the same captured evidence.
// Standard error still streams to the user.
type RunFunc func(ctx context.Context, c exec.Cmd) (string, int, error)

// ResolvedPull is one requested artifact's outcome in a [PullResolution].
//
// Exactly one of Err and Canonical is set. Canonical is the absolute,
// symlink-free source path strictly below the resolution's Root; IsDir is
// meaningful only with it. Pull treats Err as that path's own failure and
// never lets it affect a sibling.
type ResolvedPull struct {
	Canonical string
	IsDir     bool
	Err       error
}

// PullResolution is a [ResolveRemotePathsFunc] answer: the canonical root and
// one record per requested relative path, in request order.
type PullResolution struct {
	Root  string
	Paths []ResolvedPull
}

// ResolveRemotePathsFunc resolves and classifies every root-relative artifact
// of one retrieval in a single worker round trip (spec FR-041).
//
// Implementations must canonicalize root and each candidate on the remote
// filesystem, report a missing candidate or one outside the canonical root as
// that path's own Err, and return a non-nil error only when the batch as a
// whole failed. Pull fails every path closed on that error and on any answer
// whose record count, root, or canonical paths break this contract, because
// the canonical paths become rsync's sources: an intermediate symlink must
// never redirect a transfer outside the worktree. cmd/rexec adapts
// remote.Client.ResolveManyUnderRoot to this shape.
type ResolveRemotePathsFunc func(ctx context.Context, root string, relatives []string) (PullResolution, error)

// Syncer performs one workspace's synchronization against one remote host.
//
// A Syncer configuration is immutable once constructed and safe to reuse
// across a push and a later artifact pull. Only the lazy progress-capability
// cache changes; a Syncer must not be copied after use. It holds no connection
// state, because each rsync invocation opens its own ssh channel (multiplexed
// by the caller's ssh configuration, spec §15.1).
type Syncer struct {
	// Host is the SSH alias of the remote worker. An empty Host addresses the
	// destination as a plain local path instead of "host:path" — a real,
	// ssh-free rsync between two local directories. That mode exists so the
	// argument construction and convergence loop can be exercised end to end
	// against the system rsync in tests, and it is also what a future
	// local-mirror mode would use.
	Host string

	// LocalRoot is the absolute path of the authoritative repository root. It
	// is always sent with a trailing slash, so rsync copies its *contents*
	// into the remote worktree rather than nesting a directory inside it.
	LocalRoot string

	// RemoteWorktree is the absolute remote path of the execution mirror.
	RemoteWorktree string

	// Excludes are the withheld patterns in application order, normally the
	// result of [BuildRootExcludes] or [BuildExcludes]. Order is preserved
	// because rsync applies the first matching rule.
	//
	// It stays a plain pattern list because it is also what `rexec help
	// exclusions` and `rexec config show` render. The rule *kind* each pattern
	// is transferred as is resolved in [Syncer.filterRules] from membership in
	// NestedWorktrees, never from a pattern's spelling.
	Excludes []string

	// Preserve names exact repository-root-relative paths that stay worker-side
	// across synchronization. filterRules emits their anchored sender-hide and
	// receiver rules; cleanupPreservedPaths makes exact deletion possible when
	// rsync would otherwise remove an absent ancestor wholesale.
	Preserve []string

	// NestedWorktrees are the anchored patterns for the linked `git worktree`
	// checkouts discovered under LocalRoot at construction, also present in
	// Excludes. Besides letting the command layer report what was withheld, it
	// is the authority for which patterns transfer as hide rules rather than
	// perishable excludes, and for the paths the pre-transfer purge removes
	// from the mirror (issue #11; see filter.go and mirror.go).
	NestedWorktrees []string

	// MaxPasses bounds the convergence passes attempted after the initial
	// transfer. Non-positive means DefaultMaxPasses.
	MaxPasses int

	// RsyncPath overrides the rsync executable name or path.
	RsyncPath string

	// RemoteShell is the ssh invocation, with its effective schema-1 options,
	// that rsync must use for a hosted transfer. It applies to both directions,
	// so a pull is bounded by the same connection policy as a push (IR-004).
	RemoteShell []string

	// Stderr receives rsync's diagnostics as they are produced. Nil means the
	// process's standard error.
	Stderr io.Writer

	// Run executes rsync. Nil selects the production runner, which streams
	// progress when enabled and otherwise uses [exec.Output].
	Run RunFunc

	// Progress receives synchronous pass-local processed-byte observations. Nil
	// preserves the original invocation and output behavior. The callback must
	// return promptly and must not mutate the Syncer.
	Progress        func(ProgressEvent)
	progressOnce    stdsync.Once
	progressCapable bool

	// ResolveRemotePaths securely resolves every hosted artifact of one Pull
	// in one round trip before rsync sees any of them. Hosted pulls fail
	// closed when this callback is nil. Local-mode pulls perform the
	// equivalent check directly on the local filesystem.
	ResolveRemotePaths ResolveRemotePathsFunc

	// RemoveRemote deletes root-relative paths from the mirror, in one round
	// trip, on behalf of the nested-worktree purge and the divergence recovery
	// (see mirror.go). root is the remote worktree and rels are validated,
	// bounded, root-relative POSIX paths.
	//
	// Nil disables both, except in local mode where the Syncer removes the
	// paths itself — the same asymmetry Pull uses for artifact resolution. A
	// hosted Syncer whose caller has not wired the hook therefore behaves
	// exactly as it did before recovery existed rather than failing closed:
	// this is repair, and refusing to synchronize because repair is unavailable
	// would turn a mirror that merely might diverge into a run that cannot
	// start.
	RemoveRemote func(ctx context.Context, root string, rels []string) error

	// VerifyRemotePath re-proves, in one round trip, that neither root itself
	// nor any component from root down to target has become a symlink or a
	// non-directory since the caller's pre-transfer proof. It must ACCEPT a
	// missing component below the root — the D-005 pre-removal deletes the
	// object store immediately before the pass that re-creates it — and must
	// refuse a missing root. cmd/rexec wires it to
	// remote.Client.VerifyContainedPath; it is a separate hook from
	// RemoveRemote because a probe implemented by removal would make a broken
	// removal hook fail a materialization that must degrade instead, and
	// separate from ResolveRemotePaths because `realpath -e` cannot tell that
	// legitimate absence from an escape.
	//
	// Git-context materialization preserves the released nil-hook behavior and
	// degrades safely. Preserve cleanup is destructive and requires this hook
	// in hosted mode; it fails closed before rsync when the hook is absent.
	// Local mode never consults it and walks the components itself. See
	// [Syncer.verifyPassDest].
	VerifyRemotePath func(ctx context.Context, root, target string) error
}

// New builds a Syncer from merged configuration and resolved workspace paths.
//
// localRoot must be the repository root, because it is both the transfer source
// and the directory searched for `.rexecignore`. Excludes are assembled here so
// that no caller can accidentally construct a Syncer that skips the mandatory
// `.git/` rule.
func New(cfg config.Config, localRoot, remoteWorktree string) (*Syncer, error) {
	excludes, err := BuildExcludes(localRoot, cfg.SyncExclude)
	if err != nil {
		return nil, err
	}
	// Discovery repeats the one BuildExcludes already performed. This legacy
	// constructor is off the hot path, and repeating a local `git worktree
	// list` is cheaper than threading the list through the v0.1 assembly; the
	// authoritative copy is the one inside excludes either way.
	nested, err := NestedWorktreeExcludes(localRoot)
	if err != nil {
		return nil, err
	}
	return &Syncer{
		Host:            cfg.Host,
		LocalRoot:       localRoot,
		RemoteWorktree:  remoteWorktree,
		Excludes:        excludes,
		NestedWorktrees: nested,
		MaxPasses:       cfg.MaxSyncPasses,
	}, nil
}

// NewRoot builds a Syncer from the schema-1 root configuration.
//
// It differs from [New] in exactly one respect that matters: the exclusion set
// comes from [BuildRootExcludes], which never reads `.rexecignore`. Schema 1
// makes `[sync].exclude` the sole configured exclusion authority and rejects a
// root `.rexecignore` during configuration loading, so silently merging one
// here would resurrect the second authority the hard cut removed (FR-008,
// DR-001).
//
// It returns an error only when the nested-worktree discovery behind the
// mandatory exclusion set fails. That is fail-closed by decision (FR-021,
// OQ-003): with the discovery unanswered rexec cannot tell whether a sibling
// worktree would be mirrored into this workspace, so the caller must abort with
// the client/config status rather than transfer an unknown tree.
func NewRoot(root config.Root, localRoot, remoteWorktree string, remoteShell []string) (*Syncer, error) {
	mandatory, nested, err := mandatoryExcludes(localRoot)
	if err != nil {
		return nil, err
	}
	return &Syncer{
		Host:            root.Remote.Host,
		LocalRoot:       localRoot,
		RemoteWorktree:  remoteWorktree,
		Excludes:        rootExcludesFrom(mandatory, root.Sync),
		Preserve:        append([]string(nil), root.Sync.Preserve...),
		NestedWorktrees: nested,
		MaxPasses:       root.Sync.MaxPasses,
		RemoteShell:     remoteShell,
	}, nil
}

// RsyncError reports that rsync ran to completion but exited non-zero for a
// reason that is not source-tree churn: a bad exclude rule, a local filesystem
// error, a remote permission or disk-space problem, or an unreachable host.
//
// Spec §18.2 requires callers to separate these from availability failures
// before deciding whether local fallback is legitimate, so the raw exit code is
// preserved rather than folded into a message.
type RsyncError struct {
	// Argv is the full rsync invocation, useful verbatim in diagnostics.
	Argv []string

	// Code is rsync's exit status.
	Code int

	// Persistent marks an exit 23 that the convergence loop concluded was a
	// standing defect rather than source-tree churn (see isPersistentPartial).
	// It only changes the diagnostic: the classification is already "rsync
	// failed", which is what the caller acts on.
	Persistent bool
}

func (e *RsyncError) Error() string {
	msg := fmt.Sprintf("rsync exited %d: %s", e.Code, strings.Join(e.Argv, " "))
	if e.Persistent {
		msg += " (files could not be transferred and the condition did not clear;" +
			" this looks like a local filesystem or permission problem, such as an unreadable file," +
			" rather than source-tree churn)"
	}
	return msg
}

// ExitCode returns rsync's exit status for err, and whether err was an
// *RsyncError at all.
func ExitCode(err error) (int, bool) {
	if re, ok := errors.AsType[*RsyncError](err); ok {
		return re.Code, true
	}
	return 0, false
}

// Partial-transfer rsync exit statuses. 24 ("partial transfer due to vanished
// source files") is unambiguous churn: the only way to produce it is for a file
// to disappear between rsync's file list and the transfer, which is exactly
// what the convergence loop exists to absorb.
//
// 23 ("partial transfer due to error") is not. rsync reports it both for a file
// that changed as it was read — churn — and for any file it could not transfer
// at all, such as one it lacks permission to read. Treating 23 as churn
// unconditionally made a standing local defect burn the whole pass budget and
// then surface as ErrUnstableTree, sending the developer hunting an editor race
// that does not exist; spec §18.2 requires local filesystem and permission
// defects to fail as defects. See isPersistentPartial for how the two are told
// apart.
//
// Any other non-zero status is a real transport or configuration defect.
const (
	exitPartialTransfer = 23
	exitVanishedSource  = 24
)

// isPersistentPartial reports whether an exit-23 pass is a standing defect
// rather than churn.
//
// The discriminator is the itemize report of that same pass: churn means rsync
// saw the file move, so it itemizes something. A pass that itemizes nothing yet
// still exits 23 observed a quiescent tree and failed anyway — nothing changed,
// so nothing can be retried into success. The initial pass is exempt because it
// is not itemized (itemize is false there) and its report says nothing.
func isPersistentPartial(itemize bool, code, itemized int) bool {
	return itemize && code == exitPartialTransfer && itemized == 0
}

// Converge pushes the local tree to the remote worktree and repeats until a
// pass reports no changes, implementing spec §9.7.
//
// The first pass carries the bulk transfer. Each subsequent pass adds
// --itemize-changes and is judged solely by whether rsync itemized anything:
// an empty report means the source did not change while the previous pass ran,
// which is the quiescence guarantee the remote command depends on.
//
// The guarantee is bounded by rsync's quick check, which compares size and
// whole-second modification time. A rewrite that changes neither — the same
// number of bytes, written within the same second as the previous pass — is
// invisible to the itemize report and can therefore slip through as "stable".
// Spec §9.7 accepts this: the goal is deterministic quiescence for normal
// editor and agent activity, not an atomic snapshot. Adding --checksum or
// --modify-window=-1 to close the gap was rejected: the first re-reads the whole
// tree every pass and defeats incremental sync (AC-08), and the second makes
// convergence depend on the remote filesystem carrying at least the local one's
// timestamp resolution — where it does not, every pass reports every file as
// changed and rexec would never start a remote command at all.
//
// Two conditions can exhaust the budget and they are reported apart, because
// their remedies are opposite: a local tree that keeps moving is an
// *UnstableTreeError and calls for an exclude rule, while a mirror holding
// content it cannot reconcile is a *MirrorError and calls for `rexec clean`.
// mirror.go owns that distinction, the one recovery attempt Converge makes
// before giving up, and the nested-worktree purge that runs before pass 1.
//
// It returns the total number of rsync invocations performed. The returned
// error is an *UnstableTreeError (matching [ErrUnstableTree], and naming the
// paths that were still moving) when the budget was exhausted while the tree
// kept changing, a *MirrorError (matching [ErrMirrorDiverged]) when the paths
// that kept the passes busy never changed locally, an *RsyncError for a genuine
// rsync failure — including a
// partial-transfer status that never cleared, reported with Persistent set so
// the diagnostic does not blame a nonexistent editor race — or an error from
// internal/exec when rsync could not be started or was cancelled: cases callers
// must keep apart (spec §18.2 vs §18.3).
func (s *Syncer) Converge(ctx context.Context) (int, error) {
	passes := 0

	// Step 0, before any transfer: drop the registered nested worktrees from
	// the mirror. See purgeNestedWorktrees for why the filter rule alone cannot
	// reach a copy that is already there.
	if err := s.purgeNestedWorktrees(ctx); err != nil {
		return passes, err
	}

	// The initial pass is not itemized: it is expected to transfer a lot, and
	// its report would say nothing about stability anyway.
	initial, err := s.push(ctx, false /* itemize */)
	passes += initial.invocations
	if err != nil {
		return passes, err
	}

	budget := s.MaxPasses
	if budget <= 0 {
		budget = DefaultMaxPasses
	}

	// partials counts convergence passes that ended in exit 23 while still
	// itemizing changes. Each one on its own is indistinguishable from a file
	// being rewritten mid-read, but a run where *every* permitted pass ends
	// that way has an error that outlives the churn, and reporting it as tree
	// instability would hide the defect (spec §18.2).
	partials := 0

	// attempts is the budget counter and itemized the number of convergence
	// passes actually run. They diverge by at most one: a pass that triggered a
	// successful recovery is refunded, because the mirror it was judging no
	// longer exists and charging the developer's pass budget for rexec's own
	// repair would turn a repairable mirror into a failed run.
	attempts, itemized := 0, 0
	recovered, skipCompare := false, false
	var last, prev passResult
	var lastSnap, prevSnap map[string]localRecord
	var diverged []string

	for attempts < budget {
		attempts++
		itemized++
		prev, prevSnap = last, lastSnap
		phase := "mirror-verification"
		if skipCompare {
			phase = "mirror-recovery"
		}
		last, err = s.pushPhase(ctx, true /* itemize */, phase)
		passes += last.invocations
		if err != nil {
			return passes, err
		}
		if last.code == exitPartialTransfer {
			partials++
		}
		lastSnap = s.snapshotLocal(last.paths, last.deleting)

		// The pass right after a recovery re-transfers whatever was removed, so
		// its itemized report describes rexec's own repair rather than a mirror
		// that will not converge. Comparing it against the pre-recovery pass would
		// diagnose the repair as the defect. Undeletable reports still identify
		// divergence independently of those retransfers.
		held := last.undeletable
		if skipCompare {
			skipCompare = false
		} else {
			held = dedupePaths(stuckPaths(prevSnap, lastSnap, last.paths), last.undeletable)
		}

		// Recovery runs at most once per Converge, and it runs even when the
		// pass is otherwise quiescent: an undeletable directory is reported with
		// exit status 0 and no itemized entry, so returning success here would
		// leave the mirror holding it with nothing left to notice it again.
		if len(held) > 0 && !recovered && s.canRepairMirror() {
			recovered = true
			// EC-015 bounds the *stuck* set, so the count is taken before
			// eligibility filtering. Too much of the mirror is diverged to
			// repair in place, and a truncated `rm -rf` list would be a large
			// destructive operation that still left the mirror broken
			// (FR-026, D-012).
			if len(held) > maxRecoveryRemovals {
				return passes, &MirrorError{Passes: itemized, Paths: dedupePaths(diverged, held)}
			}
			targets := removableTargets(held)
			if len(targets) == 0 {
				// The mirror is holding paths recovery may not touch — a
				// materialized `.git`, the record directory, or something the
				// report mangled beyond use. There is no repair, and letting
				// the loop fall through to the quiescence check below would
				// report success for a mirror rexec knows is inconsistent
				// (FR-027: an undeletable path is stuck, and inability to
				// repair is divergence).
				return passes, &MirrorError{Passes: itemized, Paths: dedupePaths(diverged, held)}
			}
			if s.Progress != nil {
				s.Progress(ProgressEvent{Phase: "mirror-recovery"})
			}
			if rmErr := s.removeFromMirror(ctx, targets); rmErr != nil {
				// Recovery is the only tool for this condition, so a failed
				// removal cannot become success on a later pass; spending
				// the rest of the budget would only delay the same
				// diagnosis.
				return passes, &MirrorError{
					Passes:     itemized,
					Paths:      dedupePaths(diverged, held),
					RemovalErr: rmErr,
				}
			}
			diverged = dedupePaths(diverged, held)
			attempts--
			skipCompare = true
			continue
		}
		if len(last.undeletable) > 0 && !s.canRepairMirror() {
			return passes, &MirrorError{Passes: itemized, Paths: dedupePaths(diverged, held)}
		}
		if !last.changed && len(last.undeletable) == 0 {
			return passes, nil
		}
		diverged = dedupePaths(diverged, held)
	}
	if partials == itemized {
		return passes, &RsyncError{Argv: last.argv, Code: last.code, Persistent: true}
	}
	if len(diverged) > 0 {
		return passes, &MirrorError{Passes: itemized, Paths: diverged}
	}
	return passes, &UnstableTreeError{Passes: budget, Paths: dedupePaths(last.paths, prev.paths)}
}

// dedupePaths merges itemized path lists newest-first, keeping first-seen order
// so the most recently churning paths lead the diagnostic.
func dedupePaths(lists ...[]string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, list := range lists {
		for _, p := range list {
			if _, dup := seen[p]; dup {
				continue
			}
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	return out
}

// passResult reports what one rsync pass observed. code and argv are carried
// out of push so Converge can describe the pass it gave up on.
type passResult struct {
	// invocations includes the main transfer and any preserve cleanup transfers
	// that had to materialize absent ancestors for receiver-side deletion.
	invocations int

	// changed is true when the pass saw the source move under it.
	changed bool

	// code is rsync's exit status for the pass.
	code int

	// argv is the invocation that produced it.
	argv []string

	// paths are the entries the pass itemized, empty for an unitemized pass.
	paths []string

	// deleting is the subset of paths that were `*deleting` entries. Stuck
	// detection needs it to read an absent local file as expected rather than
	// as a vanished source; see localRecord.
	deleting map[string]struct{}

	// undeletable are the directories rsync reported it could not delete on
	// this pass. They are not changes — the pass can report them with exit
	// status 0 forever — but they are the mirror refusing to converge.
	undeletable []string
}

// push performs a single rsync pass and reports whether it observed changes.
//
// "Changed" means either rsync itemized at least one entry or it exited with a
// partial-transfer status that is consistent with churn; both indicate the
// source moved under the transfer. The unitemized initial pass always reports
// true, since its report is empty by construction and must never be mistaken
// for stability.
func (s *Syncer) push(ctx context.Context, itemize bool) (passResult, error) {
	phase := "mirror-transfer"
	if itemize {
		phase = "mirror-verification"
	}
	return s.pushPhase(ctx, itemize, phase)
}

func (s *Syncer) pushPhase(ctx context.Context, itemize bool, phase string) (passResult, error) {
	cleanupInvocations, err := s.cleanupPreservedPaths(ctx)
	if err != nil {
		return passResult{invocations: cleanupInvocations}, err
	}
	argv := BuildArgs(s.rsyncPath(), s.source(), s.destination(), s.RemoteShell, s.filterRules(), itemize)
	out, code, err := s.runProgress(ctx, exec.Cmd{Argv: argv, Stderr: s.Stderr}, phase)
	if err != nil {
		return passResult{invocations: cleanupInvocations + 1}, fmt.Errorf("sync: rsync push: %w", err)
	}

	res := passResult{code: code, argv: argv, invocations: cleanupInvocations + 1}
	itemized := 0
	if itemize {
		res.paths = ItemizedPaths(out)
		res.deleting = deletionPaths(out)
		res.undeletable = UndeletablePaths(out)
		itemized = CountItemizedChanges(out)
	}
	switch {
	case isPersistentPartial(itemize, code, itemized):
		return res, &RsyncError{Argv: argv, Code: code, Persistent: true}
	case code == exitPartialTransfer, code == exitVanishedSource:
		res.changed = true
	case code != 0:
		return res, &RsyncError{Argv: argv, Code: code}
	case !itemize:
		res.changed = true
	default:
		res.changed = itemized > 0
	}
	return res, nil
}

// CountItemizedChanges counts the entries in an rsync --itemize-changes report.
//
// Only itemize-shaped lines count, as decided by [isItemizeField]. rsync writes
// free-text diagnostics to the same stream — "cannot delete non-empty
// directory: pkg" is the one that matters — and counting every non-blank line
// made such a line a permanent "change": the condition never clears, so every
// permitted pass reported churn and the run failed as tree instability while
// rsync was exiting 0 the whole time (issue #10). Those lines are parsed by
// [UndeletablePaths] instead, where they name a repair target rather than
// simulating a moving source.
//
// The count is still a count of lines and not a parse of the flag vocabulary,
// which varies across rsync versions: any itemize entry at all already means
// the transfer had work to do.
func CountItemizedChanges(out string) int {
	n := 0
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		field, _, ok := strings.Cut(line, " ")
		if !ok || !isItemizeField(field) {
			continue
		}
		n++
	}
	return n
}

// ItemizedPaths extracts the path from each entry of an rsync
// --itemize-changes report, in report order.
//
// An entry is a flag field, one separator space, and the root-relative path:
// ">f.st...... src/main.go", "*deleting   src/old.go". [itemizeEntry] owns the
// split; paths keep every byte after the separator, including leading, trailing
// and interior spaces, which rsync does not escape here. Display byte escapes
// are decoded once so local probing and recovery use the filesystem name.
//
// Lines with no path at all are skipped rather than reported as an empty path:
// they would name nothing excludable, and the count for the same report still
// comes from CountItemizedChanges.
//
// rsync also writes free-text diagnostics to the same stream this parser
// reads, e.g. "delete non-empty directory: .claude/worktrees/x" or "cannot
// delete non-empty directory: ...". Those are not itemize entries: treating
// their leading word as a flag field would leak an unrelated directory name
// into the churn path list and make convergence report a false change.
// itemizeEntry rejects them by shape before the path is extracted.
func ItemizedPaths(out string) []string {
	var paths []string
	for line := range strings.SplitSeq(out, "\n") {
		if _, path, ok := itemizeEntry(line); ok {
			paths = append(paths, path)
		}
	}
	return paths
}

// deletionPaths returns the set of paths reported with the `*deleting` prefix,
// which is the one itemize entry whose local counterpart is expected to be
// absent. Everything else in the report names a file rsync intends to send.
//
// It shares [itemizeEntry] with [ItemizedPaths] because the result is looked up
// by the keys that parser produced: a second, differently-tolerant split would
// silently stop matching for exactly the paths whose spacing is unusual, and a
// deletion that is not recognized as one is read as a vanished source instead
// of as evidence of a stuck mirror.
func deletionPaths(out string) map[string]struct{} {
	var deleted map[string]struct{}
	for line := range strings.SplitSeq(out, "\n") {
		field, path, ok := itemizeEntry(line)
		if !ok || !strings.HasPrefix(field, "*deleting") {
			continue
		}
		if deleted == nil {
			deleted = make(map[string]struct{})
		}
		deleted[path] = struct{}{}
	}
	return deleted
}

// itemizeEntry splits one report line into its flag field and its path,
// reporting whether the line is an itemize entry with a path at all.
//
// The separator is exactly one space and nothing after it is trimmed, because
// the path this returns is lstat-ed by stuck detection and can end up as an
// `rm -rf` target. Leading spaces are legal filename bytes: the previous parser
// cut at the first space and then trimmed the remaining run, so a directory
// literally named " dir" was reported as "dir" and recovery would have deleted
// the wrong path.
//
// That forces the split to be decided without consulting whitespace, and rsync
// gives two shapes to decide between:
//
//   - The canonical one, a flag field padded to itemizeFieldWidth followed by
//     the separator. This covers `*deleting`, whose literal is shorter than the
//     field and is padded out to it. The path then starts at a fixed offset and
//     its own leading spaces survive.
//   - A narrower field, which older and non-GNU rsync builds emit and which the
//     tolerant width band in [isItemizeField] exists for. It is accepted only
//     when the remainder does not itself start with a space, i.e. only when
//     padding and a leading path byte cannot be confused.
//
// A canonical field containing an interior space is rejected rather than
// accepted, even though isItemizeField tolerates one for the change *count*.
// The alternative loses in the dangerous direction: prose lines such as
// "cannot delete non-empty directory: x" have field-legal leading bytes, and
// admitting one here would feed an unrelated directory name to recovery. The
// cost of the strictness is a lost itemize path on a hypothetical rsync that
// pads inside the field — weaker diagnosis, never a wrong deletion.
func itemizeEntry(line string) (field, path string, ok bool) {
	line = strings.TrimRight(line, "\r")
	if len(line) > itemizeFieldWidth+1 && line[itemizeFieldWidth] == ' ' {
		candidate := strings.TrimRight(line[:itemizeFieldWidth], " ")
		if !strings.Contains(candidate, " ") && isItemizeField(candidate) {
			return candidate, decodeRsyncPath(line[itemizeFieldWidth+1:]), true
		}
	}
	candidate, rest, cut := strings.Cut(line, " ")
	if !cut || rest == "" || strings.HasPrefix(rest, " ") || !isItemizeField(candidate) {
		return "", "", false
	}
	return candidate, decodeRsyncPath(rest), true
}

// itemizeFieldWidth is the width rsync pads the --itemize-changes flag field to
// before the separator space of its "%i %n" output. It is the eleven attribute
// positions "YXcstpoguax"; the `*deleting` literal is padded out to the same
// width, which is why its lines carry three spaces before the path.
const itemizeFieldWidth = 11

// isItemizeField reports whether field has the shape of an rsync
// --itemize-changes flag field, as opposed to the first word of an unrelated
// diagnostic line such as "delete non-empty directory: ...".
//
// The full field is 9-12 characters: a leading update-type character from
// "<>ch.*", then update flags drawn from ".+?  " and letters (rsync's
// per-attribute codes, e.g. "st......" or "+++++++++"). Some rsync versions
// abbreviate this to just the two-character update-type-plus-file-type
// prefix (e.g. ">f", "cd") when no per-attribute flags apply; that narrow
// two-character case is tolerated alongside the full-width field. Deletion
// messages use the fixed literal prefix "*deleting" instead of the flag
// vocabulary, so they are matched directly.
//
// The length gap between 2 and 9 characters is deliberately not accepted:
// prose fragments like "cannot" or "delete" can start with an allowed
// update-type byte ('c', 'h') and be all-letters afterward, so without the
// length restriction they would be misread as flag fields. No genuine rsync
// itemize field falls in that gap.
func isItemizeField(field string) bool {
	if strings.HasPrefix(field, "*deleting") {
		return true
	}
	n := len(field)
	if n != 2 && (n < 9 || n > 12) {
		return false
	}
	if !strings.ContainsRune("<>ch.*", rune(field[0])) {
		return false
	}
	for _, r := range field[1:] {
		if r == '.' || r == '+' || r == '?' || r == ' ' || unicode.IsLetter(r) {
			continue
		}
		return false
	}
	return true
}

func (s *Syncer) rsyncPath() string {
	if s.RsyncPath != "" {
		return s.RsyncPath
	}
	return DefaultRsyncPath
}

func (s *Syncer) run(ctx context.Context, c exec.Cmd) (string, int, error) {
	if s.Run != nil {
		return s.Run(ctx, c)
	}
	return exec.Output(ctx, c)
}

// source is the transfer source: the repository root with a trailing slash, so
// rsync mirrors its contents into the destination directory instead of creating
// a nested copy of the root directory itself.
func (s *Syncer) source() string {
	return withTrailingSlash(s.LocalRoot)
}

// destination is the remote worktree, trailing-slashed for symmetry with source.
func (s *Syncer) destination() string {
	return remoteSpec(s.Host, withTrailingSlash(s.RemoteWorktree))
}

// remoteSpec renders an rsync path for host, or the bare path when host is
// empty (the ssh-free local mode described on Syncer.Host).
func remoteSpec(host, path string) string {
	if host == "" {
		return path
	}
	return host + ":" + path
}

func withTrailingSlash(p string) string {
	if strings.HasSuffix(p, "/") {
		return p
	}
	return p + "/"
}

// decodeRsyncPath reverses rsync's display-only \#ooo byte escapes. Decode
// once: a literal escape-looking filename has its backslash escaped itself,
// and recursively decoding it would identify a different filesystem entry.
func decodeRsyncPath(display string) string {
	var decoded strings.Builder
	for i := 0; i < len(display); i++ {
		if display[i] == '\\' && i+4 < len(display) && display[i+1] == '#' &&
			display[i+2] >= '0' && display[i+2] <= '3' &&
			display[i+3] >= '0' && display[i+3] <= '7' &&
			display[i+4] >= '0' && display[i+4] <= '7' {
			decoded.WriteByte((display[i+2]-'0')*64 + (display[i+3]-'0')*8 + display[i+4] - '0')
			i += 4
			continue
		}
		decoded.WriteByte(display[i])
	}
	return decoded.String()
}
