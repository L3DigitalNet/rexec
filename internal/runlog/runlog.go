// Package runlog writes rexec's per-repository execution log.
//
// Everything it produces lives in a single directory at the repository root:
//
//	<repo>/.rexec/history.jsonl    one JSON record appended per invocation
//	<repo>/.rexec/last-run.log     the most recent run's debug diagnostics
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
// Records are appended with a single write to a file opened O_APPEND, and a
// record is far below the pipe/file atomicity threshold every supported system
// guarantees (4 KiB or more), so concurrent appends interleave whole lines
// rather than corrupting them. No lock file is used: rexec already serializes
// invocations of one workspace through the workspace lock, and the only
// invocations that escape it (--local) still write single small records.
package runlog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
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

	// LastRunName is the current run's diagnostic log, truncated at the start
	// of every run.
	LastRunName = "last-run.log"

	// GitignoreName is the self-ignoring rule file written on first use.
	GitignoreName = ".gitignore"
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
	// ModeRemote means the command ran on the remote host.
	ModeRemote = "remote"

	// ModeLocalFallback means the host was unavailable before the command
	// started and it ran locally instead.
	ModeLocalFallback = "local-fallback"

	// ModeLocal means --local was requested, so no remote work was attempted.
	ModeLocal = "local"
)

// Record is one invocation's history entry.
//
// It deliberately carries no environment values, command output, file contents
// or configuration values beyond the host alias: the file lives in a working
// tree, may be read by anyone with the checkout, and a log that could leak a
// secret would make rexec unsafe to enable by default. Argv is the exception and
// is recorded as given, because a command line the user typed is the one thing
// the log is useless without.
type Record struct {
	// Timestamp is when the invocation finished, in RFC 3339 form.
	Timestamp string `json:"ts"`

	// Version is the rexec build that produced the record.
	Version string `json:"version"`

	// WorkspaceID is the stable per-checkout identifier (see internal/workspace).
	WorkspaceID string `json:"workspace_id"`

	// Host is the configured ssh alias. It is empty for a --local run, which
	// never selects a host.
	Host string `json:"host"`

	// Mode is one of ModeRemote, ModeLocalFallback or ModeLocal.
	Mode string `json:"mode"`

	// Argv is the command as the caller supplied it, before any parallelism
	// rewriting, so the record reproduces what was asked for.
	Argv []string `json:"argv"`

	// RelDir is the caller's directory relative to the repository root.
	RelDir string `json:"rel_dir"`

	// SyncPasses is the number of rsync passes convergence needed, 0 when no
	// synchronization ran.
	SyncPasses int `json:"sync_passes"`

	// SyncMS, ExecMS and PullMS are wall-clock milliseconds for the three
	// phases, 0 for a phase that did not run.
	SyncMS int64 `json:"sync_ms"`

	// CPUsDetected is the remote logical CPU count, 0 when detection did not
	// run or failed.
	CPUsDetected int `json:"cpus_detected"`

	// JobsEffective is the value exported as REXEC_JOBS, 0 when none was.
	JobsEffective int `json:"jobs_effective"`

	// ParallelInjected reports whether the argv was rewritten with a
	// concurrency option.
	ParallelInjected bool `json:"parallel_injected"`

	ExecMS int64 `json:"exec_ms"`

	// ExitCode is the status rexec returned to its caller.
	ExitCode int `json:"exit_code"`

	// FailureKind is the classification of a rexec-level failure (see
	// internal/remote.FailureKind), empty when the invocation completed
	// normally — including when the command itself exited non-zero.
	FailureKind string `json:"failure_kind"`

	// Artifacts are the --pull paths requested, in order.
	Artifacts []string `json:"artifacts"`

	PullMS int64 `json:"pull_ms"`
}

// Logger owns one repository's .rexec directory for the duration of an
// invocation.
type Logger struct {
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

	dir := filepath.Join(repoRoot, DirName)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return nil, fmt.Errorf("runlog: create %s: %w", dir, err)
	}
	l := &Logger{dir: dir, maxBytes: maxBytes}
	if err := l.ensureGitignore(); err != nil {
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
func (l *Logger) ensureGitignore() error {
	path := filepath.Join(l.dir, GitignoreName)
	switch _, err := os.Stat(path); {
	case err == nil:
		return nil
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("runlog: inspect %s: %w", path, err)
	}
	// "*" covers the .gitignore itself, which is what makes the directory
	// invisible to git without any tracked change.
	if err := os.WriteFile(path, []byte("*\n"), filePerm); err != nil {
		return fmt.Errorf("runlog: write %s: %w", path, err)
	}
	return nil
}

// Append writes one record as a single JSON line, rotating the history first if
// it has grown past the configured size.
func (l *Logger) Append(rec Record) error {
	if err := l.rotateIfLarge(); err != nil {
		return err
	}

	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("runlog: encode record: %w", err)
	}
	line = append(line, '\n')

	path := l.HistoryPath()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, filePerm) // #nosec G304 -- the path is derived from the repository root, not from user input.
	if err != nil {
		return fmt.Errorf("runlog: open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	// One write per record: see the package comment on why that is the whole
	// concurrency story.
	if _, err := f.Write(line); err != nil {
		return fmt.Errorf("runlog: append to %s: %w", path, err)
	}
	return nil
}

// HistoryPath reports the history file's path.
func (l *Logger) HistoryPath() string { return filepath.Join(l.dir, HistoryName) }

// LastRunPath reports the current run's diagnostic log path.
func (l *Logger) LastRunPath() string { return filepath.Join(l.dir, LastRunName) }

// rotateIfLarge renames the history aside once it exceeds the cap.
//
// Rotation happens before the append rather than after, so the cap bounds the
// file rexec opens rather than the one it leaves behind; the difference is one
// record and the check costs a single stat.
func (l *Logger) rotateIfLarge() error {
	path := l.HistoryPath()
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("runlog: inspect %s: %w", path, err)
	case info.Size() < l.maxBytes:
		return nil
	}

	rotated := filepath.Join(l.dir, RotatedHistoryName)
	if err := os.Rename(path, rotated); err != nil {
		return fmt.Errorf("runlog: rotate %s: %w", path, err)
	}
	return nil
}

// OpenLastRun truncates and opens the current run's diagnostic log. The caller
// owns closing it.
func (l *Logger) OpenLastRun() (*os.File, error) {
	path := l.LastRunPath()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, filePerm) // #nosec G304 -- the path is derived from the repository root, not from user input.
	if err != nil {
		return nil, fmt.Errorf("runlog: open %s: %w", path, err)
	}
	return f, nil
}

// Now returns the timestamp format Record.Timestamp uses. It is a function so
// that callers and tests share one definition of "now" in the log's format.
func Now() string { return time.Now().Format(time.RFC3339) }
