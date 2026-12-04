// This file adds the long-lived counterpart of ops.go's one-shot Run: a worker
// process that outlives the call that started it, streams stdout to the client
// as it arrives, accepts stdin, and is reaped on demand. It exists for
// FR-031's protected span, whose exclusion hold must be held by a worker-side
// process for a whole client operation — across synchronization, execution and
// `--pull` — which no request/response transport can express.
//
// Everything here is built on the Runner seam, not on os/exec, so a session is
// substitutable in tests and is classified by exactly the rules a run is
// (spec §18.6, §27.12; plan D-012).

package remote

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"

	"github.com/L3DigitalNet/rexec/internal/exec"
)

// maxSessionLine bounds one stdout line so a worker that emits an unbounded
// stream cannot grow the client's heap without limit. The holder protocol's
// lines are short; this ceiling exists for the pathological case only.
const maxSessionLine = 1 << 20

// sessionLineBuffer is how many stdout lines are held for a consumer that has
// not read them yet. Beyond it the worker blocks on its own write, which is
// deliberate backpressure rather than silent loss: no line the worker emitted
// is ever dropped on the graceful path (see Close).
const sessionLineBuffer = 64

// SessionResult is a finished session's outcome, classified exactly as
// Client.Run classifies a one-shot remote command: Err is nil and Code is the
// worker process's own status when the process exited on its own, and a
// non-nil Err carries the released remote.Error classification otherwise.
type SessionResult struct {
	Code int
	Err  error
}

// Session is one long-lived worker process reached over the ordinary ssh
// transport.
//
// Lifetime and release: the process's own exit is the only release path. There
// is no trap, no worker-side cleanup step and no client-side compensation, by
// design — spec FR-031 requires that whatever the process holds (its flock on
// the workspace's exclusion object) is released by the kernel when the process
// dies, so a client that crashes, loses its network, or is killed mid-span
// cannot strand a hold on the worker. Any cleanup path this client could run
// instead would be exactly the path a dead client cannot run.
//
// Failure policy: a session that exits, closes its stdout, or never reports
// before the caller's expected line is an acquisition failure for the caller to
// classify; this type never reports such a session as a silent success. A
// process that could not be started is reported by StartSession's error and is
// never observable as an exit status.
//
// Concurrency: one consumer reads Lines (or NextLine) and one writer uses
// WriteLine. Exit, Wait, Close and Cancel are safe from any goroutine and are
// idempotent.
type Session struct {
	host string

	// cancel terminates the worker process by cancelling the context the Runner
	// started it with; it is the only kill path.
	cancel context.CancelFunc

	stdinWrite  *os.File
	stdinRead   *os.File
	stdoutRead  *os.File
	stdoutWrite *os.File

	lines chan string

	// drained publishes drainErr and closes after EOF or a read failure. The
	// reap waits for it so graceful exits retain the worker's final lines.
	drained  chan struct{}
	drainErr error

	// discard is closed by Cancel and releases the stdout drain from a consumer
	// that has stopped reading, so an abandoned session can still be reaped.
	// Close never closes it: the graceful path preserves every line.
	discard   chan struct{}
	closeOnce sync.Once
	stdinOnce sync.Once

	// finished is closed after result is set. Receiving from it is the reap;
	// testing it with a default case is the non-blocking observation FR-031
	// requires immediately before a client answers a proven-hold report.
	finished chan struct{}
	result   SessionResult
}

// StartSession starts r on the configured host as a long-lived worker process
// and returns once the process is running — not once it has produced output.
//
// The ssh argv is the one Run uses, unchanged: no pty is requested, because a
// pty would give the worker a controlling terminal whose line discipline could
// rewrite the protocol bytes and whose session semantics would change what the
// worker's death releases. On a bound Client that includes Run's FR-040
// session options and its pre-session master replacement (MuxBinding); a
// replacement waits under ctx.
//
// ctx bounds the whole session rather than this call. Cancelling it kills the
// worker; the caller must therefore keep it alive for the span and cancel it
// (or call Cancel) to abandon the session.
//
// The returned error is nil only when the process started. A start failure is
// classified as a client failure exactly as Run classifies it, so a caller can
// never read it as a worker-side result.
func (c *Client) StartSession(ctx context.Context, r Command) (*Session, error) {
	remoteCmd, err := BuildCommand(r)
	if err != nil {
		return nil, &Error{Kind: ClientFailure, Op: "session", Host: c.Host, Err: err}
	}

	// Same disclosure rule as Run: the assembled command string carries the
	// `NAME='value'` environment prefix and is never logged, while argv elements
	// and environment names are (spec §19.5).
	slog.Debug("remote session",
		"host", c.Host,
		"dir", r.Dir,
		"argv", r.Argv,
		"env_names", sortedNames(r.Env))

	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		return nil, &Error{Kind: ClientFailure, Op: "session", Host: c.Host, Err: err}
	}
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		_ = stdinRead.Close()
		_ = stdinWrite.Close()
		return nil, &Error{Kind: ClientFailure, Op: "session", Host: c.Host, Err: err}
	}

	// Real *os.File streams keep os/exec from interposing copy goroutines that
	// Wait would have to join; the child's fds are dups, so the parent's own
	// copies are what the two close steps below release.
	sessionCtx, cancel := context.WithCancel(ctx)
	proc, err := c.runner().Start(sessionCtx, exec.Cmd{
		Argv:   c.sessionArgv(sessionCtx, remoteCmd),
		Stdin:  stdinRead,
		Stdout: stdoutWrite,
		Stderr: r.Stderr,
	})
	if err != nil {
		cancel()
		for _, f := range []*os.File{stdinRead, stdinWrite, stdoutRead, stdoutWrite} {
			_ = f.Close()
		}
		_, classified := c.classifyUserProcess("session", exec.ExitStartFailure, redactEnvValues(err, r, remoteCmd))
		return nil, classified
	}

	s := &Session{
		host:        c.Host,
		cancel:      cancel,
		stdinWrite:  stdinWrite,
		stdinRead:   stdinRead,
		stdoutRead:  stdoutRead,
		stdoutWrite: stdoutWrite,
		lines:       make(chan string, sessionLineBuffer),
		drained:     make(chan struct{}),
		discard:     make(chan struct{}),
		finished:    make(chan struct{}),
	}
	go s.drain()
	go s.reap(c, proc)
	return s, nil
}

// drain reads the worker's stdout to EOF or aborts on a protocol read error.
// EOF arrives only after both the
// worker's fd and this process's stdoutWrite copy are closed — reap closes the
// latter after the exit, which is what makes the drain complete rather than
// hang on a still-open pipe.
func (s *Session) drain() {
	sc := bufio.NewScanner(s.stdoutRead)
	sc.Buffer(make([]byte, 0, 64*1024), maxSessionLine)
	for sc.Scan() {
		select {
		case s.lines <- sc.Text():
		case <-s.discard:
			// Cancelled: keep reading so the worker's writes never block its
			// death, but stop delivering to a consumer that has gone away.
		}
	}
	if err := sc.Err(); err != nil {
		// A stopped reader can strand a writer on the pipe. Abort the
		// transport and retain the protocol failure across cancellation.
		s.drainErr = fmt.Errorf("session stdout: %w", err)
		s.cancel()
		if closeErr := s.stdoutRead.Close(); closeErr != nil {
			s.drainErr = fmt.Errorf("%w (closing stdout: %w)", s.drainErr, closeErr)
		}
	}
	close(s.drained)
}

// reap waits for the worker's exit, completes the stdout drain, and only then
// publishes the result.
//
// The order is load-bearing: publishing the exit first would let a client
// observe "holder gone" while the holder's final line — the one carrying why it
// died — was still in the pipe, and FR-031 decides fail-closed versus
// pass-through from what the client had observed.
func (s *Session) reap(c *Client, proc exec.Process) {
	res := <-proc.Exit()

	// The last write end of the stdout pipe; until it is closed the drain
	// cannot see EOF even though the worker is gone.
	_ = s.stdoutWrite.Close()
	<-s.drained
	close(s.lines)

	_ = s.stdoutRead.Close()
	_ = s.stdinRead.Close()
	_ = s.closeStdin()

	code, err := c.classifyUserProcess("session", res.Code, res.Err)
	if s.drainErr != nil {
		code = exec.ExitUnknown
		err = &Error{Kind: TransportAfterStart, Op: "session", Host: s.host, Err: s.drainErr}
	}
	s.result = SessionResult{Code: code, Err: err}
	close(s.finished)
}

// Lines delivers the worker's stdout one line at a time as it arrives, and is
// closed once the worker has exited and everything it wrote has been delivered.
// A closed channel is therefore a definitive end of output, never a pause.
func (s *Session) Lines() <-chan string { return s.lines }

// NextLine returns the worker's next stdout line, bounded by ctx.
//
// It returns io.EOF once the worker has exited and its output is exhausted, and
// ctx's error if the deadline passes first. Both are failures for a caller
// waiting on an expected protocol line: a session that never reports is an
// acquisition failure, never a silent success (spec FR-031, ERR-012).
func (s *Session) NextLine(ctx context.Context) (string, error) {
	select {
	case line, ok := <-s.lines:
		if !ok {
			return "", io.EOF
		}
		return line, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// WriteLine sends one newline-terminated line to the worker's stdin.
//
// A write to a worker that has already died fails here, but the authoritative
// outcome is always the session's exit result: callers report the failure of
// the span from Exit or Wait, not from this error.
func (s *Session) WriteLine(line string) error {
	if _, err := io.WriteString(s.stdinWrite, line+"\n"); err != nil {
		return fmt.Errorf("remote: session stdin on %s: %w", s.host, err)
	}
	return nil
}

// CloseStdin closes the worker's standard input without waiting for it to
// exit. A worker that reads its stdin to EOF treats this as its shutdown
// signal; nothing else about the session changes.
func (s *Session) CloseStdin() error { return s.closeStdin() }

func (s *Session) closeStdin() error {
	var err error
	s.stdinOnce.Do(func() { err = s.stdinWrite.Close() })
	return err
}

// Exit reports the session's final outcome if it is already available, and
// never blocks.
//
// This is the liveness check FR-031 requires immediately before a client
// answers the command wrapper's proven-hold report: it drains an outcome that
// has already been delivered rather than polling the worker, so a client that
// calls it cannot be delayed by a healthy session and cannot answer "hold
// proven" for a holder whose death it could already have seen.
func (s *Session) Exit() (SessionResult, bool) {
	select {
	case <-s.finished:
		return s.result, true
	default:
		return SessionResult{}, false
	}
}

// Wait blocks until the worker has exited and its output has been fully
// delivered, and returns the classified outcome. It is the reap.
func (s *Session) Wait() SessionResult {
	<-s.finished
	return s.result
}

// Close releases the session the way FR-031 intends: it closes the worker's
// stdin and reaps the process, with no cleanup command and no trap. Every line
// the worker wrote is delivered before it returns, so a caller that stops
// reading Lines while calling Close deadlocks by construction — use Cancel to
// abandon a session whose remaining output does not matter.
func (s *Session) Close() SessionResult {
	_ = s.closeStdin()
	return s.Wait()
}

// Cancel kills the worker and reaps it, abandoning any stdout still in flight.
//
// It is the abandonment path: the process dies, the kernel releases whatever it
// held, and the drain is released from a consumer that has stopped reading.
// The returned result carries the released cancellation classification, so a
// cancelled session is never mistaken for a worker that chose to exit.
func (s *Session) Cancel() SessionResult {
	s.closeOnce.Do(func() { close(s.discard) })
	s.cancel()
	_ = s.closeStdin()
	return s.Wait()
}
