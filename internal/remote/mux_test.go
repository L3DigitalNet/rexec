package remote

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/exec"
)

// muxFakeSSH stands in for OpenSSH in the master lifecycle tests. It is found
// through PATH because the master is a real detached child: its session,
// signals, and reaping are what these tests observe, and a Runner fake could
// not exhibit any of them.
//
// Behavior is read from files beside the script rather than the environment,
// so a test changes it mid-run (creating "ready") without restarting anything:
//
//	-O check  requires "ready" and a published master PID, else exits 255.
//	-O exit   records "exit-requested" and exits 0.
//	master    records its pid and argv, then follows "mode": "fail" exits 255
//	          with OpenSSH-style stderr; "ignore" ignores SIGTERM and -O exit
//	          (its sleep inherits the ignored disposition across exec); anything
//	          else ("obey") exits 0 once -O exit was requested.
//
// The master and the readiness checks run concurrently, so each kind logs to
// its own file; the check and exit invocations are sequential among
// themselves.
const muxFakeSSH = `#!/bin/sh
d=$(dirname "$0")
case " $* " in
*" -O "*) log="$d/ops.log" ;;
*) log="$d/master.log" ;;
esac
{ for a in "$@"; do printf '%s\n' "$a"; done; printf '%s\n' '--end--'; } >> "$log"
case " $* " in
*" -O check "*)
	# The test may enable readiness before starting the master. Its PID
	# is published only after the complete master argv has been logged.
	[ -e "$d/ready" ] && [ -s "$d/master.pid" ] && exit 0
	echo "Control socket connect: No such file or directory" >&2
	exit 255 ;;
*" -O exit "*)
	: > "$d/exit-requested"
	exit 0 ;;
esac
echo $$ > "$d/master.pid"
case "$(cat "$d/mode")" in
fail)
	echo "ssh: connect to host worker port 22: Connection refused" >&2
	exit 255 ;;
ignore)
	trap '' TERM
	while :; do sleep 0.05; done ;;
*)
	while [ ! -e "$d/exit-requested" ]; do sleep 0.02; done
	exit 0 ;;
esac
`

type muxFixture struct {
	bin    string
	dir    *ControlDir
	client *Client
}

// newMuxFixture installs the fake ssh first on PATH and creates a real control
// directory under a short /tmp root: t.TempDir() exceeds the 90-byte socket
// budget on the worker, so CreateControlDir would reject it.
func newMuxFixture(t *testing.T, mode string) *muxFixture {
	t.Helper()
	requireShell(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(muxFakeSSH), 0o700); err != nil { // #nosec G306 -- the fake must be executable.
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "mode"), []byte(mode), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	dir, err := CreateControlDir(testControlOptions("", testRoot(t)))
	if err != nil {
		t.Fatalf("CreateControlDir() = %v", err)
	}
	t.Cleanup(func() {
		if err := dir.Remove(); err != nil {
			t.Errorf("cleanup Remove() = %v", err)
		}
	})
	return &muxFixture{bin: bin, dir: dir, client: testClient(nil)}
}

func (f *muxFixture) start(t *testing.T) *Master {
	t.Helper()
	m, err := f.client.StartMaster(f.dir)
	if err != nil {
		t.Fatalf("StartMaster() = %v", err)
	}
	// A failed assertion must not leave a TERM-ignoring fake running.
	t.Cleanup(func() { m.Teardown() })
	return m
}

func (f *muxFixture) invocations(t *testing.T, name string) [][]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.bin, name)) // #nosec G304 -- fixture log in this test's private directory.
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	var cur []string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line == "--end--" {
			out = append(out, cur)
			cur = nil
			continue
		}
		cur = append(cur, line)
	}
	return out
}

func (f *muxFixture) masterPID(t *testing.T) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(filepath.Join(f.bin, "master.pid")) // #nosec G304 -- fixture file in this test's private directory.
		if err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				return pid
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("fake master never published its pid")
	return 0
}

func (f *muxFixture) touch(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.bin, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitReady(ctx context.Context, m *Master) <-chan error {
	got := make(chan error, 1)
	go func() { got <- m.WaitReady(ctx) }()
	return got
}

// D-002: the schema-1 options come first, from the same renderer SSHArgs
// uses, then exactly the FR-038 sharing options, -N, and the terminated
// alias.
func TestMuxMasterArgvIsExactlyD002(t *testing.T) {
	f := newMuxFixture(t, "obey")
	m := f.start(t)
	f.masterPID(t)

	want := []string{
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=5",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "ControlMaster=yes",
		"-o", "ControlPath=" + f.dir.SocketPath,
		"-o", "ControlPersist=no",
		"-N", "--", "worker",
	}
	got := f.invocations(t, "master.log")
	if len(got) != 1 || !slices.Equal(got[0], want) {
		t.Fatalf("master argv = %q, want exactly one invocation with %q", got, want)
	}
	if diags := m.Teardown(); len(diags) != 0 {
		t.Errorf("Teardown() diagnostics = %q, want none", diags)
	}
}

// D-003: readiness polls -O check against the private ControlPath and waits
// while it fails; a failing check is not an error.
func TestMuxReadinessWaitsForAPassingCheck(t *testing.T) {
	f := newMuxFixture(t, "obey")
	m := f.start(t)

	got := waitReady(context.Background(), m)
	select {
	case err := <-got:
		t.Fatalf("WaitReady() = %v before any check passed", err)
	case <-time.After(300 * time.Millisecond):
	}
	if n := len(f.invocations(t, "ops.log")); n < 2 {
		t.Fatalf("WaitReady() ran %d checks in 300ms, want it to keep polling", n)
	}
	f.touch(t, "ready")
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("WaitReady() = %v, want nil once -O check passes", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitReady() did not return after -O check passed")
	}

	wantCheck := []string{"-o", "ControlPath=" + f.dir.SocketPath, "-O", "check", "--", "worker"}
	for i, argv := range f.invocations(t, "ops.log") {
		if !slices.Equal(argv, wantCheck) {
			t.Fatalf("check %d argv = %q, want %q", i, argv, wantCheck)
		}
	}
	select {
	case <-m.Done():
		t.Fatal("master exited during readiness")
	default:
	}
}

// A master that exits before its socket answers is a start failure carrying
// OpenSSH's own stderr (ERR-014), never a ready master.
func TestMuxReadinessFailsWhenTheMasterExitsFirst(t *testing.T) {
	f := newMuxFixture(t, "fail")
	m := f.start(t)

	var err error
	select {
	case err = <-waitReady(context.Background(), m):
	case <-time.After(10 * time.Second):
		t.Fatal("WaitReady() did not notice the master's exit")
	}
	var exitErr *MasterExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("WaitReady() = %v, want a *MasterExitError", err)
	}
	if exitErr.Code != 255 || exitErr.Err != nil {
		t.Errorf("master result = (%d, %v), want (255, nil)", exitErr.Code, exitErr.Err)
	}
	if !strings.Contains(exitErr.Stderr, "Connection refused") || !strings.Contains(err.Error(), "Connection refused") {
		t.Errorf("error = %q (stderr %q), want OpenSSH's stderr carried", err, exitErr.Stderr)
	}
	res, exited := m.Exit()
	if !exited || res.Code != 255 {
		t.Errorf("Exit() = (%+v, %v), want the observed 255 exit", res, exited)
	}
	if diags := m.Teardown(); len(diags) != 0 {
		t.Errorf("Teardown() of an exited master = %q, want no diagnostics", diags)
	}
}

// Caller cancellation ends the wait but not the master: its context is
// detached, so only teardown stops it (D-004).
func TestMuxReadinessReturnsOnCancellation(t *testing.T) {
	f := newMuxFixture(t, "obey")
	m := f.start(t)

	ctx, cancel := context.WithCancel(context.Background())
	got := waitReady(ctx, m)
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-got:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("WaitReady() = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitReady() ignored cancellation")
	}
	select {
	case <-m.Done():
		t.Fatal("caller cancellation stopped the master")
	case <-time.After(200 * time.Millisecond):
	}
}

func TestMuxTeardownRequestsExitThenRemovesSocketAndDirectory(t *testing.T) {
	f := newMuxFixture(t, "obey")
	m := f.start(t)
	pid := f.masterPID(t)
	makeSocket(t, f.dir.SocketPath)

	start := time.Now()
	if diags := m.Teardown(); len(diags) != 0 {
		t.Errorf("Teardown() diagnostics = %q, want none", diags)
	}
	// An obeyed -O exit must not pay the termination grace.
	if elapsed := time.Since(start); elapsed >= exec.TerminateGrace {
		t.Errorf("Teardown() of an obeying master took %v, want under %v", elapsed, exec.TerminateGrace)
	}

	wantExit := []string{"-o", "ControlPath=" + f.dir.SocketPath, "-O", "exit", "--", "worker"}
	ops := f.invocations(t, "ops.log")
	if len(ops) != 1 || !slices.Equal(ops[0], wantExit) {
		t.Errorf("teardown ops = %q, want exactly %q", ops, wantExit)
	}
	res, exited := m.Exit()
	if !exited || res.Code != 0 || res.Err != nil {
		t.Errorf("Exit() = (%+v, %v), want the master's own exit 0", res, exited)
	}
	assertReaped(t, pid)
	if exists(f.dir.SocketPath) || exists(f.dir.Path) {
		t.Errorf("socket or directory survived teardown under %s", f.dir.Path)
	}
	if diags := m.Teardown(); diags != nil {
		t.Errorf("second Teardown() = %q, want a no-op", diags)
	}
}

// A master that ignores both -O exit and SIGTERM is still gone after the
// grace: teardown escalates to SIGKILL and reaps it (PV-T3-001 negative).
func TestMuxTeardownEscalatesAMasterIgnoringExit(t *testing.T) {
	f := newMuxFixture(t, "ignore")
	m := f.start(t)
	pid := f.masterPID(t)
	makeSocket(t, f.dir.SocketPath)

	diags := m.Teardown()
	if len(diags) == 0 || !strings.Contains(strings.Join(diags, "\n"), "did not exit") {
		t.Errorf("Teardown() diagnostics = %q, want the escalation reported", diags)
	}
	if ops := f.invocations(t, "ops.log"); len(ops) != 1 || !slices.Contains(ops[0], "exit") {
		t.Errorf("teardown ops = %q, want one -O exit before escalation", ops)
	}
	if _, exited := m.Exit(); !exited {
		t.Fatal("Teardown() returned before the master was reaped")
	}
	assertReaped(t, pid)
	if exists(f.dir.SocketPath) || exists(f.dir.Path) {
		t.Errorf("socket or directory survived teardown under %s", f.dir.Path)
	}
}

// Stop leaves the control directory in place for a replacement master that
// reuses the same ControlPath (plan D-006).
func TestMuxStopKeepsTheControlDirectory(t *testing.T) {
	f := newMuxFixture(t, "obey")
	m := f.start(t)
	f.masterPID(t)

	if diags := m.Stop(); len(diags) != 0 {
		t.Errorf("Stop() diagnostics = %q, want none", diags)
	}
	if !exists(f.dir.Path) {
		t.Error("Stop() removed the control directory")
	}
}

func TestMuxStartFailureIsNotAnExit(t *testing.T) {
	requireShell(t)
	dir, err := CreateControlDir(testControlOptions("", testRoot(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dir.Remove(); err != nil {
			t.Errorf("cleanup Remove() = %v", err)
		}
	})
	t.Setenv("PATH", t.TempDir())

	m, err := testClient(nil).StartMaster(dir)
	if !exec.IsStartFailure(err) || m != nil {
		t.Fatalf("StartMaster() = (%v, %v), want a start failure and no master", m, err)
	}
}

// assertReaped proves the pid is neither running nor a zombie: kill(pid, 0)
// succeeds on an unreaped zombie, so ESRCH means waited for.
func assertReaped(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("kill(%d, 0) = %v, want ESRCH (reaped)", pid, err)
	}
}
