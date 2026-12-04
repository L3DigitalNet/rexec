package main

import (
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
// A second directory ahead of that one holds fakeSSHMux, the multiplexing
// layer run and sync's master needs, which passes every session through to
// the first directory's `ssh`. The private XDG_RUNTIME_DIR keeps the
// master's control directory off the developer's own runtime directory.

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
//
// Master, `-O` and dead-master invocations never get here: fakeSSHMux answers
// them first. The one multiplexing duty left to this script is the exit after
// the command, which only the process that ran the command can turn into the
// 255 a master death mid-command produces.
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
rexec_status=$?
# A multiplexed session rides its master's connection, so a master that died
# while the command ran closes the channel and OpenSSH reports exit 255 rather
# than the command's own status. fakeSSHMux exports the state file of the
# master this session attached to; the file is gone once that master is.
if [ -n "${REXEC_TEST_MUX_SESSION_STATE:-}" ] && [ ! -e "$REXEC_TEST_MUX_SESSION_STATE" ]; then
	printf 'fake ssh: the multiplexing master exited; channel closed\n' >&2
	exit 255
fi
exit "$rexec_status"
`

// fakeRsync stands in for rsync. It transfers nothing: the tests that use it
// assert on rexec's convergence and error handling, not on rsync's own
// behaviour, which internal/sync covers against the real binary.
//
// Push and pull are told apart by --delete, which BuildArgs always emits and
// BuildPullArgs deliberately never does, so a test can fail one direction
// without disturbing the other. A silent itemize report is what rexec reads as
// a quiescent tree, so the default behaviour converges on the second pass.
//
// A multiplexed remote shell — one whose --rsh carries the invocation's
// ControlPath — rides that master exactly as a direct fakeSSHMux session does:
// with the master gone the guarded ssh inside rsync exits 255 and rsync fails,
// which is how a master death reaches the synchronization and retrieval phases.
// REXEC_TEST_MUX_KILL_RSYNC (push or pull) kills the master as that direction
// starts. REXEC_TEST_MUX_KILL_RSYNC_AFTER, a case pattern on the argv, kills
// it as a matching transfer ends successfully instead, which is how a test
// leaves the master dead between sessions after the span — the one moment a
// replacement could be attempted and the seal must refuse it.
const fakeRsync = `#!/bin/sh
set -u
printf '%s\n' "$*" >> "$REXEC_TEST_RSYNC_LOG"
rexec_cp=$(printf '%s\n' "$*" | sed -n 's/.*ControlPath=\([^ ]*\).*/\1/p')
if [ -n "$rexec_cp" ] && [ "$rexec_cp" != none ]; then
	case "$*" in
	*--delete*) rexec_direction=push ;;
	*) rexec_direction=pull ;;
	esac
	if [ "${REXEC_TEST_MUX_KILL_RSYNC:-}" = "$rexec_direction" ]; then
		"$REXEC_TEST_MUX_KILL" || exit 90
	fi
	if [ ! -e "$REXEC_TEST_MUX_STATE/$(printf '%s' "$rexec_cp" | tr -c 'A-Za-z0-9' '_')" ]; then
		printf 'rsync: connection unexpectedly closed (0 bytes received so far)\n' >&2
		exit 255
	fi
	case "$*" in
	${REXEC_TEST_MUX_KILL_RSYNC_AFTER:-@never@})
		# An EXIT trap does not change the status the script exits with.
		trap '"$REXEC_TEST_MUX_KILL"' EXIT
		;;
	esac
fi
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

// fakeSSHMux is the multiplexing layer of the fake OpenSSH client (spec FR-038,
// FR-040). It is installed as `ssh` in a directory ahead of every other on
// PATH, answers the three invocations only a master-owning client makes — the
// master itself (`-o ControlMaster=yes ... -N`), `-O check` and `-O exit` —
// and execs the next `ssh` on PATH — whatever the test installed — for
// everything else. A test's own session transport (fakeSSH,
// detachedSSH, holderPidSSH) therefore never has to know multiplexing exists,
// and master and control invocations never reach the session logs that
// released tests assert on; they are logged to REXEC_TEST_MUX_LOG instead.
//
// The fake master is a shell holding a background sleep. Its liveness is a
// state file named after its ControlPath in REXEC_TEST_MUX_STATE, holding its
// pid. The file is deliberately NOT the socket inside the control directory:
// ControlDir.Remove and the dead-socket unlink refuse anything there that is
// not a socket, so a regular file would turn every teardown into a failure.
// Consequently the control directory the client creates stays empty, which is
// what a teardown assertion inspects.
//
// The next `ssh` is found on PATH rather than named by the harness, and the
// session log falls back to /dev/null, so a test that re-executes the test
// binary with only part of the harness environment (the span-death helper in
// exclusion_test.go) still reaches its transport through this layer.
//
// A guarded session (`-o ProxyCommand=false`, plan D-001) whose master is
// gone exits 255 at once, which is what the fallback guard makes OpenSSH do.
// One whose master is live runs, with REXEC_TEST_MUX_SESSION_STATE exported so
// fakeSSH can turn a master death during the command into the 255 a closed
// channel produces.
//
// Switches:
//
//	REXEC_TEST_MUX_MASTER=fail  every master exits 255 before ready, as an
//	                            authentication failure does (ERR-014 20).
//	REXEC_TEST_MUX_MASTER=hang  every master stays up and never answers
//	                            -O check (the readiness wait never ends).
//	REXEC_TEST_MUX_KILL_MATCH   a case pattern on the remote command: a guarded
//	                            session matching it kills the master as it
//	                            starts, then fails like any session of a dead
//	                            master — a master death "at" that phase.
//
// SCOPE: a master death here ends later sessions and the session that
// triggered it, but does not tear down channels already in flight on other
// sessions — the span holder in particular keeps running until it is
// released. That fidelity belongs to the real-OpenSSH loopback suite
// (plan T8, PV-T8-001); the cases here prove rexec's classification of the
// session that observes the loss.
const fakeSSHMux = `#!/bin/sh
set -u
rexec_cp='' rexec_master='' rexec_op='' rexec_guard='' rexec_prev='' rexec_sleeper=''
# Options end at "--" or at the first operand: rsync invokes its remote shell
# as "ssh OPTIONS HOST rsync --server ...", with no terminator, and nothing
# after the host may be read as an option.
for rexec_arg; do
	case "$rexec_prev" in
	-o)
		case "$rexec_arg" in
		ControlPath=*) rexec_cp=${rexec_arg#ControlPath=} ;;
		ControlMaster=yes) rexec_master=1 ;;
		ProxyCommand=false) rexec_guard=1 ;;
		esac
		rexec_prev=''
		continue
		;;
	-O)
		rexec_op=$rexec_arg
		rexec_prev=''
		continue
		;;
	esac
	case "$rexec_arg" in
	--) break ;;
	-*) rexec_prev=$rexec_arg ;;
	*) break ;;
	esac
done
for rexec_last; do :; done
unset REXEC_TEST_MUX_SESSION_STATE
rexec_next=''
rexec_ifs=$IFS
set -f
IFS=:
for rexec_dir in $PATH; do
	if [ "$rexec_dir" != "${0%/*}" ] && [ -x "$rexec_dir/ssh" ]; then
		rexec_next=$rexec_dir/ssh
		break
	fi
done
IFS=$rexec_ifs
set +f
if [ -z "$rexec_next" ]; then
	printf 'fake ssh: no session transport after %s on PATH\n' "$0" >&2
	exit 90
fi
# Every session's whole argv, NUL-terminated: the remote command often spans
# lines, so the newline-separated argv log fakeSSH keeps cannot be split back
# into invocations.
if [ -z "$rexec_master" ] && [ -z "$rexec_op" ]; then
	printf '%s\000' "$*" >> "${REXEC_TEST_SESSION_ARGV_LOG:-/dev/null}"
fi
if [ -z "$rexec_cp" ] || [ "$rexec_cp" = none ]; then
	exec "$rexec_next" "$@"
fi
rexec_state="$REXEC_TEST_MUX_STATE/$(printf '%s' "$rexec_cp" | tr -c 'A-Za-z0-9' '_')"
rexec_live() {
	[ -s "$rexec_state" ] && kill -0 "$(cat "$rexec_state")" 2>/dev/null
}

if [ -n "$rexec_master" ]; then
	printf 'master %s %s\n' "$$" "$*" >> "$REXEC_TEST_MUX_LOG"
	case "${REXEC_TEST_MUX_MASTER:-}" in
	fail)
		printf 'fake ssh: Permission denied (publickey).\n' >&2
		exit 255
		;;
	hang)
		exec sleep 3600
		;;
	esac
	trap 'rm -f "$rexec_state"; kill "$rexec_sleeper" 2>/dev/null; exit 0' TERM INT HUP
	sleep 3600 &
	rexec_sleeper=$!
	printf '%s\n' "$$" > "$rexec_state"
	wait "$rexec_sleeper"
	exit 0
fi

if [ -n "$rexec_op" ]; then
	printf 'op %s %s\n' "$rexec_op" "$rexec_cp" >> "$REXEC_TEST_MUX_LOG"
	if ! rexec_live; then
		printf 'Control socket connect(%s): No such file or directory\n' "$rexec_cp" >&2
		exit 255
	fi
	case "$rexec_op" in
	check)
		printf 'Master running (pid=%s)\n' "$(cat "$rexec_state")" >&2
		exit 0
		;;
	exit)
		kill -TERM "$(cat "$rexec_state")"
		printf 'Exit request sent.\n' >&2
		exit 0
		;;
	esac
	exit 255
fi

if [ -n "$rexec_guard" ]; then
	case "$rexec_last" in
	${REXEC_TEST_MUX_KILL_MATCH:-@never@})
		if rexec_live; then
			"$REXEC_TEST_MUX_KILL" || exit 90
		fi
		;;
	esac
	if ! rexec_live; then
		printf 'fake ssh: Control socket connect(%s): No such file or directory; ProxyCommand=false refused a direct connection\n' "$rexec_cp" >&2
		exit 255
	fi
	REXEC_TEST_MUX_SESSION_STATE=$rexec_state
	export REXEC_TEST_MUX_SESSION_STATE
fi
exec "$rexec_next" "$@"
`

// fakeMuxKill kills every live fake master as abruptly as a network loss or
// an OOM kill would: SIGKILL to the master's whole session, so no trap runs and
// its background sleep goes with it. It removes the state file first, so no
// session can find the master live afterwards, and returns only once every
// killed master has been reaped by the client — a zombie still answers kill -0
// — so the client has observed the exit before the triggering session reports
// its own failure. The wait is bounded so a broken staging fails its case in
// seconds.
const fakeMuxKill = `#!/bin/sh
set -u
for rexec_state in "$REXEC_TEST_MUX_STATE"/*; do
	[ -s "$rexec_state" ] || continue
	rexec_pid=$(cat "$rexec_state")
	rm -f "$rexec_state"
	printf 'killed %s\n' "$rexec_pid" >> "$REXEC_TEST_MUX_LOG"
	kill -s KILL -- "-$rexec_pid" 2>/dev/null || kill -s KILL "$rexec_pid" 2>/dev/null
	rexec_waited=0
	while kill -0 "$rexec_pid" 2>/dev/null; do
		rexec_waited=$((rexec_waited + 1))
		if [ "$rexec_waited" -gt 400 ]; then
			printf 'staging failure: fake master %s was never reaped\n' "$rexec_pid" >&2
			exit 90
		fi
		sleep 0.05
	done
done
`

// inproc is a sandbox prepared for calling run() inside the test binary: the
// process environment, working directory and PATH are all redirected for the
// duration of the test.
type inproc struct {
	sandbox

	// bin holds the fake transports and any per-test fake command; it is the
	// first entry on PATH after muxBin.
	bin string

	// muxBin holds fakeSSHMux, which shadows bin's ssh and delegates every
	// session to it, and the fakeMuxKill helper.
	muxBin string
	// muxLog records every master start, control operation and kill.
	muxLog string
	// muxState holds one state file per live fake master.
	muxState string
	// sessionArgvLog holds every session's argv as fakeSSHMux saw it,
	// NUL-terminated; see sessionArgvs.
	sessionArgvLog string
	// controlBase is the private, short $XDG_RUNTIME_DIR the client's control
	// directory is created under; see newInproc.
	controlBase string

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
		sandbox:        s,
		bin:            t.TempDir(),
		muxBin:         t.TempDir(),
		muxLog:         filepath.Join(t.TempDir(), "mux.log"),
		muxState:       t.TempDir(),
		sessionArgvLog: filepath.Join(t.TempDir(), "session-argv.log"),
		controlBase:    shortControlBase(t),
		sshLog:         filepath.Join(t.TempDir(), "ssh.log"),
		sshArgvLog:     filepath.Join(t.TempDir(), "ssh-argv.log"),
		rsyncLog:       filepath.Join(t.TempDir(), "rsync.log"),
	}

	t.Setenv("HOME", s.home)
	t.Setenv("XDG_CONFIG_HOME", s.config)
	t.Setenv("XDG_CACHE_HOME", s.cache)
	// The control directory's real candidates are $XDG_RUNTIME_DIR and /tmp
	// (FR-039). Pointing the first at a private directory keeps every master
	// test off the developer's runtime directory — whose stale-residue sweep
	// would otherwise run against real state — and off the shared /tmp.
	t.Setenv("XDG_RUNTIME_DIR", p.controlBase)
	t.Setenv("REXEC_TEST_SSH_LOG", p.sshLog)
	t.Setenv("REXEC_TEST_SSH_ARGV_LOG", p.sshArgvLog)
	t.Setenv("REXEC_TEST_RSYNC_LOG", p.rsyncLog)
	t.Setenv("REXEC_TEST_MUX_LOG", p.muxLog)
	t.Setenv("REXEC_TEST_SESSION_ARGV_LOG", p.sessionArgvLog)
	t.Setenv("REXEC_TEST_MUX_STATE", p.muxState)
	t.Setenv("REXEC_TEST_MUX_KILL", filepath.Join(p.muxBin, "rexec-test-mux-kill"))
	t.Setenv("PATH", p.muxBin+string(os.PathListSeparator)+p.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(s.repo)

	p.script(t, "ssh", fakeSSH)
	p.script(t, "rsync", fakeRsync)
	p.installMux(t, p.muxBin)
	// A fake master that outlived a failed test must not outlive the test
	// binary. Registered after the directories above, so it runs before their
	// removal (cleanups run last-in, first-out).
	t.Cleanup(func() { killFakeMasters(t, p) })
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
	// No fakeSSHMux layer: it needs tools this PATH deliberately lacks, and
	// only run and sync start a master, neither of which a restricted test
	// drives.
	t.Setenv("PATH", restricted.bin)
}

// installMux installs fakeSSHMux as `ssh` and fakeMuxKill as
// `rexec-test-mux-kill` in dir.
func (p *inproc) installMux(t *testing.T, dir string) {
	t.Helper()
	for name, body := range map[string]string{"ssh": fakeSSHMux, "rexec-test-mux-kill": fakeMuxKill} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil { // #nosec G306 -- the script must be executable by the test's own user.
			t.Fatalf("install fake %s: %v", name, err)
		}
	}
}

// shortControlBase creates a private directory directly under /tmp to stand
// in for $XDG_RUNTIME_DIR.
//
// It cannot be a t.TempDir: those live under the test binary's temporary
// directory, whose length is the runner's choice, and FR-039 rejects any base
// whose worst-case socket path exceeds 90 bytes — on a long $TMPDIR every
// master test would fall through to /tmp and the private base would be
// pointless. os.MkdirTemp creates it with mode 0700, which FR-039 requires of
// a runtime-directory candidate.
func shortControlBase(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "rxm")
	if err != nil {
		t.Fatalf("create the control-directory base: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove the control-directory base %s: %v", dir, err)
		}
	})
	return dir
}

// killFakeMasters runs fakeMuxKill so that no fake master survives its test.
func killFakeMasters(t *testing.T, p *inproc) {
	t.Helper()
	// #nosec G204 -- the helper is the script this harness just installed.
	if out, err := exec.Command(filepath.Join(p.muxBin, "rexec-test-mux-kill")).CombinedOutput(); err != nil {
		t.Errorf("kill leftover fake masters: %v: %s", err, out)
	}
}

// sessionArgvs returns the argv (without "ssh") of every session — every ssh
// invocation that was neither a master nor a control command — in order.
func (p *inproc) sessionArgvs(t *testing.T) []string {
	t.Helper()
	var argvs []string
	for argv := range strings.SplitSeq(readLog(t, p.sessionArgvLog), "\x00") {
		if argv != "" {
			argvs = append(argvs, argv)
		}
	}
	return argvs
}

// muxEvents returns the fake multiplexing layer's log: one `master PID ARGV`
// line per master started, one `op OP PATH` line per control invocation and
// one `killed PID` line per staged master death.
func (p *inproc) muxEvents(t *testing.T) string {
	t.Helper()
	return readLog(t, p.muxLog)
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
