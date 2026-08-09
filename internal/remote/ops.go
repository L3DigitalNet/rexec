package remote

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/L3DigitalNet/remote-execution/internal/exec"
	"github.com/L3DigitalNet/remote-execution/internal/parallel"
	"github.com/L3DigitalNet/remote-execution/internal/safety"
	"github.com/L3DigitalNet/remote-execution/internal/shell"
)

// ErrCPUDetection reports that remote logical-CPU detection failed. It is
// recoverable: remote execution may continue with automatic parallelism
// disabled for that invocation (spec §11.9.1).
var ErrCPUDetection = errors.New("remote: CPU detection failed")

// Preflight timeout bounds. The preflight exists so that an offline host costs
// only a bounded probe before local fallback (spec §27.4), which means it must
// have its own deadline: ConnectTimeout alone bounds only the TCP/handshake
// phase, not authentication or a hung remote shell.
const (
	preflightGrace      = 5 * time.Second
	preflightMinTimeout = 5 * time.Second
	preflightMaxTimeout = 30 * time.Second
)

// Preflight determines whether the host can accept a noninteractive command,
// by running `true` remotely under a bounded deadline.
//
// Every failure mode — ssh not startable, non-zero exit, authentication prompt
// suppressed by BatchMode, timeout — is reported as one explicit
// RemoteUnavailable error, so callers decide fallback from the classification
// rather than by inspecting generic subprocess errors later (spec §27.4).
func (c *Client) Preflight(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, c.preflightTimeout())
	defer cancel()

	var stderr strings.Builder
	_, code, err := c.runner().Output(ctx, exec.Cmd{
		Argv:   c.SSHArgs("true"),
		Stderr: &stderr,
	})
	if err != nil {
		return &Error{Kind: RemoteUnavailable, Op: "preflight", Host: c.Host, Err: err}
	}
	if code != 0 {
		return &Error{
			Kind: RemoteUnavailable,
			Op:   "preflight",
			Host: c.Host,
			Err:  fmt.Errorf("ssh exited %d%s", code, detail(stderr.String())),
		}
	}
	return nil
}

func (c *Client) preflightTimeout() time.Duration {
	d := time.Duration(c.SSH.ConnectTimeoutSeconds)*time.Second + preflightGrace
	if d < preflightMinTimeout {
		d = preflightMinTimeout
	}
	if d > preflightMaxTimeout {
		d = preflightMaxTimeout
	}
	return d
}

// DetectCPUs reports the number of logical CPUs available to remote processes,
// probing `nproc` first and falling back to `getconf _NPROCESSORS_ONLN`.
//
// The count must come from the remote host: the local CPU count says nothing
// about the remote one (spec §27.7). A returned error wraps ErrCPUDetection and
// is not fatal — the caller continues with automatic parallelism disabled.
func (c *Client) DetectCPUs(ctx context.Context) (int, error) {
	probes := []string{"nproc", "getconf _NPROCESSORS_ONLN"}
	var problems []error
	for _, probe := range probes {
		out, code, err := c.probe(ctx, probe)
		switch {
		case err != nil:
			problems = append(problems, fmt.Errorf("%s: %w", probe, err))
			continue
		case code != 0:
			problems = append(problems, fmt.Errorf("%s: exited %d", probe, code))
			continue
		}
		n, parseErr := parallel.ParseCPUCount(out)
		if parseErr != nil {
			problems = append(problems, fmt.Errorf("%s: %w", probe, parseErr))
			continue
		}
		return n, nil
	}
	return 0, fmt.Errorf("%w on %s: %w", ErrCPUDetection, c.Host, errors.Join(problems...))
}

// EnsureDirs creates the given remote directories (and their parents) if they
// do not exist. Calling it with no directories is a no-op.
func (c *Client) EnsureDirs(ctx context.Context, dirs ...string) error {
	if len(dirs) == 0 {
		return nil
	}
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			return &Error{
				Kind: ClientFailure,
				Op:   "mkdir",
				Host: c.Host,
				Err:  fmt.Errorf("%w: empty remote directory", ErrInvalidCommand),
			}
		}
	}
	cmd := "mkdir -p -- " + shell.QuoteCommand(dirs)
	return c.runControl(ctx, "mkdir", cmd)
}

// RemoveUnderRoot deletes target, which must resolve strictly below root.
//
// Validation happens before any command string is built, so an empty, relative,
// traversing or root-equal identifier can never reach `rm -rf` (spec §24). The
// generated command prints the exact path it removes to the remote stderr
// (spec §17.4).
//
// Containment is lexical (see internal/safety), so the command must not follow
// symlinks out of the validated subtree. Plain `rm -rf -- PATH` satisfies that:
// rm removes a symlink itself and never descends through it.
func (c *Client) RemoveUnderRoot(ctx context.Context, root, target string) error {
	validated, err := safety.ValidateUnderRoot(root, target)
	if err != nil {
		return &Error{Kind: ClientFailure, Op: "remove", Host: c.Host, Err: err}
	}

	slog.Info("removing remote path", "host", c.Host, "path", validated)
	quoted := shell.Quote(validated)
	// The format string carries a literal backslash-n for printf(1) to expand;
	// a real newline here would be embedded in the command string instead.
	cmd := "printf " + shell.Quote(`rexec: removing %s\n`) + " " + quoted + " >&2 && rm -rf -- " + quoted
	return c.runControl(ctx, "remove", cmd)
}

// Run executes r on the remote host, streaming its output, and returns the
// remote command's exit status.
//
// Classification (spec §18.6, §27.12): a local failure to start ssh is a
// ClientFailure; ssh exit 255 or a cancelled connection is TransportAfterStart,
// where the remote command may have started and completion is unknown, so the
// caller must not retry locally; any other status is the remote command's own
// exit and is returned with a nil error, whether zero or not.
func (c *Client) Run(ctx context.Context, r RemoteCommand) (int, error) {
	remoteCmd, err := BuildCommand(r)
	if err != nil {
		return ExitClientFailure, &Error{Kind: ClientFailure, Op: "run", Host: c.Host, Err: err}
	}

	argv := c.SSHArgs(remoteCmd)
	// Diagnostics record what was run, never with what secrets: spec §19.5
	// forbids environment *values* in any rexec log or history record, and
	// cmd/rexec installs a debug-level file handler on every run, so anything
	// logged here is persisted to .rexec/. The assembled command string carries
	// the `NAME='value'` assignment prefix and therefore must not be logged in
	// any form; names alone are permitted and are what a reader actually needs.
	slog.Debug("remote command",
		"host", c.Host,
		"dir", r.Dir,
		"argv", r.Argv,
		"env_names", sortedNames(r.Env))

	code, err := c.runner().Run(ctx, exec.Cmd{
		Argv:   argv,
		Stdin:  r.Stdin,
		Stdout: r.Stdout,
		Stderr: r.Stderr,
	})
	// internal/exec quotes the whole failing argv into its error messages, and
	// the last element of that argv is the env-prefixed command string. The
	// classification switch still reads the raw error (redaction preserves the
	// wrapped chain), but only the redacted form is ever carried outward, where
	// a caller may print or log it.
	err = redactEnvValues(err, r, remoteCmd)
	switch {
	case exec.IsStartFailure(err):
		return ExitClientFailure, &Error{Kind: ClientFailure, Op: "run", Host: c.Host, Err: err}
	case exec.IsSignaled(err):
		// The local ssh process was killed. Its 128+N status describes the local
		// client's death, not the remote program's: a remote signal death would
		// have arrived as an ordinary ssh exit code, already mapped by the remote
		// shell. Returning that status would be indistinguishable from a remote
		// result while the remote process is very likely still running
		// (spec §18.6, AC-13).
		return ExitTransportAfterStart, &Error{Kind: TransportAfterStart, Op: "run", Host: c.Host, Err: err}
	case err != nil:
		// Cancellation and undeterminable wait status both leave the remote
		// side unknown: ssh was already connected, so the remote command may be
		// running or finished.
		return ExitTransportAfterStart, &Error{Kind: TransportAfterStart, Op: "run", Host: c.Host, Err: err}
	case code == sshTransportExit:
		return ExitTransportAfterStart, &Error{
			Kind: TransportAfterStart,
			Op:   "run",
			Host: c.Host,
			Err:  fmt.Errorf("ssh exited %d", sshTransportExit),
		}
	}
	return code, nil
}

// probe runs a small remote command and captures its stdout. Its error return
// follows internal/exec: non-nil only when ssh itself could not run or was
// cancelled.
func (c *Client) probe(ctx context.Context, remoteCmd string) (string, int, error) {
	var stderr strings.Builder
	return c.runner().Output(ctx, exec.Cmd{
		Argv:   c.SSHArgs(remoteCmd),
		Stderr: &stderr,
	})
}

// runControl executes a management command (mkdir, rm) whose output is
// diagnostic rather than user-facing, and classifies its result.
//
// Transport loss here is deliberately *not* TransportAfterStart. Control
// operations run before (or instead of) any user command, so nothing the user
// asked for can have started: spec §27.12 cases 1-2 apply, not §18.6. Reporting
// them as transport-after-start would tell the developer "remote command
// completion is unknown" about a command that never existed, and would forbid
// the local fallback that is legitimate when nothing ran remotely.
func (c *Client) runControl(ctx context.Context, op, remoteCmd string) error {
	var stderr strings.Builder
	_, code, err := c.runner().Output(ctx, exec.Cmd{
		Argv:   c.SSHArgs(remoteCmd),
		Stderr: &stderr,
	})
	switch {
	case exec.IsStartFailure(err):
		return &Error{Kind: ClientFailure, Op: op, Host: c.Host, Err: err}
	case err != nil:
		return &Error{Kind: ControlFailure, Op: op, Host: c.Host, Err: err}
	case code == sshTransportExit:
		return &Error{
			Kind: ControlFailure,
			Op:   op,
			Host: c.Host,
			Err:  fmt.Errorf("ssh exited %d", sshTransportExit),
		}
	case code != 0:
		return &Error{
			Kind: RemoteExit,
			Op:   op,
			Host: c.Host,
			Err:  fmt.Errorf("remote command exited %d%s", code, detail(stderr.String())),
		}
	}
	return nil
}

// detail formats captured stderr for inclusion in an error message, collapsing
// it to a single trimmed clause and dropping it entirely when empty.
func detail(stderr string) string {
	s := strings.TrimSpace(stderr)
	if s == "" {
		return ""
	}
	return ": " + strings.Join(strings.Fields(s), " ")
}
