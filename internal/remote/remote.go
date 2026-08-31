// Package remote is rexec's SSH transport: it turns a local intent (run this
// argv, in this remote directory, with this environment) into an OpenSSH
// invocation, and turns the result back into a classified outcome.
//
// The package deliberately shells out to the system ssh client rather than
// embedding an SSH implementation, so ~/.ssh/config stays authoritative for
// keys, ProxyJump, host-key policy and multiplexing (spec §27.4). Nothing here
// parses ~/.ssh/config; the host is always the configured alias.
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
	"strconv"

	"github.com/L3DigitalNet/remote-execution/internal/config"
	"github.com/L3DigitalNet/remote-execution/internal/exec"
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
// Options with a non-positive configured value are omitted rather than sent as
// zero, because ConnectTimeout=0 and ServerAliveInterval=0 mean "disabled" to
// OpenSSH — the opposite of the bounded behaviour rexec wants (spec §15).
func (c *Client) SSHArgs(remoteCommand string) []string {
	args := make([]string, 0, 10)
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
	return append(args, "--", c.Host, remoteCommand)
}
