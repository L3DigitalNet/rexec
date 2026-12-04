package remote

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/L3DigitalNet/rexec/internal/config"
	"github.com/L3DigitalNet/rexec/internal/exec"
)

// fakeRunner records the exec.Cmd values it receives and replays scripted
// responses, so every classification path can be exercised without an SSH host.
type fakeRunner struct {
	calls []exec.Cmd

	// responses are consumed in order; the last one repeats once exhausted.
	responses []response
}

type response struct {
	stdout string
	stderr string
	code   int
	err    error
}

func (f *fakeRunner) next(c exec.Cmd) response {
	f.calls = append(f.calls, c)
	if len(f.responses) == 0 {
		return response{}
	}
	r := f.responses[0]
	if len(f.responses) > 1 {
		f.responses = f.responses[1:]
	}
	return r
}

func (f *fakeRunner) Run(_ context.Context, c exec.Cmd) (int, error) {
	r := f.next(c)
	if c.Stdout != nil && r.stdout != "" {
		_, _ = io.WriteString(c.Stdout, r.stdout)
	}
	if c.Stderr != nil && r.stderr != "" {
		_, _ = io.WriteString(c.Stderr, r.stderr)
	}
	return r.code, r.err
}

func (f *fakeRunner) Output(_ context.Context, c exec.Cmd) (string, int, error) {
	r := f.next(c)
	if c.Stderr != nil && r.stderr != "" {
		_, _ = io.WriteString(c.Stderr, r.stderr)
	}
	return r.stdout, r.code, r.err
}

// Start replays a scripted response as an already-finished process: the fake
// has no lifetime of its own, so the scripted stdout is written before the exit
// is delivered, matching the contract that nothing written is lost to the reap.
// Sessions with a real lifetime are exercised in session_test.go.
func (f *fakeRunner) Start(_ context.Context, c exec.Cmd) (exec.Process, error) {
	r := f.next(c)
	if exec.IsStartFailure(r.err) {
		return nil, r.err
	}
	if c.Stdout != nil && r.stdout != "" {
		_, _ = io.WriteString(c.Stdout, r.stdout)
	}
	if c.Stderr != nil && r.stderr != "" {
		_, _ = io.WriteString(c.Stderr, r.stderr)
	}
	exit := make(chan exec.Result, 1)
	exit <- exec.Result{Code: r.code, Err: r.err}
	close(exit)
	return finishedProcess{exit: exit}, nil
}

type finishedProcess struct{ exit chan exec.Result }

func (p finishedProcess) Exit() <-chan exec.Result { return p.exit }

// lastRemoteCommand returns the remote command string of the most recent call.
func (f *fakeRunner) lastRemoteCommand(t *testing.T) string {
	t.Helper()
	if len(f.calls) == 0 {
		t.Fatal("no runner calls recorded")
	}
	argv := f.calls[len(f.calls)-1].Argv
	return argv[len(argv)-1]
}

func testClient(r Runner) *Client {
	return &Client{
		Host: "worker",
		SSH: config.SSHConfig{
			BatchMode:                  true,
			ConnectTimeoutSeconds:      5,
			ServerAliveIntervalSeconds: 15,
			ServerAliveCountMax:        3,
		},
		Runner: r,
	}
}

func TestSSHArgs(t *testing.T) {
	tests := []struct {
		name string
		ssh  config.SSHConfig
		want []string
	}{
		{
			name: "full options",
			ssh: config.SSHConfig{
				BatchMode:                  true,
				ConnectTimeoutSeconds:      5,
				ServerAliveIntervalSeconds: 15,
				ServerAliveCountMax:        3,
			},
			want: []string{
				"ssh",
				"-o", "BatchMode=yes",
				"-o", "ConnectTimeout=5",
				"-o", "ServerAliveInterval=15",
				"-o", "ServerAliveCountMax=3",
				"--", "worker", "true",
			},
		},
		{
			name: "zero values omitted rather than sent as disabling zeros",
			ssh:  config.SSHConfig{},
			want: []string{"ssh", "--", "worker", "true"},
		},
		{
			name: "negative values omitted",
			ssh: config.SSHConfig{
				BatchMode:             true,
				ConnectTimeoutSeconds: -1,
			},
			want: []string{"ssh", "-o", "BatchMode=yes", "--", "worker", "true"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &Client{Host: "worker", SSH: tc.ssh}
			got := c.SSHArgs("true")
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("SSHArgs() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSSHArgsCommandIsFinalArgument(t *testing.T) {
	c := testClient(nil)
	argv := c.SSHArgs("cd '/x' && ls")
	if argv[len(argv)-1] != "cd '/x' && ls" {
		t.Errorf("command not last: %q", argv)
	}
	if argv[len(argv)-2] != "worker" {
		t.Errorf("host not immediately before command: %q", argv)
	}
}

func TestSSHArgsTerminatesOptionsBeforeRepositoryHost(t *testing.T) {
	c := &Client{Host: "-oProxyCommand=malicious-helper"}
	argv := c.SSHArgs("true")
	want := []string{"ssh", "--", "-oProxyCommand=malicious-helper", "true"}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("SSHArgs() = %q, want %q", argv, want)
	}
}

func TestNewFromConfig(t *testing.T) {
	cfg := config.Defaults()
	cfg.Host = "other-host"
	c := New(cfg)
	if c.Host != "other-host" {
		t.Errorf("Host = %q, want %q", c.Host, "other-host")
	}
	if c.SSH != cfg.SSH {
		t.Errorf("SSH = %+v, want %+v", c.SSH, cfg.SSH)
	}
	if c.Runner != nil {
		t.Error("Runner should default to nil (internal/exec)")
	}
}

func TestPreflight(t *testing.T) {
	tests := []struct {
		name    string
		resp    response
		wantErr bool
	}{
		{name: "available", resp: response{code: 0}},
		{name: "non-zero exit", resp: response{code: 1, stderr: "denied"}, wantErr: true},
		{name: "transport exit", resp: response{code: 255, stderr: "connection refused"}, wantErr: true},
		{
			name:    "ssh binary missing",
			resp:    response{code: exec.ExitStartFailure, err: &exec.StartError{Argv: []string{"ssh"}, Err: errors.New("not found")}},
			wantErr: true,
		},
		{
			name:    "timeout",
			resp:    response{code: exec.ExitUnknown, err: &exec.CancelError{Argv: []string{"ssh"}, Err: context.DeadlineExceeded}},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRunner{responses: []response{tc.resp}}
			err := testClient(f).Preflight(context.Background())
			if tc.wantErr {
				if !IsUnavailable(err) {
					t.Fatalf("err = %v, want RemoteUnavailable (kind %v)", err, KindOf(err))
				}
				var re *Error
				if !errors.As(err, &re) || re.ExitCode() != ExitRemoteUnavailable {
					t.Errorf("exit code = %v, want %d", err, ExitRemoteUnavailable)
				}
				return
			}
			if err != nil {
				t.Fatalf("Preflight() = %v, want nil", err)
			}
			if got := f.lastRemoteCommand(t); got != "true" {
				t.Errorf("probe command = %q, want %q", got, "true")
			}
		})
	}
}

func TestPreflightIsBounded(t *testing.T) {
	// A preflight must never inherit an unbounded caller context: an offline
	// host may accept the TCP connection and then hang.
	var deadlineSeen bool
	f := &deadlineRunner{seen: &deadlineSeen}
	if err := testClient(f).Preflight(context.Background()); err != nil {
		t.Fatalf("Preflight() = %v", err)
	}
	if !deadlineSeen {
		t.Error("preflight context carried no deadline")
	}
}

type deadlineRunner struct{ seen *bool }

func (d *deadlineRunner) Run(ctx context.Context, _ exec.Cmd) (int, error) {
	_, ok := ctx.Deadline()
	*d.seen = ok
	return 0, nil
}

func (d *deadlineRunner) Output(ctx context.Context, _ exec.Cmd) (string, int, error) {
	_, ok := ctx.Deadline()
	*d.seen = ok
	return "", 0, nil
}

func (d *deadlineRunner) Start(ctx context.Context, _ exec.Cmd) (exec.Process, error) {
	_, ok := ctx.Deadline()
	*d.seen = ok
	exit := make(chan exec.Result, 1)
	exit <- exec.Result{}
	close(exit)
	return finishedProcess{exit: exit}, nil
}

func TestPreflightTimeoutBounds(t *testing.T) {
	tests := []struct {
		connect int
		wantSec float64
	}{
		{connect: 0, wantSec: 5},
		{connect: 5, wantSec: 10},
		{connect: 120, wantSec: 30},
	}
	for _, tc := range tests {
		c := &Client{Host: "h", SSH: config.SSHConfig{ConnectTimeoutSeconds: tc.connect}}
		if got := c.preflightTimeout().Seconds(); got != tc.wantSec {
			t.Errorf("connect=%d timeout = %vs, want %vs", tc.connect, got, tc.wantSec)
		}
	}
}

func TestDetectCPUs(t *testing.T) {
	tests := []struct {
		name      string
		responses []response
		want      int
		wantErr   bool
		wantCalls int
	}{
		{
			name:      "nproc succeeds",
			responses: []response{{stdout: "16\n"}},
			want:      16,
			wantCalls: 1,
		},
		{
			name:      "nproc missing falls back to getconf",
			responses: []response{{code: 127, stderr: "nproc: command not found"}, {stdout: " 8 \n"}},
			want:      8,
			wantCalls: 2,
		},
		{
			name:      "unparseable nproc output falls back",
			responses: []response{{stdout: "banana\n"}, {stdout: "4\n"}},
			want:      4,
			wantCalls: 2,
		},
		{
			name:      "both probes fail",
			responses: []response{{code: 127}, {code: 127}},
			wantErr:   true,
			wantCalls: 2,
		},
		{
			name:      "zero count rejected",
			responses: []response{{stdout: "0\n"}, {stdout: "0\n"}},
			wantErr:   true,
			wantCalls: 2,
		},
		{
			name: "ssh unusable",
			responses: []response{
				{code: exec.ExitStartFailure, err: &exec.StartError{Argv: []string{"ssh"}, Err: errors.New("not found")}},
			},
			wantErr:   true,
			wantCalls: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRunner{responses: tc.responses}
			got, err := testClient(f).DetectCPUs(context.Background())
			if tc.wantErr {
				if err == nil {
					t.Fatalf("DetectCPUs() = %d, want error", got)
				}
				if !errors.Is(err, ErrCPUDetection) {
					t.Errorf("err = %v, want wrapping ErrCPUDetection", err)
				}
				if got != 0 {
					t.Errorf("count = %d, want 0 on failure", got)
				}
			} else {
				if err != nil {
					t.Fatalf("DetectCPUs() error = %v", err)
				}
				if got != tc.want {
					t.Errorf("count = %d, want %d", got, tc.want)
				}
			}
			if len(f.calls) != tc.wantCalls {
				t.Errorf("probe calls = %d, want %d", len(f.calls), tc.wantCalls)
			}
		})
	}
}

func TestDetectCPUsProbeOrder(t *testing.T) {
	f := &fakeRunner{responses: []response{{code: 1}, {stdout: "2\n"}}}
	if _, err := testClient(f).DetectCPUs(context.Background()); err != nil {
		t.Fatalf("DetectCPUs() = %v", err)
	}
	want := []string{"nproc", "getconf _NPROCESSORS_ONLN"}
	for i, call := range f.calls {
		if got := call.Argv[len(call.Argv)-1]; got != want[i] {
			t.Errorf("probe %d = %q, want %q", i, got, want[i])
		}
	}
}

func TestRunClassification(t *testing.T) {
	tests := []struct {
		name     string
		resp     response
		wantCode int
		wantKind FailureKind
	}{
		{name: "success", resp: response{code: 0}, wantCode: 0, wantKind: FailureNone},
		{name: "remote non-zero exit is not a transport failure", resp: response{code: 1}, wantCode: 1, wantKind: FailureNone},
		{name: "remote command not found", resp: response{code: 127}, wantCode: 127, wantKind: FailureNone},
		{name: "remote signal death", resp: response{code: 130}, wantCode: 130, wantKind: FailureNone},
		{name: "remote 254 passes through", resp: response{code: 254}, wantCode: 254, wantKind: FailureNone},
		{
			name:     "ssh 255 is transport failure",
			resp:     response{code: 255},
			wantCode: ExitTransportAfterStart,
			wantKind: TransportAfterStart,
		},
		{
			// A locally killed ssh client can never be a remote result: the
			// remote shell would already have mapped a remote signal death onto
			// an ordinary exit code (spec §18.6, AC-13).
			name: "locally signalled ssh is a transport failure",
			resp: response{
				code: 137,
				err:  &exec.SignalError{Argv: []string{"ssh"}, Signal: syscall.SIGKILL, Code: 137},
			},
			wantCode: ExitTransportAfterStart,
			wantKind: TransportAfterStart,
		},
		{
			name:     "cancellation leaves completion unknown",
			resp:     response{code: exec.ExitUnknown, err: &exec.CancelError{Argv: []string{"ssh"}, Err: context.Canceled}},
			wantCode: ExitTransportAfterStart,
			wantKind: TransportAfterStart,
		},
		{
			name:     "ssh binary missing is a client failure",
			resp:     response{code: exec.ExitStartFailure, err: &exec.StartError{Argv: []string{"ssh"}, Err: errors.New("not found")}},
			wantCode: ExitClientFailure,
			wantKind: ClientFailure,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRunner{responses: []response{tc.resp}}
			code, err := testClient(f).Run(context.Background(), Command{
				Dir:  "/remote/ws",
				Argv: []string{"make", "test"},
			})
			if code != tc.wantCode {
				t.Errorf("code = %d, want %d", code, tc.wantCode)
			}
			gotKind := KindOf(err)
			if gotKind != tc.wantKind {
				t.Errorf("kind = %v (err %v), want %v", gotKind, err, tc.wantKind)
			}
			if tc.wantKind == FailureNone && err != nil {
				t.Errorf("err = %v, want nil for a command result", err)
			}
			if tc.wantKind == TransportAfterStart && !IsTransportFailure(err) {
				t.Errorf("IsTransportFailure(%v) = false", err)
			}
		})
	}
}

func TestRunControlClassification(t *testing.T) {
	tests := []struct {
		name     string
		resp     response
		wantCode int
		wantKind FailureKind
	}{
		{name: "success", resp: response{}, wantCode: 0, wantKind: FailureNone},
		{name: "remote probe status is preserved", resp: response{code: 7}, wantCode: 7, wantKind: FailureNone},
		{name: "ssh 255", resp: response{code: sshTransportExit}, wantCode: ExitClientFailure, wantKind: ControlFailure},
		{
			name: "locally signalled ssh",
			resp: response{
				code: 137,
				err:  &exec.SignalError{Argv: []string{"ssh"}, Signal: syscall.SIGKILL, Code: 137},
			},
			wantCode: ExitClientFailure,
			wantKind: ControlFailure,
		},
		{
			name:     "cancelled ssh",
			resp:     response{code: exec.ExitUnknown, err: &exec.CancelError{Argv: []string{"ssh"}, Err: context.Canceled}},
			wantCode: ExitClientFailure,
			wantKind: ControlFailure,
		},
		{
			name:     "ssh binary missing",
			resp:     response{code: exec.ExitStartFailure, err: &exec.StartError{Argv: []string{"ssh"}, Err: errors.New("not found")}},
			wantCode: ExitClientFailure,
			wantKind: ClientFailure,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRunner{responses: []response{tc.resp}}
			code, err := testClient(f).RunControl(context.Background(), "probe", Command{
				Argv: []string{"command", "-v", "rsync"},
			})
			if code != tc.wantCode {
				t.Errorf("code = %d, want %d", code, tc.wantCode)
			}
			gotKind := KindOf(err)
			if gotKind != tc.wantKind {
				t.Errorf("kind = %v (err %v), want %v", gotKind, err, tc.wantKind)
			}
			if tc.wantKind == FailureNone && err != nil {
				t.Errorf("err = %v, want nil", err)
			}
			if gotKind == TransportAfterStart {
				t.Errorf("control command was classified as post-start transport failure")
			}
		})
	}
}

func TestRunControlRejectsInvalidCommandBeforeSSH(t *testing.T) {
	f := &fakeRunner{}
	code, err := testClient(f).RunControl(context.Background(), "probe", Command{})
	if code != ExitClientFailure || KindOf(err) != ClientFailure {
		t.Fatalf("RunControl() = (%d, %v), want (%d, ClientFailure)", code, err, ExitClientFailure)
	}
	if len(f.calls) != 0 {
		t.Fatalf("ssh invoked for invalid command: %q", f.calls[0].Argv)
	}
}

// Spec §19.5 and §17.7: environment *values* must never reach a log record or
// a diagnostic. cmd/rexec attaches a debug-level file handler on every run, so
// anything this package logs is persisted to .rexec/diagnostics.log.
func TestRunKeepsEnvironmentValuesOutOfLogsAndDiagnostics(t *testing.T) {
	const secret = "s3cr3t"

	var buf bytes.Buffer
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	rc := Command{
		Dir:  "/remote/ws",
		Env:  map[string]string{"SECRET": secret, "TOKEN": secret},
		Argv: []string{"make", "test"},
	}
	built, err := BuildCommand(rc)
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}

	f := &fakeRunner{responses: []response{{code: 0}}}
	if _, err := testClient(f).Run(context.Background(), rc); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	// The value still has to reach the remote shell; only diagnostics are blind.
	if got := f.lastRemoteCommand(t); !strings.Contains(got, secret) {
		t.Fatalf("ssh invocation = %q, want the real environment value", got)
	}

	// A failing runner may retain the full argv for classification, but its
	// diagnostic must not expose the environment-bearing command string.
	failing := &exec.StartError{Argv: testClient(nil).SSHArgs(built), Err: errors.New("not found")}
	f = &fakeRunner{responses: []response{{code: exec.ExitStartFailure, err: failing}}}
	_, runErr := testClient(f).Run(context.Background(), rc)
	if runErr == nil {
		t.Fatal("Run() = nil error, want a client failure")
	}
	if strings.Contains(runErr.Error(), secret) {
		t.Errorf("error message discloses an environment value: %q", runErr.Error())
	}
	// Redaction must not disturb classification, which unwraps to exec's types.
	if KindOf(runErr) != ClientFailure || !exec.IsStartFailure(runErr) {
		t.Errorf("kind = %v, IsStartFailure = %v, want ClientFailure/true", KindOf(runErr), exec.IsStartFailure(runErr))
	}

	logged := buf.String()
	if strings.Contains(logged, secret) {
		t.Errorf("log output discloses an environment value: %q", logged)
	}
	if strings.Contains(logged, built) {
		t.Errorf("log output contains the assembled command string: %q", logged)
	}
	// Names are explicitly permitted, and are the useful part.
	if !strings.Contains(logged, "SECRET") || !strings.Contains(logged, "TOKEN") {
		t.Errorf("log output = %q, want the environment names recorded", logged)
	}
	if !strings.Contains(logged, "make") {
		t.Errorf("log output = %q, want the argv recorded", logged)
	}
}

// A request with no environment is left exactly as internal/exec reported it,
// so the redaction path cannot alter ordinary diagnostics.
func TestRunErrorUnchangedWithoutEnvironment(t *testing.T) {
	t.Parallel()

	cause := &exec.StartError{Argv: []string{"ssh", "worker", "cd '/ws' && make"}, Err: errors.New("not found")}
	f := &fakeRunner{responses: []response{{code: exec.ExitStartFailure, err: cause}}}
	_, err := testClient(f).Run(context.Background(), Command{Dir: "/ws", Argv: []string{"make"}})
	var re *Error
	if !errors.As(err, &re) || re.Err.Error() != cause.Error() {
		t.Fatalf("err = %v, want the exec error verbatim", err)
	}
	if _, ok := errors.AsType[*redactedError](err); ok {
		t.Fatal("an env-free request must not be wrapped for redaction")
	}
}

func TestRedactedCommandRejectsUnbuildableRequest(t *testing.T) {
	t.Parallel()

	// An invalid environment name cannot round-trip through BuildCommand; the
	// helper must still not return anything derived from the values.
	got := redactedCommand(Command{Argv: []string{"make"}, Env: map[string]string{"not a name": "s3cr3t"}})
	if got != redactedValue {
		t.Fatalf("redactedCommand() = %q, want %q", got, redactedValue)
	}
}

func TestRunStreamsAndForwardsStdin(t *testing.T) {
	f := &fakeRunner{responses: []response{{stdout: "out", stderr: "err"}}}
	var stdout, stderr strings.Builder
	stdin := strings.NewReader("input")
	if _, err := testClient(f).Run(context.Background(), Command{
		Dir:    "/remote/ws",
		Argv:   []string{"cat"},
		Stdin:  stdin,
		Stdout: &stdout,
		Stderr: &stderr,
	}); err != nil {
		t.Fatalf("Run() = %v", err)
	}
	call := f.calls[0]
	if call.Stdin != stdin {
		t.Error("stdin not forwarded to the ssh child")
	}
	if stdout.String() != "out" || stderr.String() != "err" {
		t.Errorf("streams = %q/%q, want out/err", stdout.String(), stderr.String())
	}
}

func TestRunRejectsEmptyArgv(t *testing.T) {
	f := &fakeRunner{}
	code, err := testClient(f).Run(context.Background(), Command{Dir: "/x"})
	if KindOf(err) != ClientFailure || !errors.Is(err, ErrInvalidCommand) {
		t.Fatalf("err = %v, want ClientFailure wrapping ErrInvalidCommand", err)
	}
	if code != ExitClientFailure {
		t.Errorf("code = %d, want %d", code, ExitClientFailure)
	}
	if len(f.calls) != 0 {
		t.Error("ssh was invoked despite an invalid request")
	}
}

func TestEnsureDirs(t *testing.T) {
	f := &fakeRunner{responses: []response{{code: 0}}}
	err := testClient(f).EnsureDirs(context.Background(), "/state/ws", "/cache/uv dir")
	if err != nil {
		t.Fatalf("EnsureDirs() = %v", err)
	}
	want := "mkdir -p -- /state/ws '/cache/uv dir'"
	if got := f.lastRemoteCommand(t); got != want {
		t.Errorf("command = %q, want %q", got, want)
	}
}

func TestEnsureDirsNoDirsIsNoop(t *testing.T) {
	f := &fakeRunner{}
	if err := testClient(f).EnsureDirs(context.Background()); err != nil {
		t.Fatalf("EnsureDirs() = %v", err)
	}
	if len(f.calls) != 0 {
		t.Error("ssh invoked for an empty directory list")
	}
}

func TestEnsureDirsRejectsBlank(t *testing.T) {
	f := &fakeRunner{}
	err := testClient(f).EnsureDirs(context.Background(), "/ok", "  ")
	if KindOf(err) != ClientFailure {
		t.Fatalf("err = %v, want ClientFailure", err)
	}
	if len(f.calls) != 0 {
		t.Error("ssh invoked despite an invalid directory")
	}
}

func TestEnsureDirsClassification(t *testing.T) {
	tests := []struct {
		name string
		resp response
		want FailureKind
	}{
		{name: "remote failure", resp: response{code: 1, stderr: "permission denied"}, want: RemoteExit},
		// A management command runs before any user command exists, so a dead
		// transport here is a setup failure, not an unknown completion.
		{name: "transport failure", resp: response{code: 255}, want: ControlFailure},
		{
			name: "client failure",
			resp: response{code: exec.ExitStartFailure, err: &exec.StartError{Argv: []string{"ssh"}, Err: errors.New("boom")}},
			want: ClientFailure,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRunner{responses: []response{tc.resp}}
			err := testClient(f).EnsureDirs(context.Background(), "/state/ws")
			if got := KindOf(err); got != tc.want {
				t.Errorf("kind = %v (err %v), want %v", got, err, tc.want)
			}
		})
	}
}

// A group id of 0 or 1 must never reach the remote `kill -TERM -"$pg"`: the
// kernel reads 1 as "every process this user owns" and 0 as the caller's own
// group, so a lost or misparsed preamble would escalate a cancelled command into
// a worker-wide kill.
func TestTerminateGroupRefusesUnaddressableGroups(t *testing.T) {
	for _, pgid := range []int{-1, 0, 1} {
		t.Run(strconv.Itoa(pgid), func(t *testing.T) {
			f := &fakeRunner{}
			err := testClient(f).TerminateGroup(context.Background(), pgid)
			if KindOf(err) != ClientFailure {
				t.Fatalf("err = %v, want ClientFailure", err)
			}
			if len(f.calls) != 0 {
				t.Fatalf("a kill was built for group %d: %q", pgid, f.calls[0].Argv)
			}
		})
	}
}

// The kill has to survive the cancellation that prompted it: it is only ever
// called after the caller's context is done.
func TestTerminateGroupRunsWithACancelledCallerContext(t *testing.T) {
	f := &fakeRunner{responses: []response{{code: 0}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := testClient(f).TerminateGroup(ctx, 4242); err != nil {
		t.Fatalf("TerminateGroup() = %v", err)
	}
	got := f.lastRemoteCommand(t)
	for _, want := range []string{`kill -TERM -"$pg"`, `kill -KILL -"$pg"`, "rexec-terminate 4242 "} {
		if !strings.Contains(got, want) {
			t.Errorf("command does not contain %q: %q", want, got)
		}
	}
}

func TestRemoveUnderRootRefusals(t *testing.T) {
	tests := []struct {
		name   string
		root   string
		target string
	}{
		{name: "empty target", root: "/srv/rexec", target: ""},
		{name: "target is the root itself", root: "/srv/rexec", target: "/srv/rexec"},
		{name: "traversal escape", root: "/srv/rexec", target: "../etc"},
		{name: "indirect traversal", root: "/srv/rexec", target: "ws/../../etc"},
		{name: "absolute outside root", root: "/srv/rexec", target: "/etc"},
		{name: "filesystem root as root", root: "/", target: "/etc"},
		{name: "relative root", root: "srv/rexec", target: "ws"},
		{name: "sibling prefix is not containment", root: "/srv/rexec", target: "/srv/rexec-evil/ws"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRunner{}
			err := testClient(f).RemoveUnderRoot(context.Background(), tc.root, tc.target)
			if KindOf(err) != ClientFailure {
				t.Fatalf("err = %v, want ClientFailure", err)
			}
			if len(f.calls) != 0 {
				t.Fatalf("rm was built for a rejected path: %q", f.calls[0].Argv)
			}
		})
	}
}

func TestRemoveUnderRootCommand(t *testing.T) {
	f := &fakeRunner{responses: []response{{code: 0}}}
	err := testClient(f).RemoveUnderRoot(context.Background(), "/srv/rexec", "ws/repo-abc123")
	if err != nil {
		t.Fatalf("RemoveUnderRoot() = %v", err)
	}
	got := f.lastRemoteCommand(t)
	for _, want := range []string{
		`realpath -e -- "$1"`,
		`realpath -m -- "$2"`,
		`"$root"/*`,
		`rexec_remove_tree "$target"`,
		`rexec-remove /srv/rexec /srv/rexec/ws/repo-abc123`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("command does not contain %q: %q", want, got)
		}
	}
}

func TestRemoveUnderRootQuotesAdversarialPath(t *testing.T) {
	f := &fakeRunner{responses: []response{{code: 0}}}
	err := testClient(f).RemoveUnderRoot(context.Background(), "/srv/rexec", "ws/a b; rm -rf /")
	if err != nil {
		t.Fatalf("RemoveUnderRoot() = %v", err)
	}
	got := f.lastRemoteCommand(t)
	if !strings.Contains(got, `'/srv/rexec/ws/a b; rm -rf '`) {
		t.Errorf("adversarial path not quoted: %q", got)
	}
}

func TestRemoveUnderRootRejectsNewlinePathBeforeSSH(t *testing.T) {
	f := &fakeRunner{}
	err := testClient(f).RemoveUnderRoot(context.Background(), "/srv/rexec", "ws/repo\nname")
	if KindOf(err) != ClientFailure {
		t.Fatalf("kind = %v (err %v), want ClientFailure", KindOf(err), err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("ssh invoked for newline path: %q", f.calls[0].Argv)
	}
}

func TestResolveUnderRootReturnsCanonicalRemotePath(t *testing.T) {
	f := &fakeRunner{responses: []response{{stdout: "/srv/rexec/ws/repo/artifact\n"}}}
	got, err := testClient(f).ResolveUnderRoot(context.Background(), "/srv/rexec/ws/repo", "artifact")
	if err != nil {
		t.Fatalf("ResolveUnderRoot() = %v", err)
	}
	if got != "/srv/rexec/ws/repo/artifact" {
		t.Fatalf("resolved = %q, want canonical artifact path", got)
	}
	command := f.lastRemoteCommand(t)
	for _, want := range []string{`realpath -e -- "$1"`, `realpath -e -- "$2"`, `"$root"/*`} {
		if !strings.Contains(command, want) {
			t.Errorf("command does not contain %q: %q", want, command)
		}
	}
}

func TestResolveUnderRootRejectsMalformedResolverOutput(t *testing.T) {
	for _, output := range []string{"", "/one\n/two\n"} {
		f := &fakeRunner{responses: []response{{stdout: output}}}
		got, err := testClient(f).ResolveUnderRoot(context.Background(), "/srv/rexec/ws/repo", "artifact")
		if got != "" || KindOf(err) != ControlFailure {
			t.Errorf("stdout %q: ResolveUnderRoot() = (%q, %v), want ControlFailure", output, got, err)
		}
	}
}

func TestArtifactIsDirUnderRootRejectsMalformedType(t *testing.T) {
	f := &fakeRunner{responses: []response{
		{stdout: "/srv/rexec/ws/repo/artifact\n"},
		{stdout: "unknown\n"},
	}}
	got, err := testClient(f).ArtifactIsDirUnderRoot(t.Context(), "/srv/rexec/ws/repo", "artifact")
	if got || KindOf(err) != ControlFailure {
		t.Errorf("ArtifactIsDirUnderRoot(unknown type) = (%t, %v), want (false, ControlFailure)", got, err)
	}
}

func TestFailureKindExitCodes(t *testing.T) {
	tests := []struct {
		kind FailureKind
		want int
	}{
		{FailureNone, 0},
		{RemoteUnavailable, ExitRemoteUnavailable},
		{ClientFailure, ExitClientFailure},
		// ControlFailure deliberately shares the client-failure status: spec
		// §27.12 reserves one code for the client/configuration case, and a
		// failed management command is that case with a better diagnostic.
		{ControlFailure, ExitClientFailure},
		{SyncFailure, ExitSyncFailure},
		{TransportAfterStart, ExitTransportAfterStart},
		{RemoteExit, 0},
		{ArtifactFailure, ExitArtifactFailure},
		{LocalFallbackExit, 0},
	}
	seen := map[int]FailureKind{}
	for _, tc := range tests {
		if got := tc.kind.ExitCode(); got != tc.want {
			t.Errorf("%v.ExitCode() = %d, want %d", tc.kind, got, tc.want)
		}
		if tc.want == 0 || tc.kind == ControlFailure {
			continue
		}
		// Reserved codes must be unique and must not collide with the exit
		// codes a real command commonly produces.
		if prev, dup := seen[tc.want]; dup {
			t.Errorf("code %d used by both %v and %v", tc.want, prev, tc.kind)
		}
		seen[tc.want] = tc.kind
		if tc.want < 20 || tc.want > 24 {
			t.Errorf("%v code %d outside the documented reserved range", tc.kind, tc.want)
		}
		if tc.kind.String() == "" {
			t.Errorf("%d has no name", int(tc.kind))
		}
	}
}

func TestTransportErrorMessageStatesUnknownCompletion(t *testing.T) {
	err := &Error{Kind: TransportAfterStart, Op: "run", Host: "worker"}
	if !strings.Contains(err.Error(), "completion is unknown") {
		t.Errorf("message = %q, want an unknown-completion statement (spec 18.6)", err.Error())
	}
}

// TestClientDefaultsToExecRunner exercises runner()'s nil-Runner branch and
// execRunner's Run/Output methods, which every other test bypasses by
// injecting a fakeRunner. It runs a real, harmless local command rather than
// contacting ssh, since execRunner just forwards to internal/exec.
func TestClientDefaultsToExecRunner(t *testing.T) {
	t.Parallel()

	c := &Client{Host: "unused"}
	r := c.runner()
	if _, ok := r.(execRunner); !ok {
		t.Fatalf("runner() = %T, want execRunner (nil Client.Runner)", r)
	}

	code, err := r.Run(context.Background(), exec.Cmd{Argv: []string{"sh", "-c", "exit 0"}})
	if err != nil || code != 0 {
		t.Fatalf("execRunner.Run() = (%d, %v), want (0, nil)", code, err)
	}

	out, code, err := r.Output(context.Background(), exec.Cmd{Argv: []string{"sh", "-c", "echo hi"}})
	if err != nil || code != 0 {
		t.Fatalf("execRunner.Output() = (%q, %d, %v), want (_, 0, nil)", out, code, err)
	}
	if strings.TrimSpace(out) != "hi" {
		t.Fatalf("execRunner.Output() stdout = %q, want %q", out, "hi")
	}
}

func TestPreflightTimeoutClampsBelowMinimum(t *testing.T) {
	t.Parallel()

	// ConnectTimeoutSeconds is not clamped to non-negative by this type, so a
	// negative value (unreachable through normal config validation, but not
	// forbidden by the struct itself) drives the grace sum below the floor.
	c := &Client{Host: "h", SSH: config.SSHConfig{ConnectTimeoutSeconds: -10}}
	if got := c.preflightTimeout(); got != preflightMinTimeout {
		t.Fatalf("preflightTimeout() = %v, want the %v floor", got, preflightMinTimeout)
	}
}

func TestEnsureDirsClassificationControlFailureFromCancellation(t *testing.T) {
	t.Parallel()

	// runControl's generic err != nil branch (as opposed to IsStartFailure) is
	// only reachable via a non-StartError failure such as cancellation.
	f := &fakeRunner{responses: []response{{
		code: exec.ExitUnknown,
		err:  &exec.CancelError{Argv: []string{"ssh"}, Err: context.Canceled},
	}}}
	err := testClient(f).EnsureDirs(context.Background(), "/state/ws")
	if KindOf(err) != ControlFailure {
		t.Fatalf("kind = %v (err %v), want ControlFailure", KindOf(err), err)
	}
}

// A management command that fails before any user command exists must not
// claim the remote command's completion is unknown: no remote command was ever
// started (spec §27.12 cases 1-2, not §18.6).
func TestEnsureDirsFailureDoesNotClaimUnknownCompletion(t *testing.T) {
	t.Parallel()

	responses := map[string]response{
		"ssh transport exit": {code: sshTransportExit},
		"cancelled":          {code: exec.ExitUnknown, err: &exec.CancelError{Argv: []string{"ssh"}, Err: context.Canceled}},
		"ssh missing":        {code: exec.ExitStartFailure, err: &exec.StartError{Argv: []string{"ssh"}, Err: errors.New("not found")}},
		"remote exit":        {code: 1, stderr: "permission denied"},
	}
	for name, resp := range responses {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := &fakeRunner{responses: []response{resp}}
			err := testClient(f).EnsureDirs(context.Background(), "/state/ws")
			if err == nil {
				t.Fatal("EnsureDirs() = nil, want a failure")
			}
			if strings.Contains(err.Error(), "completion is unknown") {
				t.Errorf("message = %q, must not claim unknown completion", err.Error())
			}
			if IsTransportFailure(err) {
				t.Errorf("kind = %v, must not be TransportAfterStart", KindOf(err))
			}
		})
	}
}

// AC-13 guard: the real post-start path is untouched. A signalled or 255 ssh
// during the user's own command still means completion is unknown.
func TestRunTransportFailureStillClaimsUnknownCompletion(t *testing.T) {
	t.Parallel()

	responses := []response{
		{code: sshTransportExit},
		{code: 137, err: &exec.SignalError{Argv: []string{"ssh"}, Signal: syscall.SIGKILL, Code: 137}},
	}
	for _, resp := range responses {
		f := &fakeRunner{responses: []response{resp}}
		code, err := testClient(f).Run(context.Background(), Command{Dir: "/ws", Argv: []string{"make"}})
		if code != ExitTransportAfterStart || !IsTransportFailure(err) {
			t.Fatalf("Run() = (%d, %v), want (%d, TransportAfterStart)", code, err, ExitTransportAfterStart)
		}
		if !strings.Contains(err.Error(), "completion is unknown") {
			t.Errorf("message = %q, want the unknown-completion statement", err.Error())
		}
	}
}

func TestEnsureDirsClassificationOmitsDetailWhenStderrEmpty(t *testing.T) {
	t.Parallel()

	f := &fakeRunner{responses: []response{{code: 1}}} // no stderr text
	err := testClient(f).EnsureDirs(context.Background(), "/state/ws")
	if KindOf(err) != RemoteExit {
		t.Fatalf("kind = %v, want RemoteExit", KindOf(err))
	}
	var re *Error
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want *Error", err)
	}
	if got := re.Err.Error(); got != "remote command exited 1" {
		t.Fatalf("message = %q, want %q (no detail suffix for empty stderr)", got, "remote command exited 1")
	}
}

func TestFailureKindStringCoversEveryKind(t *testing.T) {
	t.Parallel()

	tests := []struct {
		kind FailureKind
		want string
	}{
		{FailureNone, "none"},
		{ControlFailure, "control-failure"},
		{RemoteExit, "remote-exit"},
		{ArtifactFailure, "artifact-failure"},
		{LocalFallbackExit, "local-fallback-exit"},
		{FailureKind(999), "unknown(999)"},
	}
	for _, tc := range tests {
		if got := tc.kind.String(); got != tc.want {
			t.Errorf("FailureKind(%d).String() = %q, want %q", int(tc.kind), got, tc.want)
		}
	}
}

func TestErrorMessageIncludesWrappedCause(t *testing.T) {
	t.Parallel()

	err := &Error{Kind: ClientFailure, Op: "run", Host: "worker", Err: errors.New("boom")}
	got := err.Error()
	if !strings.Contains(got, "boom") {
		t.Fatalf("Error() = %q, want it to include the wrapped cause", got)
	}
}

func TestErrorUnwrap(t *testing.T) {
	cause := errors.New("cause")
	err := &Error{Kind: ClientFailure, Op: "run", Host: "h", Err: cause}
	if !errors.Is(err, cause) {
		t.Error("Error does not unwrap to its cause")
	}
	if KindOf(nil) != FailureNone {
		t.Error("KindOf(nil) should be FailureNone")
	}
	if KindOf(errors.New("plain")) != FailureNone {
		t.Error("KindOf(plain error) should be FailureNone")
	}
}

// sessionOp is one operation that starts an ssh process, driven against a
// recording Runner so the argv it builds can be pinned.
type sessionOp struct {
	name string
	// remoteCmd is the remote command string the operation builds; it is the
	// argv's final element.
	remoteCmd string
	run       func(ctx context.Context, c *Client)
}

// sessionOps covers every session entry point: Run, Preflight (the Runner's
// Output path), RunControl, RunProtocol, and StartSession. EnsureDirs, the
// removals and the resolvers reach ssh through the same runControlCommand as
// RunControl, so the control case pins them too.
var sessionOps = []sessionOp{
	{
		name:      "run",
		remoteCmd: "cd /remote/ws && K=v make test",
		run: func(ctx context.Context, c *Client) {
			_, _ = c.Run(ctx, Command{Dir: "/remote/ws", Env: map[string]string{"K": "v"}, Argv: []string{"make", "test"}})
		},
	},
	{
		name:      "output",
		remoteCmd: "true",
		run:       func(ctx context.Context, c *Client) { _ = c.Preflight(ctx) },
	},
	{
		name:      "control",
		remoteCmd: "cd /remote/ws && uname '-s'",
		run: func(ctx context.Context, c *Client) {
			_, _ = c.RunControl(ctx, "probe", Command{Dir: "/remote/ws", Argv: []string{"uname", "-s"}})
		},
	},
	{
		name:      "protocol",
		remoteCmd: "rexec-worker converge",
		run: func(ctx context.Context, c *Client) {
			_, _ = c.RunProtocol(ctx, "converge", []string{"rexec-worker", "converge"}, nil, nil, nil)
		},
	},
	{
		name:      "session",
		remoteCmd: "cd /remote/ws && holder",
		run: func(ctx context.Context, c *Client) {
			s, err := c.StartSession(ctx, Command{Dir: "/remote/ws", Argv: []string{"holder"}})
			if err == nil {
				s.Wait()
			}
		},
	},
}

// goldenSchemaArgv is "ssh" plus testClient's schema-1 options exactly as the
// released (rev-110) SSHArgs renders them.
var goldenSchemaArgv = []string{
	"ssh",
	"-o", "BatchMode=yes",
	"-o", "ConnectTimeout=5",
	"-o", "ServerAliveInterval=15",
	"-o", "ServerAliveCountMax=3",
}

// goldenTerminateCmd is the released remote command of TerminateGroup(4242).
const goldenTerminateCmd = "sh '-c' 'pg=\"$1\"; grace=\"$2\"\nkill -TERM -\"$pg\" 2>/dev/null\nwaited=0\n" +
	"while [ \"$waited\" -lt \"$grace\" ] && kill -0 -\"$pg\" 2>/dev/null; do\n  sleep 1\n  waited=$(( waited + 1 ))\n" +
	"done\nkill -KILL -\"$pg\" 2>/dev/null\nexit 0' rexec-terminate 4242 5"

func argvWith(prefix []string, tail ...string) []string {
	return append(slices.Clone(prefix), tail...)
}

// PV-T4-001 (plan D-005): a Client with no multiplexing binding builds, for
// every operation, the argv captured from the released code before the binding
// existed — byte for byte, which is what keeps every management operation
// unchanged.
func TestSSHArgsUnboundGoldenPerOperation(t *testing.T) {
	ops := append(slices.Clone(sessionOps), sessionOp{
		name:      "terminate",
		remoteCmd: goldenTerminateCmd,
		run:       func(ctx context.Context, c *Client) { _ = c.TerminateGroup(ctx, 4242) },
	})
	for _, op := range ops {
		t.Run(op.name, func(t *testing.T) {
			f := &fakeRunner{}
			op.run(context.Background(), testClient(f))
			if len(f.calls) != 1 {
				t.Fatalf("ssh invocations = %d, want 1", len(f.calls))
			}
			want := argvWith(goldenSchemaArgv, "--", "worker", op.remoteCmd)
			if got := f.calls[0].Argv; !slices.Equal(got, want) {
				t.Errorf("argv = %q, want golden %q", got, want)
			}
		})
	}
	// rsync's remote shell is SSHArgs("") minus its "--", alias and command
	// (cmd/rexec/app.go remoteShell).
	argv := testClient(nil).SSHArgs("")
	if got := argv[:len(argv)-3]; !slices.Equal(got, goldenSchemaArgv) {
		t.Errorf("derived --rsh = %q, want golden %q", got, goldenSchemaArgv)
	}
}

// muxRoutingRunner sends the master and its -O control commands to the real
// process layer, where mux_test.go's PATH fake ssh answers them as a master
// would, and records every other invocation — the sessions under test —
// without running it. A Runner fake alone could not drive a Master: its exit,
// reap and replacement are observed on a real detached child.
type muxRoutingRunner struct {
	mu       sync.Mutex
	sessions [][]string
	// onSession, when set, answers a session with the exit code it returns;
	// otherwise a session exits 0.
	onSession func(argv []string) int
}

func (r *muxRoutingRunner) session(c exec.Cmd) int {
	r.mu.Lock()
	r.sessions = append(r.sessions, slices.Clone(c.Argv))
	hook := r.onSession
	r.mu.Unlock()
	if hook == nil {
		return 0
	}
	return hook(c.Argv)
}

func (r *muxRoutingRunner) recorded() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sessions)
}

func (r *muxRoutingRunner) Run(ctx context.Context, c exec.Cmd) (int, error) {
	if slices.Contains(c.Argv, "-O") {
		return exec.Run(ctx, c)
	}
	return r.session(c), nil
}

func (r *muxRoutingRunner) Output(_ context.Context, c exec.Cmd) (string, int, error) {
	return "", r.session(c), nil
}

func (r *muxRoutingRunner) Start(_ context.Context, c exec.Cmd) (exec.Process, error) {
	exit := make(chan exec.Result, 1)
	exit <- exec.Result{Code: r.session(c)}
	close(exit)
	return finishedProcess{exit: exit}, nil
}

func (r *muxRoutingRunner) StartDetached(ctx context.Context, c exec.Cmd) (exec.Process, error) {
	return exec.StartDetached(ctx, c)
}

// boundFixture is a Client bound to a ready fake master on a real control
// directory under /tmp.
type boundFixture struct {
	*muxFixture
	runner *muxRoutingRunner
	client *Client
	master *Master
}

func newBoundFixture(t *testing.T) *boundFixture {
	t.Helper()
	f := newMuxFixture(t, "obey")
	f.touch(t, "ready")
	runner := &muxRoutingRunner{}
	c := testClient(runner)
	m, err := c.StartMaster(f.dir)
	if err != nil {
		t.Fatalf("StartMaster() = %v", err)
	}
	if err := m.WaitReady(t.Context()); err != nil {
		t.Fatalf("WaitReady() = %v", err)
	}
	c.Mux = NewMuxBinding(f.dir, m)
	// Teardown reaps whichever master is current, including a replacement; a
	// replaced master was already reaped by the replacement itself.
	t.Cleanup(func() { c.Mux.Teardown() })
	return &boundFixture{muxFixture: f, runner: runner, client: c, master: m}
}

// kill SIGKILLs the current fake master, which leaves its control socket
// behind exactly as a killed OpenSSH master does, and waits for the reap.
func (f *boundFixture) kill(t *testing.T) {
	t.Helper()
	m := f.client.Mux.Master()
	if err := syscall.Kill(f.masterPID(t), syscall.SIGKILL); err != nil {
		t.Fatalf("kill master: %v", err)
	}
	select {
	case <-m.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("killed master was not reaped")
	}
	if err := os.Remove(filepath.Join(f.bin, "master.pid")); err != nil {
		t.Fatal(err)
	}
}

// deadSocket leaves a real, unlistened Unix socket at the ControlPath: the
// residue a killed master leaves and OpenSSH refuses to bind over.
func (f *boundFixture) deadSocket(t *testing.T) {
	t.Helper()
	l, err := net.Listen("unix", f.dir.SocketPath)
	if err != nil {
		t.Fatalf("listen %s: %v", f.dir.SocketPath, err)
	}
	ul, ok := l.(*net.UnixListener)
	if !ok {
		t.Fatalf("listener is %T, want *net.UnixListener", l)
	}
	ul.SetUnlinkOnClose(false)
	if err := ul.Close(); err != nil {
		t.Fatal(err)
	}
}

// boundSessionArgv is the FR-040 session argv: the schema options, then
// ControlMaster=no, the invocation's ControlPath, ControlPersist=no and the
// D-001 guard, all before the terminator and the alias.
func boundSessionArgv(socket, remoteCmd string) []string {
	return argvWith(goldenSchemaArgv,
		"-o", "ControlMaster=no",
		"-o", "ControlPath="+socket,
		"-o", "ControlPersist=no",
		"-o", "ProxyCommand=false",
		"--", "worker", remoteCmd)
}

// PV-T4-001 (FR-040, IR-004): every session kind of a bound client carries the
// sharing options and the guard before "--" and the alias, and so does the
// rsync remote shell derived from SSHArgs.
func TestMuxBoundSessionArgvPerKind(t *testing.T) {
	f := newBoundFixture(t)
	for _, op := range sessionOps {
		t.Run(op.name, func(t *testing.T) {
			before := len(f.runner.recorded())
			op.run(t.Context(), f.client)
			got := f.runner.recorded()[before:]
			want := boundSessionArgv(f.dir.SocketPath, op.remoteCmd)
			if len(got) != 1 || !slices.Equal(got[0], want) {
				t.Errorf("argv = %q, want exactly one invocation with %q", got, want)
			}
		})
	}

	// cmd/rexec/app.go remoteShell: SSHArgs("") minus "--", alias, command.
	argv := f.client.SSHArgs("")
	rsh := argv[:len(argv)-3]
	if want := boundSessionArgv(f.dir.SocketPath, "")[:len(argv)-3]; !slices.Equal(rsh, want) {
		t.Errorf("derived --rsh = %q, want %q", rsh, want)
	}
	// internal/sync remoteShellArg drops any token containing whitespace; a
	// dropped sharing option would silently turn rsync into a direct
	// connection.
	for _, tok := range rsh {
		if tok == "" || strings.ContainsFunc(tok, unicode.IsSpace) {
			t.Errorf("--rsh token %q would be dropped by remoteShellArg", tok)
		}
	}
	if n := len(f.invocations(t, "master.log")); n != 1 {
		t.Errorf("master invocations = %d, want 1 (no replacement of a live master)", n)
	}
}

// PV-T4-001 (D-006, FR-040): before the seal, a session that finds the master
// exited first unlinks the dead socket and starts a ready replacement on the
// same ControlPath — whose argv is the D-002 master argv, never the guard —
// and then runs guarded through it.
func TestMuxReplacesAnExitedMasterWhileUnsealed(t *testing.T) {
	f := newBoundFixture(t)
	old := f.master
	f.kill(t)
	f.deadSocket(t)

	if _, err := f.client.Run(t.Context(), Command{Argv: []string{"true"}}); err != nil {
		t.Fatalf("Run() = %v", err)
	}

	masters := f.invocations(t, "master.log")
	if len(masters) != 2 {
		t.Fatalf("master invocations = %d, want 2 (original and replacement)", len(masters))
	}
	if !slices.Equal(masters[1], masters[0]) || slices.Contains(masters[1], "ProxyCommand=false") {
		t.Errorf("replacement argv = %q, want the original D-002 argv %q", masters[1], masters[0])
	}
	if cur := f.client.Mux.Master(); cur == old {
		t.Error("binding still holds the exited master")
	} else if _, exited := cur.Exit(); exited {
		t.Error("replacement master is not running")
	}
	// The fake master never binds a socket, so the path being gone proves the
	// dead socket was unlinked rather than left to block a real master's bind.
	if _, err := os.Lstat(f.dir.SocketPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dead control socket still present: Lstat = %v", err)
	}
	got := f.runner.recorded()
	if want := boundSessionArgv(f.dir.SocketPath, "true"); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Errorf("session argv = %q, want exactly one guarded invocation %q", got, want)
	}
	if diags := strings.Join(f.client.Mux.TakeDiagnostics(), "\n"); !strings.Contains(diags, "replacement") {
		t.Errorf("diagnostics = %q, want the replacement recorded", diags)
	}
}

// PV-T4-001 negative control (D-006, EC-038): once sealed, a dead master is
// never replaced and its socket is left alone; the session still runs only
// guarded, so against real OpenSSH it would exit 255 as transport loss.
func TestMuxNeverReplacesAfterSeal(t *testing.T) {
	f := newBoundFixture(t)
	old := f.master
	f.client.Mux.Seal()
	f.kill(t)
	f.deadSocket(t)

	for _, op := range sessionOps {
		op.run(t.Context(), f.client)
	}

	if n := len(f.invocations(t, "master.log")); n != 1 {
		t.Errorf("master invocations = %d, want 1: a sealed binding must never replace", n)
	}
	if cur := f.client.Mux.Master(); cur != old {
		t.Error("sealed binding changed its master")
	}
	if _, err := os.Lstat(f.dir.SocketPath); err != nil {
		t.Errorf("sealed binding touched the control socket: Lstat = %v", err)
	}
	got := f.runner.recorded()
	if len(got) != len(sessionOps) {
		t.Fatalf("session invocations = %d, want %d", len(got), len(sessionOps))
	}
	for i, op := range sessionOps {
		if want := boundSessionArgv(f.dir.SocketPath, op.remoteCmd); !slices.Equal(got[i], want) {
			t.Errorf("%s argv = %q, want guarded %q", op.name, got[i], want)
		}
	}
}

// FR-040, ERR-014: a replacement that fails is not a reason to connect
// directly. The session still runs only guarded — so its own ssh exit 255 is
// what the phase classifies — and the failure is a diagnostic.
func TestMuxFailedReplacementStillRunsGuarded(t *testing.T) {
	f := newBoundFixture(t)
	f.kill(t)
	if err := os.WriteFile(filepath.Join(f.bin, "mode"), []byte("fail"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Without a passing -O check the replacement's readiness can only end in
	// its own exit; with one, the check could win the race against it.
	if err := os.Remove(filepath.Join(f.bin, "ready")); err != nil {
		t.Fatal(err)
	}

	if _, err := f.client.RunControl(t.Context(), "probe", Command{Argv: []string{"true"}}); err != nil {
		t.Fatalf("RunControl() = %v", err)
	}

	if n := len(f.invocations(t, "master.log")); n != 2 {
		t.Errorf("master invocations = %d, want 2 (original and one failed replacement)", n)
	}
	got := f.runner.recorded()
	if want := boundSessionArgv(f.dir.SocketPath, "true"); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Errorf("session argv = %q, want exactly one guarded invocation %q", got, want)
	}
	if diags := strings.Join(f.client.Mux.TakeDiagnostics(), "\n"); !strings.Contains(diags, "Connection refused") {
		t.Errorf("diagnostics = %q, want the failed replacement's stderr", diags)
	}
}
