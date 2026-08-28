package main

import (
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The in-process harness. The integration tests in integration_test.go execute
// the built binary, which proves the wiring end to end but exercises none of
// this package's code inside the test binary. The tests that use this harness
// call run() and its helpers directly instead, so the command pipeline is
// covered without a network.
//
// Two properties make that safe. First, every invocation runs with a private
// HOME, XDG_CONFIG_HOME and XDG_CACHE_HOME, so no test can read or write the
// developer's rexec configuration, ssh configuration or workspace locks.
// Second, `ssh` and `rsync` are resolved through PATH by internal/exec, so a
// temporary directory holding two shell scripts of those names — prepended to
// PATH — intercepts every transport call. No test ever contacts a real host.

// fakeHost is the SSH alias the in-process tests configure. It is never
// resolved: the fake ssh script below answers before any name lookup happens.
const fakeHost = "rexec-fake-host.invalid"

// fakeSSH stands in for the OpenSSH client. internal/remote always builds
// `ssh [-o ...] HOST COMMAND`, so the last argument is the remote command
// string; executing it locally gives the probes (`$HOME`, `nproc`, `test -w`,
// `df`) realistic answers and lets a requested command actually run.
//
// Commands that would mutate a real host or read host-specific state — sudo,
// dnf, apt-get, rpm, dpkg-query, /etc/os-release — are answered from canned data
// instead of being executed, both for hermeticity and because running the local machine's dnf
// from a test would be unacceptable. Each REXEC_TEST_* variable switches one
// canned answer so a test can drive a specific failure path.
//
// Patterns match on the command name alone: internal/shell quotes every
// argument that is not provably inert, so an option like -Pk arrives as '-Pk'
// and a pattern spelling the full command line would silently never match.
const fakeSSH = `#!/bin/sh
set -u
for cmd; do :; done
printf '%s\n' "$cmd" >> "$REXEC_TEST_SSH_LOG"
# The whole local argv goes to a second log, because the client options — -t
# above all — are invisible in the remote command string the first one keeps.
printf '%s\n' "$*" >> "$REXEC_TEST_SSH_ARGV_LOG"

if [ -n "${REXEC_TEST_SSH_FAIL:-}" ]; then
	printf 'fake ssh: %s: no route to host\n' "$cmd" >&2
	exit 255
fi

# REXEC_TEST_SSH_FAIL_MATCH drops the connection for one kind of command only,
# which is how a test reaches the failure handling of a single pipeline step
# without disturbing the steps that precede it.
case "$cmd" in
${REXEC_TEST_SSH_FAIL_MATCH:-@never@})
	printf 'fake ssh: %s: connection lost\n' "$cmd" >&2
	exit 255
	;;
esac

# REXEC_TEST_SSH_KILL_MATCH kills this client process for one kind of command,
# reproducing an ssh client killed locally while the remote command is still
# running. Unlike an exit status, the death is not something the remote side
# reported, so rexec must not pass 128+N off as the command's own answer.
case "$cmd" in
${REXEC_TEST_SSH_KILL_MATCH:-@never@})
	kill -KILL $$
	;;
esac

case "$cmd" in
*sudo*|*dnf*)
	printf 'fake dnf: %s\n' "$cmd"
	exit "${REXEC_TEST_DNF_EXIT:-0}"
	;;
"rpm "*)
	printf '%s' "${REXEC_TEST_RPM_OUT:-}"
	exit 0
	;;
"dpkg-query "*)
	printf '%s' "${REXEC_TEST_DPKG_OUT:-}"
	exit 0
	;;
*apt-get*)
	printf 'fake apt-get: %s\n' "$cmd"
	exit "${REXEC_TEST_APT_EXIT:-0}"
	;;
*/etc/os-release*)
	# REXEC_TEST_OS_RELEASE replaces the whole file, which is how a test reaches
	# the parse-failure path; REXEC_TEST_OS_ID only varies the distribution of an
	# otherwise well-formed file.
	if [ -n "${REXEC_TEST_OS_RELEASE:-}" ]; then
		printf '%s' "$REXEC_TEST_OS_RELEASE"
		exit 0
	fi
	printf 'ID=%s\nVERSION_ID=42\nPRETTY_NAME="Fedora Linux 42 (Test)"\n' "${REXEC_TEST_OS_ID:-fedora}"
	exit 0
	;;
"df "*)
	if [ -n "${REXEC_TEST_DF_OUT:-}" ]; then
		printf '%s' "$REXEC_TEST_DF_OUT"
		exit 0
	fi
	;;
nproc|getconf*)
	if [ -n "${REXEC_TEST_NO_CPU:-}" ]; then
		printf 'fake ssh: cpu probe disabled\n' >&2
		exit 1
	fi
	;;
*'$HOME'*)
	if [ -n "${REXEC_TEST_BAD_HOME:-}" ]; then
		printf 'not/absolute'
		exit 0
	fi
	;;
esac

eval "$cmd"
`

// fakeRsync stands in for rsync. It transfers nothing: the tests that use it
// assert on rexec's convergence and error handling, not on rsync's own
// behaviour, which internal/sync covers against the real binary.
//
// Push and pull are told apart by --delete, which BuildArgs always emits and
// BuildPullArgs deliberately never does, so a test can fail one direction
// without disturbing the other. A silent itemize report is what rexec reads as
// a quiescent tree, so the default behaviour converges on the second pass.
const fakeRsync = `#!/bin/sh
set -u
printf '%s\n' "$*" >> "$REXEC_TEST_RSYNC_LOG"
case "$*" in
*--delete*)
	# REXEC_TEST_RSYNC_KILL reproduces a transfer killed locally mid-flight,
	# which reaches rexec as a signal death rather than an rsync exit status.
	if [ -n "${REXEC_TEST_RSYNC_KILL:-}" ]; then
		kill -KILL $$
	fi
	case "$*" in
	*--itemize-changes*)
		if [ -n "${REXEC_TEST_RSYNC_CHURN:-}" ]; then
			printf '>f+++++++++ changed-file\n'
		fi
		;;
	esac
	exit "${REXEC_TEST_RSYNC_EXIT:-0}"
	;;
*)
	exit "${REXEC_TEST_RSYNC_PULL_EXIT:-0}"
	;;
esac
`

// inproc is a sandbox prepared for calling run() inside the test binary: the
// process environment, working directory and PATH are all redirected for the
// duration of the test.
type inproc struct {
	sandbox

	// bin holds the fake transports and any per-test fake command; it is the
	// first entry on PATH.
	bin string

	sshLog     string
	sshArgvLog string
	rsyncLog   string

	// output returns everything written to os.Stdout and os.Stderr since the
	// harness was created.
	output func() (stdout, stderr string)
}

// newInproc builds the sandbox, redirects the environment into it, installs the
// fake transports, captures the standard streams, and writes a default
// configuration pointing at fakeHost.
//
// It uses t.Setenv and t.Chdir, so tests built on it must not call t.Parallel.
func newInproc(t *testing.T) *inproc {
	t.Helper()

	s := newSandbox(t)
	p := &inproc{
		sandbox:    s,
		bin:        t.TempDir(),
		sshLog:     filepath.Join(t.TempDir(), "ssh.log"),
		sshArgvLog: filepath.Join(t.TempDir(), "ssh-argv.log"),
		rsyncLog:   filepath.Join(t.TempDir(), "rsync.log"),
	}

	t.Setenv("HOME", s.home)
	t.Setenv("XDG_CONFIG_HOME", s.config)
	t.Setenv("XDG_CACHE_HOME", s.cache)
	t.Setenv("REXEC_TEST_SSH_LOG", p.sshLog)
	t.Setenv("REXEC_TEST_SSH_ARGV_LOG", p.sshArgvLog)
	t.Setenv("REXEC_TEST_RSYNC_LOG", p.rsyncLog)
	t.Setenv("PATH", p.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(s.repo)

	p.script(t, "ssh", fakeSSH)
	p.script(t, "rsync", fakeRsync)
	p.output = captureStdio(t)
	redirectStdin(t)
	discardDefaultLogger(t)
	p.hostConfig(t, "")
	return p
}

// redirectStdin points os.Stdin at an empty regular file for the rest of the
// test.
//
// It reads as immediate EOF, and — deliberately — is not a character device.
// `go test` hands the test binary /dev/null, which is one, so without this the
// terminal detection that decides whether `rexec setup` may prompt for a sudo
// password would answer differently depending on how the suite was launched.
func redirectStdin(t *testing.T) {
	t.Helper()
	f := createTemp(t, filepath.Join(t.TempDir(), "stdin"))
	t.Cleanup(func() { _ = f.Close() })
	setStdin(t, f)
}

// setStdin swaps os.Stdin for the rest of the test.
func setStdin(t *testing.T, f *os.File) {
	t.Helper()
	previous := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = previous })
}

// terminalStdin gives the test an operator's terminal on stdin.
//
// It must be a real terminal, not os.DevNull: stdinIsTerminal is an isatty(3)
// since M9, and /dev/null — a character device that no operator can answer on —
// is exactly the case that must now read as unattended. A pty master is the
// only terminal a `go test` process can rely on being able to open; nothing
// ever reads from it, so no test can block on it.
func terminalStdin(t *testing.T) {
	t.Helper()
	f, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pty available to stand in for an operator's terminal: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	setStdin(t, f)
}

// discardDefaultLogger silences the package-level logger for helpers called
// outside run(), which installs its own handler. Without it every direct call
// to newApp writes its diagnostics to the test binary's real stderr.
func discardDefaultLogger(t *testing.T) {
	t.Helper()
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
}

// restrictPATH replaces PATH with a directory holding only the fake ssh and
// shims for git and sh, for the rest of the test.
//
// It is how a test removes rsync and the remote checks' probe targets at once:
// the fake transport executes remote commands with this same PATH, so a tool
// absent here is absent on both sides.
func restrictPATH(t *testing.T) {
	t.Helper()

	restricted := &inproc{bin: t.TempDir()}
	restricted.script(t, "ssh", fakeSSH)

	// git and sh are shimmed by absolute path: workspace discovery and the
	// remote-home probe both run before any check and would otherwise fail
	// first, hiding the check failures the test is about.
	for _, name := range []string{"git", "sh"} {
		real, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s is required: %v", name, err)
		}
		restricted.script(t, name, "#!/bin/sh\nexec "+real+" \"$@\"\n")
	}
	t.Setenv("PATH", restricted.bin)
}

// script installs an executable shell script called name in the harness's bin
// directory, shadowing any system command of the same name.
func (p *inproc) script(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(p.bin, name), []byte(body), 0o700); err != nil { // #nosec G306 -- the script must be executable by the test's own user.
		t.Fatalf("install fake %s: %v", name, err)
	}
}

// hostConfig writes the user configuration, pointing rexec at the fake host with a
// one-second connect timeout and appending any extra TOML the test needs.
func (p *inproc) hostConfig(t *testing.T, extra string) {
	t.Helper()
	p.writeConfig(t, "[default]\nhost = \""+fakeHost+"\"\n\n[ssh]\nconnect_timeout_seconds = 1\n"+extra)
}

// sshCommands returns every remote command string the fake ssh has been asked
// to run, which is how a test asserts that a command reached (or never reached)
// the transport.
func (p *inproc) sshCommands(t *testing.T) string {
	t.Helper()
	return readLog(t, p.sshLog)
}

// sshArgvs returns every complete local ssh argv the fake ssh has been invoked
// with, which is how a test asserts on client options such as -t.
func (p *inproc) sshArgvs(t *testing.T) string {
	t.Helper()
	return readLog(t, p.sshArgvLog)
}

// rsyncCommands returns every rsync argv the fake rsync has seen.
func (p *inproc) rsyncCommands(t *testing.T) string {
	t.Helper()
	return readLog(t, p.rsyncLog)
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- the path is the harness's own temporary log.
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// captureStdio redirects os.Stdout and os.Stderr into temporary files for the
// rest of the test and returns an accessor for what was written.
//
// Files rather than pipes: the commands under test stream directly into these
// descriptors, and a pipe would deadlock as soon as one filled its buffer.
func captureStdio(t *testing.T) func() (string, string) {
	t.Helper()

	dir := t.TempDir()
	outFile := createTemp(t, filepath.Join(dir, "stdout"))
	errFile := createTemp(t, filepath.Join(dir, "stderr"))

	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outFile, errFile
	t.Cleanup(func() {
		os.Stdout, os.Stderr = oldOut, oldErr
		_ = outFile.Close()
		_ = errFile.Close()
	})

	return func() (string, string) {
		return readLog(t, outFile.Name()), readLog(t, errFile.Name())
	}
}

func createTemp(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600) // #nosec G304 -- the path is inside the test's own temporary directory.
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	return f
}
