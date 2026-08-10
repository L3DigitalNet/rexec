package remote

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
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
	return min(max(d, preflightMinTimeout), preflightMaxTimeout)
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
// The local validation is only the first boundary: an intermediate component
// can be a remote symlink. The remote command therefore resolves both paths,
// rechecks strict containment, and removes the resolved target. Passing the
// original lexical path to rm would let an ancestor symlink escape the root.
func (c *Client) RemoveUnderRoot(ctx context.Context, root, target string) error {
	validated, err := safety.ValidateUnderRoot(root, target)
	if err != nil {
		return &Error{Kind: ClientFailure, Op: "remove", Host: c.Host, Err: err}
	}
	if strings.ContainsAny(root, "\r\n") || strings.ContainsAny(validated, "\r\n") {
		return &Error{
			Kind: ClientFailure,
			Op:   "remove",
			Host: c.Host,
			Err:  errors.New("remote removal paths must not contain newlines"),
		}
	}

	slog.Info("removing remote path", "host", c.Host, "path", validated)
	cmd := shell.QuoteCommand([]string{"sh", "-c", removeUnderRootScript, "rexec-remove", root, validated})
	return c.runControl(ctx, "remove", cmd)
}

// removeUnderRootScript runs on the remote host. A root that never existed is
// already clean, while a dangling root symlink is deliberately not treated as
// absent. realpath -m then supports a missing target below an existing root.
const removeUnderRootScript = `if [ ! -e "$1" ] && [ ! -L "$1" ]; then exit 0; fi
root=$(realpath -e -- "$1") || exit 1
target=$(realpath -m -- "$2") || exit 1
case "$target" in
  "$root"/*) ;;
  *) printf 'rexec: refusing path outside %s: %s\n' "$root" "$target" >&2; exit 1 ;;
esac
printf 'rexec: removing %s\n' "$target" >&2
rm -rf -- "$target"`

// ResolveUnderRoot returns target's canonical remote path after verifying that
// both it and root exist and that the resolved target is strictly below the
// resolved root. It is the remote-filesystem boundary used before an operation
// such as artifact transfer that could otherwise follow a symlink outside the
// workspace.
func (c *Client) ResolveUnderRoot(ctx context.Context, root, target string) (string, error) {
	validated, err := safety.ValidateUnderRoot(root, target)
	if err != nil {
		return "", &Error{Kind: ClientFailure, Op: "resolve", Host: c.Host, Err: err}
	}
	if strings.ContainsAny(root, "\r\n") || strings.ContainsAny(validated, "\r\n") {
		return "", &Error{
			Kind: ClientFailure,
			Op:   "resolve",
			Host: c.Host,
			Err:  errors.New("remote resolution paths must not contain newlines"),
		}
	}

	var stdout, stderr strings.Builder
	code, err := c.RunControl(ctx, "resolve", Command{
		Argv:   []string{"sh", "-c", resolveUnderRootScript, "rexec-resolve", root, validated},
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", &Error{
			Kind: RemoteExit,
			Op:   "resolve",
			Host: c.Host,
			Err:  fmt.Errorf("remote command exited %d%s", code, detail(stderr.String())),
		}
	}

	resolved := strings.TrimSuffix(stdout.String(), "\n")
	if resolved == "" || strings.ContainsAny(resolved, "\r\n") {
		return "", &Error{
			Kind: ControlFailure,
			Op:   "resolve",
			Host: c.Host,
			Err:  errors.New("remote resolver returned an invalid path"),
		}
	}
	return resolved, nil
}

const resolveUnderRootScript = `root=$(realpath -e -- "$1") || exit 1
target=$(realpath -e -- "$2") || exit 1
case "$target" in
  "$root"/*) printf '%s\n' "$target" ;;
  *) printf 'rexec: refusing path outside %s: %s\n' "$root" "$target" >&2; exit 1 ;;
esac`

// Termination bounds for TerminateGroup. The grace is what the remote script
// spends between TERM and KILL; the timeout additionally covers connecting to a
// host that has just dropped a connection, which is the only situation this call
// is ever made in.
const (
	terminateGroupGrace   = 5
	terminateGroupTimeout = 20 * time.Second
)

// TerminateGroup signals the remote process group pgid, escalating from TERM to
// KILL, over a connection of its own.
//
// It exists because a command started over ssh without a PTY is not signalled
// when the channel closes: sshd notifies only the session shell, and a command
// that never reads stdin or writes stdout — `sleep 300`, a compiler — never
// notices the closed pipes either. Observed live on the worker (2026-08-10): a
// cancelled `rexec -- sleep 300` left the remote sleep orphaned to PPID 1. The
// client therefore has to reconnect and kill the group explicitly.
//
// The context is deliberately detached from the caller's: every call site is a
// cancellation or transport-loss path, so inheriting the cancelled context would
// make the kill a guaranteed no-op. The internal timeout is what bounds it.
//
// The result is diagnostic only. Callers on the cancellation path must not let a
// failure here change the invocation's classification: the command's completion
// was already unknown before the kill was attempted, and it still is after.
func (c *Client) TerminateGroup(ctx context.Context, pgid int) error {
	// A negative pid is how the kernel addresses a process group, so pgid 1 would
	// become `kill -TERM -1`: every process the remote user owns. 0 addresses the
	// killer's own group. Neither can ever be a legitimate command group, so both
	// are refused before a command string exists at all.
	if pgid <= 1 {
		return &Error{
			Kind: ClientFailure,
			Op:   "terminate",
			Host: c.Host,
			Err:  fmt.Errorf("%w: remote process group %d is not addressable", ErrInvalidCommand, pgid),
		}
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), terminateGroupTimeout)
	defer cancel()

	slog.Info("terminating remote process group", "host", c.Host, "pgid", pgid)
	cmd := shell.QuoteCommand([]string{
		"sh", "-c", terminateGroupScript, "rexec-terminate",
		strconv.Itoa(pgid), strconv.Itoa(terminateGroupGrace),
	})
	return c.runControl(ctx, "terminate", cmd)
}

// terminateGroupScript runs on the remote host. It polls for the group's death
// rather than sleeping out the whole grace, so an ordinary termination returns
// in about a second; the final KILL is unconditional because a group that is
// already gone makes it a harmless no-op.
//
// Every kill is silenced and the script always succeeds: a group that exited on
// its own between the client's decision and this connection is the expected
// case, not a failure worth reporting.
const terminateGroupScript = `pg="$1"; grace="$2"
kill -TERM -"$pg" 2>/dev/null
waited=0
while [ "$waited" -lt "$grace" ] && kill -0 -"$pg" 2>/dev/null; do
  sleep 1
  waited=$(( waited + 1 ))
done
kill -KILL -"$pg" 2>/dev/null
exit 0`

// Run executes r on the remote host, streaming its output, and returns the
// remote command's exit status.
//
// Classification (spec §18.6, §27.12): a local failure to start ssh is a
// ClientFailure; ssh exit 255 or a cancelled connection is TransportAfterStart,
// where the remote command may have started and completion is unknown, so the
// caller must not retry locally; any other status is the remote command's own
// exit and is returned with a nil error, whether zero or not.
func (c *Client) Run(ctx context.Context, r Command) (int, error) {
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
	// Keep this boundary-level redaction even though internal/exec now omits
	// arguments from its own errors. A custom Runner may still return an error
	// containing the assembled environment-bearing command string.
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

// RunControl executes a probe or management command that runs before the
// caller's requested command. Ordinary remote exit statuses are returned for
// the caller to interpret; failures of the local ssh process, including exit
// 255, signals and cancellation, are classified as control failures because no
// user command has started and its completion cannot be in doubt.
//
// op is used only for diagnostics and should name the control operation (for
// example, "probe" or "detect-os").
func (c *Client) RunControl(ctx context.Context, op string, r Command) (int, error) {
	remoteCmd, err := BuildCommand(r)
	if err != nil {
		return ExitClientFailure, &Error{Kind: ClientFailure, Op: op, Host: c.Host, Err: err}
	}

	slog.Debug("remote control command",
		"op", op,
		"host", c.Host,
		"dir", r.Dir,
		"argv", r.Argv,
		"env_names", sortedNames(r.Env))
	return c.runControlCommand(ctx, op, remoteCmd, r)
}

// probe runs a small remote command and captures its stdout. Transport and
// local-process failures use the control-command classification because the
// probe runs before the user's requested command.
func (c *Client) probe(ctx context.Context, remoteCmd string) (string, int, error) {
	var stdout, stderr strings.Builder
	code, err := c.runControlCommand(ctx, "probe", remoteCmd, Command{
		Stdout: &stdout,
		Stderr: &stderr,
	})
	return stdout.String(), code, err
}

// runControl executes a management command (mkdir, rm) whose output is
// diagnostic rather than user-facing, and classifies its result.
//
// Transport loss here is deliberately *not* TransportAfterStart. Control
// operations run before (or instead of) any user command, so nothing the user
// asked for can have started: spec §27.12 cases 1-2 apply, not §18.6. Reporting
// them as transport-after-start would tell the developer that the requested
// user command's completion is unknown even though that command was never
// attempted.
func (c *Client) runControl(ctx context.Context, op, remoteCmd string) error {
	var stderr strings.Builder
	code, err := c.runControlCommand(ctx, op, remoteCmd, Command{
		Stderr: &stderr,
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return &Error{
			Kind: RemoteExit,
			Op:   op,
			Host: c.Host,
			Err:  fmt.Errorf("remote command exited %d%s", code, detail(stderr.String())),
		}
	}
	return nil
}

func (c *Client) runControlCommand(ctx context.Context, op, remoteCmd string, r Command) (int, error) {
	code, err := c.runner().Run(ctx, exec.Cmd{
		Argv:   c.SSHArgs(remoteCmd),
		Stdin:  r.Stdin,
		Stdout: r.Stdout,
		Stderr: r.Stderr,
	})
	err = redactEnvValues(err, r, remoteCmd)
	switch {
	case exec.IsStartFailure(err):
		return ExitClientFailure, &Error{Kind: ClientFailure, Op: op, Host: c.Host, Err: err}
	case err != nil:
		return ExitClientFailure, &Error{Kind: ControlFailure, Op: op, Host: c.Host, Err: err}
	case code == sshTransportExit:
		return ExitClientFailure, &Error{
			Kind: ControlFailure,
			Op:   op,
			Host: c.Host,
			Err:  fmt.Errorf("ssh exited %d", sshTransportExit),
		}
	}
	return code, nil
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
