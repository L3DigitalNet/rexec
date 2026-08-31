package remote

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	iexec "github.com/L3DigitalNet/remote-execution/internal/exec"
)

// The session cases below drive shRunner (command_test.go), which drops the ssh
// options and host and runs the generated remote command string under the local
// /bin/sh: process lifetime, stdin delivery and stdout streaming can only be
// observed against a real process, not a canned script.

// requireShell skips a case that needs a real POSIX shell to observe process
// lifetime; the injected-runner cases below run everywhere.
func requireShell(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX shell available")
	}
}

func nextLine(t *testing.T, s *Session) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	line, err := s.NextLine(ctx)
	if err != nil {
		t.Fatalf("NextLine() = %v, want a stdout line", err)
	}
	return line
}

// PV-T1-001: the first stdout line is readable while the process is still
// alive, and the session ends only when its stdin is closed.
func TestSessionFirstLineArrivesWhileTheProcessLives(t *testing.T) {
	requireShell(t)

	ctx := t.Context()

	s, err := testClient(shRunner{}).StartSession(ctx, Command{
		Argv: []string{"sh", "-c", `printf 'ready\n'; while read -r line; do printf 'echo:%s\n' "$line"; done`},
	})
	if err != nil {
		t.Fatalf("StartSession() = %v", err)
	}

	if got := nextLine(t, s); got != "ready" {
		t.Fatalf("first line = %q, want %q", got, "ready")
	}
	if res, done := s.Exit(); done {
		t.Fatalf("session already exited after its first line: %+v", res)
	}

	// Stdin reaches the process: it echoes back what was written.
	if err := s.WriteLine("ping"); err != nil {
		t.Fatalf("WriteLine() = %v", err)
	}
	if got := nextLine(t, s); got != "echo:ping" {
		t.Fatalf("echo line = %q, want %q", got, "echo:ping")
	}

	// Closing stdin is the only release path: the read loop sees EOF and exits.
	res := s.Close()
	if res.Err != nil || res.Code != 0 {
		t.Fatalf("Close() = %+v, want code 0 and no error", res)
	}
}

// PV-T1-001 negative control: the liveness assertion above is only meaningful
// because a session read after its process has exited reports EOF rather than
// blocking or replaying.
func TestSessionReadAfterExitReportsEOF(t *testing.T) {
	requireShell(t)

	ctx := t.Context()

	s, err := testClient(shRunner{}).StartSession(ctx, Command{
		Argv: []string{"sh", "-c", `printf 'only\n'`},
	})
	if err != nil {
		t.Fatalf("StartSession() = %v", err)
	}
	if got := nextLine(t, s); got != "only" {
		t.Fatalf("line = %q, want %q", got, "only")
	}
	if res := s.Close(); res.Err != nil || res.Code != 0 {
		t.Fatalf("Close() = %+v, want code 0 and no error", res)
	}
	select {
	case _, ok := <-s.Lines():
		if ok {
			t.Fatal("Lines() delivered a line after the process exited")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Lines() never reported EOF after the process exited")
	}
}

// killedSessionRunner is killedRunner's session counterpart: it discards the
// remote command and starts a shell that reports readiness and then dies of
// SIGKILL, so the real internal/exec signal path is exercised.
//
// The shell is started directly rather than through shRunner's nested
// `sh -c 'sh -c ...'` on purpose: whether the outer shell execs the inner one
// (dying of the signal itself) or forks it (reporting 137 as an ordinary exit)
// is shell-dependent, and the Debian worker's dash and a developer's bash
// disagree. One level makes the process that is killed the process the session
// started, on every host.
type killedSessionRunner struct{}

func (killedSessionRunner) Run(ctx context.Context, c iexec.Cmd) (int, error) {
	return killedRunner{}.Run(ctx, c)
}

func (killedSessionRunner) Output(ctx context.Context, c iexec.Cmd) (string, int, error) {
	return killedRunner{}.Output(ctx, c)
}

func (killedSessionRunner) Start(ctx context.Context, c iexec.Cmd) (iexec.Process, error) {
	c.Argv = []string{"sh", "-c", `printf 'up\n'; kill -KILL $$`}
	return iexec.Start(ctx, c)
}

// PV-T1-002: a killed process's exit is observable through the non-blocking
// drain, which reports nothing while the process is alive.
func TestSessionExitDrainIsNonBlocking(t *testing.T) {
	requireShell(t)

	ctx := t.Context()

	s, err := testClient(killedSessionRunner{}).StartSession(ctx, Command{
		Argv: []string{"holder"},
	})
	if err != nil {
		t.Fatalf("StartSession() = %v", err)
	}
	defer s.Cancel()

	if got := nextLine(t, s); got != "up" {
		t.Fatalf("line = %q, want %q", got, "up")
	}

	deadline := time.Now().Add(10 * time.Second)
	var res SessionResult
	for {
		start := time.Now()
		r, done := s.Exit()
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("Exit() blocked for %v; it must drain rather than wait", elapsed)
		}
		if done {
			res = r
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("killed session never reported its exit")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if !IsTransportFailure(res.Err) {
		t.Fatalf("killed session err = %v (kind %v), want TransportAfterStart", res.Err, KindOf(res.Err))
	}
	if res.Code != ExitTransportAfterStart {
		t.Errorf("code = %d, want %d", res.Code, ExitTransportAfterStart)
	}
	if !iexec.IsSignaled(res.Err) {
		t.Errorf("err = %v, want it to wrap the signal cause", res.Err)
	}
	// The result is stable: a second drain reports the same outcome.
	if again, done := s.Exit(); !done || again.Code != res.Code {
		t.Errorf("second Exit() = %+v/%v, want the same result", again, done)
	}
}

// PV-T1-002 negative control for the drain: against a live process it must
// return promptly and report no exit.
func TestSessionExitDrainReportsNothingWhileAlive(t *testing.T) {
	requireShell(t)

	ctx := t.Context()

	s, err := testClient(shRunner{}).StartSession(ctx, Command{
		Argv: []string{"sh", "-c", `printf 'up\n'; while read -r _; do :; done`},
	})
	if err != nil {
		t.Fatalf("StartSession() = %v", err)
	}
	defer s.Cancel()

	if got := nextLine(t, s); got != "up" {
		t.Fatalf("line = %q, want %q", got, "up")
	}
	start := time.Now()
	if res, done := s.Exit(); done {
		t.Fatalf("Exit() reported %+v for a live session", res)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Exit() took %v against a live process", elapsed)
	}
}

// PV-T1-002: everything the process wrote before exiting is delivered before
// the exit becomes final, so the reap cannot swallow a holder's last line.
func TestSessionDrainsStdoutBeforeTheExitIsFinal(t *testing.T) {
	requireShell(t)

	ctx := t.Context()

	s, err := testClient(shRunner{}).StartSession(ctx, Command{
		Argv: []string{"sh", "-c", `i=0; while [ $i -lt 200 ]; do printf 'line-%d\n' "$i"; i=$((i+1)); done`},
	})
	if err != nil {
		t.Fatalf("StartSession() = %v", err)
	}

	// Give the process time to exit before a single line is read: the exit must
	// still not be reported final until the pipe has been drained.
	time.Sleep(200 * time.Millisecond)

	var got []string
	done := make(chan SessionResult, 1)
	go func() { done <- s.Close() }()
	for line := range s.Lines() {
		got = append(got, line)
	}
	res := <-done

	if len(got) != 200 {
		t.Fatalf("delivered %d lines, want 200", len(got))
	}
	if got[199] != "line-199" {
		t.Errorf("last line = %q, want %q", got[199], "line-199")
	}
	if res.Err != nil || res.Code != 0 {
		t.Fatalf("Close() = %+v, want code 0 and no error", res)
	}
}

// sessionFakeRunner answers both Run and StartSession from one scripted
// outcome, so a session's classification can be compared against Run's for the
// identical underlying process result.
type sessionFakeRunner struct {
	mu    sync.Mutex
	calls []iexec.Cmd

	code int
	err  error
}

func (f *sessionFakeRunner) record(c iexec.Cmd) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

func (f *sessionFakeRunner) argvAt(t *testing.T, i int) []string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.calls) {
		t.Fatalf("only %d runner calls recorded, want at least %d", len(f.calls), i+1)
	}
	return f.calls[i].Argv
}

func (f *sessionFakeRunner) Run(_ context.Context, c iexec.Cmd) (int, error) {
	f.record(c)
	return f.code, f.err
}

func (f *sessionFakeRunner) Output(_ context.Context, c iexec.Cmd) (string, int, error) {
	f.record(c)
	return "", f.code, f.err
}

func (f *sessionFakeRunner) Start(_ context.Context, c iexec.Cmd) (iexec.Process, error) {
	f.record(c)
	if iexec.IsStartFailure(f.err) {
		return nil, f.err
	}
	exit := make(chan iexec.Result, 1)
	exit <- iexec.Result{Code: f.code, Err: f.err}
	close(exit)
	return staticProcess{exit: exit}, nil
}

type staticProcess struct{ exit chan iexec.Result }

func (p staticProcess) Exit() <-chan iexec.Result { return p.exit }

// PV-T1-002: a start failure, a cancellation and an exit 255 are classified for
// a session exactly as Client.Run classifies them.
func TestSessionClassificationMatchesRun(t *testing.T) {
	tests := []struct {
		name string
		code int
		err  error
	}{
		{
			name: "start failure",
			code: iexec.ExitStartFailure,
			err:  &iexec.StartError{Argv: []string{"ssh"}, Err: errors.New("no such file")},
		},
		{
			name: "cancellation",
			code: iexec.ExitUnknown,
			err:  &iexec.CancelError{Argv: []string{"ssh"}, Err: context.Canceled},
		},
		{
			name: "ssh transport exit 255",
			code: sshTransportExit,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := Command{Dir: "/remote/ws", Argv: []string{"holder"}}

			runFake := &sessionFakeRunner{code: tc.code, err: tc.err}
			wantCode, wantErr := testClient(runFake).Run(context.Background(), cmd)

			sessFake := &sessionFakeRunner{code: tc.code, err: tc.err}
			ctx := t.Context()

			s, err := testClient(sessFake).StartSession(ctx, cmd)
			var gotCode int
			var gotErr error
			if err != nil {
				if s != nil {
					t.Fatal("StartSession returned both a session and an error")
				}
				gotCode, gotErr = KindOf(err).ExitCode(), err
			} else {
				res := s.Wait()
				gotCode, gotErr = res.Code, res.Err
			}

			if KindOf(gotErr) != KindOf(wantErr) {
				t.Errorf("session kind = %v, Run kind = %v", KindOf(gotErr), KindOf(wantErr))
			}
			if gotCode != wantCode {
				t.Errorf("session code = %d, Run code = %d", gotCode, wantCode)
			}
			if (gotErr == nil) != (wantErr == nil) {
				t.Errorf("session err = %v, Run err = %v", gotErr, wantErr)
			}
			if wantErr != nil && !errors.Is(gotErr, errors.Unwrap(wantErr)) && !strings.Contains(gotErr.Error(), "ssh exited 255") {
				t.Errorf("session err = %v does not carry Run's cause %v", gotErr, wantErr)
			}
		})
	}
}

// PV-T1-002: the ssh argv a session builds is byte-identical to the one Run
// builds for the same host and options — no pty request, no extra option.
func TestSessionArgvMatchesRunApartFromTheRemoteCommand(t *testing.T) {
	fake := &sessionFakeRunner{}
	c := testClient(fake)

	if _, err := c.Run(context.Background(), Command{Dir: "/remote/ws", Argv: []string{"make", "test"}}); err != nil {
		t.Fatalf("Run() = %v", err)
	}

	ctx := t.Context()
	s, err := c.StartSession(ctx, Command{Dir: "/remote/ws", Argv: []string{"holder"}})
	if err != nil {
		t.Fatalf("StartSession() = %v", err)
	}
	defer s.Cancel()

	runArgv := fake.argvAt(t, 0)
	sessionArgv := fake.argvAt(t, 1)
	if len(runArgv) != len(sessionArgv) {
		t.Fatalf("session argv %q differs in length from run argv %q", sessionArgv, runArgv)
	}
	for i := range runArgv[:len(runArgv)-1] {
		if runArgv[i] != sessionArgv[i] {
			t.Errorf("argv[%d] = %q, want %q (as Run builds it)", i, sessionArgv[i], runArgv[i])
		}
	}
	for _, arg := range sessionArgv {
		if arg == "-t" || arg == "-tt" {
			t.Errorf("session argv %q requests a pty", sessionArgv)
		}
	}
}
