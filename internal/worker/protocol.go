package worker

import (
	"bytes"
	"context"
	"io"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// Op is one fixed client-owned remote operation.
//
// Argv is always a real argument vector: the transport quotes each element
// exactly once, so a tool name, URL or path containing spaces, quotes,
// newlines or shell metacharacters stays one value and can never become
// command syntax (SPEC-8T82 IR-003, SPEC-IUFN NFR-001).
type Op struct {
	// Name is the protocol operation for diagnostics only.
	Name string

	Argv   []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Transport runs one Op on the worker and reports the remote exit status.
//
// The interface exists so the whole protocol can be exercised against a fake
// worker filesystem with no SSH and no network, and so the production
// implementation stays a thin adapter over internal/remote rather than a second
// transport (plan §7 test layers).
//
// Implementations must return a non-nil error only when the remote program's
// status is not knowable — a failure to start the transport, a cancelled
// context, or a lost channel. A program that ran and exited non-zero is
// (code, nil).
type Transport interface {
	Run(ctx context.Context, op Op) (int, error)
}

// Protocol exit statuses. They are part of client-protocol-v1: the scripts
// below and this client must agree on them exactly.
const (
	statusOK          = 0
	statusTimeout     = 3
	statusInstallFail = 4
	statusCapacity    = 5
	statusLock        = 6
	statusProtocol    = 7
	statusAborted     = 8
	statusBaseline    = 9
	statusStale       = 10
	statusSignalled   = 75
)

// Protocol markers. Every line a script writes to stdout begins with one of
// these, so the client parses a fixed grammar instead of free text.
const (
	markerStatus      = "rexec-status "
	markerReceipt     = "rexec-receipt "
	markerAbsent      = "rexec-absent "
	markerBroken      = "rexec-broken "
	markerInstall     = "rexec-install "
	markerReady       = "rexec-ready "
	markerLock        = "rexec-lock "
	markerGitLauncher = "rexec-git-launcher "
)

// TransactionDeadline bounds one exact identity's cold transaction from lock
// acquisition, and TerminationGrace is the pause between TERM and KILL of the
// install's process group (SPEC-8T82 FR-006, §18.2).
//
// The deadline is per identity, not per request: a request converging a slow
// source build plus several fast tools must not lose the fast tools' published
// receipts because the slow one ran long (plan R-006).
const (
	TransactionDeadlineSeconds = 30 * 60
	TerminationGraceSeconds    = 30
)

// MinFreeKiB is the pre-mutation capacity floor: 5 GiB, expressed in the KiB
// unit df reports (FR-013). It is binary GiB, matching the requirement's units.
const MinFreeKiB = 5 * 1024 * 1024

// CompatibilityArgv builds the compatibility probe invocation.
//
// The manifest path is the only worker path this client supplies, and it is a
// compiled constant rather than configuration, so no repository can redirect
// the probe at a file it authored.
func CompatibilityArgv(manifestPath string) []string {
	return []string{"sh", "-c", compatibilityScript, "rexec-compat", manifestPath}
}

// WarmArgv builds the read-only receipt lookup.
//
// This operation never touches the mutation lock, which is what lets a warm
// activation proceed while a cold install holds it (NFR-003).
func WarmArgv(l Layout, digests []string) []string {
	argv := make([]string, 0, len(digests)+5)
	argv = append(argv, "sh", "-c", warmScript, "rexec-warm", l.Receipts, l.Tools)
	return append(argv, digests...)
}

const contributionRelPath = ".rexec-contribution"

// ConvergeParams are the bounds one cold transaction runs under. They are
// arguments rather than constants inside the script so that fault-injection
// tests can drive the same production script with short deadlines.
type ConvergeParams struct {
	DeadlineSeconds int
	GraceSeconds    int
	MinFreeKiB      int64
}

// DefaultConvergeParams returns the specified production bounds.
func DefaultConvergeParams() ConvergeParams {
	return ConvergeParams{
		DeadlineSeconds: TransactionDeadlineSeconds,
		GraceSeconds:    TerminationGraceSeconds,
		MinFreeKiB:      MinFreeKiB,
	}
}

// ConvergeArgv builds the single remote process that performs one identity's
// whole transaction: lock, recheck, capacity, install, validate, publish,
// release.
//
// replace carries the exact rejected receipt to compare under the worker lock.
// It is set only after the client rejected an observed receipt. The worker may
// replace those bytes only while they still match; a competing publication
// instead makes the client refresh its warm view.
//
// It is one process by requirement, not by convenience. FR-007 requires the
// install, validation and publication to happen under the same lock-holding
// process, so that a lost channel or a dead holder releases the kernel lock
// with no partially published state behind it.
// Git-only arguments extend the original argv tail; registry transactions keep
// the original framing, and the worker runs this client-supplied script rather
// than a separately deployed parser.
func ConvergeArgv(l Layout, id Identity, p ConvergeParams, replace bool, rejectedSnapshot ...string) ([]string, error) {
	digest := id.Digest()
	if _, err := l.ToolPath(digest); err != nil {
		return nil, err
	}
	force := "0"
	if replace {
		if len(rejectedSnapshot) != 1 {
			return nil, failf(ReasonRequestInvalid, "converge", id.Canonical(), "forced replacement requires the observed receipt snapshot")
		}
		force = "1"
	}
	argv := []string{
		"sh", "-c", convergeScript, "rexec-converge",
		l.LockPath, l.Tools, l.Receipts, l.Temp, l.Cache, digest,
		strconv.Itoa(p.DeadlineSeconds), strconv.Itoa(p.GraceSeconds), strconv.FormatInt(p.MinFreeKiB, 10),
		force, id.MiseKey(), id.Version,
	}
	if replace || id.Installer == "uv" {
		snapshot := ""
		if len(rejectedSnapshot) > 0 {
			snapshot = rejectedSnapshot[0]
		}
		if len(snapshot) > maxProtocolLine {
			return nil, failf(ReasonRequestInvalid, "converge", id.Canonical(), "rejected receipt exceeds protocol bound")
		}
		argv = append(argv, snapshot)
	}
	if id.Installer == "uv" {
		argv = append(argv, id.Installer, id.PythonDigest, id.UVDigest,
			id.Package, id.PackageVersion, id.Executable, strings.TrimPrefix(id.Name, "git+"), gitWarmPython)
	}
	return argv, nil
}

// MiseConfig renders the one-tool mise configuration the transaction installs
// from.
//
// A generated configuration file, rather than a command line, is what keeps the
// source and integrity options (url, checksum) out of argv entirely and lets
// every backend be driven by the same fixed `mise install` invocation. The
// document is produced by a real TOML encoder, so a tool key or URL containing
// quotes, brackets or newlines is escaped by the encoder instead of by string
// building (constraint: no interpolated configuration or shell JSON).
func MiseConfig(id Identity) ([]byte, error) {
	doc := map[string]any{
		"tools": map[string]any{
			id.MiseKey(): id.MiseOptions(),
		},
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(doc); err != nil {
		return nil, failf(ReasonRequestInvalid, "converge", id.Canonical(), "tool configuration could not be encoded")
	}
	return buf.Bytes(), nil
}

// compatibilityScript emits the worker compatibility record.
//
// The record is assembled from two sources on purpose. The operator-owned
// baseline manifest supplies the schema and root declarations, while this probe
// supplies live facts (actual mise release, platform, CPU sources, free space).
// A manifest that claims a mise release the deployed worker does not have
// therefore fails the client's exact comparison instead of being believed
// (FR-002, DR-005).
//
// Requirements: a POSIX shell plus coreutils (uname, sed, awk, df, base64,
// flock and setsid from util-linux) and mise on PATH; the command probe below
// fails early with a distinct status when any is absent, so a missing baseline
// command is never reported as a schema mismatch (FR-001). setsid is probed here
// because the converge transaction cannot enforce its deadline without it, and a
// worker lacking it must fail before any mutation rather than mid-transaction.
const compatibilityScript = `set -u
manifest="$1"
for c in flock setsid base64 df mkdir mv rm sed awk uname mise; do
  command -v "$c" >/dev/null 2>&1 || { printf 'rexec: worker baseline is missing required command: %s\n' "$c" >&2; exit 9; }
done
[ -r "$manifest" ] || { printf 'rexec: unreadable worker baseline manifest\n' >&2; exit 9; }
scratch=$(sed -n 's/^root_scratch=//p' -- "$manifest" | head -n1)
[ -n "$scratch" ] && [ -d "$scratch" ] && [ ! -L "$scratch" ] || {
  printf 'rexec: worker scratch root is missing, a symlink, or not a directory\n' >&2
  exit 9
}
cat -- "$manifest" || exit 9
mv=$(mise --version 2>/dev/null | head -n1 | sed -e 's/^mise //' -e 's/^v//' | awk '{print $1}')
[ -n "$mv" ] || exit 9
printf 'mise_version=%s\n' "$mv"
printf 'platform=%s-%s\n' "$(uname -s | tr 'A-Z' 'a-z')" "$(uname -m)"
online=$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 0)
printf 'cpu_online=%s\n' "$online"
printf 'cpu_affinity=%s\n' "$(nproc 2>/dev/null || echo 0)"
quota=0
if [ -r /sys/fs/cgroup/cpu.max ]; then
  set -- $(cat /sys/fs/cgroup/cpu.max)
  if [ "$1" != "max" ] && [ "${2:-0}" -gt 0 ]; then
    quota=$(( $1 / $2 ))
    [ "$quota" -lt 1 ] && quota=1
  fi
fi
printf 'cpu_quota=%s\n' "$quota"
tools=$(sed -n 's/^root_tools=//p' -- "$manifest" | head -n1)
avail=0
if [ -n "$tools" ]; then
  avail=$(df -Pk -- "$tools" 2>/dev/null | awk 'NR==2 {print $4}')
fi
case "$avail" in ''|*[!0-9]*) avail=0 ;; esac
printf 'free_bytes=%s\n' "$(( avail * 1024 ))"`

// warmScript reads published receipts for the requested digests.
//
// It is strictly read-only and takes no lock: warm activation must not wait on
// a cold install (NFR-003). A receipt is returned only when its fixed
// contribution physically resolves inside the corresponding immutable tool
// root. Receipts are base64-encoded so that the line-oriented protocol survives
// any byte a receipt contains.
const warmScript = `set -u
receipts="$1"
tools="$2"
shift 2
toolsroot=$(cd -P -- "$tools" 2>/dev/null && pwd -P) || toolsroot=
for d in "$@"; do
  f="$receipts/$d.json"
  toolroot=$(cd -P -- "$tools/$d" 2>/dev/null && pwd -P) || toolroot=
  contribution=$(cd -P -- "$tools/$d/.rexec-contribution" 2>/dev/null && pwd -P) || contribution=
  if [ "$toolroot" = "$toolsroot/$d" ]; then
    case "$contribution" in "$toolroot"/*) healthy=1 ;; *) healthy=0 ;; esac
  else
    healthy=0
  fi
  if [ -f "$f" ] && [ "$healthy" -eq 1 ]; then
    printf 'rexec-receipt %s %s\n' "$d" "$(base64 < "$f" | tr -d '\n')"
  elif [ -f "$f" ]; then
    printf 'rexec-broken %s %s\n' "$d" "$(base64 < "$f" | tr -d '\n')"
  else
    printf 'rexec-absent %s\n' "$d"
  fi
done`

// activationBinsArgv checks paths selected from decoded, validated receipts.
// It reads no receipt JSON: HasBin's meaning belongs to DecodeReceipt, including
// valid escaped field names and whitespace. The batch keeps healthy warm reuse
// to one extra read-only operation; a failed batch is resolved per identity.
func activationBinsArgv(paths []string) []string {
	argv := []string{"sh", "-c", `for bin do [ -d "$bin" ] || exit 1; done`, "rexec-activation-bins"}
	return append(argv, paths...)
}

// convergeScript is the whole cold transaction for one exact identity.
//
// Ordering contract, in the order the steps must occur:
//
//  1. An unlocked receipt check first, so a warm identity never queues behind
//     an unrelated install.
//  2. The client's generated mise configuration is read from stdin BEFORE the
//     lock, so a malformed payload fails without serializing other requests
//     behind it. The channel watcher then takes stdin over, before the lock
//     wait, so a client lost in the queue is noticed there.
//  3. flock, then a recheck: a concurrent transaction may have published this
//     identity while this one waited (EC-002).
//  4. Capacity check before acquisition begins (FR-013).
//  5. Install into an inactive work directory under its own process group.
//  6. Evidence and the fixed final contribution address are reported to the
//     client, which decides whether a receipt may be authored at all.
//  7. Publication: the tree is moved into the store first (inert, because
//     activation resolves receipts, not directories) and the receipt rename is
//     the single atomic act that makes the identity selectable.
//
// Failure and interruption paths deliberately delete nothing but the work
// directory on success: incomplete bytes must remain inactive and diagnosable
// as reclaimable residue (DR-003, FR-015).
//
// Every blocking phase's process group is created EXPLICITLY by setsid and is
// never inferred from shell job control: its session leader records its own
// pid in a transaction-private file, and that recorded id is the only group
// terminate_install ever signals. Terminating the whole backend tree is
// the requirement — killing just the direct child would leave a downloader or
// compiler running after the lock is released (EC-007).
//
// `set -m` was the previous mechanism and has been removed. It grants a
// background job its own process group only where the shell implements job
// control for a non-interactive session with no controlling terminal: bash does,
// and dash — the Debian worker's /bin/sh — prints "can't access tty; job control
// turned off" and leaves every job in the shell's own group. Observed live on
// 2026-08-10: a 2-second deadline against a 30-second install returned after
// 30.04s on the dash worker, because every `kill -- -job` addressed a process
// group that did not exist. Reading the group id back from the child rather than
// assuming it equals the job pid is also what makes the signal safe under any
// /bin/sh: a pid reused as a group id could otherwise name an unrelated group,
// including this shell's own.
//
// Client liveness is the request stream (SPEC-8T82 FR-006, FR-007, IR-003;
// GitHub #27). The client holds stdin open for the transaction's whole life —
// Converger.cold in converge.go keeps the write end until the transport
// returns — so end-of-input before the receipt reply means the client is gone.
// Nothing else reports that: on the Debian 13 reference worker (OpenSSH
// 10.0p2), sshd sends no signal to a command without a pty when its channel or
// connection is lost, and only closes the command's pipes (observed 2026-12-04
// and 2026-12-13, docs/evidence/issue-27-channel-loss/probe.md). The holder
// spends an install blocked in wait and touches neither pipe, so before the
// watcher existed an abandoned install kept the worker-wide lock until its
// deadline.
//
// The watcher is a background subshell that owns stdin once the configuration
// line has been read. A complete line is the client's reply, which it leaves in
// a transaction-private file for the holder; end-of-input makes it send the
// holder TERM, the same signal the deadline watchdog sends. Both therefore
// stop the transaction through one trap. A heartbeat written to stdout was the
// rejected alternative: it adds a protocol line, lags by its interval, and
// needs another tracked sleep.
//
// The holder cannot read stdin itself any more: a shell cannot wait on a job
// and on a descriptor at once, and two readers of one pipe would split the
// reply between them. That is why its own stdin is redirected to /dev/null as
// soon as the watcher starts. The watcher must be given the pipe through an
// explicit redirection, because without job control a background list's stdin
// is /dev/null (XCU 2.9.3). Its stdout and stderr go to /dev/null so that a
// watcher that outlived the holder could not keep the response stream open.
//
// The lock wait runs flock as a background job for the same reason every other
// blocking step goes through run_phase: a trap cannot interrupt a foreground
// external command, only the wait builtin. The lock belongs to descriptor 9's
// open file description, which the job shares, so the holder owns the lock the
// moment the job succeeds. A client lost in the queue kills that job and
// exits, instead of later acquiring the lock for an install nobody awaits.
//
// PIPE is caught, not ignored. A lost client usually takes the response stream
// with it, and the status line written on the way out would otherwise kill the
// holder before its exit cleanup runs. Ignoring the signal would be inherited
// by every installer, whose pipelines rely on a writer dying quietly when its
// reader exits; a caught signal resets to its default in subshells and across
// exec.
//
// HUP, INT and TERM share one trap so that whichever reaches the transaction
// stops it the same way. Because setsid puts the install in its own session, no
// session teardown reaches it as a side effect, so the trap is solely
// responsible for stopping the install, and it escalates TERM to KILL itself
// instead of exiting immediately.
// The escalation polls for the group's death rather than sleeping out the whole
// grace, so the ordinary case still releases the lock at once. The session
// leader records its pid before it execs the phase command, so the only window in
// which cancellation falls back to killing the job pid alone is before any
// backend process exists.
//
// The MISE_* values are exported by their own statement instead of prefixing the
// `exec setsid` command: dash does not pass assignments that prefix a special
// built-in into the exec'd program's environment (verified 2026-08-10:
// `dash -c 'FOO=bar exec env'` prints no FOO), so the prefix form would silently
// install with the worker's default data, cache and configuration paths.
//
// Every background subshell closes descriptor 9 before doing anything else; the
// flock job is the one child that needs it. The flock lives on the open file
// description, not on the descriptor, so any process that merely inherits it
// keeps the worker-wide mutation lock held for as long as it lives. Observed
// live on 2026-08-10: the watchdog's `sleep` survived a completed transaction
// holding descriptor 9, and the next identity's converge waited on
// `rexec-lock waiting` for the remainder of the 1800-second deadline. The same
// inheritance covers the shell's stdout pipe, so a surviving watchdog also
// stalls the client waiting for end-of-output.
//
// Terminating the watchdog therefore has to be reliable on both worker shells.
// The watchdog gets no session of its own — it must die with the transaction,
// not outlive it — so the parent signals it by pid; there is no group to
// address. The watchdog in turn traps TERM to kill whichever `sleep` it is
// waiting on, because that sleep is a separate process no pid-directed kill of
// the subshell would ever reach. Each `sleep` is recorded before it is waited on
// and cleared afterwards, so the trap never signals a pid the kernel may already
// have recycled.
const convergeScript = `set -u
lock="$1"; tools="$2"; receipts="$3"; tmp="$4"; cache="$5"; dg="$6"
deadline="$7"; grace="$8"; minfree="$9"
shift 9
force="$1"; key="$2"; ver="$3"; snapshot="${4:-}"; installer="${5:-}"; pydg="${6:-}"; uvdg="${7:-}"
package="${8:-}"; package_version="${9:-}"
executable=; source_url=; validation=
if [ "$installer" = uv ]; then
  shift 9
  executable="${1:-}"; source_url="${2:-}"; validation="${3:-}"
fi
recpath="$receipts/$dg.json"
work=
owned=0
publishing=0
job=
lockjob=
watchdog=
watcher=
cleanup_mode=0
holder=$$
timeoutbase="$tmp/.$dg.$$.deadline"

install_pgid() {
  [ -s "$timeoutbase.pgid" ] || return 0
  IFS= read -r pg < "$timeoutbase.pgid" || return 0
  case "$pg" in ''|*[!0-9]*) return 0 ;; esac
  printf '%s' "$pg"
}
terminate_install() {
  [ -n "$job" ] || return 0
  pg=$(install_pgid)
  if [ -z "$pg" ]; then kill -TERM "$job" 2>/dev/null; return 0; fi
  kill -TERM -"$pg" 2>/dev/null
  waited=0
  while [ "$waited" -lt "$grace" ] && kill -0 -"$pg" 2>/dev/null; do
    sleep 1
    waited=$(( waited + 1 ))
  done
  kill -KILL -"$pg" 2>/dev/null
  wait "$job" 2>/dev/null
  return 0
}
# Redirect only the child: redirecting the function would also divert a signal
# trap's protocol status into the phase's private output file.
run_phase_io() {
  phase_out="$1"; phase_err="$2"; phase_in="$3"
  shift 3
  : >"$timeoutbase.pgid"
  (
    exec 9>&-
    trap - HUP INT TERM
    [ "$phase_in" = - ] || exec <"$phase_in"
    [ "$phase_out" = - ] || exec >"$phase_out"
    [ "$phase_err" = - ] || exec 2>"$phase_err"
    exec setsid sh -c 'printf "%s\n" "$$" >"$1" || exit 90; shift; exec "$@"' rexec-phase "$timeoutbase.pgid" "$@"
  ) &
  job=$!
  cleanup_timer=
  if [ "$cleanup_mode" = 1 ]; then
    # Failure cleanup has no transaction watchdog left. Give its owned helper
    # a bounded wait without signalling the holder and recursively entering fail.
    (
      exec 9>&-
      napping=
      trap '[ -n "$napping" ] && kill "$napping" 2>/dev/null; exit 0' TERM
      sleep "$grace" & napping=$!
      wait "$napping"
      napping=
      terminate_install
    ) &
    cleanup_timer=$!
  fi
  wait "$job"; phase_rc=$?
  if [ -n "$cleanup_timer" ]; then
    kill -TERM "$cleanup_timer" 2>/dev/null
    wait "$cleanup_timer" 2>/dev/null
  fi
  job=
  : >"$timeoutbase.pgid"
  return "$phase_rc"
}
run_phase() { run_phase_io - - /dev/null "$@"; }
# Match command substitution's removal of trailing LF bytes while preserving
# embedded newlines, spaces, and a final unterminated line. The holder reads its
# own regular capture file with builtins, so no unowned cat can defer its trap.
read_capture() {
  captured=
  capture_line=
  capture_lf='
'
  while IFS= read -r capture_line || [ -n "$capture_line" ]; do
    captured="$captured$capture_line$capture_lf"
    capture_line=
  done <"$1"
  while [ "${captured%"$capture_lf"}" != "$captured" ]; do
    captured=${captured%"$capture_lf"}
  done
}
capture_phase() {
  run_phase_io "$timeoutbase.capture" /dev/null /dev/null "$@" || return "$?"
  read_capture "$timeoutbase.capture"
}
stop_watchdog() {
  [ -n "$watchdog" ] || return 0
  kill -TERM "$watchdog" 2>/dev/null
  wait "$watchdog" 2>/dev/null
  watchdog=
  return 0
}
stop_watcher() {
  [ -n "$watcher" ] || return 0
  kill -TERM "$watcher" 2>/dev/null
  wait "$watcher" 2>/dev/null
  watcher=
  return 0
}
stop_lock_wait() {
  [ -n "$lockjob" ] || return 0
  kill -TERM "$lockjob" 2>/dev/null
  wait "$lockjob" 2>/dev/null
  lockjob=
  return 0
}
on_signal() {
  # One signal is enough. The watcher and the watchdog can both fire, and a
  # second TERM taken inside this handler would restart the grace wait below.
  trap '' HUP INT TERM
  stop_lock_wait
  terminate_install
  stop_watchdog
  if [ -f "$timeoutbase.timeout" ]; then fail timeout 3; else fail signalled 75; fi
}
cleanup_deadline() {
  # Signals are ignored before the helpers are stopped: either may still send
  # TERM, and a trap taken here would exit before the scratch files are removed.
  trap '' HUP INT TERM
  stop_watchdog
  stop_watcher
  cleanup_mode=1
  exec 9>&-
  run_phase rm -f -- "$timeoutbase.timeout" "$timeoutbase.df" "$timeoutbase.capture" "$timeoutbase.reply" || :
  # The phase record must remain readable until the bounded cleanup helper and
  # its timer have both finished. Unlink it only after the lock has been closed.
  rm -f -- "$timeoutbase.pgid"
}

emit_receipt() {
  if [ -z "$watchdog" ]; then
    printf 'rexec-receipt %s %s\n' "$dg" "$(base64 < "$recpath" | tr -d '\n')"
    return 0
  fi
  capture_phase sh -c 'base64 <"$1" | tr -d "\n"' rexec-receipt "$recpath" || fail protocol_error 7
  printf 'rexec-receipt %s %s\n' "$dg" "$captured"
}
fail() {
  trap '' HUP INT TERM
  stop_watchdog
  stop_watcher
  cleanup_mode=1
  # Once publication starts, any failure must withdraw its receipt, including
  # a timeout racing the final rename. Older warm receipts are never owned here.
  if [ "$publishing" = 1 ]; then
    run_phase_io /dev/null /dev/null /dev/null rm -f -- "$recpath" "$receipts/.$dg.tmp" || :
  fi
  if [ "$installer" = uv ]; then
    # Only a final tree acquired under the lock belongs to this transaction.
    # Preflight and lock failures must not delete a previously published tree.
    [ "$owned" = 0 ] || run_phase_io /dev/null /dev/null /dev/null rm -rf -- "$tools/$dg" || :
    [ -z "$work" ] || run_phase_io /dev/null /dev/null /dev/null rm -rf -- "$work" || :
  fi
  printf 'rexec-status %s\n' "$1"; exit "$2"
}
emit_evidence() {
  [ -f "$work/install.err" ] || return 0
  run_phase sh -c 'grep -E "Cosign verified|GitHub artifact attestations verified|SLSA provenance verified successfully|checksum" -- "$1" 2>/dev/null |
    head -n 400 |
    while IFS= read -r line; do printf "rexec-evidence:%s\n" "$line"; done' rexec-evidence "$work/install.err"
  return 0
}

if [ "$force" = "0" ] && [ -f "$recpath" ]; then printf 'rexec-status warm\n'; emit_receipt; exit 0; fi

IFS= read -r cfg64 || fail protocol_error 7
[ -n "$cfg64" ] || fail protocol_error 7

mkdir -p -- "$tools" "$receipts" "$tmp" "$cache" || fail install_failed 4
# exec is a special builtin, so a bare failed redirection kills a POSIX shell
# before || can classify it. The command prefix strips that fatality (XCU 2.14)
# while the brace group -- not a subshell -- keeps fd 9 bound in this shell; the
# suppression sits on the group so the lock path never leaks to stderr.
if ! { command exec 9>"$lock"; } 2>/dev/null; then fail lock_error 6; fi

# The watcher starts after the guarded open above and before the lock wait. No
# other descriptor may be rearranged ahead of that open: dash saves an open
# descriptor above 10 before redirecting it, which fails outright under the
# same descriptor limit that makes fd 9 unopenable, and the unguarded exec below
# would then kill the shell with a diagnostic instead of reporting lock_error.
# The traps precede the watcher because it may signal as soon as it starts.
trap cleanup_deadline 0
trap : PIPE
trap on_signal HUP INT TERM
exec 3<&0
(
  exec 3<&- 9>&-
  trap - HUP INT TERM PIPE
  reply=
  if IFS= read -r reply; then
    printf '%s\n' "$reply" >"$timeoutbase.reply"
    exit 0
  fi
  kill -TERM "$holder"
) <&3 >/dev/null 2>&1 &
watcher=$!
exec 3<&- </dev/null

printf 'rexec-lock waiting\n'
flock 9 >/dev/null 2>&1 &
lockjob=$!
wait "$lockjob" || { stop_lock_wait; fail lock_error 6; }
lockjob=
printf 'rexec-lock acquired\n'

# The watchdog covers validation, the client's receipt response, and publication
# as well as installation. wait is a shell builtin, so TERM interrupts it
# immediately; foreground external commands instead run through run_phase.
(
  exec 9>&-
  napping=
  trap '[ -n "$napping" ] && kill "$napping" 2>/dev/null; exit 0' TERM
  sleep "$deadline" & napping=$!
  wait "$napping"
  napping=
  : >"$timeoutbase.timeout"
  kill -TERM "$holder"
) &
watchdog=$!

# From here every exit is reached with HUP, INT, and TERM already ignored. A
# signal taken before that point runs on_signal in the main flow, and its exit
# runs the whole exit cleanup. One still deliverable as the exit trap starts
# would run on_signal inside that trap instead, and the nested exit would end
# the shell with the scratch files left behind.
if [ "$force" = "0" ] && [ -f "$recpath" ]; then printf 'rexec-status warm\n'; emit_receipt; trap '' HUP INT TERM; exit 0; fi
if [ "$force" = "1" ]; then
  [ -f "$recpath" ] || { printf 'rexec-status stale\n'; trap '' HUP INT TERM; exit 10; }
  capture_phase sh -c 'base64 <"$1" | tr -d "\n"' rexec-snapshot "$recpath" || fail protocol_error 7
  current=$captured
  [ "$current" = "$snapshot" ] || { printf 'rexec-status stale\n'; trap '' HUP INT TERM; exit 10; }
fi

run_phase_io "$timeoutbase.df" /dev/null /dev/null df -Pk -- "$tools" || fail capacity 5
capture_phase awk 'NR==2 {print $4}' "$timeoutbase.df" || fail capacity 5
avail=$captured
case "$avail" in ''|*[!0-9]*) fail capacity 5 ;; esac
[ "$avail" -ge "$minfree" ] || fail capacity 5

work="$tmp/$dg.$$"
run_phase rm -rf -- "$work" || fail install_failed 4
run_phase mkdir -p -- "$work/data" || fail install_failed 4
printf '%s' "$cfg64" >"$work/config.base64"
run_phase_io "$work/mise.toml" - "$work/config.base64" base64 -d || fail protocol_error 7
data="$work/data"
if [ "$installer" = uv ]; then
  [ -n "$pydg" ] && [ -n "$uvdg" ] || fail protocol_error 7
  pybin="$tools/$pydg/.rexec-contribution/bin"
  uvroot="$tools/$uvdg/.rexec-contribution"
  if [ -x "$uvroot/bin/uv" ]; then uvbin="$uvroot/bin"
  elif [ -x "$uvroot/uv" ]; then uvbin="$uvroot"
  else fail install_failed 4
  fi
  [ -x "$pybin/python3" ] && [ -x "$uvbin/uv" ] || fail install_failed 4
  [ -f "$receipts/$pydg.json" ] && [ -f "$receipts/$uvdg.json" ] || fail install_failed 4
  data="$tools/$dg"
  if [ "$force" = "1" ]; then run_phase rm -f -- "$recpath" || fail install_failed 4; fi
  run_phase rm -rf -- "$data" || fail install_failed 4
  run_phase mkdir -p -- "$data" || fail install_failed 4
  owned=1
fi

cd -- "$work" || fail install_failed 4
MISE_LOG_LEVEL=debug MISE_YES=1 MISE_DATA_DIR="$data" MISE_CACHE_DIR="$cache" MISE_CONFIG_FILE="$work/mise.toml"
if [ "$installer" = uv ]; then
  PATH="$pybin:$uvbin:$PATH" UV_PYTHON="$pybin/python3" UV_PYTHON_DOWNLOADS=never
  export PATH UV_PYTHON UV_PYTHON_DOWNLOADS
fi
export MISE_LOG_LEVEL MISE_YES MISE_DATA_DIR MISE_CACHE_DIR MISE_CONFIG_FILE
if [ "$key" = rust ]; then
  # mise's rust backend installs through rustup into CARGO_HOME and RUSTUP_HOME,
  # which otherwise default to the worker user's ~/.cargo and ~/.rustup: the
  # install would land outside $data and fail containment (issue #26).
  # RUSTUP_TOOLCHAIN is cleared so an inherited override cannot redirect it.
  CARGO_HOME="$data/cargo" RUSTUP_HOME="$data/rustup"
  export CARGO_HOME RUSTUP_HOME
  unset RUSTUP_TOOLCHAIN
fi
run_phase_io "$work/install.out" "$work/install.err" /dev/null mise install --yes; rc=$?

emit_evidence
[ -f "$timeoutbase.timeout" ] && fail timeout 3
[ "$rc" -eq 0 ] || fail install_failed 4

run_phase_io "$work/where.out" /dev/null /dev/null mise where "$key@$ver" || fail install_failed 4
read_capture "$work/where.out" || fail install_failed 4
where=$captured
case "$where" in
  "$data"/*) ;;
  *) fail install_failed 4 ;;
esac
[ -d "$where" ] || fail install_failed 4
capture_phase sh -c 'cd -P -- "$1" 2>/dev/null && pwd -P' rexec-resolve "$where" || fail install_failed 4
resolved=$captured
case "$resolved" in
  "$data"/*) resolved_rel=${resolved#"$data"/} ;;
  *) fail install_failed 4 ;;
esac
if [ "$key" = rust ]; then
  # mise reports $CARGO_HOME/bin, which holds only rustup proxies. At run time
  # those consult RUSTUP_HOME and rust-toolchain.toml, which activation does not
  # carry, so they would fall back to the worker's own ~/.rustup. Publishing the
  # one installed toolchain directory instead puts the real binaries on PATH;
  # rustc derives its sysroot from its own location, so the tree stays valid
  # after the move to the immutable identity.
  toolchain=
  for candidate in "$data/rustup/toolchains/$ver"-*; do
    [ -d "$candidate/bin" ] || continue
    [ -z "$toolchain" ] || fail install_failed 4
    toolchain=$candidate
  done
  [ -n "$toolchain" ] || fail install_failed 4
  capture_phase sh -c 'cd -P -- "$1" 2>/dev/null && pwd -P' rexec-resolve "$toolchain" || fail install_failed 4
  resolved=$captured
  case "$resolved" in
    "$data"/*) resolved_rel=${resolved#"$data"/} ;;
    *) fail install_failed 4 ;;
  esac
fi
if [ "$installer" = uv ]; then
  run_phase_io "$work/launcher.out" /dev/null /dev/null env REXEC_GIT_WHERE="$where" REXEC_GIT_PACKAGE="$package" REXEC_GIT_PACKAGE_VERSION="$package_version" \
    REXEC_GIT_EXECUTABLE="$executable" REXEC_GIT_SOURCE="$source_url" REXEC_GIT_COMMIT="$ver" \
    REXEC_GIT_PYTHON="$pybin/python3" "$pybin/python3" -c "$validation" || fail install_failed 4
  read_capture "$work/launcher.out" || fail install_failed 4
  launcher_hash=$captured
  printf 'rexec-git-launcher %s\n' "$launcher_hash"
  printf 'rexec-evidence:git_commit_observed\n'
fi
hasbin=false
[ -d "$resolved/bin" ] && hasbin=true
capture_phase sh -c 'printf "%s" "$1" | base64 | tr -d "\n"' rexec-install-path '.rexec-contribution' || fail protocol_error 7
printf 'rexec-install %s %s\n' "$captured" "$hasbin"

printf 'rexec-ready %s\n' "$dg"
wait "$watcher"
watcher=
rec64=
{ IFS= read -r rec64 <"$timeoutbase.reply"; } 2>/dev/null || fail protocol_error 7
[ "$rec64" = "ABORT" ] && fail aborted 8
[ -n "$rec64" ] || fail protocol_error 7

if [ "$installer" != uv ]; then
  publishing=1
  if [ "$force" = "1" ]; then run_phase rm -f -- "$recpath" || fail install_failed 4; fi
  run_phase rm -rf -- "$tools/$dg" || fail install_failed 4
  run_phase mv -T -- "$work/data" "$tools/$dg" || fail install_failed 4
fi
# The relative link is created only at the final immutable address. Pointing it
# at the resolved tree avoids retaining an archive backend's absolute scratch
# link, while the still-absent receipt keeps this tree inactive.
publishing=1
run_phase ln -s -- "$resolved_rel" "$tools/$dg/.rexec-contribution" || fail install_failed 4
[ -d "$tools/$dg/.rexec-contribution" ] || fail install_failed 4
printf '%s' "$rec64" >"$work/receipt.base64"
run_phase_io "$receipts/.$dg.tmp" - "$work/receipt.base64" base64 -d || fail install_failed 4
run_phase mv -- "$receipts/.$dg.tmp" "$recpath" || fail install_failed 4
run_phase rm -rf -- "$work" || fail install_failed 4
printf 'rexec-status installed\n'
emit_receipt
stop_watchdog
trap '' HUP INT TERM
exit 0`
