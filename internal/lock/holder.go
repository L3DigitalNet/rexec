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
//
// Because a busy lock still does not prove that the sidecar beside it belongs
// to the current holder, ReadHolder adds two cheap corroborations — pid
// liveness and an unchanged record across the probe — and reports the holder
// as unidentified whenever either fails. See ReadHolder for why that is the
// stopping point rather than a nonce handshake.

package lock

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
)

// ErrHolderUnknown reports a lock that is demonstrably held but whose holder
// cannot be named or cannot be shown to be the one the sidecar describes: no
// sidecar, one that does not parse, one naming a dead process, or one that
// changed while the lock was being probed. It is returned with ok=false, so a
// caller that ignores the error still never mistakes it for a free lock —
// reporting a busy workspace as free would send a reader looking for a bug
// that is really a queue. It arises legitimately when a holder was interrupted
// between taking the lock and renaming its sidecar into place, when one run
// hands the lock to the next mid-read, and when something other than rexec
// holds the path.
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
// ok is true only when the lock is provably held AND the sidecar can be tied
// to that specific holder. It is false in three cases, distinguished by the
// error: the lock is free (nil error — any sidecar found is stale and is
// ignored); the lock is held but its holder cannot be named or cannot be
// proven to be the one described (ErrHolderUnknown); or the sidecar could not
// be read for an unexpected reason (that error).
//
// Attribution is best effort by design, and it is deliberately biased towards
// saying "unidentified" rather than naming the wrong run. A busy try-lock
// proves only that SOMETHING holds the lock — it says nothing about who wrote
// the sidecar sitting next to it. Three real states produce a sidecar that
// does not describe the current holder: a crashed run's leftover record beside
// a new holder that published none (Acquire does not publish); a holder killed
// between taking the lock and renaming its record into place; and a handover
// from run A to run B in the window between this try-lock and the read. So a
// holder is named only when all of these hold:
//
//	the try-lock fails, proving the lock is held;
//	the recorded pid is alive, so the record cannot be a dead run's leftover;
//	the record is byte-identical before and after the try-lock, so no handover
//	  happened underneath the probe;
//	the record parses and carries an invocation id.
//
// A nonce protocol — writing a token into the lock file and matching it — was
// rejected: it would put content back into the lock file, which is exactly
// what the package comment forbids, to buy certainty for a diagnostic. So was
// recording a hostname: the lock lives under the invoking user's own cache
// directory, so a pid from another machine is not a state this can reach.
//
// ReadHolder mutates nothing: it deletes no stale sidecar, writes no file, and
// does not create a missing lock file (a workspace that has never been locked
// reports free). That is a contract, not an implementation detail — `rexec
// status` is a read-only reporting surface (FR-022, IR-006), and the single
// reader that also cleaned up would make every reader a writer. Removing a
// stale sidecar is instead the job of AcquireNotify, which does it while
// holding the lock, where no concurrent holder can be publishing one.
func ReadHolder(path string) (Holder, bool, error) {
	if _, err := os.Stat(path); err != nil { // #nosec G703 -- metadata probe of the caller's requested lock path; no containment root applies.
		if os.IsNotExist(err) {
			return Holder{}, false, nil
		}
		return Holder{}, false, fmt.Errorf("lock: stat %q: %w", path, err)
	}

	// Sampled BEFORE the try-lock so the pair brackets it: the second sample
	// below is what turns "a sidecar exists" into "the sidecar did not change
	// while we were proving the lock is held".
	before, beforeErr := readSidecar(path)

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

	after, err := readSidecar(path)
	if err != nil {
		return Holder{}, false, err
	}
	if after == nil {
		return Holder{}, false, ErrHolderUnknown
	}
	// A read error on the first sample only matters once the second sample
	// succeeded: the two must be comparable for the turnover guard to mean
	// anything, and a record that appeared mid-probe is a turnover.
	if beforeErr != nil || !bytes.Equal(before, after) {
		return Holder{}, false, ErrHolderUnknown
	}

	var h Holder
	if err := json.Unmarshal(after, &h); err != nil {
		return Holder{}, false, ErrHolderUnknown
	}
	if h.InvocationID == "" || !pidAlive(h.PID) {
		return Holder{}, false, ErrHolderUnknown
	}
	return h, true, nil
}

// readSidecar returns the raw record beside the lock, with a missing file
// reported as (nil, nil) rather than as an error: absence is an ordinary state
// here (an Acquire holder publishes nothing), while an unreadable file is not.
//
// It is a variable rather than a plain function so a test can drive the
// turnover guard deterministically: the guard fires on a difference between
// two samples taken microseconds apart around a flock call, which no test can
// schedule reliably from the outside. Production code never reassigns it.
var readSidecar = func(path string) ([]byte, error) {
	f, err := openSidecar(holderPath(path))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("lock: read holder for %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	const maxHolderBytes = 64 * 1024
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxHolderBytes {
		return nil, ErrHolderUnknown
	}
	data, err := io.ReadAll(io.LimitReader(f, maxHolderBytes+1))
	if err != nil || len(data) > maxHolderBytes {
		return nil, ErrHolderUnknown
	}
	return data, nil
}
