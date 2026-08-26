package lock

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// observed captures both values the AcquireNotify hook receives, so a test can
// assert on the holder it was told about rather than only on the fact that it
// waited.
type observed struct {
	holder Holder
	ok     bool
}

func testHolder(id string) Holder {
	return NewHolder(id, "run", "argv", []string{"pytest", "<2 arguments redacted>"})
}

// The sidecar's whole purpose: a held lock reports who holds it, with the
// fields a waiting caller needs to decide whether to keep waiting.
func TestReadHolder_DescribesTheLiveHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.lock")

	held, err := AcquireNotify(context.Background(), path, false, testHolder("inv-1"), nil)
	if err != nil {
		t.Fatalf("AcquireNotify() error: %v", err)
	}
	defer func() { _ = held.Release() }()

	got, ok, err := ReadHolder(path)
	if err != nil || !ok {
		t.Fatalf("ReadHolder() = (%+v, %t, %v), want a described holder", got, ok, err)
	}
	if got.InvocationID != "inv-1" || got.PID != os.Getpid() || got.Subcommand != "run" || got.CommandMode != "argv" {
		t.Errorf("ReadHolder() = %+v, want the published identity", got)
	}
	if got.StartedAt == "" {
		t.Error("ReadHolder() returned no start time, which is what a waiter reports")
	}
}

// Release must take the sidecar with it, or the next reader would find a record
// for a run that has already finished.
func TestReadHolder_ReleaseRemovesTheSidecar(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.lock")

	held, err := AcquireNotify(context.Background(), path, false, testHolder("inv-2"), nil)
	if err != nil {
		t.Fatalf("AcquireNotify() error: %v", err)
	}
	if err := held.Release(); err != nil {
		t.Fatalf("Release() error: %v", err)
	}

	if _, ok, err := ReadHolder(path); ok || err != nil {
		t.Errorf("ReadHolder() after Release = (ok=%t, err=%v), want a free lock", ok, err)
	}
	if _, err := os.Stat(path + holderSuffix); !os.IsNotExist(err) {
		t.Errorf("stat sidecar after Release = %v, want it removed", err)
	}
}

// The reason the sidecar is never trusted on its own: a crashed holder leaves
// its record behind, and only the try-lock can tell that apart from a live one.
//
// Canary for the read-only contract: ReadHolder must leave the stale record
// byte-for-byte alone. `rexec status` is the main caller, and a reporting
// command that deletes state is exactly the defect this pins (FR-022/IR-006).
func TestReadHolder_StaleSidecarIsRejectedAndLeftUntouched(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "workspace.lock")

	held, err := AcquireNotify(context.Background(), path, false, testHolder("crashed"), nil)
	if err != nil {
		t.Fatalf("AcquireNotify() error: %v", err)
	}
	// Unlock through the flock directly, bypassing Release's cleanup: this is
	// exactly the state a killed process leaves behind.
	if err := held.fl.Unlock(); err != nil {
		t.Fatalf("Unlock() error: %v", err)
	}
	before, err := os.ReadFile(path + holderSuffix) // #nosec G304 -- the path is the test's own t.TempDir() lock file.
	if err != nil {
		t.Fatalf("read the stale sidecar the crash left behind: %v", err)
	}

	got, ok, err := ReadHolder(path)
	if ok || err != nil {
		t.Fatalf("ReadHolder() = (%+v, %t, %v), want the stale record rejected", got, ok, err)
	}
	after, err := os.ReadFile(path + holderSuffix) // #nosec G304 -- the path is the test's own t.TempDir() lock file.
	if err != nil {
		t.Fatalf("ReadHolder() removed the stale sidecar: %v", err)
	}
	if string(after) != string(before) {
		t.Errorf("sidecar after ReadHolder = %q, want it unchanged at %q", after, before)
	}
}

// The counterpart to the canary above: the cleanup ReadHolder gave up belongs
// to the next acquisition, which does it under the lock.
func TestAcquireNotify_EvictsAStaleSidecar(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.lock")

	crashed, err := AcquireNotify(context.Background(), path, false, testHolder("crashed"), nil)
	if err != nil {
		t.Fatalf("AcquireNotify() error: %v", err)
	}
	if err := crashed.fl.Unlock(); err != nil {
		t.Fatalf("Unlock() error: %v", err)
	}

	next, err := AcquireNotify(context.Background(), path, false, testHolder("successor"), nil)
	if err != nil {
		t.Fatalf("successor AcquireNotify() error: %v", err)
	}
	defer func() { _ = next.Release() }()

	got, ok, err := ReadHolder(path)
	if err != nil || !ok || got.InvocationID != "successor" {
		t.Fatalf("ReadHolder() = (%+v, %t, %v), want the successor", got, ok, err)
	}
}

// A held lock with no sidecar must never read as free: reporting a busy
// workspace as free sends the reader looking for a bug instead of a queue.
func TestReadHolder_HeldWithoutSidecarIsUnknownNotFree(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.lock")

	held, err := Acquire(context.Background(), path, false)
	if err != nil {
		t.Fatalf("Acquire() error: %v", err)
	}
	defer func() { _ = held.Release() }()

	if _, ok, err := ReadHolder(path); ok || !errors.Is(err, ErrHolderUnknown) {
		t.Errorf("ReadHolder() = (ok=%t, err=%v), want ErrHolderUnknown", ok, err)
	}
}

// `rexec status` must be able to report on a workspace that has never been
// locked without creating the lock file it is reporting on.
func TestReadHolder_MissingLockFileCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "never-locked.lock")

	if _, ok, err := ReadHolder(path); ok || err != nil {
		t.Fatalf("ReadHolder() = (ok=%t, err=%v), want a free lock", ok, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("stat lock file = %v, want ReadHolder to have created nothing", err)
	}
}

// Corrupt content is a diagnostic problem, never a liveness one: the lock is
// still demonstrably held.
func TestReadHolder_CorruptSidecarIsUnknown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.lock")

	held, err := AcquireNotify(context.Background(), path, false, testHolder("inv-3"), nil)
	if err != nil {
		t.Fatalf("AcquireNotify() error: %v", err)
	}
	defer func() { _ = held.Release() }()

	if err := os.WriteFile(path+holderSuffix, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, ok, err := ReadHolder(path); ok || !errors.Is(err, ErrHolderUnknown) {
		t.Errorf("ReadHolder() = (ok=%t, err=%v), want ErrHolderUnknown", ok, err)
	}
}

// deadPID returns a pid that is certain not to be running: a child is started,
// waited for, and its pid reused only after the kernel has reaped it. Picking
// a large constant instead would be flaky, because the number can be live.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run a throwaway process to retire its pid: %v", err)
	}
	return cmd.Process.Pid
}

// plantSidecar writes a holder record beside the lock without taking the lock,
// which is how a test reproduces a record that outlived its writer.
func plantSidecar(t *testing.T, path string, h Holder) []byte {
	t.Helper()
	data, err := json.Marshal(h)
	if err != nil {
		t.Fatalf("marshal holder: %v", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path+holderSuffix, data, 0o600); err != nil {
		t.Fatalf("plant sidecar: %v", err)
	}
	return data
}

// The attribution defect this guards: a crashed run leaves a record, a new
// holder takes the lock without publishing one (Acquire never publishes), and
// a try-lock-only check confidently names the run that is already gone.
func TestReadHolder_StaleRecordIsNotAttributedToANonPublishingHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.lock")

	held, err := Acquire(context.Background(), path, false)
	if err != nil {
		t.Fatalf("Acquire() error: %v", err)
	}
	defer func() { _ = held.Release() }()

	stale := testHolder("crashed-predecessor")
	stale.PID = deadPID(t)
	planted := plantSidecar(t, path, stale)

	got, ok, err := ReadHolder(path)
	if ok || !errors.Is(err, ErrHolderUnknown) {
		t.Errorf("ReadHolder() = (%+v, %t, %v), want ErrHolderUnknown", got, ok, err)
	}
	after, err := os.ReadFile(path + holderSuffix) // #nosec G304 -- the path is the test's own t.TempDir() lock file.
	if err != nil || string(after) != string(planted) {
		t.Errorf("sidecar after ReadHolder = (%q, %v), want it untouched", after, err)
	}
}

// A record naming a process that no longer exists cannot describe whatever is
// holding the lock now, whether or not the try-lock says the lock is busy.
func TestReadHolder_DeadPIDIsUnidentified(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.lock")

	held, err := AcquireNotify(context.Background(), path, false, testHolder("live"), nil)
	if err != nil {
		t.Fatalf("AcquireNotify() error: %v", err)
	}
	defer func() { _ = held.Release() }()

	dead := testHolder("retired")
	dead.PID = deadPID(t)
	plantSidecar(t, path, dead)

	if got, ok, err := ReadHolder(path); ok || !errors.Is(err, ErrHolderUnknown) {
		t.Errorf("ReadHolder() = (%+v, %t, %v), want ErrHolderUnknown", got, ok, err)
	}
}

// The turnover guard: run A releases and run B acquires between the two
// samples ReadHolder takes around its try-lock. The lock is busy both times
// and both records name live processes, so nothing but the change in the
// record itself can reveal that the observed lock and the observed record
// belong to different runs.
func TestReadHolder_RecordChangedDuringTheProbeIsUnidentified(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.lock")

	held, err := AcquireNotify(context.Background(), path, false, testHolder("run-a"), nil)
	if err != nil {
		t.Fatalf("AcquireNotify() error: %v", err)
	}
	defer func() { _ = held.Release() }()

	runB, err := json.Marshal(testHolder("run-b"))
	if err != nil {
		t.Fatalf("marshal holder: %v", err)
	}
	original := readSidecar
	t.Cleanup(func() { readSidecar = original })
	sample := 0
	readSidecar = func(p string) ([]byte, error) {
		sample++
		if sample >= 2 {
			// The second sample is the post-try-lock one: hand it a different
			// generation, exactly as an A-to-B handover would.
			return append(runB, '\n'), nil
		}
		return original(p)
	}

	got, ok, err := ReadHolder(path)
	if ok || !errors.Is(err, ErrHolderUnknown) {
		t.Errorf("ReadHolder() = (%+v, %t, %v), want ErrHolderUnknown after a handover", got, ok, err)
	}
}
