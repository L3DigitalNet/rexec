// Package remote is rexec's SSH transport: it turns a local intent (run this
// argv, in this remote directory, with this environment) into an OpenSSH
// invocation, and turns the result back into a classified outcome.
//
// The package deliberately shells out to the system ssh client rather than
// embedding an SSH implementation, so ~/.ssh/config stays authoritative for
// keys, ProxyJump, host-key policy and every other way of reaching the host
// (spec §27.4). Nothing here parses ~/.ssh/config; the host is always the
// configured alias.
//
// Connection sharing is the one exception, and only for run and sync (spec
// FR-038 to FR-040, IR-004). Those invocations bind their Client to a
// multiplexing master of their own (MuxBinding), and every session they start
// — each direct ssh process and rsync's remote shell — carries rexec's
// ControlMaster=no, ControlPath and ControlPersist=no plus a fallback guard
// before the alias, where they override the user's connection-sharing
// settings for rexec's processes and change nothing about the user's other
// ssh use. Every other operation uses an unbound Client and leaves
// connection sharing to ~/.ssh/config as before.
//
// The invariant this package exists to protect is the distinction between a
// transport failure and a remote command result (spec §18.6, §27.12). The
// OpenSSH client reports its own failures as exit status 255 and otherwise
// passes the remote program's exit status through unchanged, so 255 is the only
// signal available; any other status is the remote command's own. Misreading
// one for the other would either hide a real failure or invite a duplicate
// execution of a command that may already have had side effects.
//
// Remote paths are POSIX paths and use "path", never "path/filepath"
// (spec §27.11). Every value interpolated into a remote command string passes
// through internal/shell first (spec §11.4, §24).
package remote

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/exec"
)

// sshTransportExit is the exit status the OpenSSH client uses to report its own
// errors (connection refused, authentication failure, connection loss). It is
// the sole boundary between transport failure and remote command result.
//
// A remote program that itself exits 255 is therefore indistinguishable from a
// transport failure. That ambiguity is inherent to the ssh protocol and is
// resolved conservatively: the run is reported as transport failure with an
// unknown completion state, never as a success.
const sshTransportExit = 255

// Runner executes a local child process. It exists so tests can substitute
// canned ssh behaviour; production code uses the internal/exec implementation.
//
// Implementations must preserve internal/exec's contract: a process that ran to
// completion yields (code, nil) even for a non-zero code, and a non-nil error
// means the process never started or was cancelled. Classification in this
// package depends on it.
//
// Start is the asynchronous member and carries the same obligations plus three
// of its own, because its process outlives the call (spec FR-031, Protected
// span; plan D-012). A child that never started is reported by Start's error
// return and never as a Result, so a start failure can never surface as an exit
// status. The Result delivered on Process.Exit uses Run's classification
// unchanged, so a cancellation and an ssh exit 255 mean for a session exactly
// what they mean for a run. And ctx bounds the child's whole lifetime rather
// than one call: an implementation must terminate the child when ctx is
// cancelled and must deliver the outcome exactly once, so a caller can reap it.
//
// The asynchronous primitive lives on this interface rather than beside its one
// caller precisely so it stays substitutable: a holder started outside the seam
// could not be killed deterministically by a test, and its start failures,
// cancellations and exit-255 transport errors would be classified by a second
// code path no test covers.
type Runner interface {
	Run(ctx context.Context, c exec.Cmd) (int, error)
	Output(ctx context.Context, c exec.Cmd) (string, int, error)
	Start(ctx context.Context, c exec.Cmd) (exec.Process, error)
}

// execRunner is the default Runner, backed by internal/exec.
type execRunner struct{}

func (execRunner) Run(ctx context.Context, c exec.Cmd) (int, error) {
	return exec.Run(ctx, c)
}

func (execRunner) Output(ctx context.Context, c exec.Cmd) (string, int, error) {
	return exec.Output(ctx, c)
}

func (execRunner) Start(ctx context.Context, c exec.Cmd) (exec.Process, error) {
	return exec.Start(ctx, c)
}

// Client runs commands on the configured remote host over the system ssh
// client.
type Client struct {
	// Host is the SSH alias to connect to, exactly as configured. It is passed
	// to ssh verbatim; user, hostname and port resolution belong to
	// ~/.ssh/config.
	Host string

	// SSH holds the OpenSSH client options applied to every invocation.
	SSH config.SSHConfig

	// Runner executes the local ssh process. A nil Runner uses internal/exec.
	Runner Runner

	// Mux, when set, routes every session through an invocation's
	// multiplexing master (spec FR-040; plan D-005). Only run and sync set it;
	// nil keeps every argv exactly as it was before multiplexing existed, so
	// no other operation can change by accident.
	Mux *MuxBinding
}

// New builds a Client from merged configuration.
func New(cfg config.Config) *Client {
	return &Client{Host: cfg.Host, SSH: cfg.SSH}
}

func (c *Client) runner() Runner {
	if c.Runner != nil {
		return c.Runner
	}
	return execRunner{}
}

// SSHArgs returns the full local argv for running remoteCommand on the
// configured host. The explicit option terminator is a security boundary: the
// host can come from repository configuration, so even a malformed alias that
// starts with "-" must remain an operand rather than becoming an ssh option.
//
// A bound Client (Mux set) adds the FR-040 session options after the schema
// options and before the terminator; see MuxBinding. Callers derive rsync's
// remote shell and the provisioning base from this argv by dropping its tail
// (cmd/rexec remoteShell, sshBase, provisionBase), so those inherit the
// binding with no change of their own, and must keep treating "--", the
// alias and the command as exactly the last three elements.
func (c *Client) SSHArgs(remoteCommand string) []string {
	args := c.schemaArgs()
	if c.Mux != nil {
		args = append(args, c.Mux.sessionOptions()...)
	}
	return append(args, "--", c.Host, remoteCommand)
}

// schemaArgs is "ssh" followed by the effective schema-1 options (IR-004) and
// nothing else: the shared prefix of every argv this package builds. The
// master (mux.go masterArgs) is built from it rather than from SSHArgs, which
// is what keeps the FR-040 guard off the master even when a bound Client
// starts a replacement.
//
// Options with a non-positive configured value are omitted rather than sent as
// zero, because ConnectTimeout=0 and ServerAliveInterval=0 mean "disabled" to
// OpenSSH — the opposite of the bounded behaviour rexec wants (spec §15).
func (c *Client) schemaArgs() []string {
	args := make([]string, 0, 20)
	args = append(args, "ssh")
	if c.SSH.BatchMode {
		args = append(args, "-o", "BatchMode=yes")
	}
	if c.SSH.ConnectTimeoutSeconds > 0 {
		args = append(args, "-o", "ConnectTimeout="+strconv.Itoa(c.SSH.ConnectTimeoutSeconds))
	}
	if c.SSH.ServerAliveIntervalSeconds > 0 {
		args = append(args, "-o", "ServerAliveInterval="+strconv.Itoa(c.SSH.ServerAliveIntervalSeconds))
	}
	if c.SSH.ServerAliveCountMax > 0 {
		args = append(args, "-o", "ServerAliveCountMax="+strconv.Itoa(c.SSH.ServerAliveCountMax))
	}
	return args
}

// sessionArgv is the one pre-session choke point (plan D-006): every session
// start — Run, Preflight's Output, RunControl and with it RunProtocol and every
// control operation, and StartSession — builds its argv here, so the
// replacement hook cannot be bypassed by a new call site that forgets it.
// TerminateGroup deliberately does not come through here (D-007).
func (c *Client) sessionArgv(ctx context.Context, remoteCommand string) []string {
	if c.Mux != nil {
		c.Mux.beforeSession(ctx, c)
	}
	return c.SSHArgs(remoteCommand)
}

// standaloneArgs is the D-007 argv for the one direct connection FR-040
// permits after the master is gone: ControlPath=none keeps it off any user
// master, and it carries no guard, because the guard exists to make exactly
// this kind of direct connection fail.
func (c *Client) standaloneArgs(remoteCommand string) []string {
	return append(c.schemaArgs(),
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"--", c.Host, remoteCommand)
}

// MuxBinding binds a Client's sessions to one invocation's multiplexing master
// (plan contract mux-session-argv-v1; spec FR-040, IR-004, D-022).
//
// Every session of a bound Client carries, after the schema options and
// before "--" and the alias:
//
//	-o ControlMaster=no -o ControlPath=P -o ControlPersist=no -o ProxyCommand=false
//
// Command-line options are OpenSSH's first-obtained values, so they beat any
// connection-sharing setting in the user's configuration: the session never
// becomes or attaches to a user master, and never backgrounds one. The last
// option is the D-001 fallback guard. OpenSSH silently connects directly when
// the control socket is absent or not listening; it consults ProxyCommand only
// on that fallback, so the guard turns every would-be direct connection into
// an immediate ssh exit 255, which the existing per-phase rules classify as
// transport loss. It also overrides a user ProxyJump for the guarded session
// only; the master, which is the one process that actually connects, keeps the
// user's proxy settings and never carries the guard.
//
// Lifecycle for the caller (the run and sync lifecycle, task T5): create the
// ControlDir, StartMaster and WaitReady (ERR-014 classification is the
// caller's), then NewMuxBinding and set Client.Mux. Seal immediately after the
// FR-031 span is acquired. Teardown after the last session, including span
// release and group termination, has ended. TakeDiagnostics returns the
// replacement and standalone-termination lines ERR-014 asks diagnostics to
// record.
//
// Replacement (D-006, EC-037): until Seal, a session that finds the master
// already exited first replaces it — reap the old one, unlink its dead socket
// inside the verified directory, start a new master on the same ControlPath
// and wait for it to be ready under the session's own context — so the
// ControlPath, and therefore an rsync --rsh computed from SSHArgs earlier,
// stays valid. A replacement that fails is recorded as a diagnostic and the
// session still runs, guarded: it exits 255 against the missing master and is
// classified as that session's own connection failure, which is what FR-040
// requires and why no separate error path exists here. After Seal nothing is
// ever replaced (EC-038): the span holder rode the lost master, and its loss
// already fails the invocation closed under ERR-012 and ERR-013.
//
// A MuxBinding is safe for concurrent use. A replacement holds the binding's
// lock for its readiness wait, so concurrent session starts wait for one
// replacement instead of each starting their own.
type MuxBinding struct {
	dir *ControlDir

	mu     sync.Mutex
	master *Master
	sealed bool
	diags  []string
}

// NewMuxBinding binds sessions to master, which must have been started on dir.
func NewMuxBinding(dir *ControlDir, master *Master) *MuxBinding {
	return &MuxBinding{dir: dir, master: master}
}

// Seal ends replacement for good. The lifecycle calls it immediately after the
// FR-031 span is acquired.
func (b *MuxBinding) Seal() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sealed = true
}

// Master returns the current master: the one passed to NewMuxBinding, or its
// latest replacement.
func (b *MuxBinding) Master() *Master {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.master
}

// ControlPath returns the socket path every session and master of this
// binding uses; it never changes, replacement included.
func (b *MuxBinding) ControlPath() string { return b.dir.SocketPath }

// TakeDiagnostics returns the diagnostic lines recorded since the last call —
// master exits observed, replacements and their outcome, standalone group
// termination — and clears them.
func (b *MuxBinding) TakeDiagnostics() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	diags := b.diags
	b.diags = nil
	return diags
}

// Teardown tears down the current master and removes the control directory
// (Master.Teardown). Earlier masters were already reaped by their
// replacement.
func (b *MuxBinding) Teardown() []string {
	return b.Master().Teardown()
}

func (b *MuxBinding) note(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.diags = append(b.diags, fmt.Sprintf(format, args...))
}

// sessionOptions renders the FR-040 options in the order the type comment
// documents. SSHArgs places them before "--".
func (b *MuxBinding) sessionOptions() []string {
	return []string{
		"-o", "ControlMaster=no",
		"-o", "ControlPath=" + b.dir.SocketPath,
		"-o", "ControlPersist=no",
		"-o", "ProxyCommand=false",
	}
}

// masterLive reports whether the current master has not been observed to
// exit.
func (b *MuxBinding) masterLive() bool {
	_, exited := b.Master().Exit()
	return !exited
}

// beforeSession is the replacement hook. It is attempted at most once per
// session start; a failure leaves the exited (or never-ready) master in place
// so the next unsealed session tries again.
func (b *MuxBinding) beforeSession(ctx context.Context, c *Client) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sealed {
		return
	}
	res, exited := b.master.Exit()
	if !exited {
		return
	}
	cause := fmt.Sprintf("exit %d", res.Code)
	if res.Err != nil {
		cause += ": " + res.Err.Error()
	}
	if tail := strings.TrimSpace(b.master.Stderr()); tail != "" {
		cause += ": " + tail
	}
	b.diags = append(b.diags, fmt.Sprintf(
		"ssh multiplexing master exited before the protected span (%s); starting a replacement on %s",
		cause, b.dir.SocketPath))
	// Stop on an exited master only reaps it; its lines are still reported.
	b.diags = append(b.diags, b.master.Stop()...)
	// The dead master is reaped, so nothing owns the socket any more. OpenSSH
	// refuses to bind a ControlPath that exists, so without the unlink every
	// replacement would fail at bind.
	if err := unlinkDeadSocket(b.dir); err != nil {
		b.diags = append(b.diags, "ssh multiplexing master replacement failed: "+err.Error())
		return
	}
	m, err := c.StartMaster(b.dir)
	if err != nil {
		b.diags = append(b.diags, "ssh multiplexing master replacement failed: "+err.Error())
		return
	}
	// Bound from here on even if it never becomes ready: a cancelled wait
	// leaves a live master that Teardown must still reap, and an exited one
	// is retried by the next unsealed session.
	b.master = m
	if err := m.WaitReady(ctx); err != nil {
		b.diags = append(b.diags, "ssh multiplexing master replacement failed: "+err.Error())
		return
	}
	b.diags = append(b.diags, "ssh multiplexing master replacement ready on "+b.dir.SocketPath)
}

// unlinkDeadSocket removes the control socket "s" from d after its master was
// reaped, leaving the directory itself in place for a replacement master on
// the same ControlPath (D-006).
//
// SCOPE: only an entry named exactly "s" that is a socket is unlinked, and
// only from a directory that still passes the ControlDir ownership and mode
// rules, checked and acted on through one O_NOFOLLOW descriptor as
// ControlDir.Remove does (muxdir.go removeSocketDir) — a directory swapped for
// a symlink, or an "s" replaced by anything but a socket, is refused, never
// followed or deleted. OpenSSH's temporary bind names are left for Remove:
// they carry a random suffix and never block a new bind. An absent socket is
// not an error; OpenSSH may have unlinked it on its way out.
func unlinkDeadSocket(d *ControlDir) error {
	fd, err := unix.Open(d.Path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%w: open %s: %w", ErrControlDirUnverified, d.Path, err)
	}
	defer func() { _ = unix.Close(fd) }()

	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("%w: fstat %s: %w", ErrControlDirUnverified, d.Path, err)
	}
	// uint32 conversion: Stat_t.Mode is uint32 on Linux but uint16 on Darwin.
	if int64(st.Uid) != int64(d.uid) || uint32(st.Mode)&0o7777 != 0o700 {
		return fmt.Errorf("%w: %s changed owner or mode", ErrControlDirUnverified, d.Path)
	}
	var child unix.Stat_t
	if err := unix.Fstatat(fd, controlSocket, &child, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return fmt.Errorf("stat control socket %s: %w", d.SocketPath, err)
	}
	if uint32(child.Mode)&unix.S_IFMT != unix.S_IFSOCK {
		return fmt.Errorf("%w: %s is not a socket", ErrControlDirUnverified, d.SocketPath)
	}
	if err := unix.Unlinkat(fd, controlSocket, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("unlink dead control socket %s: %w", d.SocketPath, err)
	}
	return nil
}
