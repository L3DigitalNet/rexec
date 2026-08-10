package remote

import (
	"context"
	"fmt"
	"io"
	"strings"
)

// RunProtocol executes one fixed client-owned worker-protocol operation.
//
// It is the transport half of the worker convergence contract (SPEC-8T82
// IR-003): the caller supplies a complete argument vector, this method turns it
// into exactly one quoted remote command, and the remote exit status comes back
// for the caller to interpret against its own protocol status table.
//
// Two properties separate it from [Client.RunControl], and both are contractual
// rather than stylistic:
//
//   - No environment. Protocol payloads travel as argv elements and stdin
//     bytes, never as environment assignments, so nothing this method sends can
//     end up in a command prefix that a diagnostic might render. An op that
//     tried to carry environment would be a design error, so it is rejected
//     here instead of being quietly accepted.
//   - No working directory. Every path a protocol op touches is absolute and
//     worker-reported, so a remote `cd` would only add a failure mode.
//
// Classification follows the control-command rules: the requested user command
// has not started, so transport loss is a control failure and never
// transport-after-start.
func (c *Client) RunProtocol(ctx context.Context, op string, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(argv) == 0 {
		return ExitClientFailure, &Error{
			Kind: ClientFailure, Op: op, Host: c.Host,
			Err: fmt.Errorf("%w: empty protocol argv", ErrInvalidCommand),
		}
	}
	for _, arg := range argv {
		// A NUL cannot survive an argv boundary: the remote shell would truncate
		// the value silently, which for a path argument means operating on a
		// prefix of the intended target.
		if strings.ContainsRune(arg, 0) {
			return ExitClientFailure, &Error{
				Kind: ClientFailure, Op: op, Host: c.Host,
				Err: fmt.Errorf("%w: protocol argument contains a NUL byte", ErrInvalidCommand),
			}
		}
	}
	return c.RunControl(ctx, op, Command{
		Argv:   argv,
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
	})
}
