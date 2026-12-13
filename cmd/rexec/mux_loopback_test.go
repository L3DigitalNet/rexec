//go:build loopback && linux

package main

// PV-T8-001 and PV-T13-001: the real-OpenSSH re-proof matrix for run and
// sync's per-invocation multiplexing (spec FR-038, FR-040, NFR-002, EC-034,
// EC-037 to EC-040, ERR-014, IR-005, §17.1; plan T8 and T13, REQ-008).
//
// Every case drives the production lifecycle — run() itself, signal handling
// included — against internal/sshtest's loopback sshd with the system ssh and
// rsync, and inspects the outcome from outside the client: /proc for leftover
// processes, the filesystem for sockets and control directories, the server's
// own log for connection counts, and an independent `flock -n` for the worker
// locks. The worker-side scripts (span holder, command wrapper, Git-context
// materialization, batched resolution, convergence transaction) are the real
// ones, executed by sshd on this host.
//
// What is NOT real, and why each substitute is sound:
//
//   - The worker protocol (compatibility probe, warm lookup, convergence) is
//     answered in process by run_test.go's fakeWorker, exactly as the rest of
//     cmd/rexec's lifecycle suite does: the probe reads an operator manifest at
//     a compiled absolute path a test cannot create, and a real convergence
//     needs a real mise and a network. No case here depends on those
//     operations riding a session; the convergence backstop, which does, is
//     proven separately through internal/worker's real converge script over a
//     real session (lbConvergenceBackstop).
//   - The direct (unbound) oracle. Production has no opt-out (plan OQ-007), so
//     the oracle is produced by the PATH shim in lbShimScript: in direct mode
//     it strips exactly the four FR-040 session options rexec adds, which turns
//     every session argv back into the released unbound argv byte for byte and
//     makes it open its own connection. Everything else — the binary, the
//     lifecycle, the master (which then simply idles) — is identical, so a
//     difference between the two modes is a difference the transport made.
//     Under a user configuration that declares its own master (the signal
//     teardown cases), the unbound argv is the released client's, so the
//     oracle's sessions attach to that user master exactly as a released
//     client's would; the case closes it before judging the multiplexed run.
//   - Transport loss. A multiplexed loss is a SIGKILL of the invocation's real
//     master. A direct loss is the same event for a per-session transport:
//     every live server-side connection is killed, and the session that
//     observed the phase plus every later one fails to connect (the shim's
//     "down" state), so nothing the oracle does can silently reconnect where a
//     multiplexed session would have been refused by the FR-040 guard.
//
// Every rexec invocation runs in a child process — this test binary
// re-executed as TestMuxProofHelperProcess — so that SIGINT, SIGTERM and
// SIGKILL reach a real client process, and so that "nothing remains after the
// client exited" is observed by a process that is not the client.
//
// Requirements, each load-bearing:
//   - Linux and the `loopback` build tag (plan D-012): /proc inspection, the
//     parent-death signal under proof, and internal/sshtest's own requirements
//     (an OpenSSH server binary at an absolute path; ssh and ssh-keygen on
//     PATH).
//   - rsync, git, util-linux flock and setsid, and a POSIX sh on this host: the
//     loopback "worker" is this host, so the worker baseline FR-031's holder,
//     the command wrapper and the convergence script need must be present
//     here. A missing server binary skips the subtest, which the case-count
//     assertion turns into a failure: PV-T8-001 cannot pass by skipping.
//   - The Go toolchain on PATH: each helper re-execution runs this package's
//     TestMain, which builds the rexec binary before any test runs.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/L3DigitalNet/rexec/internal/config"
	rexecexec "github.com/L3DigitalNet/rexec/internal/exec"
	"github.com/L3DigitalNet/rexec/internal/lock"
	"github.com/L3DigitalNet/rexec/internal/remote"
	"github.com/L3DigitalNet/rexec/internal/runlog"
	"github.com/L3DigitalNet/rexec/internal/shell"
	"github.com/L3DigitalNet/rexec/internal/sshtest"
	"github.com/L3DigitalNet/rexec/internal/worker"
	"github.com/L3DigitalNet/rexec/internal/workspace"
)

// lbExpectedCases is the size of the matrix in TestLoopbackMuxProofMatrix:
// PV-T8-001's 21 cases and PV-T13-001's 9 for GitHub #25, and the 3 client-loss
// shapes of GitHub #27 (PV-T3-001 of docs/plans/2026-12-13-rexec-issue-27-channel-loss.md).
// Each proof asserts that exactly this many cases ran to completion, so a
// skipped or silently dropped case fails them.
const lbExpectedCases = 33

// Transport modes of one invocation; see the file comment for the direct
// oracle's construction.
const (
	lbMux    = "mux"
	lbDirect = "direct"
)

// lbHelperEnv carries a JSON lbHelperSpec into the re-executed test binary.
// Its presence is what makes TestMuxProofHelperProcess a client rather than a
// skipped test.
const lbHelperEnv = "REXEC_LOOPBACK_HELPER"

// lbShimScript is the `ssh` every invocation resolves through PATH: rexec's
// own argv and rsync's remote shell both reach it.
//
// It always prepends -F with the case's client configuration (OpenSSH reads
// the user configuration from the password-database home, not $HOME, so
// without -F the developer's own ~/.ssh/config would apply). Beyond that it
// does five things, all keyed on the shape of the argv rexec built:
//
//   - A master (`-o ControlMaster=yes`) records its pid in $LB_STATE/masters
//     before exec, so the pid is the master's own; the per-phase kill and the
//     replacement count read it.
//   - A session matching the case pattern $LB_TRIGGER, once per invocation,
//     publishes $LB_STATE/trigger and blocks until the test writes
//     $LB_STATE/ack. The test performs the transport loss in between, so the
//     loss lands exactly as that phase's session starts.
//   - In direct mode, every session drops the FR-040 options (and only
//     those); after a staged loss ($LB_STATE/down) it is refused a connection
//     the way an unreachable network refuses it, by a ProxyCommand that fails
//     at once — the same immediate exit 255 the multiplexed guard produces.
//   - A session matching $LB_HOLD, once per invocation, runs the real client
//     with its standard input withheld: the connection (or channel) is made
//     and the remote end starts, but it never receives a byte, so an rsync
//     server or the command wrapper blocks in its first read with the phase
//     in flight on the transport. It publishes $LB_STATE/held and stays so
//     until the client cancels it; the cancellation cases signal the client
//     there. The hold is applied after the direct-mode stripping, so both
//     modes hold the same session at the same point. With $LB_HOLD_AFTER set,
//     only a session that starts after one matching it can be held: rsync's
//     secluded arguments keep paths and most options off a transfer's argv,
//     so a pass is told apart from an identical-looking earlier one by the
//     control session that precedes it.
//   - With $LB_REFUSE_EXIT set, `-O exit` fails as a control socket that does
//     not answer would, and the master is left running for teardown's
//     escalation (ERR-014's teardown-failure case).
//
// Cross-file contract: the stripped set must equal remote.MuxBinding's
// sessionOptions (internal/remote/remote.go). An option added there and not
// here would leave the oracle half-multiplexed; lbAssertDirectArgv catches a
// surviving ControlPath or guard by inspecting the session log, and any other
// addition must be mirrored here by hand.
const lbShimScript = `#!/bin/sh
set -u
st=$LB_STATE
kind=session
prev=
for a do
	if [ -n "$prev" ]; then
		case "$prev$a" in
		-oControlMaster=yes) kind=master ;;
		-Oexit) kind=exit ;;
		-O*) kind=op ;;
		esac
		prev=
		continue
	fi
	case $a in
	--) break ;;
	-o|-O) prev=$a ;;
	-*) ;;
	*) break ;;
	esac
done
if [ "$kind" = master ]; then
	printf '%s\n' "$$" >> "$st/masters"
	exec "$LB_REAL_SSH" -F "$LB_CONFIG" "$@"
fi
if [ "$kind" = exit ] && [ -n "${LB_REFUSE_EXIT:-}" ]; then
	printf 'loopback shim: -O exit refused\n' >&2
	exit 255
fi
if [ "$kind" = op ] || [ "$kind" = exit ]; then
	exec "$LB_REAL_SSH" -F "$LB_CONFIG" "$@"
fi
if [ -n "${LB_TRIGGER:-}" ]; then
	case "$*" in
	$LB_TRIGGER)
		if mkdir "$st/triggered" 2>/dev/null; then
			: > "$st/trigger"
			i=0
			while [ ! -e "$st/ack" ]; do
				i=$((i + 1))
				if [ "$i" -gt 1200 ]; then
					printf 'loopback shim: the test never acknowledged the trigger\n' >&2
					exit 91
				fi
				sleep 0.05
			done
		fi
		;;
	esac
fi
if [ "${LB_MODE:-mux}" = direct ]; then
	n=$#
	i=0
	opts=1
	while [ "$i" -lt "$n" ]; do
		a=$1
		shift
		i=$((i + 1))
		if [ "$opts" = 1 ]; then
			case $a in
			-o)
				v=$1
				shift
				i=$((i + 1))
				case $v in
				ControlMaster=no|ControlPath=*|ControlPersist=no|ProxyCommand=false) continue ;;
				esac
				set -- "$@" "$a" "$v"
				continue
				;;
			--) opts=0 ;;
			-*) ;;
			*) opts=0 ;;
			esac
		fi
		set -- "$@" "$a"
	done
	if [ -e "$st/down" ]; then
		set -- -o ProxyCommand=false -o ControlPath=none "$@"
	fi
fi
printf '%s\000' "$*" >> "$st/sessions"
if [ -n "${LB_HOLD_AFTER:-}" ]; then
	case "$*" in
	$LB_HOLD_AFTER) : > "$st/hold-armed" ;;
	esac
fi
if [ -n "${LB_HOLD:-}" ] && { [ -z "${LB_HOLD_AFTER:-}" ] || [ -e "$st/hold-armed" ]; }; then
	case "$*" in
	$LB_HOLD)
		if mkdir "$st/holding" 2>/dev/null; then
			{
				: > "$st/held"
				i=0
				while [ "$i" -lt 2400 ]; do
					i=$((i + 1))
					sleep 0.05
				done
				printf 'loopback shim: the held session was never cancelled\n' >&2
			} | "$LB_REAL_SSH" -F "$LB_CONFIG" "$@"
			exit $?
		fi
		;;
	esac
fi
exec "$LB_REAL_SSH" -F "$LB_CONFIG" "$@"
`

// lbHelperSpec is everything the helper process needs to act as one rexec
// client. The environment is applied by the helper itself, after its TestMain
// has built the binary with the developer's real HOME and module cache.
type lbHelperSpec struct {
	Args       []string          `json:"args"`
	Dir        string            `json:"dir"`
	Env        map[string]string `json:"env"`
	WorkerRoot string            `json:"worker_root"`
	Scratch    string            `json:"scratch"`
	Stdout     string            `json:"stdout"`
	Stderr     string            `json:"stderr"`
	Code       string            `json:"code"`
	ScratchOut string            `json:"scratch_out"`
}

// TestMuxProofHelperProcess is the rexec client the matrix starts, signals and
// kills. Its name deliberately does not contain "Loopback", so `-run Loopback`
// never selects it as a case of its own.
func TestMuxProofHelperProcess(t *testing.T) {
	raw := os.Getenv(lbHelperEnv)
	if raw == "" {
		t.Skip("not a loopback helper process")
	}
	var spec lbHelperSpec
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		t.Fatalf("malformed helper specification: %v", err)
	}
	// This process's TestMain created its own scratch root, which a SIGKILL
	// would leak; the parent removes whatever path is reported here.
	lbWriteAtomic(t, spec.ScratchOut, testScratchRoot)

	w := &fakeWorker{
		t:        t,
		root:     spec.WorkerRoot,
		receipts: map[string]string{},
		layout:   lbLayout(spec.WorkerRoot, spec.Scratch),
	}
	newWorkerTransport = func(*remote.Client) worker.Transport { return w }
	for k, v := range spec.Env {
		t.Setenv(k, v)
	}
	t.Chdir(spec.Dir)

	stdout, err := os.Create(spec.Stdout)
	if err != nil {
		t.Fatalf("create stdout: %v", err)
	}
	stderr, err := os.Create(spec.Stderr)
	if err != nil {
		t.Fatalf("create stderr: %v", err)
	}
	os.Stdout, os.Stderr = stdout, stderr
	code := run(spec.Args)
	_ = stdout.Close()
	_ = stderr.Close()
	lbWriteAtomic(t, spec.Code, strconv.Itoa(code))
}

// lbLayout is the fake worker's layout under root, shared by the helper (which
// answers the protocol with it) and the parent (which inspects it).
func lbLayout(root, scratch string) worker.Layout {
	return worker.Layout{
		Workspaces: filepath.Join(root, "workspaces"),
		Scratch:    scratch,
		Tools:      filepath.Join(root, worker.StoreSchema, "tools"),
		Receipts:   filepath.Join(root, worker.StoreSchema, "receipts"),
		Cache:      filepath.Join(root, "cache"),
		Temp:       filepath.Join(root, worker.StoreSchema, "tmp"),
		LockPath:   filepath.Join(root, "locks", "cold-install.lock"),
	}
}

// lbEnv is one case's loopback server, shim and inspection state.
type lbEnv struct {
	srv       *sshtest.Server
	realSSH   string
	shim      string
	flock     string
	moduleDir string
	pristine  []string
	// cfg is the client configuration the shim passes with -F: the harness's
	// own, unless a case declares a user master (EC-034).
	cfg string
	// userCtl is the directory a user configuration's ControlPath points
	// into; empty when the case declares none.
	userCtl string
}

func lbSetup(t *testing.T) *lbEnv {
	t.Helper()
	flockBin := exclusionFlock(t)
	for _, tool := range []string{"rsync", "git", "setsid", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is required on the loopback worker: %v", tool, err)
		}
	}
	realSSH, err := exec.LookPath("ssh")
	if err != nil {
		t.Fatalf("ssh is required: %v", err)
	}
	moduleDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	srv := sshtest.Start(t)
	shim := t.TempDir()
	// #nosec G306 -- the shim must be executable; it lives in the test's private directory.
	if err := os.WriteFile(filepath.Join(shim, "ssh"), []byte(lbShimScript), 0o700); err != nil {
		t.Fatalf("install the ssh shim: %v", err)
	}
	return &lbEnv{
		srv:       srv,
		realSSH:   realSSH,
		shim:      shim,
		flock:     flockBin,
		moduleDir: moduleDir,
		pristine:  os.Environ(),
		cfg:       srv.ConfigPath,
	}
}

// useUserMaster switches the case to a client configuration that declares its
// own connection-sharing master for the alias (EC-034), with ControlPersist so
// that any process honoring it would background a master that outlives it.
func (e *lbEnv) useUserMaster(t *testing.T) {
	t.Helper()
	e.userCtl = sshtest.ShortDir(t)
	e.cfg = e.srv.WriteConfig(t, "user_config",
		"ControlMaster auto",
		"ControlPath "+filepath.Join(e.userCtl, "u-%C"),
		"ControlPersist 10m")
}

// lbSandbox is one repository plus its private client state and fake worker.
type lbSandbox struct {
	sandbox
	workerRoot string
	scratch    string
	layout     worker.Layout
	workspace  string
	lockFile   string
	flags      string
}

func (e *lbEnv) newSandbox(t *testing.T, rootExtra string) *lbSandbox {
	t.Helper()
	s := newSandbox(t)
	body := "schema = 1\n\n[remote]\nhost = \"" + e.srv.Alias + "\"\n\n[ssh]\nconnect_timeout_seconds = 10\n" + rootExtra
	if err := os.WriteFile(filepath.Join(s.repo, config.RootFileName), []byte(body), 0o600); err != nil {
		t.Fatalf("write root config: %v", err)
	}
	scratch, err := newCompactTestScratchRoot()
	if err != nil {
		t.Fatalf("scratch root: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(scratch) })
	root := t.TempDir()
	sb := &lbSandbox{sandbox: s, workerRoot: root, scratch: scratch, layout: lbLayout(root, scratch), flags: t.TempDir()}
	// The workspaces root exists before any invocation, as on a provisioned
	// worker: FR-031's arbitration lock is a flock on its own inode.
	if err := os.MkdirAll(sb.layout.Workspaces, 0o700); err != nil {
		t.Fatalf("create the workspaces root: %v", err)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatalf("hostname: %v", err)
	}
	// The same derivation newRunContext applies (app.go), computed here so
	// the parent can inspect the workspace and its local lock from outside.
	id := workerWorkspaceID(workspace.ID(host, s.repo))
	sb.workspace = filepath.Join(sb.layout.Workspaces, id)
	sb.lockFile = filepath.Join(s.cache, "rexec", "locks", id+".lock")
	// Remote commands may still be waiting on a flag when a case fails; this
	// releases them, and the kill sweeps whatever a lost channel orphaned.
	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(sb.flags, "go"), []byte("x"), 0o600)
		lbKillMentioning(sb.flags)
		lbKillMentioning(sb.workerRoot)
	})
	return sb
}

// object is the workspace's FR-031 exclusion object.
func (sb *lbSandbox) object() string { return remote.ExclusionObjectPath(sb.workspace) }

// waitCommand is a requested command that reports it started and then waits
// for the test's go flag. The output after the flag is what a parity case
// compares.
func (sb *lbSandbox) waitCommand(tag string) []string {
	started := shell.Quote(filepath.Join(sb.flags, tag+"-started"))
	goFlag := shell.Quote(filepath.Join(sb.flags, "go"))
	return []string{"--", "sh", "-c",
		"printf x > " + started + "; while [ ! -e " + goFlag + " ]; do sleep 0.05; done; printf '" + tag + "-done'"}
}

func (sb *lbSandbox) waitStarted(t *testing.T, tag string, r *lbRun) {
	t.Helper()
	if !lbWaitFor(30*time.Second, func() bool { return lbExists(filepath.Join(sb.flags, tag+"-started")) }) {
		t.Fatalf("the requested command never started%s", r.report(t))
	}
}

func (sb *lbSandbox) release(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(sb.flags, "go"), []byte("x"), 0o600); err != nil {
		t.Fatalf("release the requested command: %v", err)
	}
}

// lbInvocation is one rexec client to start.
type lbInvocation struct {
	mode string
	sb   *lbSandbox
	args []string
	// base is the $XDG_RUNTIME_DIR the control directory is created under;
	// empty gives the invocation a fresh private one.
	base string
	// trigger is the shim's session pattern (lbShimScript); killOnTrigger
	// arms the transport loss for it, or for a trigger the requested command
	// publishes itself.
	trigger       string
	killOnTrigger bool
	// state is the shim's state directory; empty allocates one. A requested
	// command that publishes the trigger itself must know it in advance.
	state string
	// hold and holdAfter are the shim's $LB_HOLD and $LB_HOLD_AFTER session
	// patterns; refuseExit sets $LB_REFUSE_EXIT. See lbShimScript for all
	// three.
	hold       string
	holdAfter  string
	refuseExit bool
}

// lbRun is one started client.
type lbRun struct {
	e       *lbEnv
	inv     lbInvocation
	state   string
	base    string
	stdout  string
	stderr  string
	code    string
	scratch string
	output  *bytes.Buffer
	cmd     *exec.Cmd
	done    chan struct{}
	waitErr error
	killed  chan struct{}
}

func (e *lbEnv) start(t *testing.T, inv lbInvocation) *lbRun {
	t.Helper()
	dir := t.TempDir()
	r := &lbRun{
		e:       e,
		inv:     inv,
		state:   inv.state,
		base:    inv.base,
		stdout:  filepath.Join(dir, "stdout"),
		stderr:  filepath.Join(dir, "stderr"),
		code:    filepath.Join(dir, "code"),
		scratch: filepath.Join(dir, "scratch"),
		output:  &bytes.Buffer{},
		done:    make(chan struct{}),
		killed:  make(chan struct{}),
	}
	if r.state == "" {
		r.state = filepath.Join(dir, "state")
		if err := os.Mkdir(r.state, 0o700); err != nil {
			t.Fatalf("create the shim state: %v", err)
		}
	}
	if r.base == "" {
		// Directly under /tmp: FR-039 rejects a base whose socket path could
		// exceed 90 bytes, and t.TempDir follows the long worker $TMPDIR.
		r.base = sshtest.ShortDir(t)
	}
	spec := lbHelperSpec{
		Args:       inv.args,
		Dir:        inv.sb.repo,
		WorkerRoot: inv.sb.workerRoot,
		Scratch:    inv.sb.scratch,
		Stdout:     r.stdout,
		Stderr:     r.stderr,
		Code:       r.code,
		ScratchOut: r.scratch,
		Env: map[string]string{
			"HOME":            inv.sb.home,
			"XDG_CONFIG_HOME": inv.sb.config,
			"XDG_CACHE_HOME":  inv.sb.cache,
			"XDG_RUNTIME_DIR": r.base,
			"PATH":            e.shim + string(os.PathListSeparator) + os.Getenv("PATH"),
		},
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatalf("encode the helper specification: %v", err)
	}
	// #nosec G204,G702 -- re-executes this test binary with fixed flags; no caller input reaches the argv.
	r.cmd = exec.Command(os.Args[0], "-test.run=^TestMuxProofHelperProcess$", "-test.timeout=180s")
	// TestMain builds the package from its own directory, so the helper starts
	// there and changes into the sandbox itself.
	r.cmd.Dir = e.moduleDir
	r.cmd.Env = append(slices.Clone(e.pristine),
		lbHelperEnv+"="+string(raw),
		// The helper's TestMain build directory lands here and is removed with
		// the case, even when the helper is killed before its own cleanup.
		"TMPDIR="+t.TempDir(),
		"LB_STATE="+r.state,
		"LB_MODE="+inv.mode,
		"LB_CONFIG="+e.cfg,
		"LB_REAL_SSH="+e.realSSH,
		"LB_TRIGGER="+inv.trigger,
		"LB_HOLD="+inv.hold,
		"LB_HOLD_AFTER="+inv.holdAfter,
	)
	if inv.refuseExit {
		r.cmd.Env = append(r.cmd.Env, "LB_REFUSE_EXIT=1")
	}
	r.cmd.Stdout, r.cmd.Stderr = r.output, r.output
	// Its own process group, so an emulated terminal Ctrl-C reaches the
	// client's foreground group and never this test.
	r.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := r.cmd.Start(); err != nil {
		t.Fatalf("start the rexec helper: %v", err)
	}
	go func() {
		r.waitErr = r.cmd.Wait()
		close(r.done)
	}()
	t.Cleanup(func() {
		select {
		case <-r.done:
		default:
			_ = syscall.Kill(-r.cmd.Process.Pid, syscall.SIGKILL)
			<-r.done
		}
		// The helper's own TestMain scratch root, which a killed helper never
		// removes; only a path of newCompactTestScratchRoot's shape is accepted.
		if data, err := os.ReadFile(r.scratch); err == nil && strings.HasPrefix(string(data), "/tmp/r") && !strings.Contains(string(data), "..") {
			_ = os.RemoveAll(string(data)) // #nosec G703 -- a /tmp/r* path this test's own helper reported.
		}
	})
	if inv.killOnTrigger {
		go r.serveTrigger(t)
	}
	return r
}

// serveTrigger performs the transport loss when the shim (or the requested
// command) publishes the trigger, then acknowledges it.
func (r *lbRun) serveTrigger(t *testing.T) {
	defer close(r.killed)
	trigger := filepath.Join(r.state, "trigger")
	for !lbExists(trigger) {
		select {
		case <-r.done:
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
	switch r.inv.mode {
	case lbMux:
		r.killMaster(t)
	case lbDirect:
		if err := os.WriteFile(filepath.Join(r.state, "down"), nil, 0o600); err != nil {
			t.Errorf("stage the network loss: %v", err)
		}
		r.e.killConnections(t)
	}
	if err := os.WriteFile(filepath.Join(r.state, "ack"), nil, 0o600); err != nil {
		t.Errorf("acknowledge the trigger: %v", err)
	}
}

// masters returns the pid of every master the invocation started, in order.
func (r *lbRun) masters(t *testing.T) []int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.state, "masters"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read the master log: %v", err)
	}
	var pids []int
	for f := range strings.FieldsSeq(string(data)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			t.Fatalf("master log entry %q: %v", f, err)
		}
		pids = append(pids, pid)
	}
	return pids
}

// killMaster SIGKILLs the invocation's current master — the abrupt death a
// network loss, an OOM kill or a crash would cause — and waits until the
// process is dead, so the sessions that follow find no listener.
func (r *lbRun) killMaster(t *testing.T) int {
	t.Helper()
	pids := r.masters(t)
	if len(pids) == 0 {
		t.Errorf("no master to kill")
		return 0
	}
	pid := pids[len(pids)-1]
	if !strings.Contains(lbCmdline(pid), "ControlMaster=yes") {
		t.Errorf("pid %d is not the invocation's master: %q", pid, lbCmdline(pid))
		return 0
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Errorf("kill the master %d: %v", pid, err)
	}
	if !lbWaitFor(10*time.Second, func() bool { return !lbLive(pid) }) {
		t.Errorf("the master %d survived SIGKILL", pid)
	}
	return pid
}

// killConnections drops every live connection the loopback server holds by
// SIGKILLing its per-connection processes (sshd-session and friends), leaving
// the listener. Commands those connections ran stay alive and see their
// channel's end-of-file, exactly as they would on a severed network.
func (e *lbEnv) killConnections(t *testing.T) {
	t.Helper()
	listeners := sshtest.ProcessesMentioning(t, filepath.Join(filepath.Dir(e.srv.ConfigPath), "sshd_config"))
	if len(listeners) == 0 {
		t.Errorf("the loopback sshd listener was not found")
		return
	}
	table := lbProcTable()
	var victims []int
	frontier := slices.Clone(listeners)
	for len(frontier) > 0 {
		var next []int
		for pid, p := range table {
			if slices.Contains(frontier, p.ppid) {
				next = append(next, pid)
				if strings.HasPrefix(filepath.Base(p.exe), "sshd") {
					victims = append(victims, pid)
				}
			}
		}
		frontier = next
	}
	if len(victims) == 0 {
		t.Errorf("the loopback sshd held no connection to drop")
	}
	for _, pid := range victims {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	if !lbWaitFor(10*time.Second, func() bool { return !slices.ContainsFunc(victims, lbLive) }) {
		t.Errorf("server connections %v survived SIGKILL", victims)
	}
}

// lbResult is a finished client's observable outcome.
type lbResult struct {
	code    int
	stdout  string
	stderr  string
	outcome string
	phase   string
}

// wait waits for the client to exit and returns its outcome, failing t if it
// does not exit in time or never reported a status.
func (r *lbRun) wait(t *testing.T) lbResult {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(150 * time.Second):
		t.Fatalf("the rexec client did not exit%s", r.report(t))
	}
	data, err := os.ReadFile(r.code)
	if err != nil {
		t.Fatalf("the rexec client reported no status (%v)%s", r.waitErr, r.report(t))
	}
	code, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatalf("status %q: %v", data, err)
	}
	res := lbResult{code: code, stdout: lbRead(r.stdout), stderr: lbRead(r.stderr)}
	if rec, ok := lbLastRecord(t, r.inv.sb.repo); ok {
		res.outcome, res.phase = rec.Outcome, rec.Phase
	}
	return res
}

// report is the context every failed assertion prints.
func (r *lbRun) report(t *testing.T) string {
	t.Helper()
	sessions := strings.ReplaceAll(lbRead(filepath.Join(r.state, "sessions")), "\x00", "\n  ")
	return fmt.Sprintf("\nmode %s, masters %v\nstderr:\n%s\nsessions:\n  %s\nhelper output:\n%s",
		r.inv.mode, r.masters(t), lbRead(r.stderr), sessions, r.output.String())
}

// assertTornDown checks, from outside the exited client, that the invocation
// left nothing behind (FR-038): no ssh process, no control socket or
// directory, no user master (EC-034), its local workspace lock and its FR-031
// hold released.
func (r *lbRun) assertTornDown(t *testing.T) {
	t.Helper()
	for _, token := range []string{r.base, r.e.cfg} {
		if pids := sshtest.ProcessesMentioning(t, token); len(pids) != 0 {
			t.Errorf("processes outlived the client: %v%s", lbDescribe(pids), r.report(t))
		}
	}
	if entries := lbEntries(t, r.base); len(entries) != 0 {
		t.Errorf("control-directory base holds %v after the client exited", entries)
	}
	r.e.assertNoUserMaster(t)
	r.inv.sb.assertLocksReleased(t, r.e)
}

func (e *lbEnv) assertNoUserMaster(t *testing.T) {
	t.Helper()
	if e.userCtl == "" {
		return
	}
	if entries := lbEntries(t, e.userCtl); len(entries) != 0 {
		t.Errorf("the user's ControlPath directory holds %v: rexec created or attached to a user master", entries)
	}
	if pids := sshtest.ProcessesMentioning(t, e.userCtl); len(pids) != 0 {
		t.Errorf("a user master is running: %s", lbDescribe(pids))
	}
}

// assertLocksReleased probes the local workspace lock and the worker-side
// exclusion object with independent acquirers.
func (sb *lbSandbox) assertLocksReleased(t *testing.T, e *lbEnv) {
	t.Helper()
	if held, err := lock.Acquire(context.Background(), sb.lockFile, false); err != nil {
		t.Errorf("the local workspace lock %s was not released: %v", sb.lockFile, err)
	} else {
		_ = held.Release()
	}
	if lbExists(sb.object()) && !waitForRelease(t, e.flock, sb.object()) {
		t.Errorf("the FR-031 exclusion object is still held")
	}
}

// connections returns the server's accepted-connection count.
func (e *lbEnv) connections(t *testing.T) int {
	t.Helper()
	return e.srv.Connections(t)
}

// lbAssertDirectArgv proves the oracle really ran unshared: no session it
// started carried a ControlPath other than "none" or the FR-040 guard, unless
// the staged loss added the guard on purpose.
func lbAssertDirectArgv(t *testing.T, r *lbRun) {
	t.Helper()
	for argv := range strings.SplitSeq(lbRead(filepath.Join(r.state, "sessions")), "\x00") {
		if argv == "" || strings.HasPrefix(argv, "-o ProxyCommand=false -o ControlPath=none ") {
			continue
		}
		if strings.Contains(argv, "ControlPath=/") || strings.Contains(argv, "ProxyCommand=false") {
			t.Errorf("the direct oracle ran a multiplexed session: %q", argv)
		}
	}
}

// ── The matrix ──

func TestLoopbackMuxProofMatrix(t *testing.T) {
	cases := []struct {
		name string
		fn   func(t *testing.T)
	}{
		{"teardown/success", lbTeardownSuccess},
		{"teardown/classified failure", lbTeardownClassifiedFailure},
		{"teardown/SIGINT", func(t *testing.T) { lbTeardownSignal(t, syscall.SIGINT) }},
		{"teardown/SIGTERM", func(t *testing.T) { lbTeardownSignal(t, syscall.SIGTERM) }},
		{"teardown/SIGKILL", lbTeardownSIGKILL},
		{"negative control/user ControlPersist master persists", lbUserMasterPersists},
		{"concurrent invocations are isolated", lbConcurrentIsolation},
		{"killed session releases the span holder", lbKilledSessionReleasesHolder},
		{"master kill/run: synchronization", lbPhaseKill(lbPhaseCase{
			sync: false, trigger: lbPushPattern, wantStatus: statusSyncFailure,
			wantReasons: []outcomeReason{reasonSyncFailure}, wantPhase: phaseSync,
		})},
		{"master kill/sync: synchronization", lbPhaseKill(lbPhaseCase{
			sync: true, trigger: lbPushPattern, wantStatus: statusSyncFailure,
			wantReasons: []outcomeReason{reasonSyncFailure}, wantPhase: phaseSync,
		})},
		{"master kill/run: Git-context materialization", lbPhaseKill(lbPhaseCase{
			sync: false, gitContext: true, trigger: "*rexec-git-context*", wantStatus: statusSyncFailure,
			wantReasons: []outcomeReason{reasonGitContextFailure}, wantPhase: phaseGitContext,
		})},
		{"master kill/sync: Git-context materialization", lbPhaseKill(lbPhaseCase{
			sync: true, gitContext: true, trigger: "*rexec-git-context*", wantStatus: statusSyncFailure,
			wantReasons: []outcomeReason{reasonGitContextFailure}, wantPhase: phaseGitContext,
		})},
		{"master kill/run: before the go-ahead", lbPhaseKill(lbPhaseCase{
			trigger: "*" + strings.TrimSpace(runGroupSentinel) + "*", wantStatus: statusWorkerUnavailable,
			wantReasons: []outcomeReason{reasonWorkerUnavailable}, wantPhase: phaseExecute,
		})},
		{"master kill/run: after the go-ahead", lbPhaseKill(lbPhaseCase{
			afterGoAhead: true, wantStatus: statusCompletionUnknown,
			wantReasons: []outcomeReason{reasonCompletionUnknown}, wantPhase: phaseExecute,
			// The command group was reported, so FR-040's one standalone
			// connection terminates it after the master is gone.
			wantMuxConnections: 2,
		})},
		{"master kill/run: retrieval", lbPhaseKill(lbPhaseCase{
			pull: true, trigger: lbPullPattern, wantStatus: statusPullOnly,
			// ERR-013 precedence: whether the client attributes the loss to
			// the transfer or to the span it observed lost is a race between
			// two sessions on the same dead transport, in both modes; both
			// reasons are 24.
			wantReasons: []outcomeReason{reasonPullFailure, reasonPullRefusedExclusionLost}, wantPhase: phasePull,
		})},
		{"cold-lock wait replacement", lbColdLockReplacement},
		{"convergence backstop releases the mutation lock", lbConvergenceBackstop},
		{"exit status parity/0", lbExitParity("exit 0", 0, reasonCommandExit)},
		{"exit status parity/1", lbExitParity("exit 1", 1, reasonCommandExit)},
		// A command's own 255 is indistinguishable from OpenSSH's transport
		// status, and the released client resolves it conservatively as
		// completion unknown (internal/remote sshTransportExit); multiplexing
		// must keep exactly that answer.
		{"exit status parity/255", lbExitParity("exit 255", statusCompletionUnknown, reasonCompletionUnknown)},
		// A shell killed by SIGTERM is reported by the command wrapper as the
		// conventional 128+15.
		{"exit status parity/signal death", lbExitParity("kill -TERM $$", 128+int(syscall.SIGTERM), reasonCommandExit)},
		// PV-T13-001 from here: cancellation parity in the phases cases 3 and
		// 4 do not reach, the never-ready master, and teardown failure.
		{"cancellation/SIGINT: Git-context materialization", lbPhaseCancel(syscall.SIGINT, lbCancelGitContext)},
		{"cancellation/SIGTERM: Git-context materialization", lbPhaseCancel(syscall.SIGTERM, lbCancelGitContext)},
		{"cancellation/SIGINT: before the go-ahead", lbPhaseCancel(syscall.SIGINT, lbCancelBeforeGoAhead)},
		{"cancellation/SIGTERM: before the go-ahead", lbPhaseCancel(syscall.SIGTERM, lbCancelBeforeGoAhead)},
		{"cancellation/SIGINT: retrieval", lbPhaseCancel(syscall.SIGINT, lbCancelRetrieval)},
		{"cancellation/SIGTERM: retrieval", lbPhaseCancel(syscall.SIGTERM, lbCancelRetrieval)},
		{"master never ready", lbNeverReadyMaster},
		{"teardown failure/-O exit refused", lbTeardownFailure(lbRefusedExit)},
		{"teardown failure/control directory not removable", lbTeardownFailure(lbStrayEntry)},
		// GitHub #27 from here: a transaction whose client is killed frees the
		// mutation lock on end-of-input alone.
		{"convergence client loss/" + lbLossDirectClient, func(t *testing.T) { lbClientLoss(t, lbLossDirectClient) }},
		{"convergence client loss/" + lbLossMuxSession, func(t *testing.T) { lbClientLoss(t, lbLossMuxSession) }},
		{"convergence client loss/" + lbLossMaster, func(t *testing.T) { lbClientLoss(t, lbLossMaster) }},
	}
	if len(cases) != lbExpectedCases {
		t.Fatalf("the matrix declares %d cases, its proofs expect %d", len(cases), lbExpectedCases)
	}
	passed := 0
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.fn(t)
			// Reached only when tc.fn neither skipped nor failed fatally;
			// Skip and Fatal end the goroutine before this line.
			if !t.Failed() {
				passed++
			}
		})
	}
	if passed != lbExpectedCases {
		t.Fatalf("loopback proof matrix: %d of %d cases passed; a skipped or failed case cannot satisfy PV-T8-001, PV-T13-001, or GitHub #27's PV-T3-001", passed, lbExpectedCases)
	}
	t.Logf("loopback proof matrix: %d of %d cases passed (PV-T8-001, PV-T13-001, GitHub #27 PV-T3-001)", passed, lbExpectedCases)
}

// ── Teardown (FR-038, EC-034, EC-039) ──

// lbTeardownSuccess: a successful invocation under a user master
// configuration opens exactly one connection and leaves nothing behind.
func lbTeardownSuccess(t *testing.T) {
	e := lbSetup(t)
	e.useUserMaster(t)
	sb := e.newSandbox(t, "")
	before := e.connections(t)
	r := e.start(t, lbInvocation{mode: lbMux, sb: sb, args: []string{"--", "sh", "-c", "printf ok"}})
	res := r.wait(t)
	if res.code != 0 || res.stdout != "ok" {
		t.Fatalf("status %d, stdout %q; want 0, %q%s", res.code, res.stdout, "ok", r.report(t))
	}
	if got := e.connections(t) - before; got != 1 {
		t.Errorf("server connections = %d, want 1: the master's alone (FR-038)", got)
	}
	if got := len(r.masters(t)); got != 1 {
		t.Errorf("masters started = %d, want 1", got)
	}
	r.assertTornDown(t)
}

// lbTeardownClassifiedFailure: a retrieval of a path that does not exist is a
// classified rexec failure (24/pull_failure) after the command; teardown
// follows it all the same.
func lbTeardownClassifiedFailure(t *testing.T) {
	e := lbSetup(t)
	e.useUserMaster(t)
	sb := e.newSandbox(t, "")
	r := e.start(t, lbInvocation{mode: lbMux, sb: sb, args: []string{"--pull", "missing", "--", "true"}})
	res := r.wait(t)
	if res.code != statusPullOnly || res.outcome != string(reasonPullFailure) {
		t.Fatalf("status %d/%s, want %d/%s%s", res.code, res.outcome, statusPullOnly, reasonPullFailure, r.report(t))
	}
	if strings.Contains(res.stderr, masterExitClause) {
		t.Errorf("a failure with a live master carries the master-exit clause: %s", res.stderr)
	}
	r.assertTornDown(t)
}

// lbTeardownSignal: SIGINT is delivered to the client's whole process group,
// as a terminal's Ctrl-C is (EC-039); SIGTERM to the client process alone, as
// kill(1) does. Both arrive while the requested command runs, so the oracle
// status is the direct transport's cancellation after possible start.
func lbTeardownSignal(t *testing.T, sig syscall.Signal) {
	e := lbSetup(t)
	e.useUserMaster(t)
	results := map[string]lbResult{}
	for _, mode := range []string{lbDirect, lbMux} {
		sb := e.newSandbox(t, "")
		before := e.connections(t)
		r := e.start(t, lbInvocation{mode: mode, sb: sb, args: sb.waitCommand("cmd")})
		sb.waitStarted(t, "cmd", r)
		if mode == lbMux {
			lbAssertTokenLive(t, r.base, 3)
		}
		target := r.cmd.Process.Pid
		if sig == syscall.SIGINT {
			target = -target
		}
		if err := syscall.Kill(target, sig); err != nil {
			t.Fatalf("signal the client: %v", err)
		}
		res := r.wait(t)
		results[mode] = res
		t.Logf("%s: status %d, outcome %s, phase %s", mode, res.code, res.outcome, res.phase)
		if mode == lbDirect {
			lbAssertDirectArgv(t, r)
			// The oracle's sessions honored the user configuration, so its
			// user master is the oracle's own artifact: close it before the
			// multiplexed run is held to an empty user ControlPath.
			e.closeUserMaster(t)
			continue
		}
		if res.code != statusCompletionUnknown || res.outcome != string(reasonCompletionUnknownCancelled) {
			t.Errorf("status %d/%s, want %d/%s%s", res.code, res.outcome,
				statusCompletionUnknown, reasonCompletionUnknownCancelled, r.report(t))
		}
		// EC-039: the remote group termination rode the still-live master,
		// so the invocation still opened only the master's connection.
		if got := e.connections(t) - before; got != 1 {
			t.Errorf("server connections = %d, want 1: cancellation must not open a standalone connection while the master lives", got)
		}
		if !lbWaitFor(5*time.Second, func() bool { return len(sshtest.ProcessesMentioning(t, sb.flags)) == 0 }) {
			t.Errorf("the requested command survived the cancellation: %v", lbDescribe(sshtest.ProcessesMentioning(t, sb.flags)))
		}
		r.assertTornDown(t)
	}
	lbAssertParity(t, results[lbDirect], results[lbMux], false)
}

// lbTeardownSIGKILL: the client runs no code after SIGKILL, so everything
// here is the parent-death signal's and OpenSSH's doing. FR-038 requires no
// ssh process once the termination grace has elapsed and permits only the
// inert control directory, which the next invocation sweeps (FR-039).
func lbTeardownSIGKILL(t *testing.T) {
	e := lbSetup(t)
	e.useUserMaster(t)
	sb := e.newSandbox(t, "")
	r := e.start(t, lbInvocation{mode: lbMux, sb: sb, args: sb.waitCommand("cmd")})
	sb.waitStarted(t, "cmd", r)
	if holders := lbHolderPIDs(t, sb.object()); len(holders) != 1 || probeExclusive(t, e.flock, sb.object()) {
		t.Fatalf("the span is not held by one holder while the command runs (holders %v)%s", holders, r.report(t))
	}
	masters := r.masters(t)
	if len(masters) != 1 {
		t.Fatalf("masters %v, want one", masters)
	}
	lbAssertTokenLive(t, r.base, 3)
	killedAt := time.Now()
	if err := r.cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL the client: %v", err)
	}
	<-r.done
	grace := killedAt.Add(rexecexec.TerminateGrace + time.Second)
	gone := lbWaitFor(time.Until(grace), func() bool {
		return !lbLive(masters[0]) && len(sshtest.ProcessesMentioning(t, r.base)) == 0 &&
			len(sshtest.ProcessesMentioning(t, e.cfg)) == 0
	})
	if !gone {
		t.Errorf("ssh processes remain %v after the termination grace: %v", time.Since(killedAt),
			lbDescribe(append(sshtest.ProcessesMentioning(t, r.base), sshtest.ProcessesMentioning(t, e.cfg)...)))
	} else {
		t.Logf("the master and every ssh process were gone %v after the client's SIGKILL", time.Since(killedAt).Round(time.Millisecond))
	}
	e.assertNoUserMaster(t)
	// The holder rode the master; its channel closed with it. The object
	// itself stays shared-locked by the still-running command's wrapper (its
	// FR-031 execution hold), so the holder's release is observed as the
	// holder process and its descriptor going away, and the independent
	// exclusive probe follows once the command has ended.
	if !lbWaitFor(10*time.Second, func() bool { return len(lbHolderPIDs(t, sb.object())) == 0 }) {
		t.Errorf("the FR-031 span holder survived the client's SIGKILL: %s", lbDescribe(lbHolderPIDs(t, sb.object())))
	} else {
		t.Logf("the span holder released %v after the client's SIGKILL", time.Since(killedAt).Round(time.Millisecond))
	}
	sb.release(t)
	if !waitForRelease(t, e.flock, sb.object()) {
		t.Errorf("the exclusion object is still held after the orphaned command ended")
	}
	if held, err := lock.Acquire(context.Background(), sb.lockFile, false); err != nil {
		t.Errorf("the local workspace lock was not released by the client's death: %v", err)
	} else {
		_ = held.Release()
	}

	residue := lbEntries(t, r.base)
	prefix := "rexec-mux-" + strconv.Itoa(r.cmd.Process.Pid) + "-"
	for _, name := range residue {
		if !strings.HasPrefix(name, prefix) {
			t.Errorf("unexpected residue %q under the control base", name)
			continue
		}
		children := lbEntries(t, filepath.Join(r.base, name))
		for _, c := range children {
			if c != "s" && !strings.HasPrefix(c, "s.") {
				t.Errorf("control directory residue holds %q", c)
			}
		}
		t.Logf("residue after SIGKILL: control directory with children %v", children)
	}

	// FR-039: the next invocation on the same base sweeps the dead client's
	// directory and removes its own.
	sb.release(t)
	next := e.start(t, lbInvocation{mode: lbMux, sb: sb, base: r.base, args: []string{"--", "true"}})
	if res := next.wait(t); res.code != 0 {
		t.Fatalf("the follow-up invocation exited %d%s", res.code, next.report(t))
	}
	next.assertTornDown(t)
}

// lbUserMasterPersists is the negative control for every teardown case: the
// same user configuration, without rexec's options, does background a master
// that outlives its client. Without it the empty user ControlPath asserted
// elsewhere could be an artifact of a configuration that never multiplexes.
func lbUserMasterPersists(t *testing.T) {
	e := lbSetup(t)
	e.useUserMaster(t)
	res := e.srv.Run(t, e.cfg, e.srv.Alias, "true")
	if res.ExitCode != 0 {
		t.Fatalf("plain ssh under the user configuration exited %d: %s", res.ExitCode, res.Stderr)
	}
	if !lbWaitFor(5*time.Second, func() bool { return len(lbEntries(t, e.userCtl)) == 1 }) {
		t.Fatalf("no user master socket appeared: %v", lbEntries(t, e.userCtl))
	}
	// A ControlPersist master retitles itself "ssh: PATH [mux]" when it
	// detaches, so it is found by its ControlPath, not by its -F argument.
	if pids := sshtest.ProcessesMentioning(t, e.userCtl); len(pids) == 0 {
		t.Errorf("no persisted master process after its client exited")
	} else {
		t.Logf("persisted user master: %s", lbDescribe(pids))
	}
	e.closeUserMaster(t)
}

// closeUserMaster stops a user master left by plain ssh use and waits for it.
func (e *lbEnv) closeUserMaster(t *testing.T) {
	t.Helper()
	if len(lbEntries(t, e.userCtl)) == 0 {
		return
	}
	if res := e.srv.Run(t, e.cfg, "-O", "exit", e.srv.Alias); res.ExitCode != 0 {
		t.Errorf("-O exit of the user master: %d %s", res.ExitCode, res.Stderr)
	}
	if !lbWaitFor(5*time.Second, func() bool {
		return len(lbEntries(t, e.userCtl)) == 0 && len(sshtest.ProcessesMentioning(t, e.userCtl)) == 0
	}) {
		t.Errorf("the user master did not exit")
	}
}

// ── Concurrency (EC-040) ──

// lbConcurrentIsolation: two invocations share one control-directory base.
// Killing one's master fails only that one, its teardown leaves the other's
// directory alone, and the other completes normally.
func lbConcurrentIsolation(t *testing.T) {
	e := lbSetup(t)
	base := sshtest.ShortDir(t)
	sbA, sbB := e.newSandbox(t, ""), e.newSandbox(t, "")
	a := e.start(t, lbInvocation{mode: lbMux, sb: sbA, base: base, args: sbA.waitCommand("a")})
	b := e.start(t, lbInvocation{mode: lbMux, sb: sbB, base: base, args: sbB.waitCommand("b")})
	sbA.waitStarted(t, "a", a)
	sbB.waitStarted(t, "b", b)

	mA, mB := a.masters(t), b.masters(t)
	if len(mA) != 1 || len(mB) != 1 || mA[0] == mB[0] {
		t.Fatalf("masters A %v, B %v: want one distinct master each", mA, mB)
	}
	dirs := lbEntries(t, base)
	if len(dirs) != 2 {
		t.Fatalf("control directories %v, want two", dirs)
	}
	dirA := lbControlDir(mA[0])
	if dirA == "" || !slices.Contains(dirs, filepath.Base(dirA)) {
		t.Fatalf("A's master %d names control directory %q, not one of %v", mA[0], dirA, dirs)
	}

	b.killMaster(t)
	resB := b.wait(t)
	if resB.code != statusCompletionUnknown {
		t.Errorf("B after its master's death: status %d/%s, want %d%s", resB.code, resB.outcome, statusCompletionUnknown, b.report(t))
	}
	if !lbLive(mA[0]) {
		t.Fatalf("A's master died with B's")
	}
	if got := lbEntries(t, base); len(got) != 1 || got[0] != filepath.Base(dirA) {
		t.Errorf("after B's teardown the base holds %v, want only A's %s", got, filepath.Base(dirA))
	}
	if !lbExists(filepath.Join(dirA, "s")) {
		t.Errorf("A's control socket disappeared with B's teardown")
	}

	sbA.release(t)
	resA := a.wait(t)
	if resA.code != 0 || resA.stdout != "a-done" {
		t.Errorf("A: status %d, stdout %q; want 0, %q%s", resA.code, resA.stdout, "a-done", a.report(t))
	}
	if len(a.masters(t)) != 1 {
		t.Errorf("A started %d masters, want 1", len(a.masters(t)))
	}
	a.assertTornDown(t)
	sbB.assertLocksReleased(t, e)
}

// ── Span holder (FR-031 over FR-040) ──

// lbKilledSessionReleasesHolder: SIGKILL of the span holder's own ssh client
// closes only its channel; the worker-side holder sees end-of-file and
// releases its hold, while the master and the sibling command session keep
// running. The direct oracle severs the holder's own connection the same way,
// and the multiplexed release must be no slower.
//
// The exclusion object stays shared-locked throughout by the running
// command's wrapper (its own FR-031 execution hold, by design), so an
// exclusive probe cannot succeed until the command ends. The holder's release
// is therefore observed from /proc — the holder shell, the only process of
// its kind with a descriptor on the object, is gone — and the independent
// `flock -n` probe in assertTornDown confirms afterwards that nothing else
// kept a hold.
func lbKilledSessionReleasesHolder(t *testing.T) {
	e := lbSetup(t)
	latency := map[string]time.Duration{}
	results := map[string]lbResult{}
	for _, mode := range []string{lbDirect, lbMux} {
		sb := e.newSandbox(t, "")
		r := e.start(t, lbInvocation{mode: mode, sb: sb, args: sb.waitCommand("cmd")})
		sb.waitStarted(t, "cmd", r)
		if probeExclusive(t, e.flock, sb.object()) {
			t.Fatalf("%s: the span is not held while the command runs", mode)
		}
		if holders := lbHolderPIDs(t, sb.object()); len(holders) != 1 {
			t.Fatalf("%s: worker-side holders %v, want one%s", mode, holders, r.report(t))
		}
		holder := lbSSHClients(t, "rexec-exclusion-holder", sb.workerRoot)
		command := lbSSHClients(t, strings.TrimSpace(runGroupSentinel), sb.workerRoot)
		if len(holder) != 1 || len(command) != 1 {
			t.Fatalf("%s: holder clients %v, command clients %v; want one each%s", mode, holder, command, r.report(t))
		}
		killedAt := time.Now()
		if err := syscall.Kill(holder[0], syscall.SIGKILL); err != nil {
			t.Fatalf("kill the holder's client: %v", err)
		}
		if !lbWaitFor(20*time.Second, func() bool { return len(lbHolderPIDs(t, sb.object())) == 0 }) {
			t.Fatalf("%s: the span holder never released after its client died: %s", mode, lbDescribe(lbHolderPIDs(t, sb.object())))
		}
		latency[mode] = time.Since(killedAt)
		if mode == lbMux {
			if !lbLive(r.masters(t)[0]) {
				t.Errorf("the master died with one of its sessions")
			}
			if !lbLive(command[0]) {
				t.Errorf("the sibling command session died with the holder's")
			}
		}
		sb.release(t)
		res := r.wait(t)
		results[mode] = res
		t.Logf("%s: hold released %v after the holder's client died; final status %d/%s",
			mode, latency[mode].Round(time.Millisecond), res.code, res.outcome)
		if mode == lbDirect {
			lbAssertDirectArgv(t, r)
		}
		r.assertTornDown(t)
	}
	if latency[lbMux] > latency[lbDirect]+time.Second {
		t.Errorf("multiplexed release took %v, direct %v: a multiplexed session must release no later", latency[lbMux], latency[lbDirect])
	}
	lbAssertParity(t, results[lbDirect], results[lbMux], false)
}

// ── Master kill per phase (FR-040, EC-038) ──

// The shim's trigger patterns. rsync runs its remote end as
// "rsync --server [--sender] ...": a pull adds --sender, a push follows
// --server with its single-dash short options.
//
// Shell trap: the shim expands these unquoted in a case pattern, where quote
// characters coming from an expansion are literal, not quoting. They must
// therefore contain none; the spaces need no quoting because a case pattern is
// never field-split.
const (
	lbPushPattern = `*rsync --server -[!-]*`
	lbPullPattern = `*rsync --server --sender*`
)

type lbPhaseCase struct {
	sync         bool
	gitContext   bool
	pull         bool
	afterGoAhead bool
	trigger      string
	wantStatus   int
	wantReasons  []outcomeReason
	wantPhase    string
	// wantMuxConnections is the server's connection count for the
	// multiplexed run; zero means 1, the master's alone.
	wantMuxConnections int
}

func lbPhaseKill(tc lbPhaseCase) func(t *testing.T) {
	return func(t *testing.T) {
		e := lbSetup(t)
		results := map[string]lbResult{}
		for _, mode := range []string{lbDirect, lbMux} {
			extra := ""
			if tc.gitContext {
				extra = "\n[sync]\ngit_context = true\n"
			}
			sb := e.newSandbox(t, extra)
			if tc.gitContext {
				lbSeedHistory(t, sb)
			}
			inv := lbInvocation{mode: mode, sb: sb, trigger: tc.trigger, killOnTrigger: true}
			switch {
			case tc.sync:
				inv.args = []string{"sync"}
			case tc.pull:
				inv.args = []string{"--pull", "dist", "--", "sh", "-c", "mkdir -p dist && printf artifact > dist/a"}
			case tc.afterGoAhead:
				// The requested command publishes the trigger itself: the loss
				// lands while it runs, after the go-ahead by construction.
				inv.state = t.TempDir()
				inv.args = []string{"--", "sh", "-c", "printf x > " + shell.Quote(filepath.Join(inv.state, "trigger")) +
					"; while [ ! -e " + shell.Quote(filepath.Join(inv.state, "ack")) + " ]; do sleep 0.05; done; sleep 1; exit 0"}
			default:
				inv.args = []string{"--", "true"}
			}
			before := e.connections(t)
			r := e.start(t, inv)
			res := r.wait(t)
			select {
			case <-r.killed:
			case <-time.After(10 * time.Second):
				t.Fatalf("%s: the trigger handler never finished", mode)
			}
			if !lbExists(filepath.Join(r.state, "ack")) {
				t.Fatalf("%s: the staged loss never happened%s", mode, r.report(t))
			}
			results[mode] = res
			t.Logf("%s: status %d, outcome %s, phase %s", mode, res.code, res.outcome, res.phase)
			if res.code != tc.wantStatus || !slices.Contains(tc.wantReasons, outcomeReason(res.outcome)) || res.phase != tc.wantPhase {
				t.Errorf("%s: %d/%s in %s, want %d/one of %v in %s%s", mode, res.code, res.outcome, res.phase,
					tc.wantStatus, tc.wantReasons, tc.wantPhase, r.report(t))
			}
			if mode == lbDirect {
				lbAssertDirectArgv(t, r)
				// Negative control for the multiplexed count below: the
				// oracle's sessions really did connect one by one (the
				// master, then at least the executables check, the span
				// holder and the session that met the loss).
				if got := e.connections(t) - before; got < 3 {
					t.Errorf("the direct oracle opened %d connection(s); per-session connections were expected", got)
				}
				r.inv.sb.assertLocksReleased(t, e)
				continue
			}
			if !strings.Contains(res.stderr, masterExitClause) {
				t.Errorf("diagnostic lacks the master-exit clause %q:\n%s", masterExitClause, res.stderr)
			}
			if got := len(r.masters(t)); got != 1 {
				t.Errorf("masters started = %d, want 1: no replacement after the span (EC-038)", got)
			}
			want := tc.wantMuxConnections
			if want == 0 {
				want = 1
			}
			if got := e.connections(t) - before; got != want {
				t.Errorf("server connections = %d, want %d: no multiplexed session may connect on its own after the master died", got, want)
			}
			if tc.afterGoAhead {
				// The second connection must be D-007's standalone group
				// termination and nothing else.
				standalone := 0
				for argv := range strings.SplitSeq(lbRead(filepath.Join(r.state, "sessions")), "\x00") {
					if strings.Contains(argv, "ControlPath=none") {
						standalone++
						if !strings.Contains(argv, "rexec-terminate") || strings.Contains(argv, "ProxyCommand=false") {
							t.Errorf("an unguarded standalone session that is not the group termination: %q", argv)
						}
					}
				}
				if standalone != 1 {
					t.Errorf("standalone sessions = %d, want exactly the one group termination%s", standalone, r.report(t))
				}
			}
			r.assertTornDown(t)
		}
		lbAssertParity(t, results[lbDirect], results[lbMux], tc.pull)
	}
}

// lbSeedHistory gives the sandbox a history for the Git-context opt-in to
// materialize: two commits and a staged addition.
func lbSeedHistory(t *testing.T, sb *lbSandbox) {
	t.Helper()
	for i, name := range []string{"one.txt", "two.txt"} {
		if err := os.WriteFile(filepath.Join(sb.repo, name), []byte(name+"\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		gitInSandbox(t, sb.repo, "add", name)
		gitInSandbox(t, sb.repo, "commit", "--quiet", "-m", "commit "+strconv.Itoa(i))
	}
	if err := os.WriteFile(filepath.Join(sb.repo, "staged.txt"), []byte("staged\n"), 0o600); err != nil {
		t.Fatalf("write staged.txt: %v", err)
	}
	gitInSandbox(t, sb.repo, "add", "staged.txt")
}

// ── Cancellation per phase (FR-040, ERR-007, ERR-008, FR-011; PV-T13-001) ──

// lbCancelPhase is one phase a cancellation lands in: the session the shim
// holds in flight there, the worker-side process that proves the hold reached
// the remote end, and the classification the released transport gives a
// cancellation in that phase.
type lbCancelPhase struct {
	gitContext bool
	args       func(sb *lbSandbox) []string
	hold       string
	holdAfter  string
	inFlight   func(args []string) bool
	// notRun, when set, is a file the requested command would create: its
	// absence afterwards is ERR-008's "no command started".
	notRun     func(sb *lbSandbox) string
	wantStatus int
	wantReason outcomeReason
	wantPhase  string
}

// lbRsyncServer matches the worker-side end of an rsync transfer: the receiver,
// or with sender the sender, whose short-option cluster begins with flags when
// flags is set. The local rsync client never runs --server, and the shim and
// the ssh client carry the remote command as one argument, so neither can
// match.
func lbRsyncServer(sender bool, flags string) func([]string) bool {
	return func(args []string) bool {
		if len(args) < 3 || filepath.Base(args[0]) != "rsync" || args[1] != "--server" || (args[2] == "--sender") != sender {
			return false
		}
		return flags == "" || slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, flags) })
	}
}

// lbMetadataPassFlags opens the server-side option cluster of a Git-context
// pass that preserves times. Every Git-context transfer is preceded by a
// rexec-verify control session (internal/sync verifyPassDest), and of the
// transfers after the first of those only the mutable-metadata and state
// passes carry -t: the object passes drop it by design
// (gitContextObjectModeFlags). The first match is therefore the metadata
// pass. A change to rsync's flag rendering makes the hold never happen, which
// fails the case loudly rather than holding a different pass.
const lbMetadataPassFlags = "-slDtp"

var (
	// The mutable-metadata pass: a fail-closed Git-context transfer, held with
	// the synchronization passes before it and the object passes after the
	// arming session excluded (see lbMetadataPassFlags). Paths and long
	// options cannot select it: rsync's secluded arguments keep them off the
	// argv. The reference object pass would be the wrong session to hold: it
	// is best-effort and its failure is swallowed (internal/sync
	// PushGitContext). The patterns have no quote characters; see the shell
	// trap at lbPushPattern.
	lbCancelGitContext = lbCancelPhase{
		gitContext: true,
		args:       func(*lbSandbox) []string { return []string{"--", "true"} },
		holdAfter:  "*rexec-verify*",
		hold:       "*rsync --server " + lbMetadataPassFlags + "*",
		inFlight:   lbRsyncServer(false, lbMetadataPassFlags),
		wantStatus: statusClientOrCancelled, wantReason: reasonPreCommandCancelled, wantPhase: phaseGitContext,
	}
	// The command wrapper's session with its stdin withheld: the wrapper has
	// started on the worker and reported its process group, and is blocked
	// reading the identity triple that precedes its proven-hold report, so the
	// client cannot have sent the go-ahead. FR-031 makes that answer the
	// pre-command boundary; cases 3 and 4 are the same signals one decision
	// later, while the command runs, and must be 23 where these are 21.
	lbCancelBeforeGoAhead = lbCancelPhase{
		args: func(sb *lbSandbox) []string {
			return []string{"--", "sh", "-c", "printf x > " + shell.Quote(filepath.Join(sb.flags, "ran"))}
		},
		hold: "*" + strings.TrimSpace(runGroupSentinel) + "*",
		inFlight: func(args []string) bool {
			return len(args) > 3 && args[0] == "sh" && args[1] == "-c" && args[3] == "rexec-group"
		},
		notRun:     func(sb *lbSandbox) string { return filepath.Join(sb.flags, "ran") },
		wantStatus: statusClientOrCancelled, wantReason: reasonPreCommandCancelled, wantPhase: phaseExecute,
	}
	// The command has succeeded, so ERR-008's pull_cancelled owns the status;
	// caller cancellation outranks the span loss the cancellation itself
	// causes (run.go), so unlike the master-kill retrieval case only one
	// reason is acceptable.
	lbCancelRetrieval = lbCancelPhase{
		args: func(*lbSandbox) []string {
			return []string{"--pull", "dist", "--", "sh", "-c", "mkdir -p dist && printf artifact > dist/a"}
		},
		hold:       lbPullPattern,
		inFlight:   lbRsyncServer(true, ""),
		wantStatus: statusPullOnly, wantReason: reasonPullCancelled, wantPhase: phasePull,
	}
)

// lbPhaseCancel: the client is cancelled — SIGINT to its whole process group
// as a terminal's Ctrl-C is, or SIGTERM to the process alone as kill(1) does —
// while the phase's session is in flight on the transport, first over the
// direct oracle and then multiplexed. The direct run's status, reason and
// phase decide; the multiplexed run must equal them and, because its master
// was live throughout, must neither open a second connection nor carry the
// master-exit clause.
func lbPhaseCancel(sig syscall.Signal, tc lbCancelPhase) func(t *testing.T) {
	return func(t *testing.T) {
		e := lbSetup(t)
		results := map[string]lbResult{}
		for _, mode := range []string{lbDirect, lbMux} {
			extra := ""
			if tc.gitContext {
				extra = "\n[sync]\ngit_context = true\n"
			}
			sb := e.newSandbox(t, extra)
			if tc.gitContext {
				lbSeedHistory(t, sb)
			}
			before := e.connections(t)
			r := e.start(t, lbInvocation{mode: mode, sb: sb, args: tc.args(sb), hold: tc.hold, holdAfter: tc.holdAfter})
			if !lbWaitFor(90*time.Second, func() bool { return lbExists(filepath.Join(r.state, "held")) }) {
				t.Fatalf("%s: the phase's session was never held%s", mode, r.report(t))
			}
			// Positive control for the absence check after the signal, and
			// proof that the phase really is in flight on the worker rather
			// than queued in the client.
			if !lbWaitFor(30*time.Second, func() bool { return len(lbRemoteProcs(t, e, tc.inFlight)) > 0 }) {
				t.Fatalf("%s: the held session's worker-side process never started%s", mode, r.report(t))
			}
			if mode == lbMux {
				lbAssertTokenLive(t, r.base, 3)
			}
			target := r.cmd.Process.Pid
			if sig == syscall.SIGINT {
				target = -target
			}
			if err := syscall.Kill(target, sig); err != nil {
				t.Fatalf("signal the client: %v", err)
			}
			res := r.wait(t)
			results[mode] = res
			t.Logf("%s: status %d, outcome %s, phase %s", mode, res.code, res.outcome, res.phase)
			if res.code != tc.wantStatus || res.outcome != string(tc.wantReason) || res.phase != tc.wantPhase {
				t.Errorf("%s: %d/%s in %s, want %d/%s in %s%s", mode, res.code, res.outcome, res.phase,
					tc.wantStatus, tc.wantReason, tc.wantPhase, r.report(t))
			}
			if !lbWaitFor(10*time.Second, func() bool { return len(lbRemoteProcs(t, e, tc.inFlight)) == 0 }) {
				t.Errorf("%s: the cancelled phase's worker-side process outlived the client: %s", mode,
					lbDescribe(lbRemoteProcs(t, e, tc.inFlight)))
			}
			if tc.notRun != nil && lbExists(tc.notRun(sb)) {
				t.Errorf("%s: the requested command ran although no go-ahead was sent", mode)
			}
			if mode == lbDirect {
				lbAssertDirectArgv(t, r)
				// Negative control for the multiplexed count below.
				if got := e.connections(t) - before; got < 3 {
					t.Errorf("the direct oracle opened %d connection(s); per-session connections were expected", got)
				}
				r.inv.sb.assertLocksReleased(t, e)
				continue
			}
			if strings.Contains(res.stderr, masterExitClause) {
				t.Errorf("a cancellation with a live master carries the master-exit clause:\n%s", res.stderr)
			}
			if got := len(r.masters(t)); got != 1 {
				t.Errorf("masters started = %d, want 1", got)
			}
			// EC-039: everything after the signal — the span release and any
			// remote group termination — rode the still-live master.
			if got := e.connections(t) - before; got != 1 {
				t.Errorf("server connections = %d, want 1: cancellation must not open a standalone connection while the master lives", got)
			}
			r.assertTornDown(t)
		}
		lbAssertParity(t, results[lbDirect], results[lbMux], false)
	}
}

// lbRemoteProcs returns the live worker-side processes of this case's server
// — descendants of its sshd listener — whose argv satisfies match. Ancestry,
// not a path on the command line, is what scopes them: rsync's secluded
// arguments (-s) carry every path over the protocol, so a worker-side rsync's
// argv names no file at all.
func lbRemoteProcs(t *testing.T, e *lbEnv, match func([]string) bool) []int {
	t.Helper()
	table := lbProcTable()
	var pids []int
	frontier := sshtest.ProcessesMentioning(t, filepath.Join(filepath.Dir(e.srv.ConfigPath), "sshd_config"))
	for len(frontier) > 0 {
		var next []int
		for pid, p := range table {
			if !slices.Contains(frontier, p.ppid) {
				continue
			}
			next = append(next, pid)
			data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline")) // #nosec G304 -- /proc entry.
			if err == nil && lbLive(pid) && match(strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")) {
				pids = append(pids, pid)
			}
		}
		frontier = next
	}
	return pids
}

// ── Never-ready master (ERR-014, FR-038; PV-T13-001) ──

// lbNeverReadyMaster: the master reaches the real server and fails to
// authenticate, so readiness never arrives. ERR-014 is the oracle — the
// released client's first contact is the compatibility probe, which this
// harness answers in process — and requires 20/worker_unavailable before the
// probe, with no worker session and, under FR-040, no direct connection
// standing in for the master.
//
// Authentication is made to fail by the case's client configuration alone
// (PubkeyAuthentication off ahead of the harness's own key), so the master's
// argv is exactly rexec's and the refusal is the real server's.
func lbNeverReadyMaster(t *testing.T) {
	e := lbSetup(t)
	e.cfg = e.srv.WriteConfig(t, "no_auth_config", "PubkeyAuthentication no")
	sb := e.newSandbox(t, "")
	before := e.connections(t)
	r := e.start(t, lbInvocation{mode: lbMux, sb: sb, args: []string{"--", "sh", "-c", "printf x > " + shell.Quote(filepath.Join(sb.flags, "ran"))}})
	res := r.wait(t)
	t.Logf("status %d, outcome %s, phase %s", res.code, res.outcome, res.phase)
	if res.code != statusWorkerUnavailable || res.outcome != string(reasonWorkerUnavailable) || res.phase != phaseCompatibility {
		t.Errorf("%d/%s in %s, want %d/%s in %s%s", res.code, res.outcome, res.phase,
			statusWorkerUnavailable, reasonWorkerUnavailable, phaseCompatibility, r.report(t))
	}
	if !strings.Contains(res.stderr, "Permission denied") {
		t.Errorf("the diagnostic does not carry the master's authentication failure:\n%s", res.stderr)
	}
	if got := len(r.masters(t)); got != 1 {
		t.Errorf("masters started = %d, want 1", got)
	}
	if sessions := lbRead(filepath.Join(r.state, "sessions")); sessions != "" {
		t.Errorf("worker sessions were started after the master failed: %q", strings.ReplaceAll(sessions, "\x00", "\n"))
	}
	if lbExists(filepath.Join(sb.flags, "ran")) {
		t.Errorf("the requested command ran")
	}
	if got := e.connections(t) - before; got != 1 {
		t.Errorf("server connections = %d, want 1: the master's attempt alone, with no direct fallback", got)
	}
	r.assertTornDown(t)

	// Negative control for the count: a direct session under the same
	// configuration also fails, and is still logged as a connection, so a
	// fallback would have been counted above even though it could not
	// authenticate either.
	before = e.connections(t)
	if direct := e.srv.Run(t, e.cfg, e.srv.Alias, "true"); direct.ExitCode != 255 {
		t.Errorf("a direct session under the failing configuration exited %d, want 255: %s", direct.ExitCode, direct.Stderr)
	}
	if got := e.connections(t) - before; got != 1 {
		t.Errorf("the failed direct session was logged as %d connection(s), want 1", got)
	}
}

// ── Teardown failure (ERR-014; PV-T13-001) ──

// The two ways ERR-014 names for teardown to fail.
const (
	// The master does not leave on `-O exit` and must be escalated.
	lbRefusedExit = "refused exit"
	// The control directory holds an entry that is not the master's socket,
	// which FR-039's removal refuses to delete.
	lbStrayEntry = "stray entry"
)

// lbTeardownFailure: the same invocation runs twice, once with a clean
// teardown and once with a teardown that fails, and its observable outcome —
// status, reason, phase, stdout — must be identical. The failure must appear
// only in diagnostics. The command exits 3 rather than 0 so that "unchanged"
// cannot be confused with a teardown failure collapsing to success.
func lbTeardownFailure(kind string) func(t *testing.T) {
	return func(t *testing.T) {
		e := lbSetup(t)
		results := map[bool]lbResult{}
		for _, failing := range []bool{false, true} {
			sb := e.newSandbox(t, "")
			args := sb.waitCommand("cmd")
			args[len(args)-1] += "; exit 3"
			r := e.start(t, lbInvocation{mode: lbMux, sb: sb, args: args, refuseExit: failing && kind == lbRefusedExit})
			sb.waitStarted(t, "cmd", r)
			masters := r.masters(t)
			if len(masters) != 1 {
				t.Fatalf("masters %v, want one%s", masters, r.report(t))
			}
			ctlDir := lbControlDir(masters[0])
			stray := filepath.Join(ctlDir, "stray")
			if failing && kind == lbStrayEntry {
				if err := os.WriteFile(stray, []byte("x"), 0o600); err != nil {
					t.Fatalf("plant the stray entry: %v", err)
				}
			}
			sb.release(t)
			res := r.wait(t)
			results[failing] = res
			t.Logf("failing teardown %v: status %d, outcome %s, phase %s", failing, res.code, res.outcome, res.phase)
			if res.code != 3 || res.outcome != string(reasonCommandExit) || res.stdout != "cmd-done" {
				t.Errorf("failing teardown %v: status %d/%s, stdout %q; want 3/%s, %q%s", failing,
					res.code, res.outcome, res.stdout, reasonCommandExit, "cmd-done", r.report(t))
			}
			diag := lbRead(filepath.Join(sb.repo, runlog.DirName, runlog.DiagnosticsName))
			want := map[string]string{lbRefusedExit: "-O exit failed", lbStrayEntry: "remove control directory"}[kind]
			if !failing {
				// Control: the same invocation tears down cleanly, so the
				// failure text below is the staged failure's and nothing else.
				if strings.Contains(res.stderr, "ssh multiplexing teardown") || !strings.Contains(diag, "clean=true") {
					t.Errorf("the control run's teardown was not clean:\nstderr:\n%s\ndiagnostics:\n%s", res.stderr, diag)
				}
				r.assertTornDown(t)
				continue
			}
			if !strings.Contains(res.stderr, want) {
				t.Errorf("stderr diagnostics lack the teardown failure %q:\n%s", want, res.stderr)
			}
			if !strings.Contains(diag, "ssh multiplexing teardown") || !strings.Contains(diag, "clean=false") {
				t.Errorf("diagnostics.log does not record the failed teardown:\n%s", diag)
			}
			if strings.Contains(res.stdout, want) || strings.Contains(res.stdout, "teardown") {
				t.Errorf("the teardown failure reached stdout: %q", res.stdout)
			}
			if rec, ok := lbLastRecord(t, sb.repo); !ok || rec.CommandExitCode == nil || *rec.CommandExitCode != 3 {
				t.Errorf("history record %+v does not carry the command's own status", rec)
			}
			if kind == lbRefusedExit {
				// The escalation still stopped the master: nothing remains.
				r.assertTornDown(t)
				continue
			}
			// The refused removal leaves exactly the directory it would not
			// delete; every process is gone and both locks are free.
			for _, token := range []string{r.base, e.cfg} {
				if pids := sshtest.ProcessesMentioning(t, token); len(pids) != 0 {
					t.Errorf("processes outlived the client: %v", lbDescribe(pids))
				}
			}
			if !lbExists(stray) {
				t.Errorf("the stray entry was deleted: removal must refuse what is not the master's socket")
			}
			if got := lbEntries(t, r.base); len(got) != 1 || got[0] != filepath.Base(ctlDir) {
				t.Errorf("control base holds %v, want only the refused directory %s", got, filepath.Base(ctlDir))
			}
			sb.assertLocksReleased(t, e)
		}
		if a, b := results[false], results[true]; a.code != b.code || a.outcome != b.outcome || a.phase != b.phase || a.stdout != b.stdout {
			t.Errorf("a failed teardown changed the outcome: clean %+v, failed %+v", a, b)
		}
	}
}

// ── Replacement before the span (EC-037) ──

// lbColdLockReplacement: the master dies while the invocation waits for the
// workspace lock — the run's pre-span wait with no session in flight — and
// the session that follows the wait (the span holder's) first starts a
// replacement, so the invocation succeeds over two masters and never a
// direct session.
func lbColdLockReplacement(t *testing.T) {
	e := lbSetup(t)
	sb := e.newSandbox(t, "")
	held, err := lock.Acquire(context.Background(), sb.lockFile, false)
	if err != nil {
		t.Fatalf("hold the workspace lock: %v", err)
	}
	releaseLock := func() {
		if held != nil {
			_ = held.Release()
			held = nil
		}
	}
	defer releaseLock()

	before := e.connections(t)
	r := e.start(t, lbInvocation{mode: lbMux, sb: sb, args: []string{"--", "sh", "-c", "printf replaced"}})
	if !lbWaitFor(60*time.Second, func() bool { return strings.Contains(lbRead(r.stderr), "waiting for the workspace lock") }) {
		t.Fatalf("the client never reported waiting for the workspace lock%s", r.report(t))
	}
	killed := r.killMaster(t)
	releaseLock()
	res := r.wait(t)
	if res.code != 0 || res.stdout != "replaced" {
		t.Fatalf("status %d/%s, stdout %q; want 0, %q%s", res.code, res.outcome, res.stdout, "replaced", r.report(t))
	}
	masters := r.masters(t)
	if len(masters) != 2 || masters[0] != killed {
		t.Errorf("masters %v, want the killed %d and one replacement", masters, killed)
	}
	if got := e.connections(t) - before; got != 2 {
		t.Errorf("server connections = %d, want 2: two masters and no direct session", got)
	}
	diag := lbRead(filepath.Join(sb.repo, runlog.DirName, runlog.DiagnosticsName))
	if !strings.Contains(diag, "replacement ready") {
		t.Errorf("diagnostics record no replacement:\n%s", diag)
	}
	r.assertTornDown(t)
}

// ── Convergence backstop (FR-040 acceptance; internal/worker converge.go cold) ──

// lbConvergenceBackstop: when the client-side convergence deadline expires
// with the worker-wide mutation lock held, killing the multiplexed session
// must release that lock no later than killing a direct session does.
//
// The real converge script runs over a real session, exactly as
// Converger.cold issues it (the "converge" protocol op through RunProtocol
// with the request line on an OS-pipe stdin), under a context deadline. The
// worker's own watchdog is set well past that deadline so it is the client's
// expiry, not the worker's, that ends the transaction.
//
// Staging: the transaction must block while holding the lock, and its only
// blocking step after `flock` is the installer. A uv identity is used because
// the script puts the store's Python and uv bin directories ahead of PATH for
// it; a staged Python bin directory holding a `mise` that sleeps is therefore
// what the transaction runs, without a real mise, network or root. Everything
// the script does up to and including taking the lock is the production path.
func lbConvergenceBackstop(t *testing.T) {
	e := lbSetup(t)
	t.Setenv("PATH", e.shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LB_MODE", lbMux)
	t.Setenv("LB_CONFIG", e.cfg)
	t.Setenv("LB_REAL_SSH", e.realSSH)
	t.Setenv("LB_TRIGGER", "")
	t.Setenv("LB_STATE", t.TempDir())

	newClient := func() *remote.Client {
		return &remote.Client{Host: e.srv.Alias, SSH: config.SSHConfig{BatchMode: true, ConnectTimeoutSeconds: 10}}
	}
	direct := lbBackstop(t, e, newClient(), "direct")

	c := newClient()
	dir, err := remote.CreateControlDir(remote.ControlDirOptions{
		FallbackBase: sshtest.ShortDir(t),
		UID:          os.Getuid(),
		PID:          os.Getpid(),
		PIDAlive:     func(pid int) bool { return syscall.Kill(pid, 0) == nil },
	})
	if err != nil {
		t.Fatalf("CreateControlDir: %v", err)
	}
	master, err := c.StartMaster(dir)
	if err != nil {
		t.Fatalf("StartMaster: %v", err)
	}
	c.Mux = remote.NewMuxBinding(dir, master)
	t.Cleanup(func() {
		for _, d := range c.Mux.Teardown() {
			t.Errorf("teardown: %s", d)
		}
	})
	if err := master.WaitReady(t.Context()); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	before := e.connections(t)
	mux := lbBackstop(t, e, c, "mux")
	if got := e.connections(t) - before; got != 0 {
		t.Errorf("the multiplexed transaction opened %d connection(s) of its own, want 0", got)
	}
	if _, exited := c.Mux.Master().Exit(); exited {
		t.Errorf("the master exited with the killed session")
	}
	t.Logf("mutation lock released %v after the deadline over a direct session, %v over a multiplexed one",
		direct.Round(time.Millisecond), mux.Round(time.Millisecond))
	if mux > direct+time.Second {
		t.Errorf("multiplexed release %v is later than direct %v", mux, direct)
	}
}

// lbStagedInstall is one cold transaction staged to block in its installer
// while holding the mutation lock; see lbConvergenceBackstop for why a uv
// identity is what makes that possible without a real mise.
type lbStagedInstall struct {
	root    string
	layout  worker.Layout
	argv    []string
	marker  string // holds the sleeping installer's pid once it runs
	receipt string
}

func lbStageColdInstall(t *testing.T, workerDeadline int) lbStagedInstall {
	t.Helper()
	root := t.TempDir()
	layout := lbLayout(root, "")
	if err := os.MkdirAll(filepath.Dir(layout.LockPath), 0o700); err != nil {
		t.Fatalf("create the lock directory: %v", err)
	}
	id := worker.Identity{
		Schema: worker.IdentitySchema, Backend: "pipx", Name: "loopback-tool", Version: "1.0.0",
		Platform: "linux-x86_64", Mechanism: "uv", MiseVersion: config.MiseVersion, StoreSchema: worker.StoreSchema,
		Package: "loopback-tool", PackageVersion: "1.0.0", Executable: "loopback-tool", Installer: "uv",
		PythonDigest: strings.Repeat("a", 64), UVDigest: strings.Repeat("b", 64),
	}
	marker := filepath.Join(root, "installing")
	pybin := filepath.Join(layout.Tools, id.PythonDigest, ".rexec-contribution", "bin")
	uvbin := filepath.Join(layout.Tools, id.UVDigest, ".rexec-contribution", "bin")
	for path, body := range map[string]string{
		filepath.Join(pybin, "python3"): "#!/bin/sh\nexit 0\n",
		filepath.Join(uvbin, "uv"):      "#!/bin/sh\nexit 0\n",
		filepath.Join(pybin, "mise"): "#!/bin/sh\nprintf '%s\\n' \"$$\" > " + shell.Quote(marker+".tmp") +
			" && mv " + shell.Quote(marker+".tmp") + " " + shell.Quote(marker) + "\nexec sleep 60\n",
		filepath.Join(layout.Receipts, id.PythonDigest+".json"): "{}\n",
		filepath.Join(layout.Receipts, id.UVDigest+".json"):     "{}\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("stage %s: %v", path, err)
		}
		// #nosec G306 -- staged worker executables must be executable.
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatalf("stage %s: %v", path, err)
		}
	}
	t.Cleanup(func() {
		if pid := readPID(t, marker); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		lbKillMentioning(root)
	})
	argv, err := worker.ConvergeArgv(layout, id, worker.ConvergeParams{DeadlineSeconds: workerDeadline, GraceSeconds: 2, MinFreeKiB: 1}, false)
	if err != nil {
		t.Fatalf("ConvergeArgv: %v", err)
	}
	return lbStagedInstall{
		root: root, layout: layout, argv: argv, marker: marker,
		receipt: filepath.Join(layout.Receipts, id.Digest()+".json"),
	}
}

// lbBackstop runs one deadline-bounded transaction and returns how long after
// the deadline the mutation lock became free.
func lbBackstop(t *testing.T, e *lbEnv, c *remote.Client, label string) time.Duration {
	t.Helper()
	// The worker's own watchdog, in seconds. It must exceed the 4-second
	// client deadline below so that the client's expiry acts first: killing
	// the local ssh ends the request stream, and that end-of-input is what
	// stops the transaction. The watchdog only keeps either mode's worst case
	// finite if that ever fails to arrive.
	const workerDeadline = 8
	staged := lbStageColdInstall(t, workerDeadline)
	layout, marker, argv := staged.layout, staged.marker, staged.argv

	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer func() { _ = stdinR.Close(); _ = stdinW.Close() }()
	// The request line the script reads before it takes the lock; its
	// content only has to decode, because the staged installer ignores it.
	if _, err := stdinW.WriteString("eA==\n"); err != nil {
		t.Fatalf("write the request line: %v", err)
	}

	deadline := time.Now().Add(4 * time.Second)
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	var stdout bytes.Buffer
	done := make(chan error, 1)
	go func() {
		_, err := c.RunProtocol(ctx, "converge", argv, stdinR, &stdout, &bytes.Buffer{})
		done <- err
	}()
	if !lbWaitFor(time.Until(deadline), func() bool { return lbExists(marker) }) {
		t.Fatalf("%s: the transaction never reached the installer before the deadline; stdout:\n%s", label, stdout.String())
	}
	if probeExclusive(t, e.flock, layout.LockPath) {
		t.Fatalf("%s: the mutation lock is free while the transaction installs", label)
	}
	<-ctx.Done()
	released := lbWaitFor(time.Duration(workerDeadline+10)*time.Second, func() bool {
		return probeExclusive(t, e.flock, layout.LockPath)
	})
	latency := time.Since(deadline)
	if !released {
		t.Fatalf("%s: the mutation lock was never released", label)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Errorf("%s: the transaction returned no error after its deadline", label)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("%s: RunProtocol did not return after its deadline", label)
	}
	return latency
}

// ── Client loss during convergence (SPEC-8T82 FR-006, FR-007; GitHub #27) ──

// The three ways a transaction's client can vanish from the transport's point
// of view. They differ in what the server sees: a closed connection, a closed
// channel on a connection that stays up, and a closed connection that carried
// the channel.
const (
	lbLossDirectClient = "direct session client"
	lbLossMuxSession   = "multiplexed session client"
	lbLossMaster       = "master"
)

// lbClientLoss proves against a real OpenSSH client and server that a cold
// transaction whose client is SIGKILLed frees the mutation lock at once, with
// nothing but the transport telling it so.
//
// It is the half of the proof internal/worker cannot give. That package's
// client-loss tests close the request stream themselves; whether a real sshd
// closes it when a client dies, and sends no signal instead, is a property of
// the transport, and it is the one GitHub #27 turned on. The worker deadline
// is set far beyond the release bound asserted below, so the deadline watchdog
// that used to end an abandoned transaction cannot be what frees the lock.
func lbClientLoss(t *testing.T, shape string) {
	// The bound is the staged transaction's 2-second termination grace plus
	// slack; the worker deadline is sixty times that grace.
	const (
		workerDeadline = 120
		releaseBound   = 7 * time.Second
	)
	e := lbSetup(t)
	state := t.TempDir()
	t.Setenv("PATH", e.shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LB_MODE", lbMux)
	t.Setenv("LB_CONFIG", e.cfg)
	t.Setenv("LB_REAL_SSH", e.realSSH)
	t.Setenv("LB_TRIGGER", "")
	t.Setenv("LB_STATE", state)

	c := &remote.Client{Host: e.srv.Alias, SSH: config.SSHConfig{BatchMode: true, ConnectTimeoutSeconds: 10}}
	if shape != lbLossDirectClient {
		dir, err := remote.CreateControlDir(remote.ControlDirOptions{
			FallbackBase: sshtest.ShortDir(t),
			UID:          os.Getuid(),
			PID:          os.Getpid(),
			PIDAlive:     func(pid int) bool { return syscall.Kill(pid, 0) == nil },
		})
		if err != nil {
			t.Fatalf("CreateControlDir: %v", err)
		}
		master, err := c.StartMaster(dir)
		if err != nil {
			t.Fatalf("StartMaster: %v", err)
		}
		c.Mux = remote.NewMuxBinding(dir, master)
		// Teardown's diagnostics are not asserted: the master case kills the
		// master on purpose, and teardown then has a dead one to report.
		t.Cleanup(func() { _ = c.Mux.Teardown() })
		if err := master.WaitReady(t.Context()); err != nil {
			t.Fatalf("WaitReady: %v", err)
		}
	}

	staged := lbStageColdInstall(t, workerDeadline)
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer func() { _ = stdinR.Close(); _ = stdinW.Close() }()
	if _, err := stdinW.WriteString("eA==\n"); err != nil {
		t.Fatalf("write the request line: %v", err)
	}
	var stdout bytes.Buffer
	done := make(chan error, 1)
	go func() {
		_, err := c.RunProtocol(t.Context(), "converge", staged.argv, stdinR, &stdout, &bytes.Buffer{})
		done <- err
	}()
	if !lbWaitFor(20*time.Second, func() bool { return lbExists(staged.marker) }) {
		t.Fatalf("the transaction never reached the installer")
	}
	installer := readPID(t, staged.marker)
	if installer <= 0 || !lbLive(installer) {
		t.Fatalf("the staged installer %d is not running", installer)
	}
	if probeExclusive(t, e.flock, staged.layout.LockPath) {
		t.Fatalf("the mutation lock is free while the transaction installs")
	}

	var victim int
	if shape == lbLossMaster {
		raw := strings.Fields(lbRead(filepath.Join(state, "masters")))
		if len(raw) == 0 {
			t.Fatalf("the shim recorded no master")
		}
		victim, err = strconv.Atoi(raw[len(raw)-1])
		if err != nil || !strings.Contains(lbCmdline(victim), "ControlMaster=yes") {
			t.Fatalf("pid %q is not the master: %q (%v)", raw[len(raw)-1], lbCmdline(victim), err)
		}
	} else {
		// The staged root appears only in the transaction's own argv, so it
		// selects the one ssh process carrying the session and never the master.
		clients := lbSSHClients(t, staged.root)
		if len(clients) != 1 {
			t.Fatalf("found %d ssh processes carrying the transaction, want 1: %s", len(clients), lbDescribe(clients))
		}
		victim = clients[0]
	}
	if err := syscall.Kill(victim, syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL the %s %d: %v", shape, victim, err)
	}
	killedAt := time.Now()

	if !lbWaitFor(releaseBound, func() bool { return probeExclusive(t, e.flock, staged.layout.LockPath) }) {
		t.Fatalf("the mutation lock was still held %v after the %s was killed; the worker deadline is %ds", releaseBound, shape, workerDeadline)
	}
	t.Logf("mutation lock released %v after SIGKILL of the %s", time.Since(killedAt).Round(time.Millisecond), shape)
	if !lbWaitFor(releaseBound, func() bool { return !lbLive(installer) }) {
		t.Errorf("the installer %d outlived the abandoned transaction", installer)
	}
	if lbExists(staged.receipt) {
		t.Errorf("a receipt was published for the abandoned transaction")
	}
	if shape == lbLossMuxSession {
		if _, exited := c.Mux.Master().Exit(); exited {
			t.Errorf("the master exited with the killed session")
		}
	}
	select {
	case err := <-done:
		if err == nil {
			t.Errorf("RunProtocol reported success for a transaction whose %s was killed", shape)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("RunProtocol did not return after the %s was killed", shape)
	}
}

// ── Exit-status parity (IR-005, R-004) ──

// lbExitParity: a requested command's own status is returned identically
// through a multiplexed and a direct session, with byte-identical stdout and
// no OpenSSH multiplexing chatter on stderr. want and wantReason are the
// IR-005 answer both modes must give.
func lbExitParity(tail string, want int, wantReason outcomeReason) func(t *testing.T) {
	return func(t *testing.T) {
		e := lbSetup(t)
		results := map[string]lbResult{}
		for _, mode := range []string{lbDirect, lbMux} {
			sb := e.newSandbox(t, "")
			r := e.start(t, lbInvocation{mode: mode, sb: sb, args: []string{"--", "sh", "-c", "printf 'out\\n'; " + tail}})
			res := r.wait(t)
			results[mode] = res
			t.Logf("%s: status %d, outcome %s, stdout %q", mode, res.code, res.outcome, res.stdout)
			for _, chatter := range []string{"mux_client", "Shared connection", "ControlSocket", "control socket"} {
				if strings.Contains(res.stderr, chatter) {
					t.Errorf("%s: stderr carries OpenSSH multiplexing chatter %q:\n%s", mode, chatter, res.stderr)
				}
			}
			if res.code != want || res.outcome != string(wantReason) {
				t.Errorf("%s: status %d/%s, want %d/%s%s", mode, res.code, res.outcome, want, wantReason, r.report(t))
			}
			if res.stdout != "out\n" {
				t.Errorf("%s: stdout %q, want %q", mode, res.stdout, "out\n")
			}
			if mode == lbDirect {
				lbAssertDirectArgv(t, r)
				continue
			}
			r.assertTornDown(t)
		}
		lbAssertParity(t, results[lbDirect], results[lbMux], false)
		if results[lbMux].stdout != results[lbDirect].stdout {
			t.Errorf("stdout differs: mux %q, direct %q", results[lbMux].stdout, results[lbDirect].stdout)
		}
	}
}

// lbAssertParity compares a multiplexed outcome with its direct oracle.
// anyPullReason accepts either ERR-013 retrieval reason on each side (see the
// retrieval case), never a different status or phase.
func lbAssertParity(t *testing.T, direct, mux lbResult, anyPullReason bool) {
	t.Helper()
	if direct.code != mux.code || direct.phase != mux.phase {
		t.Errorf("parity: mux %d in %s, direct %d in %s", mux.code, mux.phase, direct.code, direct.phase)
	}
	if anyPullReason {
		pull := []string{string(reasonPullFailure), string(reasonPullRefusedExclusionLost)}
		if !slices.Contains(pull, direct.outcome) || !slices.Contains(pull, mux.outcome) {
			t.Errorf("parity: mux outcome %s, direct %s", mux.outcome, direct.outcome)
		}
		return
	}
	if direct.outcome != mux.outcome {
		t.Errorf("parity: mux outcome %s, direct %s", mux.outcome, direct.outcome)
	}
}

// ── Process and filesystem inspection ──

type lbProc struct {
	ppid int
	exe  string
}

// lbProcTable reads every process's parent and executable. Processes that
// exit mid-scan, or whose exe is unreadable, are recorded without an exe.
func lbProcTable() map[int]lbProc {
	table := map[int]lbProc{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return table
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat")) // #nosec G304 -- /proc entry.
		if err != nil {
			continue
		}
		// The command name is parenthesized and may itself contain spaces or
		// parentheses, so fields are counted from the last ")".
		rest := string(stat)
		if i := strings.LastIndexByte(rest, ')'); i >= 0 {
			rest = rest[i+1:]
		}
		fields := strings.Fields(rest)
		if len(fields) < 2 {
			continue
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		exe, _ := os.Readlink(filepath.Join("/proc", e.Name(), "exe"))
		table[pid] = lbProc{ppid: ppid, exe: exe}
	}
	return table
}

// lbLive reports whether pid exists and is not a zombie: a SIGKILLed child
// not yet reaped by its parent still answers kill(0).
func lbLive(pid int) bool {
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")) // #nosec G304 -- /proc entry.
	if err != nil {
		return false
	}
	rest := string(stat)
	if i := strings.LastIndexByte(rest, ')'); i >= 0 {
		rest = rest[i+1:]
	}
	fields := strings.Fields(rest)
	return len(fields) > 0 && fields[0] != "Z" && fields[0] != "X"
}

func lbCmdline(pid int) string {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline")) // #nosec G304 -- /proc entry.
	if err != nil {
		return ""
	}
	return strings.ReplaceAll(string(data), "\x00", " ")
}

func lbDescribe(pids []int) string {
	var b strings.Builder
	for _, pid := range pids {
		fmt.Fprintf(&b, "\n  %d: %.300s", pid, lbCmdline(pid))
	}
	return b.String()
}

// lbControlDir returns the control directory a master's ControlPath names.
func lbControlDir(pid int) string {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline")) // #nosec G304 -- /proc entry.
	if err != nil {
		return ""
	}
	for arg := range strings.SplitSeq(string(data), "\x00") {
		if path, ok := strings.CutPrefix(arg, "ControlPath="); ok {
			return filepath.Dir(path)
		}
	}
	return ""
}

// lbSSHClients returns the live local ssh clients whose argv mentions every
// token: the session clients rexec started, never the server-side processes
// running the same script.
func lbSSHClients(t *testing.T, tokens ...string) []int {
	t.Helper()
	table := lbProcTable()
	var pids []int
	for _, pid := range sshtest.ProcessesMentioning(t, tokens[0]) {
		if filepath.Base(table[pid].exe) != "ssh" {
			continue
		}
		cmdline := lbCmdline(pid)
		if !strings.Contains(cmdline, "-F ") {
			continue
		}
		all := true
		for _, tok := range tokens[1:] {
			all = all && strings.Contains(cmdline, tok)
		}
		if all {
			pids = append(pids, pid)
		}
	}
	return pids
}

// lbAssertTokenLive is the positive control for a later absence check on the
// same token: at least min live processes carry it while the client runs, so
// "none remain" afterwards cannot pass because the token never matched.
func lbAssertTokenLive(t *testing.T, token string, minimum int) {
	t.Helper()
	if pids := sshtest.ProcessesMentioning(t, token); len(pids) < minimum {
		t.Fatalf("only %d live process(es) mention %s while the client runs, want at least %d:%s", len(pids), token, minimum, lbDescribe(pids))
	}
}

// lbHolderPIDs returns the worker-side FR-031 span holders — processes running
// the holder script, not the ssh clients that started them — that still have
// a descriptor open on object. The holder takes its shared lock through that
// descriptor, so an empty result means its hold is gone.
func lbHolderPIDs(t *testing.T, object string) []int {
	t.Helper()
	want, err := os.Stat(object)
	if err != nil {
		return nil
	}
	table := lbProcTable()
	var pids []int
	for _, pid := range sshtest.ProcessesMentioning(t, "rexec-exclusion-holder") {
		if filepath.Base(table[pid].exe) == "ssh" {
			continue
		}
		fdDir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			if info, err := os.Stat(filepath.Join(fdDir, fd.Name())); err == nil && os.SameFile(info, want) {
				pids = append(pids, pid)
				break
			}
		}
	}
	return pids
}

// lbKillMentioning SIGKILLs every process mentioning token. Cleanup only.
func lbKillMentioning(token string) {
	self := os.Getpid()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		if strings.Contains(lbCmdline(pid), token) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func lbEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatalf("read %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func lbExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func lbRead(path string) string {
	data, err := os.ReadFile(path) // #nosec G304 -- test-private path.
	if err != nil {
		return ""
	}
	return string(data)
}

func lbWaitFor(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func lbWriteAtomic(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path+".tmp", []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatalf("publish %s: %v", path, err)
	}
}

// lbLastRecord returns the newest history record of the repository.
func lbLastRecord(t *testing.T, repo string) (runlog.Record, bool) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(lbRead(filepath.Join(repo, runlog.DirName, runlog.HistoryName))), "\n")
	if len(lines) == 0 || lines[len(lines)-1] == "" {
		return runlog.Record{}, false
	}
	var rec runlog.Record
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &rec); err != nil {
		t.Fatalf("decode history record: %v", err)
	}
	return rec, true
}
