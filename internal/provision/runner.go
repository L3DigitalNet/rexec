package provision

import (
	"context"
	"io"
	"os"

	"github.com/L3DigitalNet/remote-execution/internal/exec"
	"github.com/L3DigitalNet/remote-execution/internal/shell"
)

// Command is a single remote command expressed as structured argv.
//
// Argv is never a shell fragment: the provider builds it word by word and the
// runner is responsible for encoding it for the remote shell. That split is
// what keeps SSH argv construction (and therefore internal/remote) out of this
// package while leaving the privileged command shapes fully testable.
type Command struct {
	// Argv is the program and its arguments, already validated by the
	// provider.
	Argv []string

	// Interactive requests that the caller's stdin be wired to the remote
	// command so sudo can prompt for a password. Only Apply sets it.
	Interactive bool

	// Privileged marks a command that changes shared worker state, which is
	// exactly the set that must run under the worker-wide mutation lock
	// (SPEC-8T82 FR-006). It is set by the provider, never by configuration,
	// and a decorating Runner uses it to decide what to serialize.
	//
	// Read-only probes deliberately leave it false: a dpkg query or tool probe
	// that waited for the mutation lock would make `doctor` and `setup --check`
	// queue behind an unrelated cold install, which NFR-003 forbids.
	Privileged bool

	// Stdout and Stderr receive the command's output. Nil means the runner's
	// default (the rexec process's own streams).
	Stdout, Stderr io.Writer
}

// Runner executes one command on the remote host and reports its exit status.
//
// The contract mirrors internal/exec: a non-nil error means the command could
// not be run at all (transport failure), while a command that ran and exited
// non-zero returns its code with a nil error. Providers depend on that
// distinction — a non-zero `rpm -q` is an observation, a broken SSH connection
// is a failure.
type Runner interface {
	Run(ctx context.Context, cmd Command) (int, error)
}

// RunnerFunc adapts a function to the Runner interface, which is what test
// doubles and simple wiring use.
type RunnerFunc func(ctx context.Context, cmd Command) (int, error)

// Run implements Runner.
func (f RunnerFunc) Run(ctx context.Context, cmd Command) (int, error) { return f(ctx, cmd) }

// SSHRunner runs provisioning commands over an SSH invocation supplied by the
// caller.
//
// Base is the complete local argv up to but excluding the remote command (for
// example `ssh -o BatchMode=yes worker`); this package deliberately does not
// know how that argv is assembled, so SSH option policy stays owned by
// internal/remote and configuration.
type SSHRunner struct {
	// Base is the local ssh argv the remote command string is appended to. It
	// must be non-empty.
	Base []string

	// Stdin is the reader wired to interactive commands. Nil means os.Stdin,
	// which is what an interactive `rexec setup` needs for the sudo prompt.
	Stdin io.Reader
}

// NewSSHRunner returns a Runner that appends the encoded remote command to
// base. The returned runner passes os.Stdin to interactive commands.
func NewSSHRunner(base []string) *SSHRunner {
	return &SSHRunner{Base: append([]string(nil), base...)}
}

// Run implements Runner by encoding cmd.Argv as a single POSIX shell word list
// (every element quoted) and appending it to the SSH base argv.
func (r *SSHRunner) Run(ctx context.Context, cmd Command) (int, error) {
	argv := make([]string, 0, len(r.Base)+1)
	argv = append(argv, r.Base...)
	argv = append(argv, shell.QuoteCommand(cmd.Argv))

	c := exec.Cmd{
		Argv:   argv,
		Stdout: cmd.Stdout,
		Stderr: cmd.Stderr,
	}
	if cmd.Interactive {
		// Only interactive commands get stdin. Leaving it nil elsewhere means a
		// probe can never consume the terminal input of the surrounding rexec
		// run, and it keeps non-interactive children in their own process group
		// (see internal/exec).
		c.Stdin = r.Stdin
		if c.Stdin == nil {
			c.Stdin = os.Stdin
		}
	}
	return exec.Run(ctx, c)
}
