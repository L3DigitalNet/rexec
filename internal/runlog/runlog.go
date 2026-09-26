// Package runlog writes rexec's per-repository execution log.
//
// Everything it produces lives in a single directory at the repository root:
//
//	<repo>/.rexec/history.jsonl    one JSON record appended per invocation
//	<repo>/.rexec/diagnostics.log  appended, correlated debug diagnostics
//	<repo>/.rexec/.gitignore       "*", so the directory ignores itself
//
// The log is repository-local on purpose: "what did rexec do in this project"
// is the question developers and coding agents actually ask, and keeping the
// answer beside the code means it travels with the checkout rather than living
// in a user-global directory nobody thinks to look in. The directory ignores
// itself so that adding it never dirties `git status`, and internal/sync
// excludes it so it never reaches the remote worktree.
//
// # Best-effort contract
//
// Nothing here may change the outcome of a command. Every failure — an
// unwritable repository, a full disk, a directory replaced by a file — is
// returned for the caller to mention under -v and otherwise ignored. A log that
// could fail a build would be worse than no log at all.
//
// # Concurrency
//
// History rotation and its following append are one transaction under
// .rexec/.rotate.lock. Keeping the append inside the critical section matters:
// a writer that opened the old generation after another process renamed it
// would otherwise successfully append a record that history.jsonl no longer
// contains. diagnostics.log is opened with O_APPEND and every record carries
// an invocation id, so concurrent invocations retain evidence without taking a
// lifetime lock or erasing one another's failures.
package runlog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gofrs/flock"
)

// File and directory names inside the repository.
const (
	// DirName is the repository-local directory holding every artifact of this
	// package.
	DirName = ".rexec"

	// HistoryName is the append-only JSON Lines history.
	HistoryName = "history.jsonl"

	// RotatedHistoryName is the single retained previous generation of the
	// history, replaced on each rotation.
	RotatedHistoryName = "history.jsonl.1"

	// DiagnosticsName is the append-only correlated diagnostic log.
	DiagnosticsName = "diagnostics.log"

	// GitignoreName is the self-ignoring rule file written on first use.
	GitignoreName = ".gitignore"

	// RotateLockName is the lock file serializing history rotation between
	// processes and the append immediately following it. It is a separate file
	// from the history so taking the lock cannot disturb the data being rotated.
	RotateLockName = ".rotate.lock"
)

// DefaultHistoryMaxBytes is the size at which history.jsonl is rotated.
//
// 5 MiB is roughly a hundred thousand records: long enough that a busy
// repository keeps months of history, small enough that the file stays trivial
// to read with jq or tail and cannot become a surprise in a backup. Exactly one
// previous generation is kept, because this is a convenience log and not an
// audit trail.
const DefaultHistoryMaxBytes int64 = 5 << 20

const (
	dirPerm  fs.FileMode = 0o750
	filePerm fs.FileMode = 0o600
)

// Execution modes recorded in [Record.Mode].
const (
	// ModeRemote means the command ran on the worker. It is the only execution
	// mode in the v0.2 contract: rexec has no local execution path, so a record
	// never has to say where a command ran, only how it was expressed
	// (see [Record.CommandMode]).
	ModeRemote = "remote"
)

// Command expression modes recorded in [Record.CommandMode].
const (
	// CommandModeArgv means the caller supplied `-- command [args...]`.
	CommandModeArgv = "argv"

	// CommandModeShell means the caller supplied `--shell expression`.
	CommandModeShell = "shell"
)

// Modes recorded for the management subcommands, each named after the
// subcommand that produced it.
//
// They extend the set above rather than replacing it: Mode is a plain string in
// the record, so a reader that only knows the three execution modes keeps
// decoding these records and simply sees a mode it does not recognize, which is
// what lets the set grow without a schema version.
const (
	ModeSync    = "sync"
	ModeClean   = "clean"
	ModeSetup   = "setup"
	ModeDoctor  = "doctor"
	ModeReclaim = "reclaim"
)

// Record is one invocation's history entry.
//
// It deliberately carries no environment values, command output, file contents
// or configuration values beyond the host alias: the file lives in a working
// tree, may be read by anyone with the checkout, and a log that could leak a
// secret would make rexec unsafe to enable by default. Argv therefore keeps only
// the executable identity and a redaction summary, never caller-supplied values.
type Record struct {
	// InvocationID correlates this summary with diagnostics.log records.
	InvocationID string `json:"invocation_id"`

	// StartedAt and Timestamp bound the invocation in RFC 3339 form;
	// DurationMS is the elapsed wall-clock time.
	StartedAt  string `json:"started_at"`
	Timestamp  string `json:"ts"`
	DurationMS int64  `json:"duration_ms"`

	// Version is the rexec build that produced the record.
	Version string `json:"version"`

	// WorkspaceID is the stable per-checkout identifier (see internal/workspace).
	WorkspaceID string `json:"workspace_id"`

	// Host is the configured ssh alias. It is empty for a --local run, which
	// never selects a host.
	Host string `json:"host"`

	// Mode identifies an execution location or management subcommand.
	Mode string `json:"mode"`

	// CommandMode distinguishes an argv invocation from a `--shell` one. It is
	// empty for a management subcommand, which expresses no user command.
	CommandMode string `json:"command_mode"`

	// Argv is a redacted summary of the effective command after any parallelism
	// rewriting. Use SetArgv to preserve the derived count through Append;
	// directly assigned slices are treated as raw argv at persistence.
	Argv []string `json:"argv"`

	// argvSummary proves that Argv was derived by SetArgv. A private copy also
	// prevents later edits to the public slice from inheriting that trust.
	argvSummary []string

	// RelDir is the caller's directory relative to the repository root.
	RelDir string `json:"rel_dir"`

	// SyncPasses is the number of rsync passes convergence needed, 0 when no
	// synchronization ran.
	SyncPasses int `json:"sync_passes"`

	// SyncMS, ExecMS and PullMS are wall-clock milliseconds for the three
	// phases, 0 for a phase that did not run. They are declared together so the
	// shared comment stays adjacent to every field it describes.
	SyncMS int64 `json:"sync_ms"`
	ExecMS int64 `json:"exec_ms"`
	PullMS int64 `json:"pull_ms"`

	// ConvergeMS is the wall-clock time spent validating worker compatibility
	// and converging the declared exact environment, and ToolsWarm/
	// ToolsInstalled split that work into reuse and acquisition. The split is
	// the observable half of the warm-path guarantee: a repeated unchanged
	// invocation must install nothing (SPEC-IUFN NFR-006).
	ConvergeMS     int64 `json:"converge_ms"`
	ToolsWarm      int   `json:"tools_warm"`
	ToolsInstalled int   `json:"tools_installed"`

	// CPUsDetected is the remote logical CPU count, 0 when detection did not
	// run or failed.
	CPUsDetected int `json:"cpus_detected"`

	// JobsEffective is the value exported as REXEC_JOBS, 0 when none was.
	JobsEffective int `json:"jobs_effective"`

	// ParallelInjected reports whether the argv was rewritten with a
	// concurrency option.
	ParallelInjected bool `json:"parallel_injected"`

	// Phase names the last pipeline phase reached. Reason is a bounded,
	// single-line diagnostic when rexec has an error to record.
	Phase  string `json:"phase"`
	Reason string `json:"reason"`

	// RemoteExecution distinguishes a command that started, may have started,
	// or definitely never started on the worker.
	RemoteExecution string `json:"remote_execution"`

	// CommandExitCode is nil when no requested command produced a known result;
	// keeping it separate from ExitCode exposes pull failures and other rexec
	// overrides without losing the command's outcome.
	CommandExitCode *int `json:"command_exit_code"`

	// Outcome is the correlated classification that disambiguates ExitCode.
	// A completed command's status is returned unchanged even when it collides
	// with a rexec failure status, so the status alone is never a reliable
	// discriminator; this reason is (SPEC-IUFN IR-005, EC-003).
	Outcome string `json:"outcome"`

	// PullOutcome carries the artifact-retrieval classification separately,
	// because a failed command plus a failed pull must report both reasons
	// while returning only the command's status (FR-013).
	PullOutcome string `json:"pull_outcome"`

	// PreflightMS and LockWaitMS expose the two phases that finish before sync
	// timing begins and commonly explain an otherwise opaque exit 21.
	PreflightMS int64 `json:"preflight_ms"`
	LockWaitMS  int64 `json:"lock_wait_ms"`

	// GitContextMS is the wall-clock time spent materializing the sanitized
	// Git context, 0 when [sync].git_context is off and the phase never ran.
	// Without it that work is charged to no phase at all, and a run whose
	// overhead is dominated by it looks unexplained next to sync_ms.
	GitContextMS int64 `json:"git_context_ms"`

	// ExitCode is the status rexec returned to its caller.
	ExitCode int `json:"exit_code"`

	// FailureKind is the classification of a rexec-level failure (see
	// internal/remote.FailureKind), empty when the invocation completed
	// normally — including when the command itself exited non-zero.
	FailureKind string `json:"failure_kind"`

	// Artifacts are the --pull paths requested, in order.
	Artifacts []string `json:"artifacts"`
}

// Logger owns one repository's .rexec directory for the duration of an
// invocation.
type Logger struct {
	repoRoot string
	dir      string
	maxBytes int64
}

// New prepares the log directory for the repository rooted at repoRoot and
// writes the self-ignoring .gitignore if it is not already there.
//
// maxBytes bounds history.jsonl; a non-positive value selects
// DefaultHistoryMaxBytes. An error means logging is unavailable for this
// invocation and the caller should proceed without it.
func New(repoRoot string, maxBytes int64) (*Logger, error) {
	if repoRoot == "" {
		return nil, errors.New("runlog: empty repository root")
	}
	if maxBytes <= 0 {
		maxBytes = DefaultHistoryMaxBytes
	}

	repo, err := os.OpenRoot(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("runlog: open repository root %s: %w", repoRoot, err)
	}
	defer func() { _ = repo.Close() }()

	if err := ensureDirectory(repo, DirName); err != nil {
		return nil, fmt.Errorf("runlog: create %s: %w", filepath.Join(repoRoot, DirName), err)
	}
	l := &Logger{repoRoot: repoRoot, dir: filepath.Join(repoRoot, DirName), maxBytes: maxBytes}
	dir, err := l.openDir()
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	if err := l.ensureGitignore(dir); err != nil {
		return nil, err
	}
	return l, nil
}

// Dir reports the log directory.
func (l *Logger) Dir() string { return l.dir }

// ensureGitignore writes the self-ignoring rule once.
//
// The directory ignores itself rather than asking the user to add a line to the
// repository's .gitignore: rexec must be safe to run inside someone else's
// checkout without editing a tracked file. An existing file is never rewritten,
// so a project that deliberately tracks something here keeps its own rule.
func (l *Logger) ensureGitignore(dir *os.Root) error {
	path := filepath.Join(l.dir, GitignoreName)
	if info, err := dir.Lstat(GitignoreName); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("runlog: refuse symbolic link %s", path)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("runlog: %s is not a regular file", path)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("runlog: inspect %s: %w", path, err)
	}
	// "*" covers the .gitignore itself, which is what makes the directory
	// invisible to git without any tracked change.
	f, err := dir.OpenFile(GitignoreName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, filePerm)
	if err != nil {
		return fmt.Errorf("runlog: create %s: %w", path, err)
	}
	if _, err := f.Write([]byte("*\n")); err != nil {
		_ = f.Close()
		return fmt.Errorf("runlog: write %s: %w", path, err)
	}
	return f.Close()
}

// Append writes one record as a single JSON line, rotating the history first if
// it has grown past the configured size.
func (l *Logger) Append(rec Record) error {
	// Only SetArgv can establish summary provenance; recognizing marker text
	// would let a caller's argument masquerade as a derived count. Management
	// argv is rebuilt from valueless flags by cmd/rexec and its mode already
	// names the command.
	switch rec.Mode {
	case ModeSync, ModeClean, ModeSetup, ModeDoctor, ModeReclaim:
	default:
		if !slices.Equal(rec.Argv, rec.argvSummary) {
			rec.Argv = SafeArgv(rec.Argv)
		}
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("runlog: encode record: %w", err)
	}
	line = append(line, '\n')

	dir, err := l.openDir()
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()

	lock, err := l.acquireLock(dir, RotateLockName, true /* wait */)
	if err != nil {
		return err
	}
	defer lock.release()

	if err := l.rotateIfLarge(dir); err != nil {
		return err
	}

	path := l.HistoryPath()
	f, err := openRegular(dir, HistoryName, os.O_APPEND|os.O_CREATE|os.O_WRONLY, filePerm)
	if err != nil {
		return fmt.Errorf("runlog: open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	if _, err := f.Write(line); err != nil {
		return fmt.Errorf("runlog: append to %s: %w", path, err)
	}
	return nil
}

// HistoryPath reports the history file's path.
func (l *Logger) HistoryPath() string { return filepath.Join(l.dir, HistoryName) }

// DiagnosticsPath reports the append-only diagnostic log path.
func (l *Logger) DiagnosticsPath() string { return filepath.Join(l.dir, DiagnosticsName) }

// rotateIfLarge renames the history aside once it exceeds the cap.
//
// Rotation happens before the append, while Append holds the history lock, so
// the cap bounds the file rexec opens rather than the one it leaves behind. The
// shared critical section prevents another writer from opening the generation
// that this call is about to rename.
func (l *Logger) rotateIfLarge(dir *os.Root) error {
	if oversize, err := l.oversize(dir, HistoryName); err != nil || !oversize {
		return err
	}

	if info, err := dir.Lstat(RotatedHistoryName); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("runlog: refuse non-regular %s", filepath.Join(l.dir, RotatedHistoryName))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("runlog: inspect %s: %w", filepath.Join(l.dir, RotatedHistoryName), err)
	}
	if err := dir.Rename(HistoryName, RotatedHistoryName); err != nil {
		return fmt.Errorf("runlog: rotate %s: %w", l.HistoryPath(), err)
	}
	return nil
}

// oversize reports whether the history has grown past the cap. A history that
// does not exist yet is not oversize.
func (l *Logger) oversize(dir *os.Root, name string) (bool, error) {
	path := filepath.Join(l.dir, name)
	info, err := dir.Lstat(name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("runlog: inspect %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, fmt.Errorf("runlog: refuse non-regular %s", path)
	}
	return info.Size() >= l.maxBytes, nil
}

// OpenDiagnostics opens the correlated diagnostic stream for append. O_APPEND
// keeps each handler write attached to the current end even when several rexec
// processes share the repository; invocation ids make interleaved lines
// attributable without serializing the commands themselves.
func (l *Logger) OpenDiagnostics() (*os.File, error) {
	dir, err := l.openDir()
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()

	path := l.DiagnosticsPath()
	f, err := openRegular(dir, DiagnosticsName, os.O_APPEND|os.O_CREATE|os.O_WRONLY, filePerm)
	if err != nil {
		return nil, fmt.Errorf("runlog: open %s: %w", path, err)
	}
	return f, nil
}

type heldLock struct{ flock *flock.Flock }

func (l *heldLock) release() {
	_ = l.flock.Unlock()
	_ = l.flock.Close()
}

func (l *Logger) acquireLock(dir *os.Root, name string, wait bool) (*heldLock, error) {
	if info, err := dir.Lstat(name); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		return nil, fmt.Errorf("runlog: refuse non-regular lock %s", filepath.Join(l.dir, name))
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("runlog: inspect %s: %w", filepath.Join(l.dir, name), err)
	}
	lock := flock.New(filepath.Join(l.dir, name), flock.SetPermissions(filePerm))
	if wait {
		if err := lock.Lock(); err != nil {
			_ = lock.Close()
			return nil, fmt.Errorf("runlog: lock %s: %w", lock.Path(), err)
		}
		return &heldLock{flock: lock}, nil
	}
	locked, err := lock.TryLock()
	if err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("runlog: lock %s: %w", lock.Path(), err)
	}
	if !locked {
		_ = lock.Close()
		return nil, fmt.Errorf("runlog: lock %s is busy", lock.Path())
	}
	return &heldLock{flock: lock}, nil
}

func (l *Logger) openDir() (*os.Root, error) {
	repo, err := os.OpenRoot(l.repoRoot)
	if err != nil {
		return nil, fmt.Errorf("runlog: open repository root %s: %w", l.repoRoot, err)
	}
	defer func() { _ = repo.Close() }()
	info, err := repo.Lstat(DirName)
	if err != nil {
		return nil, fmt.Errorf("runlog: inspect %s: %w", l.dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("runlog: refuse non-directory %s", l.dir)
	}
	dir, err := repo.OpenRoot(DirName)
	if err != nil {
		return nil, fmt.Errorf("runlog: open %s: %w", l.dir, err)
	}
	opened, openErr := dir.Stat(".")
	current, currentErr := repo.Lstat(DirName)
	if openErr != nil || currentErr != nil || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(opened, current) {
		_ = dir.Close()
		if openErr != nil {
			return nil, fmt.Errorf("runlog: inspect opened %s: %w", l.dir, openErr)
		}
		if currentErr != nil {
			return nil, fmt.Errorf("runlog: re-inspect %s: %w", l.dir, currentErr)
		}
		return nil, fmt.Errorf("runlog: refuse replaced directory %s", l.dir)
	}
	return dir, nil
}

func ensureDirectory(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return root.Mkdir(name, dirPerm)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("refuse non-directory %s", name)
	}
	return nil
}

// openRegular validates both the directory entry and opened descriptor before
// returning. The post-open identity check ensures truncation and writes happen
// only after the final path is known to name the descriptor we actually hold.
func openRegular(root *os.Root, name string, flags int, perm fs.FileMode) (*os.File, error) {
	if info, err := root.Lstat(name); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("refuse non-regular file %s", name)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := root.OpenFile(name, flags, perm)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	entry, err := root.Lstat(name)
	if err != nil || entry.Mode()&os.ModeSymlink != 0 || !entry.Mode().IsRegular() || !os.SameFile(opened, entry) {
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("refuse replaced or non-regular file %s", name)
	}
	return f, nil
}

// SetArgv derives a command summary from raw argv and preserves its provenance
// through Append without retaining the raw command values.
func (r *Record) SetArgv(argv []string) {
	r.Argv = SafeArgv(argv)
	r.argvSummary = slices.Clone(r.Argv)
}

// SafeArgv summarizes raw argv without retaining caller argument values.
// Shell source is fully opaque because even parsing it to identify operands can
// accidentally copy credentials embedded in assignments or expansions.
func SafeArgv(argv []string) []string {
	if len(argv) == 0 {
		return nil
	}
	executable := filepath.Base(argv[0])
	if len(argv) >= 2 && argv[1] == "-c" && (executable == "sh" || executable == "bash" || executable == "zsh") {
		return []string{executable, "-c", "<shell expression redacted>"}
	}
	if len(argv) == 1 {
		return []string{executable}
	}
	return []string{executable, fmt.Sprintf("<%d arguments redacted>", len(argv)-1)}
}

const maxReasonRunes = 2048

// SafeReason bounds a persisted diagnostic and removes line breaks and control
// characters so one failure cannot corrupt the JSONL shape or impersonate a
// second diagnostic record. Callers must still avoid passing command or
// environment values; this function is a structural boundary, not a secret
// detector.
func SafeReason(reason string) string {
	reason = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' || r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, reason)
	reason = strings.Join(strings.Fields(reason), " ")
	runes := []rune(reason)
	if len(runes) > maxReasonRunes {
		reason = string(runes[:maxReasonRunes])
	}
	return reason
}

var invocationSequence atomic.Uint64

// NewInvocationID returns a process-unique correlation key without depending
// on entropy availability. Nanosecond time, pid, and a per-process sequence
// keep simultaneous agent invocations distinct across processes and tests.
func NewInvocationID() string {
	return fmt.Sprintf("%s-%d-%d",
		time.Now().UTC().Format("20060102T150405.000000000Z"),
		os.Getpid(), invocationSequence.Add(1))
}

// Now returns the timestamp format Record.Timestamp uses. It is a function so
// that callers and tests share one definition of "now" in the log's format.
func Now() string { return time.Now().Format(time.RFC3339) }
