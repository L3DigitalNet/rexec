package remote

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/L3DigitalNet/remote-execution/internal/shell"
)

// ErrInvalidCommand reports a remote command request that cannot be encoded
// safely: empty argv, or an environment name that is not a POSIX shell name.
var ErrInvalidCommand = errors.New("remote: invalid remote command")

// RemoteCommand describes one command to execute on the remote host.
type RemoteCommand struct {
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
func BuildCommand(r RemoteCommand) (string, error) {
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

// sortedNames returns the map keys in a deterministic order so that the
// generated command string is stable across runs (diagnostics and tests both
// depend on it).
func sortedNames(env map[string]string) []string {
	names := make([]string, 0, len(env))
	for name := range env {
		names = append(names, name)
	}
	sort.Strings(names)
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
