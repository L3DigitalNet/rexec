//go:build loopback && linux

// Package sshtest is loopback-harness-v1: a real OpenSSH server and client
// pair, private to one test, against which rexec's transport assumptions and
// later its multiplexed transport are proven with the system binaries rather
// than fakes.
//
// Start launches an unprivileged sshd on 127.0.0.1 at an ephemeral port with
// a freshly generated host key and an authorized client key, logs every
// accepted connection to a private file, and writes a client configuration
// that tests pass to ssh with -F. Connections reports how many TCP
// connections the server has accepted, which is the observable the
// connection-count proofs assert on.
//
// Requirements, each load-bearing:
//   - Linux: ProcessesMentioning reads /proc, and the bind-length proofs are
//     about Linux's 108-byte sun_path.
//   - An OpenSSH server binary at an absolute path. sshd refuses to re-exec
//     itself from a relative path, and Start skips — with the reason, never a
//     silent pass — only when no server binary exists (plan D-012).
//   - ssh and ssh-keygen on PATH. Their absence fails the test rather than
//     skipping: a host with sshd but no client is a broken environment, not
//     an unsupported one.
//   - The build tag `loopback` (D-012): the default `make go-check` never
//     compiles this package, so the gate stays hermetic, and the suite is an
//     explicit command where the plan requires it.
//
// Isolation invariants. The harness never reads or writes the developer's
// ~/.ssh and never touches system SSH state:
//   - Every client invocation carries -F. OpenSSH resolves the user
//     configuration from the password-database home directory, not $HOME, so
//     overriding $HOME would not isolate anything; -F replaces both the user
//     and the system-wide client configuration.
//   - Inside that file, every client default that would resolve under
//     ~/.ssh is pinned to the harness directory or disabled: IdentityFile with
//     IdentitiesOnly, IdentityAgent none, UserKnownHostsFile, and
//     GlobalKnownHostsFile /dev/null with strict host-key checking against the
//     harness's own known_hosts.
//   - The server's AuthorizedKeysFile, HostKey, and log are temporary files,
//     and PermitUserRC no stops sshd from running the user's ~/.ssh/rc.
//   - sshd listens only on 127.0.0.1 and runs as the invoking user, which is
//     also the only user it can authenticate (AllowUsers pins that).
//   - sshd and every background client are killed and reaped on test cleanup;
//     t.Cleanup's last-in-first-out order runs that before the temporary
//     directory holding their keys and sockets is removed.
package sshtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Alias is the Host name the harness configuration declares; tests use it as
// the ssh destination exactly as rexec uses a configured alias.
const Alias = "loopback"

const (
	commandTimeout = 30 * time.Second
	startTimeout   = 10 * time.Second
	stopTimeout    = 5 * time.Second
	portAttempts   = 5
)

// serverBinaries lists where an OpenSSH server is installed on the supported
// Linux hosts. Only absolute paths qualify; see the package requirements.
var serverBinaries = []string{"/usr/sbin/sshd", "/usr/local/sbin/sshd", "/sbin/sshd"}

// Server is one running loopback sshd and the client configuration that
// reaches it.
type Server struct {
	// Alias is the ssh destination the configuration files declare.
	Alias string
	// ConfigPath is the base client configuration; pass it with -F.
	ConfigPath string
	// Port is the loopback port sshd listens on.
	Port int

	dir        string
	user       string
	sshPath    string
	logPath    string
	clientKey  string
	knownHosts string
}

// Result is the outcome of one finished client process. ExitCode is -1 when
// the process was killed by a signal, including the harness's own timeout.
type Result struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// Background is a client process started without waiting for it, such as a
// foreground multiplexing master.
type Background struct {
	cmd        *exec.Cmd
	done       chan struct{}
	waitErr    error
	stdoutPath string
	stderrPath string
}

// Start launches a loopback sshd for t and registers its teardown. It skips t
// when no OpenSSH server binary is installed and fails t on any other setup
// problem.
func Start(t testing.TB) *Server {
	t.Helper()
	sshd := findServer()
	if sshd == "" {
		t.Skipf("sshtest: no OpenSSH server binary at any of %v; the loopback proofs need a real sshd", serverBinaries)
	}
	sshPath := lookAbs(t, "ssh")
	keygen := lookAbs(t, "ssh-keygen")
	current, err := user.Current()
	if err != nil {
		t.Fatalf("sshtest: current user: %v", err)
	}

	dir := t.TempDir()
	s := &Server{
		Alias:      Alias,
		dir:        dir,
		user:       current.Username,
		sshPath:    sshPath,
		logPath:    filepath.Join(dir, "sshd.log"),
		clientKey:  filepath.Join(dir, "client_key"),
		knownHosts: filepath.Join(dir, "known_hosts"),
	}
	hostKey := filepath.Join(dir, "host_key")
	for _, key := range []string{hostKey, s.clientKey} {
		res := RunCommand(t, keygen, "-q", "-t", "ed25519", "-N", "", "-C", "sshtest", "-f", key)
		if res.ExitCode != 0 {
			t.Fatalf("sshtest: ssh-keygen -f %s = exit %d: %s", key, res.ExitCode, res.Stderr)
		}
	}
	clientPub := readFile(t, s.clientKey+".pub")
	authorized := filepath.Join(dir, "authorized_keys")
	writeFile(t, authorized, clientPub)

	s.Port = s.startServer(t, sshd, hostKey, authorized)
	hostPub := strings.TrimSpace(readFile(t, hostKey+".pub"))
	writeFile(t, s.knownHosts, fmt.Sprintf("[127.0.0.1]:%d %s\n", s.Port, hostPub))
	s.ConfigPath = s.WriteConfig(t, "ssh_config")
	return s
}

// startServer runs sshd in the foreground on a free loopback port and returns
// that port once sshd has logged that it is listening.
//
// The port is found by binding :0 and releasing it, so another process can
// take it before sshd binds; a bind failure is therefore retried on a new
// port rather than reported. Readiness is read from sshd's own log instead of
// probing the port, because a probe connection would be logged as an accepted
// connection and corrupt the counts tests assert on.
func (s *Server) startServer(t testing.TB, sshd, hostKey, authorized string) int {
	t.Helper()
	var lastLog string
	for attempt := range portAttempts {
		port := freePort(t)
		config := filepath.Join(s.dir, "sshd_config")
		writeFile(t, config, strings.Join([]string{
			"ListenAddress 127.0.0.1",
			"Port " + strconv.Itoa(port),
			"HostKey " + hostKey,
			"AuthorizedKeysFile " + authorized,
			"AuthorizedPrincipalsFile none",
			"AllowUsers " + s.user,
			// PAM needs root, so an unprivileged sshd runs without it (some
			// distribution builds log a harmless warning about this).
			// StrictModes would reject the authorized-keys file because an
			// ancestor such as /tmp is world-writable.
			"UsePAM no",
			"StrictModes no",
			"PidFile none",
			"PermitUserRC no",
			"PermitUserEnvironment no",
			"PasswordAuthentication no",
			"KbdInteractiveAuthentication no",
			"PubkeyAuthentication yes",
			"X11Forwarding no",
			"PrintMotd no",
			"PrintLastLog no",
			// VERBOSE is the lowest level that logs "Connection from" for
			// every accepted TCP connection, which Connections counts.
			"LogLevel VERBOSE",
		}, "\n")+"\n")
		if err := os.Remove(s.logPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("sshtest: reset log: %v", err)
		}

		// #nosec G204 -- sshd is one of the fixed absolute serverBinaries.
		cmd := exec.Command(sshd, "-D", "-f", config, "-E", s.logPath)
		out, err := os.Create(filepath.Join(s.dir, "sshd.out"))
		if err != nil {
			t.Fatalf("sshtest: %v", err)
		}
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			closeQuietly(t, out)
			t.Fatalf("sshtest: start %s: %v", sshd, err)
		}
		closeQuietly(t, out)
		done := make(chan struct{})
		var waitErr error
		go func() {
			waitErr = cmd.Wait()
			close(done)
		}()

		listening := fmt.Sprintf("Server listening on 127.0.0.1 port %d.", port)
		deadline := time.Now().Add(startTimeout)
		for {
			lastLog = readOptional(t, s.logPath)
			if strings.Contains(lastLog, listening) {
				t.Cleanup(func() { stopProcess(t, cmd, done) })
				return port
			}
			exited := false
			select {
			case <-done:
				exited = true
			case <-time.After(20 * time.Millisecond):
			}
			if exited {
				lastLog = fmt.Sprintf("%s%s(sshd: %v)\n", readOptional(t, s.logPath), readOptional(t, filepath.Join(s.dir, "sshd.out")), waitErr)
				break
			}
			if time.Now().After(deadline) {
				stopProcess(t, cmd, done)
				t.Fatalf("sshtest: sshd not listening after %v; log:\n%s", startTimeout, lastLog)
			}
		}
		if !strings.Contains(lastLog, "Address already in use") {
			t.Fatalf("sshtest: sshd exited during startup (attempt %d); log:\n%s", attempt+1, lastLog)
		}
	}
	t.Fatalf("sshtest: sshd could not bind a free port in %d attempts; last log:\n%s", portAttempts, lastLog)
	return 0
}

// WriteConfig writes a client configuration file named name in the harness
// directory and returns its path. The file declares Host Alias with the
// harness's isolation settings; directives are emitted first in that block, so
// under OpenSSH's first-obtained-value rule they win over the harness
// defaults, while command-line -o options still win over both.
func (s *Server) WriteConfig(t testing.TB, name string, directives ...string) string {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "Host %s\n", s.Alias)
	for _, d := range directives {
		fmt.Fprintf(&b, "  %s\n", d)
	}
	for _, d := range []string{
		"HostName 127.0.0.1",
		"Port " + strconv.Itoa(s.Port),
		"User " + s.user,
		"IdentityFile " + s.clientKey,
		"IdentitiesOnly yes",
		"IdentityAgent none",
		"UserKnownHostsFile " + s.knownHosts,
		"GlobalKnownHostsFile /dev/null",
		"StrictHostKeyChecking yes",
		"CheckHostIP no",
		"UpdateHostKeys no",
		"BatchMode yes",
		"PreferredAuthentications publickey",
		"ConnectTimeout 10",
		"RequestTTY no",
		"ForwardAgent no",
		"ForwardX11 no",
	} {
		fmt.Fprintf(&b, "  %s\n", d)
	}
	path := filepath.Join(s.dir, name)
	// ssh rejects a configuration file writable by group or other.
	writeFile(t, path, b.String())
	return path
}

// Run runs the real ssh client with -F config followed by args, waits for it,
// and returns its outcome. It fails t only when the client cannot be run at
// all; every exit status is the caller's to judge.
func (s *Server) Run(t testing.TB, config string, args ...string) Result {
	t.Helper()
	return RunCommand(t, s.sshPath, append([]string{"-F", config}, args...)...)
}

// StartSSH starts the real ssh client with -F config followed by args without
// waiting for it. The process is killed and reaped on test cleanup if it is
// still running.
//
// Output goes to files rather than pipes: a client that daemonizes (the
// ControlPersist failure mode TestCommandLineBeatsUserConfigMaster guards)
// would otherwise hold the pipe open and hang Wait for its whole persistence.
func (s *Server) StartSSH(t testing.TB, config string, args ...string) *Background {
	t.Helper()
	dir, err := os.MkdirTemp(s.dir, "client-")
	if err != nil {
		t.Fatalf("sshtest: %v", err)
	}
	b := &Background{
		done:       make(chan struct{}),
		stdoutPath: filepath.Join(dir, "stdout"),
		stderrPath: filepath.Join(dir, "stderr"),
	}
	stdout, err := os.Create(b.stdoutPath)
	if err != nil {
		t.Fatalf("sshtest: %v", err)
	}
	defer closeQuietly(t, stdout)
	stderr, err := os.Create(b.stderrPath)
	if err != nil {
		t.Fatalf("sshtest: %v", err)
	}
	defer closeQuietly(t, stderr)

	// #nosec G204 -- the harness's own resolved ssh binary with test-chosen arguments.
	b.cmd = exec.Command(s.sshPath, append([]string{"-F", config}, args...)...)
	b.cmd.Stdout, b.cmd.Stderr = stdout, stderr
	if err := b.cmd.Start(); err != nil {
		t.Fatalf("sshtest: start ssh %v: %v", args, err)
	}
	go func() {
		b.waitErr = b.cmd.Wait()
		close(b.done)
	}()
	t.Cleanup(func() { stopProcess(t, b.cmd, b.done) })
	return b
}

// WaitMasterReady waits until the master b answers `ssh -O check` on
// controlPath, failing t if b exits first or the wait exceeds the start
// timeout.
func (s *Server) WaitMasterReady(t testing.TB, b *Background, config, controlPath string) {
	t.Helper()
	deadline := time.Now().Add(startTimeout)
	for {
		if b.Exited() {
			res := b.result()
			t.Fatalf("sshtest: master exited with %d before ready; stderr:\n%s", res.ExitCode, res.Stderr)
		}
		check := s.Run(t, config, "-o", "ControlPath="+controlPath, "-O", "check", s.Alias)
		if check.ExitCode == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("sshtest: master not ready after %v; last -O check stderr: %s", startTimeout, check.Stderr)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Connections returns how many TCP connections sshd has accepted so far, from
// its "Connection from" log lines. sshd logs that line when it accepts a
// connection, before key exchange, so a client that exited successfully has
// always been counted; proving that a failed client was not counted needs a
// later successful connection as an ordering barrier.
func (s *Server) Connections(t testing.TB) int {
	t.Helper()
	n := 0
	for line := range strings.SplitSeq(readFile(t, s.logPath), "\n") {
		if strings.HasPrefix(line, "Connection from ") {
			n++
		}
	}
	return n
}

// ShimDir returns a new directory holding an executable named ssh that runs
// the real client with -F ConfigPath prepended to its arguments. Placing it
// first on PATH lets a test drive rexec's own unmodified argv at the harness:
// rexec passes no -F, and without one OpenSSH would read the developer's real
// configuration. The shim adds only -F, so every behavior under test is the
// real client's.
func (s *Server) ShimDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp(s.dir, "shim-")
	if err != nil {
		t.Fatalf("sshtest: %v", err)
	}
	script := fmt.Sprintf("#!/bin/sh\nexec %s -F %s \"$@\"\n", shellQuote(s.sshPath), shellQuote(s.ConfigPath))
	path := filepath.Join(dir, "ssh")
	writeFile(t, path, script)
	// #nosec G302 -- the shim must be executable; it lives in the test's private directory.
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatalf("sshtest: %v", err)
	}
	return dir
}

// Exited reports whether the process has exited.
func (b *Background) Exited() bool {
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

// Wait waits up to timeout for the process to exit and returns its outcome,
// failing t on timeout.
func (b *Background) Wait(t testing.TB, timeout time.Duration) Result {
	t.Helper()
	select {
	case <-b.done:
		return b.result()
	case <-time.After(timeout):
		t.Fatalf("sshtest: %v did not exit within %v", b.cmd.Args, timeout)
		return Result{}
	}
}

// result is valid only after done is closed, which orders the waitErr and
// ProcessState writes before these reads. A Wait error that is not a plain
// exit status is appended to Stderr rather than lost.
func (b *Background) result() Result {
	stderr := readFileNoTest(b.stderrPath)
	var exitErr *exec.ExitError
	if b.waitErr != nil && !errors.As(b.waitErr, &exitErr) {
		stderr += fmt.Sprintf("\n<sshtest: wait: %v>", b.waitErr)
	}
	return Result{
		ExitCode: b.cmd.ProcessState.ExitCode(),
		Stdout:   readFileNoTest(b.stdoutPath),
		Stderr:   stderr,
	}
}

// RunCommand runs name with args under the harness's command timeout and
// returns its outcome, failing t only when the process cannot be run.
func RunCommand(t testing.TB, name string, args ...string) Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	// #nosec G204 -- test-chosen program and arguments.
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// A client that leaves a daemonized descendant holding the output pipes
	// must not hang the test; after this delay Wait returns regardless.
	cmd.WaitDelay = stopTimeout
	err := cmd.Run()
	if cmd.ProcessState == nil {
		t.Fatalf("sshtest: run %s %v: %v", name, args, err)
	}
	if ctx.Err() != nil {
		t.Errorf("sshtest: %s %v timed out after %v", name, args, commandTimeout)
	}
	return Result{ExitCode: cmd.ProcessState.ExitCode(), Stdout: stdout.String(), Stderr: stderr.String()}
}

// ShortDir returns a new private directory directly under /tmp, removed on
// cleanup. Control-socket tests need it because their paths are
// length-bounded: the test runner's temporary directory follows $TMPDIR,
// which rexec's worker sets to a long per-workspace path that alone could
// exceed the 90-byte budget under test.
func ShortDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sshtest-")
	if err != nil {
		t.Fatalf("sshtest: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("sshtest: remove %s: %v", dir, err)
		}
	})
	return dir
}

// ProcessesMentioning returns the pids of live processes, other than the
// caller, with token in any command-line argument. Tests give every client a
// private path on its command line, so a process left behind — such as a
// master ControlPersist backgrounded — is found by that path.
func ProcessesMentioning(t testing.TB, token string) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatalf("sshtest: read /proc: %v", err)
	}
	self := os.Getpid()
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		// A process can exit between ReadDir and this read; a vanished
		// process is correctly not reported.
		data, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline")) // #nosec G304 -- /proc entry.
		if err != nil {
			continue
		}
		for arg := range bytes.SplitSeq(data, []byte{0}) {
			if bytes.Contains(arg, []byte(token)) {
				pids = append(pids, pid)
				break
			}
		}
	}
	return pids
}

func findServer() string {
	for _, path := range serverBinaries {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return path
		}
	}
	return ""
}

func lookAbs(t testing.TB, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("sshtest: %s not found on PATH: %v", name, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("sshtest: %v", err)
	}
	return abs
}

func freePort(t testing.TB) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("sshtest: find free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("sshtest: %v", err)
	}
	return port
}

// stopProcess terminates cmd and waits for done, escalating to SIGKILL. Both
// signals tolerate a process that already exited.
func stopProcess(t testing.TB, cmd *exec.Cmd, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
		return
	default:
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("sshtest: SIGTERM %v: %v", cmd.Args, err)
	}
	select {
	case <-done:
		return
	case <-time.After(stopTimeout):
	}
	if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("sshtest: SIGKILL %v: %v", cmd.Args, err)
	}
	select {
	case <-done:
	case <-time.After(stopTimeout):
		t.Errorf("sshtest: %v not reaped after SIGKILL", cmd.Args)
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func writeFile(t testing.TB, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("sshtest: %v", err)
	}
}

func readFile(t testing.TB, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- harness-private file.
	if err != nil {
		t.Fatalf("sshtest: %v", err)
	}
	return string(data)
}

// readOptional reads a file that may not exist yet, such as sshd's log
// before its first line.
func readOptional(t testing.TB, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- harness-private file.
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sshtest: %v", err)
	}
	return string(data)
}

func readFileNoTest(path string) string {
	data, err := os.ReadFile(path) // #nosec G304 -- harness-private file.
	if err != nil {
		return fmt.Sprintf("<unreadable %s: %v>", path, err)
	}
	return string(data)
}

func closeQuietly(t testing.TB, f *os.File) {
	t.Helper()
	if err := f.Close(); err != nil {
		t.Errorf("sshtest: close %s: %v", f.Name(), err)
	}
}
