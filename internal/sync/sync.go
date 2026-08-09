// Package sync mirrors the authoritative local repository onto the remote
// execution worktree with rsync, and pulls declared artifacts back.
//
// This package is the authority boundary of rexec. Three properties are load
// bearing and every change here must preserve them:
//
//   - Excludes decide what leaves the workstation. `.git/` is mandatory
//     (spec §9.3) and `.rexecignore` is how a developer keeps secrets local
//     (spec §9.4, AC-15). A dropped pattern is a disclosure, not a cosmetic bug.
//   - Deletion semantics keep the mirror a mirror. Without --delete a file
//     removed locally survives remotely and silently participates in the remote
//     build (spec §9.6, AC-02).
//   - Convergence keeps the remote command off a torn tree. Editors and coding
//     agents write while rsync runs, so execution starts only after a pass that
//     reports no changes (spec §9.7, AC-16/AC-17).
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

	"github.com/L3DigitalNet/remote-execution/internal/config"
	"github.com/L3DigitalNet/remote-execution/internal/exec"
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
// The message is the spec's wording verbatim, minus the "rexec: " prefix that
// cmd/rexec adds when it prints a diagnostic; callers must not reword it.
var ErrUnstableTree = errors.New("local source tree changed continuously during synchronization; remote execution was not started")

// RunFunc executes one rsync invocation and returns its captured standard
// output, its exit code, and an error that is non-nil only when the process
// never ran or was cancelled.
//
// This mirrors [exec.Output] exactly so that the production implementation is
// the identity, while tests substitute scripted rsync behaviour. Standard
// output must be captured rather than streamed because convergence is decided
// by reading --itemize-changes lines; standard error still streams to the user.
type RunFunc func(ctx context.Context, c exec.Cmd) (string, int, error)

// Syncer performs one workspace's synchronization against one remote host.
//
// A Syncer is immutable once constructed and safe to reuse across a push and a
// later artifact pull; it holds no connection state, because each rsync
// invocation opens its own ssh channel (multiplexed by the caller's ssh
// configuration, spec §15.1).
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

	// Excludes are rsync exclude patterns in application order, normally the
	// result of [BuildExcludes]. Order is preserved because rsync applies the
	// first matching rule.
	Excludes []string

	// MaxPasses bounds the convergence passes attempted after the initial
	// transfer. Non-positive means DefaultMaxPasses.
	MaxPasses int

	// RsyncPath overrides the rsync executable name or path.
	RsyncPath string

	// Stderr receives rsync's diagnostics as they are produced. Nil means the
	// process's standard error.
	Stderr io.Writer

	// Run executes rsync. Nil means [exec.Output].
	Run RunFunc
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
	return &Syncer{
		Host:           cfg.Host,
		LocalRoot:      localRoot,
		RemoteWorktree: remoteWorktree,
		Excludes:       excludes,
		MaxPasses:      cfg.MaxSyncPasses,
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
}

func (e *RsyncError) Error() string {
	return fmt.Sprintf("rsync exited %d: %s", e.Code, strings.Join(e.Argv, " "))
}

// ExitCode returns rsync's exit status for err, and whether err was an
// *RsyncError at all.
func ExitCode(err error) (int, bool) {
	var re *RsyncError
	if errors.As(err, &re) {
		return re.Code, true
	}
	return 0, false
}

// Transient rsync exit statuses. 23 ("partial transfer due to error") and 24
// ("partial transfer due to vanished source files") are what rsync reports when
// files are created, rewritten, or removed underneath it — exactly the churn
// the convergence loop exists to absorb. Treating them as fatal would turn a
// developer saving a file mid-sync into a hard failure, so they count as
// "the tree changed, run another pass" instead. Any other non-zero status is a
// real transport or configuration defect (spec §18.2).
const (
	exitPartialTransfer = 23
	exitVanishedSource  = 24
)

func isChurnExit(code int) bool {
	return code == exitPartialTransfer || code == exitVanishedSource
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
// It returns the total number of rsync invocations performed. The returned
// error is [ErrUnstableTree] when the budget was exhausted while the tree kept
// changing, an *RsyncError for a genuine rsync failure, or an error from
// internal/exec when rsync could not be started or was cancelled — three cases
// callers must keep apart (spec §18.2 vs §18.3).
func (s *Syncer) Converge(ctx context.Context) (int, error) {
	passes := 0

	// The initial pass is not itemized: it is expected to transfer a lot, and
	// its report would say nothing about stability anyway.
	_, err := s.push(ctx, false)
	passes++
	if err != nil {
		return passes, err
	}

	budget := s.MaxPasses
	if budget <= 0 {
		budget = DefaultMaxPasses
	}

	for range budget {
		changed, err := s.push(ctx, true)
		passes++
		if err != nil {
			return passes, err
		}
		if !changed {
			return passes, nil
		}
	}
	return passes, ErrUnstableTree
}

// push performs a single rsync pass and reports whether it observed changes.
//
// "Changed" means either rsync itemized at least one entry or it exited with a
// churn status; both indicate the source moved under the transfer. The
// unitemized initial pass always reports true, since its report is empty by
// construction and must never be mistaken for stability.
func (s *Syncer) push(ctx context.Context, itemize bool) (bool, error) {
	argv := BuildArgs(s.rsyncPath(), s.source(), s.destination(), s.Excludes, itemize)
	out, code, err := s.run(ctx, exec.Cmd{Argv: argv, Stderr: s.Stderr})
	if err != nil {
		return false, fmt.Errorf("sync: rsync push: %w", err)
	}
	if isChurnExit(code) {
		return true, nil
	}
	if code != 0 {
		return false, &RsyncError{Argv: argv, Code: code}
	}
	if !itemize {
		return true, nil
	}
	return CountItemizedChanges(out) > 0, nil
}

// CountItemizedChanges counts the entries in an rsync --itemize-changes report.
//
// Without -v or --stats rsync writes nothing else to standard output, so every
// non-blank line is one changed, deleted, or newly created entry. Counting
// lines rather than parsing the eleven-character itemize flags is deliberate:
// the flag vocabulary varies across rsync versions, and any line at all already
// means the source was not quiescent.
func CountItemizedChanges(out string) int {
	n := 0
	for line := range strings.SplitSeq(out, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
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
