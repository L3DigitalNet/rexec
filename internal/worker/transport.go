package worker

import (
	"context"
	"io"
	"strings"

	"github.com/L3DigitalNet/rexec/internal/config"
)

// ProtocolRunner is the transport capability this package needs, expressed as
// the narrowest possible interface.
//
// *remote.Client satisfies it through RunProtocol. Declaring it here rather
// than importing internal/remote keeps the dependency arrow pointing one way —
// the lifecycle owner wires a concrete transport in, and this package stays
// testable against a fake worker filesystem with no SSH at all.
type ProtocolRunner interface {
	RunProtocol(ctx context.Context, op string, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
}

// SSHTransport adapts a ProtocolRunner to the protocol [Transport].
type SSHTransport struct {
	Runner ProtocolRunner
}

// Run forwards one operation to the transport.
//
// Nothing is added, reordered or reinterpreted here: the argv this package
// built is the argv that runs. Any translation at this seam would be a second
// place where a value could stop being one argument.
func (t SSHTransport) Run(ctx context.Context, op Op) (int, error) {
	return t.Runner.RunProtocol(ctx, op.Name, op.Argv, op.Stdin, op.Stdout, op.Stderr)
}

// Probe reads the worker's compatibility record and returns it validated.
//
// This is the single entry point a caller needs before any mutation: it fails
// on an unreadable baseline, an unparseable record, any exact schema or pin
// mismatch, an unsafe layout, or a backend the worker cannot serve — all before
// the first byte of shared state changes (FR-002, ERR-001).
func Probe(ctx context.Context, transport Transport, backends []string) (Compatibility, error) {
	var stdout, stderr limitedBuffer
	code, err := transport.Run(ctx, Op{
		Name:   "compatibility",
		Argv:   CompatibilityArgv(BaselineManifestPath),
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		return Compatibility{}, transportFailure("compatibility", "", err)
	}
	switch code {
	case statusOK:
	case statusBaseline:
		return Compatibility{}, failf(ReasonCompatibilityMismatch, "compatibility", "",
			"%s", baselineRemedy(string(stderr.Bytes())))
	default:
		return Compatibility{}, failf(ReasonCompatibilityMalformed, "compatibility", "",
			"the compatibility probe exited %d", code)
	}

	compat, err := ParseCompatibility(stdout.Bytes())
	if err != nil {
		return Compatibility{}, err
	}
	if err := compat.Validate(backends); err != nil {
		return Compatibility{}, err
	}
	return compat, nil
}

const baselineCommands = "flock setsid base64 df mkdir mv rm sed awk uname mise"

// Only diagnostics from the compatibility script may reach the user and
// run log. SSH banners and arbitrary worker stderr must stay out of both.
func baselineRemedy(stderr string) string {
	line := strings.TrimSuffix(stderr, "\n")
	switch line {
	case "rexec: unreadable worker baseline manifest":
		return "cannot read " + BaselineManifestPath + ". Check the worker installation and SSH account read permissions (docs/worker.md)"
	case "rexec: worker scratch root is missing, a symlink, or not a directory":
		return "invalid worker scratch root. Check root_scratch in " + BaselineManifestPath + " and restore a real directory, never a symlink"
	}
	for command := range strings.FieldsSeq(baselineCommands) {
		if line == "rexec: worker baseline is missing required command: "+command {
			if command == "mise" {
				command += " " + config.MiseVersion
			}
			return "worker missing " + command + ". Install it on the worker and check the SSH account's noninteractive PATH (docs/worker.md)"
		}
	}
	return "worker baseline incomplete. Check " + BaselineManifestPath + " and run mise --version as the SSH account (expected " + config.MiseVersion + "). See docs/worker.md"
}

// limitedBuffer caps what a probe may return.
//
// The probe's output is worker-controlled, and this client reads it before it
// has established that the worker is the one it was released against. Bounding
// the read means a wedged or hostile responder costs a fixed amount of memory
// rather than an unbounded one.
type limitedBuffer struct {
	buf []byte
}

const probeOutputLimit = 64 * 1024

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := probeOutputLimit - len(b.buf); room > 0 {
		if len(p) > room {
			b.buf = append(b.buf, p[:room]...)
		} else {
			b.buf = append(b.buf, p...)
		}
	}
	// The full length is reported as written: the writer's job here is to
	// observe, not to apply back pressure to a remote process this client is
	// about to reject anyway.
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte { return b.buf }
