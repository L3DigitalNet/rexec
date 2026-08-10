package worker

import (
	"bytes"
	"context"
	"io"
	"strconv"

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
	statusSignalled   = 75
)

// Protocol markers. Every line a script writes to stdout begins with one of
// these, so the client parses a fixed grammar instead of free text.
const (
	markerStatus  = "rexec-status "
	markerReceipt = "rexec-receipt "
	markerAbsent  = "rexec-absent "
	markerInstall = "rexec-install "
	markerReady   = "rexec-ready "
	markerLock    = "rexec-lock "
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
	argv := make([]string, 0, len(digests)+4)
	argv = append(argv, "sh", "-c", warmScript, "rexec-warm", l.Receipts)
	return append(argv, digests...)
}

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
// replace suppresses the transaction's own receipt rechecks. It is set only
// when the client has already read that receipt and rejected it — tampered,
// foreign-schema, or otherwise unusable. Without it, the worker's cheap
// "a receipt file exists" test would hand the same rejected bytes back forever
// and the identity could never be repaired.
//
// It is one process by requirement, not by convenience. FR-007 requires the
// install, validation and publication to happen under the same lock-holding
// process, so that a lost channel or a dead holder releases the kernel lock
// with no partially published state behind it.
func ConvergeArgv(l Layout, id Identity, p ConvergeParams, replace bool) ([]string, error) {
	digest := id.Digest()
	if _, err := l.ToolPath(digest); err != nil {
		return nil, err
	}
	force := "0"
	if replace {
		force = "1"
	}
	return []string{
		"sh", "-c", convergeScript, "rexec-converge",
		l.LockPath, l.Tools, l.Receipts, l.Temp, l.Cache, digest,
		strconv.Itoa(p.DeadlineSeconds), strconv.Itoa(p.GraceSeconds), strconv.FormatInt(p.MinFreeKiB, 10),
		force, id.MiseKey(), id.Version,
	}, nil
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
// flock from util-linux) and mise on PATH; the command probe below fails early
// with a distinct status when any is absent, so a missing baseline command is
// never reported as a schema mismatch (FR-001).
const compatibilityScript = `set -u
manifest="$1"
for c in flock base64 df mkdir mv rm sed awk uname mise; do
  command -v "$c" >/dev/null 2>&1 || { printf 'rexec: worker baseline is missing required command: %s\n' "$c" >&2; exit 9; }
done
[ -r "$manifest" ] || { printf 'rexec: unreadable worker baseline manifest\n' >&2; exit 9; }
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
  mkdir -p -- "$tools" 2>/dev/null
  avail=$(df -Pk -- "$tools" 2>/dev/null | awk 'NR==2 {print $4}')
fi
case "$avail" in ''|*[!0-9]*) avail=0 ;; esac
printf 'free_bytes=%s\n' "$(( avail * 1024 ))"`

// warmScript reads published receipts for the requested digests.
//
// It is strictly read-only and takes no lock: warm activation must not wait on
// a cold install (NFR-003). Receipts are returned base64-encoded so that the
// line-oriented protocol survives any byte a receipt contains.
const warmScript = `set -u
receipts="$1"
shift
for d in "$@"; do
  f="$receipts/$d.json"
  if [ -f "$f" ]; then
    printf 'rexec-receipt %s %s\n' "$d" "$(base64 < "$f" | tr -d '\n')"
  else
    printf 'rexec-absent %s\n' "$d"
  fi
done`

// convergeScript is the whole cold transaction for one exact identity.
//
// Ordering contract, in the order the steps must occur:
//
//  1. An unlocked receipt check first, so a warm identity never queues behind
//     an unrelated install.
//  2. The client's generated mise configuration is read from stdin BEFORE the
//     lock, so a malformed payload fails without serializing other requests
//     behind it.
//  3. flock, then a recheck: a concurrent transaction may have published this
//     identity while this one waited (EC-002).
//  4. Capacity check before acquisition begins (FR-013).
//  5. Install into an inactive work directory under its own process group.
//  6. Evidence and install location are reported to the client, which decides
//     whether a receipt may be authored at all.
//  7. Publication: the tree is moved into the store first (inert, because
//     activation resolves receipts, not directories) and the receipt rename is
//     the single atomic act that makes the identity selectable.
//
// Failure and interruption paths deliberately delete nothing but the work
// directory on success: incomplete bytes must remain inactive and diagnosable
// as reclaimable residue (DR-003, FR-015).
//
// The install runs as a background job under `set -m` so the shell places it in
// its own process group. That is what makes both the deadline watchdog and the
// HUP trap able to terminate the whole backend process tree — killing only the
// direct child would leave a downloader or compiler running after the lock is
// released (EC-007). Channel loss reaches this script as SIGHUP from sshd,
// which is why HUP is trapped alongside TERM and INT.
//
// Both background subshells close descriptor 9 before doing anything else. The
// flock lives on the open file description, not on the descriptor, so any
// process that merely inherits it keeps the worker-wide mutation lock held for
// as long as it lives. Observed live on 2026-08-10: the watchdog's `sleep`
// survived a completed transaction holding descriptor 9, and the next
// identity's converge waited on `rexec-lock waiting` for the remainder of the
// 1800-second deadline. The same inheritance covers the shell's stdout pipe, so
// a surviving watchdog also stalls the client waiting for end-of-output.
//
// Terminating the watchdog therefore has to be reliable on both worker shells.
// `set -m` only grants a background job its own process group where the shell
// implements job control for a non-interactive session without a controlling
// terminal: bash does, and dash (the Debian worker's /bin/sh) prints "can't
// access tty; job control turned off" and leaves every job in the shell's own
// group, where a `kill -- -pid` finds no such group. So the parent kills the
// watchdog's group and falls back to its pid, and the watchdog itself traps
// TERM to kill whichever `sleep` it is currently waiting on — the sleep is a
// separate process that no pid-directed kill of the subshell would ever reach.
// Each `sleep` is re-recorded before it is waited on so the trap never signals
// a pid the kernel may already have recycled.
const convergeScript = `set -u
lock="$1"; tools="$2"; receipts="$3"; tmp="$4"; cache="$5"; dg="$6"
deadline="$7"; grace="$8"; minfree="$9"
shift 9
force="$1"; key="$2"; ver="$3"
recpath="$receipts/$dg.json"

emit_receipt() { printf 'rexec-receipt %s %s\n' "$dg" "$(base64 < "$recpath" | tr -d '\n')"; }
fail() { printf 'rexec-status %s\n' "$1"; exit "$2"; }
emit_evidence() {
  [ -f "$work/install.err" ] || return 0
  grep -E 'Cosign verified|GitHub artifact attestations verified|SLSA provenance verified successfully|checksum' -- "$work/install.err" 2>/dev/null |
    head -n 400 |
    while IFS= read -r line; do printf 'rexec-evidence:%s\n' "$line"; done
  return 0
}

if [ "$force" = "0" ] && [ -f "$recpath" ]; then printf 'rexec-status warm\n'; emit_receipt; exit 0; fi

IFS= read -r cfg64 || fail protocol_error 7
[ -n "$cfg64" ] || fail protocol_error 7

mkdir -p -- "$tools" "$receipts" "$tmp" "$cache" || fail install_failed 4
exec 9>"$lock" || fail lock_error 6
printf 'rexec-lock waiting\n'
flock 9 || fail lock_error 6
printf 'rexec-lock acquired\n'

if [ "$force" = "0" ] && [ -f "$recpath" ]; then printf 'rexec-status warm\n'; emit_receipt; exit 0; fi

avail=$(df -Pk -- "$tools" 2>/dev/null | awk 'NR==2 {print $4}')
case "$avail" in ''|*[!0-9]*) fail capacity 5 ;; esac
[ "$avail" -ge "$minfree" ] || fail capacity 5

work="$tmp/$dg.$$"
rm -rf -- "$work"
mkdir -p -- "$work/data" || fail install_failed 4
printf '%s' "$cfg64" | base64 -d > "$work/mise.toml" || fail protocol_error 7

set -m
(
  exec 9>&-
  cd -- "$work" || exit 90
  MISE_LOG_LEVEL=debug MISE_YES=1 MISE_DATA_DIR="$work/data" MISE_CACHE_DIR="$cache" \
    MISE_CONFIG_FILE="$work/mise.toml" mise install --yes
) >"$work/install.out" 2>"$work/install.err" &
job=$!
(
  exec 9>&-
  napping=
  trap '[ -n "$napping" ] && kill "$napping" 2>/dev/null; exit 0' TERM
  sleep "$deadline" & napping=$!
  wait "$napping"
  : >"$work/timeout"; kill -TERM -"$job" 2>/dev/null
  sleep "$grace" & napping=$!
  wait "$napping"
  kill -KILL -"$job" 2>/dev/null
) &
watchdog=$!
stop_watchdog() { kill -TERM -"$watchdog" 2>/dev/null || kill -TERM "$watchdog" 2>/dev/null; }
trap 'kill -TERM -"$job" 2>/dev/null; stop_watchdog; printf "rexec-status signalled\n"; exit 75' HUP INT TERM
wait "$job"; rc=$?
stop_watchdog
wait "$watchdog" 2>/dev/null
trap - HUP INT TERM

emit_evidence
[ -f "$work/timeout" ] && fail timeout 3
[ "$rc" -eq 0 ] || fail install_failed 4

where=$(cd -- "$work" && MISE_DATA_DIR="$work/data" MISE_CACHE_DIR="$cache" \
  MISE_CONFIG_FILE="$work/mise.toml" mise where "$key@$ver" 2>/dev/null)
case "$where" in
  "$work/data"/*) rel=${where#"$work/data"/} ;;
  *) fail install_failed 4 ;;
esac
[ -d "$where" ] || fail install_failed 4
hasbin=false
[ -d "$where/bin" ] && hasbin=true
printf 'rexec-install %s %s\n' "$(printf '%s' "$rel" | base64 | tr -d '\n')" "$hasbin"

printf 'rexec-ready %s\n' "$dg"
IFS= read -r rec64 || fail protocol_error 7
[ "$rec64" = "ABORT" ] && fail aborted 8
[ -n "$rec64" ] || fail protocol_error 7

rm -rf -- "$tools/$dg"
mv -T -- "$work/data" "$tools/$dg" || fail install_failed 4
printf '%s' "$rec64" | base64 -d >"$receipts/.$dg.tmp" || fail install_failed 4
mv -- "$receipts/.$dg.tmp" "$recpath" || fail install_failed 4
rm -rf -- "$work"
printf 'rexec-status installed\n'
emit_receipt
exit 0`
