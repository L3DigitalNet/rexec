package lock

import (
	"context"
	"errors"
	"os"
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
	before, err := os.ReadFile(path + holderSuffix)
	if err != nil {
		t.Fatalf("read the stale sidecar the crash left behind: %v", err)
	}

	got, ok, err := ReadHolder(path)
	if ok || err != nil {
		t.Fatalf("ReadHolder() = (%+v, %t, %v), want the stale record rejected", got, ok, err)
	}
	after, err := os.ReadFile(path + holderSuffix)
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
