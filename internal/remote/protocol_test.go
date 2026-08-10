package remote

import (
	"strings"
	"testing"

	"github.com/L3DigitalNet/remote-execution/internal/shell"
)

// A worker-protocol operation must reach the remote shell as exactly one
// command whose every element survives byte for byte. These are the values a
// repository can influence — tool names, versions, URLs — so each hostile shape
// is checked as data rather than as syntax.
func TestRunProtocolKeepsHostileArgumentsAsData(t *testing.T) {
	hostile := []string{
		"sh", "-c", "printf '%s' \"$1\"", "rexec-op",
		"; rm -rf / #",
		"$(id)", "`whoami`",
		"a b\tc",
		"quote'and\"quote",
		"new\nline",
		"--looks-like-a-flag",
		"",
		"üñïçø∂é",
	}
	runner := &fakeRunner{responses: []response{{code: 0}}}
	client := testClient(runner)

	code, err := client.RunProtocol(t.Context(), "converge", hostile, nil, nil, nil)
	if err != nil || code != 0 {
		t.Fatalf("RunProtocol: code=%d err=%v", code, err)
	}

	remoteCmd := runner.lastRemoteCommand(t)
	if remoteCmd != shell.QuoteCommand(hostile) {
		t.Fatalf("remote command was not the quoted argv:\n%s", remoteCmd)
	}
	// The dangerous fragments must appear only inside quoting, never as syntax.
	for _, fragment := range []string{"; rm -rf /", "$(id)", "`whoami`"} {
		if strings.Contains(remoteCmd, " "+fragment) {
			t.Fatalf("fragment %q reached the shell unquoted: %s", fragment, remoteCmd)
		}
	}
	// An empty argument must still occupy its position, or every later argument
	// shifts by one and the transaction reads its parameters off by one slot.
	if !strings.Contains(remoteCmd, "''") {
		t.Fatalf("empty argument was dropped: %s", remoteCmd)
	}
}

func TestRunProtocolRejectsUnencodableOperations(t *testing.T) {
	runner := &fakeRunner{responses: []response{{code: 0}}}
	client := testClient(runner)

	if _, err := client.RunProtocol(t.Context(), "converge", nil, nil, nil, nil); KindOf(err) != ClientFailure {
		t.Fatalf("empty argv was accepted: %v", err)
	}
	if _, err := client.RunProtocol(t.Context(), "converge", []string{"sh", "arg\x00null"}, nil, nil, nil); KindOf(err) != ClientFailure {
		t.Fatalf("NUL-bearing argument was accepted: %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatal("an unencodable protocol operation reached the transport")
	}
}

// Transport loss during a protocol operation is a control failure: no requested
// user command exists yet, so its completion can never be in doubt.
func TestRunProtocolClassifiesTransportLossAsControlFailure(t *testing.T) {
	runner := &fakeRunner{responses: []response{{code: 255}}}
	client := testClient(runner)

	code, err := client.RunProtocol(t.Context(), "warm", []string{"sh", "-c", "true"}, nil, nil, nil)
	if KindOf(err) != ControlFailure {
		t.Fatalf("kind = %v (err=%v)", KindOf(err), err)
	}
	if code != ExitClientFailure {
		t.Fatalf("code = %d, want %d", code, ExitClientFailure)
	}
	if IsTransportFailure(err) {
		t.Fatal("a protocol operation must never report completion-unknown")
	}
}

// The remote command must carry no environment prefix: protocol payloads travel
// as argv and stdin, and an assignment prefix is exactly the construction that
// leaks values into rendered diagnostics.
func TestRunProtocolSendsNoEnvironmentPrefix(t *testing.T) {
	runner := &fakeRunner{responses: []response{{code: 0}}}
	client := testClient(runner)

	if _, err := client.RunProtocol(t.Context(), "warm", []string{"sh", "-c", "true", "rexec-warm"}, nil, nil, nil); err != nil {
		t.Fatalf("RunProtocol: %v", err)
	}
	remoteCmd := runner.lastRemoteCommand(t)
	if strings.Contains(remoteCmd, "=") {
		t.Fatalf("protocol command carries an assignment prefix: %s", remoteCmd)
	}
	if strings.HasPrefix(remoteCmd, "cd ") {
		t.Fatalf("protocol command changed directory: %s", remoteCmd)
	}
}
