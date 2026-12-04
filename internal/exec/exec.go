// Package exec runs external commands (including ssh and rsync) with streaming
// output, context cancellation, and exit-status extraction.
//
// The central contract of this package is that callers can always tell a
// command that ran and exited non-zero from a command that never started.
// Transport layers classify failures on that distinction (spec §27.12): a
// non-zero exit of the requested program is a command result, while a failure
// to start the local ssh/rsync binary is a client failure. Run therefore
// returns (code, nil) whenever the child ran to completion, and a non-nil
// error only when the child could not be started or was cancelled.
//
// Output is never buffered in full merely to replay it after completion
// (spec §11.6, §27.3): the caller's writers are wired straight to the child.
package exec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
)

// ExitStartFailure is the exit code reported alongside a *StartError, when the
// command could never be launched (missing executable, unreadable working
// directory, empty argv). 127 matches the POSIX shell convention for
// "command not found" and is deliberately distinct from a successful run.
const ExitStartFailure = 127

// ExitUnknown is the exit code reported when a child ran but its final status
// could not be established (an I/O failure while waiting, or a cancellation
// that killed the process before the kernel status could be interpreted).
// Callers must not treat it as a command result; the accompanying error is
// always non-nil.
const ExitUnknown = -1

// terminateGrace is how long a cancelled child is given to exit after SIGTERM.
// Linux owns group escalation and output draining separately; other platforms
// retain os/exec's WaitDelay cancellation behavior.
const terminateGrace = 2 * time.Second

// TerminateGrace is the termination grace exported for callers that must stage
// their own shutdown against the same bound this package's cancellation uses
// (the multiplexing master's teardown waits this long after asking it to exit,
// before cancelling and so escalating through the grace again).
const TerminateGrace = terminateGrace

// Cmd describes a single external command invocation.
//
// The zero value is not usable: Argv must name the program and its arguments.
// No shell is involved — Argv[0] is resolved through PATH and the remaining
// elements are passed to the program verbatim, so callers that need shell
// semantics must construct an explicit shell invocation themselves.
type Cmd struct {
	// Argv is the program and its arguments. Argv[0] is resolved via PATH.
	Argv []string

	// Dir is the child's working directory; empty means the current process's
	// working directory.
	Dir string

	// Env holds additional environment entries in "KEY=value" form.
	//
	// Semantics: nil means the child inherits the parent environment unchanged.
	// A non-nil Env is appended to os.Environ(), so entries here override
	// inherited ones of the same name (the last assignment wins in exec) while
	// everything else is still inherited. This package never offers a way to
	// run with a fully empty environment, because ssh and rsync depend on
	// inherited state such as HOME, PATH, and SSH_AUTH_SOCK.
	Env []string

	// Stdin, when non-nil, is wired to the child's standard input. A nil Stdin
	// gives the child an immediately-closed (empty) stdin rather than the
	// parent's, so background transports cannot steal terminal input.
	Stdin io.Reader

	// Stdout and Stderr receive the child's output as it is produced. Nil means
	// os.Stdout / os.Stderr. Output is never accumulated in memory first.
	Stdout io.Writer
	Stderr io.Writer
}

// StartError reports that a command never ran: the executable was not found,
// was not executable, the working directory was invalid, or Argv was empty.
// Callers classify this as a client-side failure, never as a command result.
type StartError struct {
	// Argv contains only the executable when the error comes from Run. Error
	// deliberately ignores later elements in manually constructed values too.
	Argv []string
	Err  error
}

func (e *StartError) Error() string {
	return fmt.Sprintf("exec: cannot start %s: %v", operationName(e.Argv), e.Err)
}

func (e *StartError) Unwrap() error { return e.Err }

// CancelError reports that a command started but was terminated because its
// context was cancelled or its deadline expired. The child's exit status is
// meaningless in this case; Err carries the context's reason.
type CancelError struct {
	// Argv contains only the executable when the error comes from Run. Error
	// deliberately ignores later elements in manually constructed values too.
	Argv []string
	Err  error
}

func (e *CancelError) Error() string {
	return fmt.Sprintf("exec: %s cancelled: %v", operationName(e.Argv), e.Err)
}

func (e *CancelError) Unwrap() error { return e.Err }

// IsStartFailure reports whether err indicates the command never started.
func IsStartFailure(err error) bool {
	var se *StartError
	return errors.As(err, &se)
}

// IsCancel reports whether err indicates the command was terminated by context
// cancellation or deadline expiry.
func IsCancel(err error) bool {
	var ce *CancelError
	return errors.As(err, &ce)
}

// SignalError reports that a command was killed by a signal instead of exiting
// on its own. It accompanies the conventional 128+N code rather than replacing
// it, so callers that only propagate a status keep shell-compatible behaviour.
//
// The distinction matters for transports: a status a process never chose cannot
// be read as that process's answer. For the ssh child specifically, a remote
// program's own signal death arrives as a normal ssh exit code (the remote shell
// has already applied 128+N), so a *locally* signalled ssh always means the
// transport died with the remote side's completion unknown (spec §18.6).
type SignalError struct {
	// Argv contains only the executable when the error comes from Run. Error
	// deliberately ignores later elements in manually constructed values too.
	Argv []string

	// Signal is the signal that killed the process.
	Signal os.Signal

	// Code is the 128+N status reported alongside this error.
	Code int
}

func (e *SignalError) Error() string {
	return fmt.Sprintf("exec: %s was terminated by signal %v", operationName(e.Argv), e.Signal)
}

// IsSignaled reports whether err indicates the command was killed by a signal.
// Context cancellation is reported as a *CancelError instead, even though it
// also kills the child, because there the caller already knows why.
func IsSignaled(err error) bool {
	var se *SignalError
	return errors.As(err, &se)
}

// Run starts the command and waits for it to finish, streaming its output to
// the configured writers as it is produced.
//
// If the child exited on its own, Run returns its exit code and a nil error —
// including for non-zero exits, which are command results and not failures of
// this package. A non-nil error means the child never started (*StartError,
// with code ExitStartFailure), was killed by context cancellation
// (*CancelError, code ExitUnknown), was killed by some other signal
// (*SignalError, alongside the 128+N code), or its status could not be
// determined (code ExitUnknown).
//
// On cancellation the child's whole process group is signalled where the
// platform allows it, so that ssh's own children die with it.
func Run(ctx context.Context, c Cmd) (int, error) {
	cmd, cancellationSent, streams, err := c.command(ctx)
	if err != nil {
		return ExitStartFailure, err
	}
	if err := cmd.Start(); err != nil {
		return ExitStartFailure, &StartError{Argv: c.operationArgv(), Err: err}
	}

	waitErr := waitCommand(ctx, cmd, cancellationSent, streams)
	return interpretResult(c, waitErr, cancellationSent.Load(), ctx.Err())
}

// interpretResult distinguishes a cancellation that actually reached the
// child from a context cancelled after the child had already completed. A
// late ctx.Err() alone is not evidence that cancellation caused the result.
func interpretResult(c Cmd, waitErr error, cancellationSent bool, ctxErr error) (int, error) {
	if cancellationSent {
		if ctxErr == nil {
			ctxErr = waitErr
		}
		return ExitUnknown, &CancelError{Argv: c.operationArgv(), Err: ctxErr}
	}
	if waitErr == nil {
		return 0, nil
	}

	if exitErr, ok := errors.AsType[*osexec.ExitError](waitErr); ok {
		code := exitCode(exitErr)
		if sig, ok := signalOf(exitErr); ok {
			return code, &SignalError{Argv: c.operationArgv(), Signal: sig, Code: code}
		}
		return code, nil
	}
	return ExitUnknown, fmt.Errorf("exec: %s: %w", operationName(c.Argv), waitErr)
}

// Result is the outcome of a child observed asynchronously: exactly the
// (code, error) pair Run would have returned for the same process, so both
// paths are classified by one set of rules.
type Result struct {
	Code int
	Err  error
}

// Process is a child started by Start and still running (or already finished)
// while its caller does other work.
//
// Exit returns the channel carrying the child's single Result. The channel is
// buffered and closed after the Result is delivered, so a caller may receive
// from it without blocking to test whether the child has finished, and a
// caller that never receives leaks nothing.
type Process interface {
	Exit() <-chan Result
}

// Start launches the command and returns without waiting for it, so the caller
// can stream its output, write to its stdin, and observe its exit on its own
// schedule. It is the asynchronous counterpart of Run and classifies the child
// identically: the Result carries (code, nil) for a child that exited on its
// own, and a non-nil error for a cancellation, a signal death, or an
// indeterminable status. A child that never started is reported by Start's own
// error return — never as a Result — so a start failure can never be mistaken
// for an exit status.
//
// Unlike Run, ctx bounds the child's whole lifetime rather than one call:
// cancelling it terminates the child (and its process group where the platform
// allows), and the outcome then arrives on Exit as a *CancelError. A caller
// that cancels ctx as soon as Start returns kills the process it just started.
//
// The caller owns c.Stdin, c.Stdout and c.Stderr for the child's lifetime.
// Passing *os.File values avoids output-copy goroutines. On Linux, other
// writers are drained before the Result is delivered, so their output may
// outlive the child's exit while the caller accepts it.
func Start(ctx context.Context, c Cmd) (Process, error) {
	cmd, cancellationSent, streams, err := c.command(ctx)
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, &StartError{Argv: c.operationArgv(), Err: err}
	}

	exit := make(chan Result, 1)
	go c.deliver(ctx, cmd, cancellationSent, streams, exit)
	return &process{exit: exit}, nil
}

// StartDetached is Start for a child that must not outlive this process: it
// starts the child as the leader of a new session (no controlling terminal,
// its own process group) and, on Linux, with SIGTERM as its parent-death
// signal, so the kernel terminates it even when this process dies by SIGKILL
// and no cleanup code runs (spec FR-038, D-021; plan D-004). Every other part
// of Start's contract is unchanged: a start failure is StartDetached's error
// and never a Result, ctx bounds the child's whole lifetime, and cancellation
// signals the child's process group (here, its session's group) with SIGTERM
// and escalates to SIGKILL after the termination grace.
//
// The child gets no terminal: a Stdin that is the caller's terminal is passed
// as a plain descriptor, but the child cannot be in its foreground group.
// Other platforms start the child in a new session without a parent-death
// signal; Linux is the only supported runtime (NFR-005).
func StartDetached(ctx context.Context, c Cmd) (Process, error) {
	started := make(chan error, 1)
	exit := make(chan Result, 1)
	go func() {
		// Linux sends the parent-death signal when the *thread* that forked
		// the child exits, not when the process does (prctl(2),
		// PR_SET_PDEATHSIG). The Go runtime retires idle threads and moves
		// goroutines between them freely, so forking from an unlocked
		// goroutine would let an ordinary runtime thread exit SIGTERM a
		// perfectly healthy child mid-invocation. Locking pins the fork to a
		// thread this goroutine owns, and the goroutine then blocks in
		// deliver until the child is reaped, so the thread provably outlives
		// the child. The lock is deliberately never released: when the
		// goroutine returns the runtime destroys the thread, which is
		// harmless once the child is reaped, and it can never be handed back
		// to the scheduler while a child is bound to it.
		runtime.LockOSThread()
		cmd, cancellationSent, streams, err := c.command(ctx)
		if err != nil {
			started <- err
			return
		}
		setNewSession(cmd)
		if err := cmd.Start(); err != nil {
			started <- &StartError{Argv: c.operationArgv(), Err: err}
			return
		}
		started <- nil
		c.deliver(ctx, cmd, cancellationSent, streams, exit)
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return &process{exit: exit}, nil
}

// deliver waits for a started child and publishes its single Result on exit.
func (c Cmd) deliver(ctx context.Context, cmd *osexec.Cmd, cancellationSent *atomic.Bool, streams []outputStream, exit chan<- Result) {
	waitErr := waitCommand(ctx, cmd, cancellationSent, streams)
	code, err := interpretResult(c, waitErr, cancellationSent.Load(), ctx.Err())
	exit <- Result{Code: code, Err: err}
	close(exit)
}

type process struct{ exit chan Result }

func (p *process) Exit() <-chan Result { return p.exit }

// Output runs the command with its standard output captured and returned as a
// string. It is intended only for small, bounded probes such as `nproc`;
// anything whose output the user should see must go through Run, which streams.
//
// Standard error still streams to c.Stderr (or os.Stderr). The returned string
// is whatever the child wrote before exiting, even when the exit code is
// non-zero or an error is returned.
func Output(ctx context.Context, c Cmd) (string, int, error) {
	var buf strings.Builder
	c.Stdout = &buf
	code, err := Run(ctx, c)
	return buf.String(), code, err
}

// command builds the os/exec command, including the platform-specific process
// group setup and cancellation behaviour.
func (c Cmd) command(ctx context.Context) (*osexec.Cmd, *atomic.Bool, []outputStream, error) {
	cancellationSent := &atomic.Bool{}
	if len(c.Argv) == 0 {
		return nil, cancellationSent, nil, &StartError{Err: errors.New("empty argv")}
	}

	cmd := osexec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...) // #nosec G204 -- callers own argv construction; no shell is involved.
	cmd.Dir = c.Dir
	if c.Env != nil {
		cmd.Env = append(os.Environ(), c.Env...)
	}
	if c.Stdin != nil {
		cmd.Stdin = c.Stdin
	}
	cmd.Stdout = c.Stdout
	if cmd.Stdout == nil {
		cmd.Stdout = os.Stdout
	}
	cmd.Stderr = c.Stderr
	if cmd.Stderr == nil {
		cmd.Stderr = os.Stderr
	}

	// A child reading the caller's foreground terminal must remain in the
	// foreground process group or the kernel stops it with SIGTTIN. Redirected
	// and piped stdin do not have that job-control constraint, so they still get
	// an isolated group and tree-wide cancellation.
	setProcessGroup(cmd, !foregroundTerminal(c.Stdin))
	cmd.Cancel = func() error {
		err := terminate(cmd)
		if err == nil {
			cancellationSent.Store(true)
		}
		return err
	}
	cmd.WaitDelay = terminateGrace
	streams, err := prepareCommand(cmd)
	if err != nil {
		return nil, cancellationSent, nil, &StartError{Argv: c.operationArgv(), Err: err}
	}
	return cmd, cancellationSent, streams, nil
}

type outputStream struct {
	reader io.ReadCloser
	writer io.Writer
}

func (c Cmd) operationArgv() []string {
	if len(c.Argv) == 0 {
		return nil
	}
	return []string{c.Argv[0]}
}

func operationName(argv []string) string {
	if len(argv) == 0 || argv[0] == "" {
		return "command"
	}
	return argv[0]
}
