package exec_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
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
		Argv:   []string{"rexec-no-such-command-9f3a"},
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

// TestErrorMessagesIncludeArgvAndCause exercises the Error() formatting for
// both wrapper types directly, since Run's error paths only ever surface
// *StartError/*CancelError through errors.As and never call Error() itself.
func TestErrorMessagesIncludeArgvAndCause(t *testing.T) {
	t.Parallel()

	startErr := &exec.StartError{Argv: []string{"nope", "-x"}, Err: errors.New("boom")}
	if got := startErr.Error(); !strings.Contains(got, "nope -x") || !strings.Contains(got, "boom") {
		t.Fatalf("StartError.Error() = %q, want it to contain argv and cause", got)
	}
	if !errors.Is(startErr.Unwrap(), startErr.Err) {
		t.Fatalf("StartError.Unwrap() = %v, want %v", startErr.Unwrap(), startErr.Err)
	}

	cancelErr := &exec.CancelError{Argv: []string{"sleep", "5"}}
	cancelErr.Err = context.Canceled
	if got := cancelErr.Error(); !strings.Contains(got, "sleep 5") || !strings.Contains(got, "context canceled") {
		t.Fatalf("CancelError.Error() = %q, want it to contain argv and cause", got)
	}
	if !errors.Is(cancelErr.Unwrap(), context.Canceled) {
		t.Fatalf("CancelError.Unwrap() = %v, want context.Canceled", cancelErr.Unwrap())
	}
}

// TestRunSignalExitMapsTo128PlusN exercises exitCode's signal branch: a child
// that kills itself must be reported via the shell's 128+N convention, not
// the -1 that ProcessState.ExitCode gives for signalled processes.
func TestRunSignalExitMapsTo128PlusN(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	code, err := exec.Run(context.Background(), exec.Cmd{
		Argv:   []string{"sh", "-c", "kill -TERM $$"},
		Stdout: &out,
		Stderr: &out,
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil for a command that ran (even if signalled)", err)
	}
	const wantSIGTERM = 128 + 15
	if code != wantSIGTERM {
		t.Fatalf("Run() code = %d, want %d (128+SIGTERM)", code, wantSIGTERM)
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

// TestRunCancellationWithStdinSignalsProcessOnly exercises terminate's
// non-group branch: when Stdin is wired the child stays in the caller's
// process group (so background jobs don't raise SIGTTIN on tty reads), so
// cancellation must signal the process directly rather than the group.
func TestRunCancellationWithStdinSignalsProcessOnly(t *testing.T) {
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
			// A non-nil, already-exhausted Stdin lets the input-copy goroutine
			// finish immediately (EOF) while the child itself blocks in sleep,
			// so Wait() isn't held up waiting on stdin plumbing.
			Argv:   []string{"sh", "-c", "echo started; sleep 300"},
			Stdin:  strings.NewReader(""),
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
