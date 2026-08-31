package remote

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/shell"
)

// ErrInvalidCommand reports a remote command request that cannot be encoded
// safely: empty argv, or an environment name that is not a POSIX shell name.
var ErrInvalidCommand = errors.New("remote: invalid remote command")

// Command describes one command to execute on the remote host.
//
// Client.StartSession (session.go) reuses this shape for a long-lived worker
// process but owns the two streams the protocol runs over: it supplies its own
// stdin and stdout and ignores the fields below, so a caller drives a session
// through Session.WriteLine and Session.Lines rather than by setting them.
// Stderr is still the caller's and is passed through unchanged.
type Command struct {
	// Dir is the absolute remote working directory. Empty means the login
	// directory chosen by the remote shell.
	Dir string

	// Env holds additional environment entries for the command only. Names must
	// be POSIX shell names ([A-Za-z_][A-Za-z0-9_]*); values are arbitrary and
	// are quoted. Nothing from the local process environment is forwarded
	// implicitly (spec §11.3).
	Env map[string]string

	// Argv is the program and its arguments, passed with argument boundaries
	// preserved. Shell-expression mode is the caller's responsibility: it
	// builds an explicit shell argv (spec §11.5).
	Argv []string

	// Stdin, when non-nil, is forwarded to the remote command.
	Stdin io.Reader

	// Stdout and Stderr receive the remote streams as they arrive; nil means
	// the local process's own streams. Output is never fully buffered
	// (spec §11.6).
	Stdout io.Writer
	Stderr io.Writer
}

// BuildCommand encodes r as a single POSIX shell command string suitable for
// the remote end of an ssh invocation.
//
// The environment is applied as a shell assignment prefix on the simple command
// (`cd DIR && K=V prog args`) rather than via env(1). The prefix scopes the
// assignments to that one command exactly like env does, but it is pure POSIX
// shell grammar, so a program name beginning with "-" cannot be mistaken for an
// option by an intervening utility. Its cost is that names must be valid shell
// names, which is enforced here.
//
// Every interpolated value — directory, environment values, and each argv
// element — is quoted by internal/shell. Nothing reaches the remote shell raw.
func BuildCommand(r Command) (string, error) {
	if len(r.Argv) == 0 {
		return "", fmt.Errorf("%w: empty argv", ErrInvalidCommand)
	}

	var b strings.Builder
	if r.Dir != "" {
		b.WriteString("cd ")
		b.WriteString(shell.Quote(r.Dir))
		b.WriteString(" && ")
	}

	for _, name := range sortedNames(r.Env) {
		if !validEnvName(name) {
			return "", fmt.Errorf("%w: environment name %q is not a POSIX shell name", ErrInvalidCommand, name)
		}
		b.WriteString(name)
		b.WriteString("=")
		b.WriteString(shell.Quote(r.Env[name]))
		b.WriteString(" ")
	}

	b.WriteString(shell.QuoteCommand(r.Argv))
	return b.String(), nil
}

// redactedValue replaces every environment value in any command rendering that
// may be printed or logged. Spec §19.5 permits names and forbids values.
const redactedValue = "<redacted>"

// redactedCommand renders r the way BuildCommand does but with every
// environment value replaced by a placeholder, so a troubleshooting message can
// still show the shape of the invocation (directory, assignment names, argv)
// without disclosing a single secret.
func redactedCommand(r Command) string {
	safe := r
	safe.Env = make(map[string]string, len(r.Env))
	for name := range r.Env {
		safe.Env[name] = redactedValue
	}
	cmd, err := BuildCommand(safe)
	if err != nil {
		// Unreachable for a command that already built once, but a redaction
		// helper must never fall back to the unredacted string.
		return redactedValue
	}
	return cmd
}

// redactedError carries a message with environment values removed while keeping
// the original error reachable through Unwrap, so classification with
// errors.As/Is (exec.IsStartFailure, exec.IsSignaled, ...) is unaffected.
type redactedError struct {
	err error
	msg string
}

func (e *redactedError) Error() string { return e.msg }

func (e *redactedError) Unwrap() error { return e.err }

// redactEnvValues rewrites err's message so the env-prefixed command string
// remoteCmd appears only in redacted form.
//
// internal/exec embeds the full argv of a failing command in *StartError,
// *CancelError and *SignalError messages, and the last argv element of an ssh
// invocation is exactly the string BuildCommand produced. Without this, every
// failed run with `--env` or `[env]` set would write those values into the
// diagnostic and into .rexec/diagnostics.log.
func redactEnvValues(err error, r Command, remoteCmd string) error {
	if err == nil || len(r.Env) == 0 {
		return err
	}
	msg := err.Error()
	if !strings.Contains(msg, remoteCmd) {
		return err
	}
	return &redactedError{err: err, msg: strings.ReplaceAll(msg, remoteCmd, redactedCommand(r))}
}

// sortedNames returns the map keys in a deterministic order so that the
// generated command string is stable across runs (diagnostics and tests both
// depend on it).
func sortedNames(env map[string]string) []string {
	names := make([]string, 0, len(env))
	for name := range env {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func validEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_':
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}
