package exec_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/exec"
)

// lineWriter is the observation point for the streaming contract: it publishes
// each write to a channel so a test can see output while the child is still
// running. It is written by the os/exec copy goroutine and read by the test, so
// the buffer is mutex-guarded for the race detector.
type lineWriter struct {
	mu     sync.Mutex
	buf    strings.Builder
	writes chan string
}

func newLineWriter() *lineWriter {
	return &lineWriter{writes: make(chan string, 16)}
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.buf.Write(p)
	w.mu.Unlock()
	select {
	case w.writes <- string(p):
	default:
	}
	return len(p), nil
}

func (w *lineWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func TestRunStreamsBeforeExit(t *testing.T) {
	t.Parallel()

	out := newLineWriter()
	done := make(chan struct{})
	var code int
	var runErr error
	go func() {
		defer close(done)
		code, runErr = exec.Run(context.Background(), exec.Cmd{
			Argv:   []string{"sh", "-c", "echo first; sleep 2; echo second"},
			Stdout: out,
			Stderr: out,
		})
	}()

	select {
	case got := <-out.writes:
		if !strings.Contains(got, "first") {
			t.Fatalf("first write = %q, want it to contain %q", got, "first")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no output observed before the child exited; output is being buffered")
	}

	select {
	case <-done:
		t.Fatal("command finished before the streamed line was observed")
	default:
	}

	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("command did not finish")
	}
	if runErr != nil || code != 0 {
		t.Fatalf("Run() = (%d, %v), want (0, nil)", code, runErr)
	}
	if got := out.String(); !strings.Contains(got, "second") {
		t.Fatalf("output = %q, want it to contain %q", got, "second")
	}
}

func TestRunPropagatesExitCode(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	code, err := exec.Run(context.Background(), exec.Cmd{
		Argv:   []string{"sh", "-c", "exit 37"},
		Stdout: &out,
		Stderr: &out,
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil for a command that ran", err)
	}
	if code != 37 {
		t.Fatalf("Run() code = %d, want 37", code)
	}
}

func TestRunStartFailureIsDistinguishable(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	code, err := exec.Run(context.Background(), exec.Cmd{
		Argv:   []string{"rexec-no-such-command-9f3a", "credential"},
		Stdout: &out,
		Stderr: &out,
	})
	if err == nil {
		t.Fatal("Run() error = nil, want a start failure")
	}
	if !exec.IsStartFailure(err) {
		t.Fatalf("IsStartFailure(%v) = false, want true", err)
	}
	if exec.IsCancel(err) {
		t.Fatalf("IsCancel(%v) = true, want false", err)
	}
	if code != exec.ExitStartFailure {
		t.Fatalf("Run() code = %d, want %d", code, exec.ExitStartFailure)
	}
	var startErr *exec.StartError
	if !errors.As(err, &startErr) {
		t.Fatalf("errors.As(%v, *StartError) = false, want true", err)
	}
	if len(startErr.Argv) != 1 || startErr.Argv[0] != "rexec-no-such-command-9f3a" {
		t.Fatalf("StartError.Argv = %q, want executable only", startErr.Argv)
	}
}

func TestRunEmptyArgvIsStartFailure(t *testing.T) {
	t.Parallel()

	code, err := exec.Run(context.Background(), exec.Cmd{})
	if !exec.IsStartFailure(err) {
		t.Fatalf("Run() error = %v, want a start failure", err)
	}
	if code != exec.ExitStartFailure {
		t.Fatalf("Run() code = %d, want %d", code, exec.ExitStartFailure)
	}
}

func TestRunCancellationTerminatesChild(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	out := newLineWriter()
	type result struct {
		code int
		err  error
	}
	results := make(chan result, 1)
	go func() {
		code, err := exec.Run(ctx, exec.Cmd{
			// The subshell child outlives sh unless the whole process group is
			// signalled, which is what cancellation must achieve.
			Argv:   []string{"sh", "-c", "sleep 300 & echo started; wait"},
			Stdout: out,
			Stderr: out,
		})
		results <- result{code, err}
	}()

	select {
	case <-out.writes:
	case <-time.After(10 * time.Second):
		t.Fatal("child never reported that it started")
	}

	start := time.Now()
	cancel()

	select {
	case got := <-results:
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("Run() returned %v after cancellation, want prompt termination", elapsed)
		}
		if !exec.IsCancel(got.err) {
			t.Fatalf("Run() error = %v, want a cancellation error", got.err)
		}
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("errors.Is(%v, context.Canceled) = false, want true", got.err)
		}
		if exec.IsStartFailure(got.err) {
			t.Fatalf("IsStartFailure(%v) = true, want false", got.err)
		}
		// Cancellation kills the child too, but it stays a *CancelError: the
		// caller already knows why the process died, and the transport layer
		// treats the two cases differently.
		if exec.IsSignaled(got.err) {
			t.Fatalf("IsSignaled(%v) = true, want false", got.err)
		}
		var cancelErr *exec.CancelError
		if !errors.As(got.err, &cancelErr) {
			t.Fatalf("Run() error = %v, want *CancelError", got.err)
		}
		if len(cancelErr.Argv) != 1 {
			t.Fatalf("CancelError.Argv = %q, want executable only", cancelErr.Argv)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run() did not return after cancellation")
	}
}

func TestOutputCapturesStdout(t *testing.T) {
	t.Parallel()

	var stderr strings.Builder
	got, code, err := exec.Output(context.Background(), exec.Cmd{
		Argv:   []string{"sh", "-c", "echo 12; echo noise >&2"},
		Stderr: &stderr,
	})
	if err != nil {
		t.Fatalf("Output() error = %v, want nil", err)
	}
	if code != 0 {
		t.Fatalf("Output() code = %d, want 0", code)
	}
	if strings.TrimSpace(got) != "12" {
		t.Fatalf("Output() stdout = %q, want %q", got, "12")
	}
	if !strings.Contains(stderr.String(), "noise") {
		t.Fatalf("stderr = %q, want it to contain %q", stderr.String(), "noise")
	}
}

func TestOutputReturnsPartialOutputWithExitCode(t *testing.T) {
	t.Parallel()

	var stderr strings.Builder
	got, code, err := exec.Output(context.Background(), exec.Cmd{
		Argv:   []string{"sh", "-c", "echo partial; exit 3"},
		Stderr: &stderr,
	})
	if err != nil {
		t.Fatalf("Output() error = %v, want nil", err)
	}
	if code != 3 {
		t.Fatalf("Output() code = %d, want 3", code)
	}
	if strings.TrimSpace(got) != "partial" {
		t.Fatalf("Output() stdout = %q, want %q", got, "partial")
	}
}

func TestEnvExtendsParentEnvironment(t *testing.T) {
	t.Setenv("REXEC_TEST_INHERITED", "inherited-value")

	got, code, err := exec.Output(context.Background(), exec.Cmd{
		Argv: []string{"sh", "-c", `printf '%s|%s' "$REXEC_TEST_INHERITED" "$REXEC_TEST_EXTRA"`},
		Env:  []string{"REXEC_TEST_EXTRA=extra-value"},
	})
	if err != nil || code != 0 {
		t.Fatalf("Output() = (%d, %v), want (0, nil)", code, err)
	}
	if got != "inherited-value|extra-value" {
		t.Fatalf("child env = %q, want %q", got, "inherited-value|extra-value")
	}
}

func TestEnvOverridesInheritedValue(t *testing.T) {
	t.Setenv("REXEC_TEST_OVERRIDE", "original")

	got, code, err := exec.Output(context.Background(), exec.Cmd{
		Argv: []string{"sh", "-c", `printf '%s' "$REXEC_TEST_OVERRIDE"`},
		Env:  []string{"REXEC_TEST_OVERRIDE=replaced"},
	})
	if err != nil || code != 0 {
		t.Fatalf("Output() = (%d, %v), want (0, nil)", code, err)
	}
	if got != "replaced" {
		t.Fatalf("child env = %q, want %q", got, "replaced")
	}
}

func TestStdinIsForwarded(t *testing.T) {
	t.Parallel()

	got, code, err := exec.Output(context.Background(), exec.Cmd{
		Argv:  []string{"sh", "-c", "cat"},
		Stdin: strings.NewReader("piped input"),
	})
	if err != nil || code != 0 {
		t.Fatalf("Output() = (%d, %v), want (0, nil)", code, err)
	}
	if got != "piped input" {
		t.Fatalf("child stdin echo = %q, want %q", got, "piped input")
	}
}

func TestDirSetsWorkingDirectory(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	got, code, err := exec.Output(context.Background(), exec.Cmd{
		Argv: []string{"sh", "-c", "pwd"},
		Dir:  dir,
	})
	if err != nil || code != 0 {
		t.Fatalf("Output() = (%d, %v), want (0, nil)", code, err)
	}
	// TempDir can sit behind a symlink (notably on macOS), so compare the
	// resolved paths rather than the literal strings.
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("resolving %q: %v", dir, err)
	}
	resolved, err := filepath.EvalSymlinks(strings.TrimSpace(got))
	if err != nil {
		t.Fatalf("resolving %q: %v", got, err)
	}
	if resolved != want {
		t.Fatalf("child cwd = %q, want %q", resolved, want)
	}
}

// TestErrorMessagesExcludeArguments guards the logging boundary: command
// arguments can contain credentials and must not survive error formatting.
func TestErrorMessagesExcludeArguments(t *testing.T) {
	t.Parallel()

	startErr := &exec.StartError{Argv: []string{"nope", "--token=secret"}, Err: errors.New("boom")}
	if got := startErr.Error(); !strings.Contains(got, "nope") || !strings.Contains(got, "boom") {
		t.Fatalf("StartError.Error() = %q, want it to contain operation and cause", got)
	} else if strings.Contains(got, "secret") {
		t.Fatalf("StartError.Error() = %q, want command arguments omitted", got)
	}
	if !errors.Is(startErr.Unwrap(), startErr.Err) {
		t.Fatalf("StartError.Unwrap() = %v, want %v", startErr.Unwrap(), startErr.Err)
	}

	cancelErr := &exec.CancelError{Argv: []string{"sleep", "credential"}}
	cancelErr.Err = context.Canceled
	if got := cancelErr.Error(); !strings.Contains(got, "sleep") || !strings.Contains(got, "context canceled") {
		t.Fatalf("CancelError.Error() = %q, want it to contain operation and cause", got)
	} else if strings.Contains(got, "credential") {
		t.Fatalf("CancelError.Error() = %q, want command arguments omitted", got)
	}
	if !errors.Is(cancelErr.Unwrap(), context.Canceled) {
		t.Fatalf("CancelError.Unwrap() = %v, want context.Canceled", cancelErr.Unwrap())
	}
}

// TestRunSignalExitMapsTo128PlusN exercises exitCode's signal branch: a child
// that kills itself must be reported via the shell's 128+N convention, not
// the -1 that ProcessState.ExitCode gives for signalled processes.
//
// The 128+N status is accompanied by a *SignalError, because a status the
// process never chose must not be readable as its own answer: internal/remote
// depends on that distinction to tell a killed ssh client from a remote result
// (spec §18.6).
func TestRunSignalExitMapsTo128PlusN(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		script   string
		wantCode int
		wantSig  os.Signal
	}{
		{name: "SIGTERM", script: "kill -TERM $$", wantCode: 128 + 15, wantSig: syscall.SIGTERM},
		{name: "SIGKILL", script: "kill -KILL $$", wantCode: 128 + 9, wantSig: syscall.SIGKILL},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var out strings.Builder
			code, err := exec.Run(context.Background(), exec.Cmd{
				Argv:   []string{"sh", "-c", tc.script},
				Stdout: &out,
				Stderr: &out,
			})
			if code != tc.wantCode {
				t.Fatalf("Run() code = %d, want %d (128+N)", code, tc.wantCode)
			}
			if !exec.IsSignaled(err) {
				t.Fatalf("Run() error = %v, want a *SignalError", err)
			}
			if exec.IsCancel(err) || exec.IsStartFailure(err) {
				t.Fatalf("Run() error = %v, want it classified only as signalled", err)
			}
			var se *exec.SignalError
			if !errors.As(err, &se) {
				t.Fatalf("errors.As(%v, *SignalError) = false", err)
			}
			if se.Signal != tc.wantSig {
				t.Errorf("SignalError.Signal = %v, want %v", se.Signal, tc.wantSig)
			}
			if se.Code != tc.wantCode {
				t.Errorf("SignalError.Code = %d, want %d", se.Code, tc.wantCode)
			}
			if len(se.Argv) != 1 || se.Argv[0] != "sh" {
				t.Errorf("SignalError.Argv = %q, want executable only", se.Argv)
			}
			if got := se.Error(); !strings.Contains(got, "sh") || !strings.Contains(got, "signal") {
				t.Errorf("SignalError.Error() = %q, want it to name the operation and the signal", got)
			} else if strings.Contains(got, tc.script) {
				t.Errorf("SignalError.Error() = %q, want command arguments omitted", got)
			}
		})
	}
}

// A command that exits on its own — even non-zero, even with 137 — is not
// signalled: only a real signal death carries a *SignalError, so callers cannot
// be fooled by a program that merely chooses a 128+N status.
func TestRunOrdinaryExitIsNotSignaled(t *testing.T) {
	t.Parallel()

	code, err := exec.Run(context.Background(), exec.Cmd{Argv: []string{"sh", "-c", "exit 137"}})
	if code != 137 || err != nil {
		t.Fatalf("Run() = (%d, %v), want (137, nil)", code, err)
	}
	if exec.IsSignaled(err) {
		t.Error("IsSignaled(nil) = true")
	}
}

// TestRunDefaultsOutputToOSStreams exercises command()'s nil-Stdout branch (the
// nil-Stderr branch happens to already be covered by other tests' zero
// values), by leaving both writers unset and relying on a silent command so
// the test's own output stays clean.
func TestRunDefaultsOutputToOSStreams(t *testing.T) {
	t.Parallel()

	code, err := exec.Run(context.Background(), exec.Cmd{
		Argv: []string{"sh", "-c", "exit 0"},
	})
	if err != nil || code != 0 {
		t.Fatalf("Run() = (%d, %v), want (0, nil)", code, err)
	}
}

func TestRunCancellationWithStdinTerminatesProcessGroup(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	marker := filepath.Join(dir, "grandchild-terminated")
	helper := filepath.Join(dir, "grandchild.sh")
	const script = `#!/bin/bash
trap 'printf terminated > "$1"; exit 0' TERM
printf 'started\n'
while :; do
  sleep 300 &
  wait $!
done
`
	if err := os.WriteFile(helper, []byte(script), 0o600); err != nil {
		t.Fatalf("writing helper: %v", err)
	}
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("opening redirected stdin: %v", err)
	}
	t.Cleanup(func() {
		if err := stdin.Close(); err != nil {
			t.Errorf("closing redirected stdin: %v", err)
		}
	})

	out := newLineWriter()
	type result struct {
		code int
		err  error
	}
	results := make(chan result, 1)
	go func() {
		code, err := exec.Run(ctx, exec.Cmd{
			// The helper is a grandchild. Redirected os.Stdin-style input must
			// still use an isolated group and reach the helper's TERM trap.
			Argv:   []string{"sh", "-c", `bash "$1" "$2" & wait`, "parent", helper, marker},
			Stdin:  stdin,
			Stdout: out,
			Stderr: out,
		})
		results <- result{code, err}
	}()

	select {
	case <-out.writes:
	case <-time.After(10 * time.Second):
		t.Fatal("child never reported that it started")
	}

	start := time.Now()
	cancel()

	select {
	case got := <-results:
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("Run() returned %v after cancellation, want prompt termination", elapsed)
		}
		if !exec.IsCancel(got.err) {
			t.Fatalf("Run() error = %v, want a cancellation error", got.err)
		}
		contents, err := os.ReadFile(marker) // #nosec G304 -- marker is a test-owned path under TempDir.
		if err != nil {
			t.Fatalf("grandchild did not handle process-group termination: %v", err)
		}
		if string(contents) != "terminated" {
			t.Fatalf("grandchild marker = %q, want %q", contents, "terminated")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run() did not return after cancellation")
	}
}

func TestRunInvalidDirIsStartFailure(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	code, err := exec.Run(context.Background(), exec.Cmd{
		Argv:   []string{"sh", "-c", "true"},
		Dir:    "/rexec-no-such-directory-9f3a",
		Stdout: &out,
		Stderr: &out,
	})
	if !exec.IsStartFailure(err) {
		t.Fatalf("Run() error = %v, want a start failure", err)
	}
	if code != exec.ExitStartFailure {
		t.Fatalf("Run() code = %d, want %d", code, exec.ExitStartFailure)
	}
}

// Start's asymmetry with Run: a child that never started is reported by Start's
// own error, so a caller can never read it as an exit status on the Exit
// channel (spec FR-031's holder must not mistake one for the other).
func TestStartReportsAStartFailureWithoutAProcess(t *testing.T) {
	t.Parallel()

	proc, err := exec.Start(context.Background(), exec.Cmd{
		Argv: []string{"sh", "-c", "true"},
		Dir:  "/rexec-no-such-directory-9f3a",
	})
	if !exec.IsStartFailure(err) {
		t.Fatalf("Start() error = %v, want a start failure", err)
	}
	if proc != nil {
		t.Fatal("Start() returned a process alongside a start failure")
	}
}

func TestStartDeliversTheChildStatusOnce(t *testing.T) {
	t.Parallel()

	proc, err := exec.Start(context.Background(), exec.Cmd{
		Argv:   []string{"sh", "-c", "exit 7"},
		Stdout: &strings.Builder{},
		Stderr: &strings.Builder{},
	})
	if err != nil {
		t.Fatalf("Start() = %v", err)
	}
	select {
	case res := <-proc.Exit():
		if res.Code != 7 || res.Err != nil {
			t.Fatalf("Exit() = %+v, want code 7 and no error", res)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Start()'s child never reported its exit")
	}
	// The channel is closed after the single result, so a second receive is a
	// zero value rather than a block: an abandoned caller leaks nothing.
	if _, ok := <-proc.Exit(); ok {
		t.Error("Exit() delivered a second result")
	}
}

// ctx bounds the whole child lifetime, not just the Start call, so cancelling
// it after Start returns still kills the child and classifies it as cancelled.
func TestStartCancellationKillsTheChild(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	proc, err := exec.Start(ctx, exec.Cmd{
		Argv:   []string{"sh", "-c", "sleep 60"},
		Stdout: &strings.Builder{},
		Stderr: &strings.Builder{},
	})
	if err != nil {
		t.Fatalf("Start() = %v", err)
	}
	select {
	case res := <-proc.Exit():
		t.Fatalf("child exited on its own before cancellation: %+v", res)
	case <-time.After(100 * time.Millisecond):
	}

	cancel()
	select {
	case res := <-proc.Exit():
		if !exec.IsCancel(res.Err) {
			t.Fatalf("Exit() error = %v, want a cancellation", res.Err)
		}
		if res.Code != exec.ExitUnknown {
			t.Errorf("Exit() code = %d, want %d", res.Code, exec.ExitUnknown)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("cancelled child was never reaped")
	}
}
