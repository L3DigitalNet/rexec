package remote

// Multiplexing master (spec FR-038, ERR-014, D-021; plan contract
// mux-master-v1): the one OpenSSH client process a run or sync invocation
// starts with ControlMaster=yes on its private control socket, whose
// authenticated connection every later session of the invocation shares.
//
// Lifecycle for callers (the run and sync lifecycle, and the session
// binding's replacement hook):
//
//	Client.StartMaster -- start → a live child, not yet ready. A returned
//	    error means no master process exists (ERR-014 client failure).
//	Master.WaitReady   -- ready only after `ssh -O check` passes; a master
//	    that exits first is a *MasterExitError carrying its bounded stderr
//	    and is never ready; caller cancellation returns ctx.Err() and leaves
//	    the master running for teardown.
//	Master.Done / Exit -- observe the master's exit at any time.
//	Master.Stop        -- `-O exit`, cancellation with TERM→KILL escalation,
//	    reap; leaves the control directory for a replacement master that
//	    reuses the same ControlPath (plan D-006).
//	Master.Teardown    -- Stop, then unlink the socket and remove the
//	    directory (plan D-008).
//
// Stop and Teardown never return an error: by the time they run the
// invocation's status is decided, so every failure is a diagnostic line the
// caller writes and nothing more (D-008).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/L3DigitalNet/rexec/internal/exec"
)

// masterCheckInterval is the readiness poll period (D-003). `-O check` is a
// local socket round trip, so polling briefly costs one short ssh process per
// tick while authentication proceeds; no overall deadline is added because
// ConnectTimeout and caller cancellation already bound the connect phase.
const masterCheckInterval = 50 * time.Millisecond

// masterStderrMax bounds the retained tail of the master's stderr. The tail,
// not the head, is kept: a master that lived for a while and then failed
// reports the cause last.
const masterStderrMax = 4096

// DetachedRunner is the Runner extension that can start a master: a child in
// a new session bound to this process's lifetime (exec.StartDetached). The
// default Runner implements it. A substituted Runner that does not is refused
// by StartMaster rather than silently starting a real, unbound ssh beside a
// fake.
type DetachedRunner interface {
	StartDetached(ctx context.Context, c exec.Cmd) (exec.Process, error)
}

func (execRunner) StartDetached(ctx context.Context, c exec.Cmd) (exec.Process, error) {
	return exec.StartDetached(ctx, c)
}

// MasterExitError reports a master that exited before it became ready: its
// exec Result and the tail of what it wrote to stderr, which carries
// OpenSSH's own reason (ERR-014).
type MasterExitError struct {
	exec.Result
	Stderr string
}

func (e *MasterExitError) Error() string {
	msg := fmt.Sprintf("ssh multiplexing master exited before it was ready (exit %d)", e.Code)
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	if e.Stderr != "" {
		msg += ": " + e.Stderr
	}
	return msg
}

func (e *MasterExitError) Unwrap() error { return e.Err }

// Master is one running multiplexing master. Its methods are safe for
// concurrent use.
type Master struct {
	host   string
	dir    *ControlDir
	runner Runner
	stderr *tailBuffer

	// cancel is the only way the master's context ends. See StartMaster.
	cancel context.CancelFunc

	done   chan struct{}
	result exec.Result // written once before done is closed

	stopMu  sync.Mutex
	stopped bool
	removed bool
}

// StartMaster starts the invocation's multiplexing master on dir.SocketPath
// with the D-002 argv: the effective schema-1 options, then ControlMaster=yes,
// the ControlPath, ControlPersist=no, -N, and the terminated alias. Its stdin
// is /dev/null (exec's nil Stdin), its stdout is discarded, and the tail of its
// stderr is kept for MasterExitError and Stderr.
//
// The master never takes a caller context. Its context is detached and
// cancelled only by Stop or Teardown (D-004): the invocation's own
// cancellation must first let the lifecycle release the FR-031 span holder and
// run remote group termination over this very master, so a caller-cancelled
// context that killed the master on the spot would cut those final sessions
// off and leave the worker's lock to be reclaimed by timeout instead.
//
// A returned error means no master process exists: a start failure
// (exec.IsStartFailure) or a Runner that cannot start a detached child.
func (c *Client) StartMaster(dir *ControlDir) (*Master, error) {
	if dir == nil || dir.SocketPath == "" {
		return nil, errors.New("start ssh multiplexing master: no control directory")
	}
	starter, ok := c.runner().(DetachedRunner)
	if !ok {
		return nil, errors.New("start ssh multiplexing master: runner cannot start a detached child")
	}
	// The master's stdout carries nothing (-N), but it must not be the
	// caller's terminal; a direct /dev/null descriptor also spares exec an
	// output pipe and copy goroutine for the master's whole life.
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return nil, fmt.Errorf("start ssh multiplexing master: %w", err)
	}

	m := &Master{
		host:   c.Host,
		dir:    dir,
		runner: c.runner(),
		stderr: &tailBuffer{max: masterStderrMax},
		done:   make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	proc, err := starter.StartDetached(ctx, exec.Cmd{
		Argv:   c.masterArgs(dir.SocketPath),
		Stdout: devNull,
		Stderr: m.stderr,
	})
	if err != nil {
		cancel()
		return nil, errors.Join(err, closeDevNull(devNull))
	}
	m.cancel = cancel
	go func() {
		res := <-proc.Exit()
		// The child holds its own duplicate; ours is released once it is
		// reaped. A close failure on /dev/null affects nothing observable.
		if err := closeDevNull(devNull); err != nil && res.Err == nil {
			res.Err = err
		}
		m.result = res
		close(m.done)
	}()
	return m, nil
}

func closeDevNull(f *os.File) error {
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", os.DevNull, err)
	}
	return nil
}

// masterArgs renders the D-002 argv.
//
// The schema-1 options come from schemaArgs (remote.go), the renderer SSHArgs
// also uses, and not from SSHArgs itself: on a bound Client — the one a
// replacement master is started from — SSHArgs carries the FR-040 session
// options, whose ControlMaster=no and ProxyCommand=false would stop the master
// from ever connecting (D-001). TestMuxMasterArgvIsExactlyD002 and
// TestMuxReplacesAnExitedMasterWhileUnsealed pin the result.
func (c *Client) masterArgs(socketPath string) []string {
	return append(c.schemaArgs(),
		"-o", "ControlMaster=yes",
		"-o", "ControlPath="+socketPath,
		"-o", "ControlPersist=no",
		"-N", "--", c.Host)
}

// controlArgs renders `ssh -o ControlPath=P -O op -- ALIAS`. The schema
// options are omitted: a control command talks only to the local socket.
func (m *Master) controlArgs(op string) []string {
	return []string{"ssh", "-o", "ControlPath=" + m.dir.SocketPath, "-O", op, "--", m.host}
}

// Done is closed once the master has exited and been reaped.
func (m *Master) Done() <-chan struct{} { return m.done }

// Exit reports the master's Result once it has exited; exited is false while
// it is still running.
func (m *Master) Exit() (res exec.Result, exited bool) {
	select {
	case <-m.done:
		return m.result, true
	default:
		return exec.Result{}, false
	}
}

// Stderr returns the retained tail of the master's stderr.
func (m *Master) Stderr() string { return m.stderr.String() }

// WaitReady polls `ssh -O check` (D-003) until it exits 0, the master exits,
// or ctx ends. It returns nil only after a passing check; a *MasterExitError
// when the master exited first, however the check fared; ctx.Err() on
// cancellation, without stopping the master; and a start failure of the check
// itself as that error.
func (m *Master) WaitReady(ctx context.Context) error {
	ticker := time.NewTicker(masterCheckInterval)
	defer ticker.Stop()
	for {
		// The exit is consulted before every check, so an exited master is
		// reported as such even if something else were to answer its path.
		if err := m.exitedBeforeReady(); err != nil {
			return err
		}
		code, err := m.runner.Run(ctx, exec.Cmd{Argv: m.controlArgs("check"), Stdout: io.Discard, Stderr: io.Discard})
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case exec.IsStartFailure(err):
			return fmt.Errorf("ssh multiplexing master readiness check: %w", err)
		case err == nil && code == 0:
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-m.done:
		case <-ticker.C:
		}
	}
}

func (m *Master) exitedBeforeReady() error {
	res, exited := m.Exit()
	if !exited {
		return nil
	}
	return &MasterExitError{Result: res, Stderr: strings.TrimSpace(m.Stderr())}
}

// Stop ends the master and reaps it, keeping the control directory: `-O
// exit`, a wait of up to exec.TerminateGrace for the master to leave on its
// own, then cancellation of its context, which signals its session's process
// group with SIGTERM and SIGKILL after the grace, and the reap. A master that
// already exited is only reaped. Every failure is a returned diagnostic line;
// a second call returns nil.
func (m *Master) Stop() []string {
	m.stopMu.Lock()
	defer m.stopMu.Unlock()
	return m.stopLocked()
}

func (m *Master) stopLocked() []string {
	if m.stopped {
		return nil
	}
	m.stopped = true
	var diags []string
	if _, exited := m.Exit(); !exited {
		diags = append(diags, m.requestExit()...)
	}
	// Cancelling a master that already exited is a no-op; otherwise exec
	// escalates TERM → KILL to the whole session and reaps the leader.
	m.cancel()
	<-m.done
	return diags
}

// requestExit asks the master to exit over its control socket and waits up to
// the grace for it to do so. Waiting matters for latency, not correctness:
// cancelling a still-exiting master costs the full TERM grace on Linux, which
// would add that delay to every invocation's teardown.
func (m *Master) requestExit() []string {
	ctx, cancel := context.WithTimeout(context.Background(), exec.TerminateGrace)
	defer cancel()
	stderr := &tailBuffer{max: masterStderrMax}
	code, err := m.runner.Run(ctx, exec.Cmd{Argv: m.controlArgs("exit"), Stdout: io.Discard, Stderr: stderr})
	if err != nil || code != 0 {
		detail := strings.TrimSpace(stderr.String())
		if err != nil {
			detail = strings.TrimSpace(err.Error() + "; " + detail)
		}
		return []string{fmt.Sprintf("ssh multiplexing master: -O exit failed (exit %d): %s", code, detail)}
	}
	timer := time.NewTimer(exec.TerminateGrace)
	defer timer.Stop()
	select {
	case <-m.done:
		return nil
	case <-timer.C:
		return []string{fmt.Sprintf("ssh multiplexing master did not exit within %v of -O exit; terminating it", exec.TerminateGrace)}
	}
}

// Teardown is Stop followed by removal of the control socket and directory
// (D-008), in that order: the socket is unlinked only after the master that
// owns it is reaped, so a live master never loses its rendezvous point.
// A second call returns nil.
func (m *Master) Teardown() []string {
	m.stopMu.Lock()
	defer m.stopMu.Unlock()
	if m.removed {
		return nil
	}
	m.removed = true
	diags := m.stopLocked()
	if err := m.dir.Remove(); err != nil {
		diags = append(diags, "ssh multiplexing master: "+err.Error())
	}
	return diags
}

// tailBuffer is a concurrency-safe writer that keeps only the last max bytes
// written, so a long-lived child's stderr cannot grow without bound.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - b.max; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
