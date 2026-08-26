// Holder identity for the workspace lock: a sidecar file beside the lock,
// never inside it.
//
// The lock file itself stays content-free for the reason the package comment
// gives — content outlives its writer, so an id read out of a lock file cannot
// be distinguished from one left behind by a crashed process. The sidecar does
// not weaken that: it is never trusted on its own. Every read validates it
// against the lock with a non-blocking try-lock first, so the sidecar answers
// only "who holds it", never "is it held". That split is the whole design, and
// it is what makes a stale sidecar harmless rather than a false report.

package lock

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
)

// ErrHolderUnknown reports a lock that is demonstrably held but whose holder
// cannot be named: no sidecar, an unreadable one, or one that does not parse.
// It is returned with ok=false, so a caller that ignores the error still never
// mistakes it for a free lock — reporting a busy workspace as free would send
// a reader looking for a bug that is really a queue. It arises legitimately
// when a holder was interrupted between taking the lock and renaming its
// sidecar into place, and when something other than rexec holds the path.
var ErrHolderUnknown = errors.New("lock: the lock is held but its holder is unidentified")

// holderSuffix is appended to the lock path to name its sidecar. Both ends of
// this convention live in this file: holderPath is the only place that builds
// the name.
const holderSuffix = ".holder"

// Holder describes the invocation that holds a workspace lock.
//
// Argv is already redacted by the caller (runlog.SafeArgv) and carries exactly
// what history.jsonl records for the same run, so the sidecar can never expose
// a command line the run log would have withheld. It is empty for subcommands
// that run no requested command.
type Holder struct {
	InvocationID string `json:"invocation_id"`
	PID          int    `json:"pid"`
	// StartedAt is RFC3339 in UTC, matching the wall-clock form a reader can
	// compare against history.jsonl without a timezone conversion.
	StartedAt string `json:"started_at"`
	// Subcommand is the rexec subcommand holding the lock ("run", "sync",
	// "clean"), and CommandMode is "argv" or "shell" for a run, empty
	// otherwise.
	Subcommand  string   `json:"subcommand"`
	CommandMode string   `json:"command_mode"`
	Argv        []string `json:"argv,omitempty"`
}

// NewHolder fills in the fields the caller cannot know differently from every
// other caller: this process's pid and the current time in the recorded form.
func NewHolder(invocationID, subcommand, commandMode string, argv []string) Holder {
	return Holder{
		InvocationID: invocationID,
		PID:          os.Getpid(),
		StartedAt:    time.Now().UTC().Format(time.RFC3339),
		Subcommand:   subcommand,
		CommandMode:  commandMode,
		Argv:         argv,
	}
}

// holderPath is the sidecar path for a lock path.
func holderPath(lockFile string) string {
	return lockFile + holderSuffix
}

// writeHolder publishes h beside the lock at lockFile.
//
// The write is temp-plus-rename within the lock directory, so a reader either
// sees the previous generation or this one and never a half-written record;
// rename(2) is atomic only within one filesystem, which is why the temp file
// is created in the destination's own directory rather than in TMPDIR.
//
// Never fails the caller: writeHolder is called by AcquireNotify after the
// lock is already held, and the lock's guarantee does not depend on the
// sidecar. Losing a diagnostic must not fail a run, so the error is returned
// for logging and deliberately dropped at the acquisition site.
func writeHolder(lockFile string, h Holder) error {
	data, err := json.Marshal(h)
	if err != nil {
		return fmt.Errorf("lock: encode holder for %q: %w", lockFile, err)
	}
	dest := holderPath(lockFile)
	tmp, err := os.CreateTemp(filepath.Dir(dest), filepath.Base(dest)+".*")
	if err != nil {
		return fmt.Errorf("lock: create holder temp for %q: %w", lockFile, err)
	}
	name := tmp.Name()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return fmt.Errorf("lock: write holder for %q: %w", lockFile, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("lock: close holder temp for %q: %w", lockFile, err)
	}
	if err := os.Rename(name, dest); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("lock: publish holder for %q: %w", lockFile, err)
	}
	return nil
}

// ReadHolder reports who holds the workspace lock at path.
//
// ok is true only when the lock is provably held and the sidecar describes its
// holder. It is false in three cases, distinguished by the error: the lock is
// free (nil error — any sidecar found is stale and is ignored); the lock is
// held but unidentifiable (ErrHolderUnknown); or the sidecar could not be read
// for an unexpected reason (that error).
//
// Liveness is decided by a non-blocking try-lock and nothing else. A successful
// try proves no process holds the lock, which is exactly the proof a sidecar
// cannot provide about itself.
//
// ReadHolder mutates nothing: it deletes no stale sidecar, writes no file, and
// does not create a missing lock file (a workspace that has never been locked
// reports free). That is a contract, not an implementation detail — `rexec
// status` is a read-only reporting surface (FR-022, IR-006), and the single
// reader that also cleaned up would make every reader a writer. Removing a
// stale sidecar is instead the job of AcquireNotify, which does it while
// holding the lock, where no concurrent holder can be publishing one.
func ReadHolder(path string) (Holder, bool, error) {
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return Holder{}, false, nil
		}
		return Holder{}, false, fmt.Errorf("lock: stat %q: %w", path, err)
	}

	fl := flock.New(path)
	locked, err := fl.TryLock()
	if err != nil {
		return Holder{}, false, fmt.Errorf("lock: try-lock %q: %w", path, err)
	}
	if locked {
		// Any sidecar present is stale by construction — nothing holds the
		// lock — but it is left in place: see the read-only contract above.
		if err := fl.Unlock(); err != nil {
			return Holder{}, false, fmt.Errorf("lock: release probe on %q: %w", path, err)
		}
		return Holder{}, false, nil
	}
	// The try failed, so the file descriptor opened above is still open;
	// closing it releases nothing this process holds.
	defer func() { _ = fl.Close() }()

	data, err := os.ReadFile(holderPath(path))
	if err != nil {
		if os.IsNotExist(err) {
			return Holder{}, false, ErrHolderUnknown
		}
		return Holder{}, false, fmt.Errorf("lock: read holder for %q: %w", path, err)
	}
	var h Holder
	if err := json.Unmarshal(data, &h); err != nil {
		return Holder{}, false, ErrHolderUnknown
	}
	if h.InvocationID == "" {
		return Holder{}, false, ErrHolderUnknown
	}
	return h, true, nil
}
