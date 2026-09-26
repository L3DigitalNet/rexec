set -u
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
watchdog=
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
  rm -f -- "$timeoutbase.pgid"
  (
    exec 9>&-
    [ "$phase_in" = - ] || exec <"$phase_in"
    [ "$phase_out" = - ] || exec >"$phase_out"
    [ "$phase_err" = - ] || exec 2>"$phase_err"
    exec setsid sh -c 'printf "%s\n" "$$" >"$1" || exit 90; shift; exec "$@"' rexec-phase "$timeoutbase.pgid" "$@"
  ) &
  job=$!
  wait "$job"; phase_rc=$?
  job=
  rm -f -- "$timeoutbase.pgid"
  return "$phase_rc"
}
run_phase() { run_phase_io - - /dev/null "$@"; }
stop_watchdog() {
  [ -n "$watchdog" ] || return 0
  kill -TERM "$watchdog" 2>/dev/null
  wait "$watchdog" 2>/dev/null
  watchdog=
  return 0
}
cleanup_deadline() {
  stop_watchdog
  rm -f -- "$timeoutbase.timeout" "$timeoutbase.pgid" "$timeoutbase.df"
}

emit_receipt() { printf 'rexec-receipt %s %s\n' "$dg" "$(base64 < "$recpath" | tr -d '\n')"; }
fail() {
  # Once publication starts, any failure must withdraw its receipt, including
  # a timeout racing the final rename. Older warm receipts are never owned here.
  if [ "$publishing" = 1 ]; then
    rm -f -- "$recpath" "$receipts/.$dg.tmp" 2>/dev/null || :
  fi
  if [ "$installer" = uv ]; then
    # Only a final tree acquired under the lock belongs to this transaction.
    # Preflight and lock failures must not delete a previously published tree.
    [ "$owned" = 0 ] || rm -rf -- "$tools/$dg" 2>/dev/null || :
    [ -z "$work" ] || rm -rf -- "$work" 2>/dev/null || :
  fi
  printf 'rexec-status %s\n' "$1"; exit "$2"
}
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
# exec is a special builtin, so a bare failed redirection kills a POSIX shell
# before || can classify it. The command prefix strips that fatality (XCU 2.14)
# while the brace group -- not a subshell -- keeps fd 9 bound in this shell; the
# suppression sits on the group so the lock path never leaks to stderr.
if ! { command exec 9>"$lock"; } 2>/dev/null; then fail lock_error 6; fi
printf 'rexec-lock waiting\n'
flock 9 || fail lock_error 6
printf 'rexec-lock acquired\n'

# The watchdog covers validation, the client's receipt response, and publication
# as well as installation. wait and read are shell builtins, so TERM interrupts
# them immediately; foreground external commands instead run through run_phase.
trap cleanup_deadline 0
trap 'terminate_install; stop_watchdog; if [ -f "$timeoutbase.timeout" ]; then fail timeout 3; else fail signalled 75; fi' HUP INT TERM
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

if [ "$force" = "0" ] && [ -f "$recpath" ]; then printf 'rexec-status warm\n'; emit_receipt; exit 0; fi
if [ "$force" = "1" ]; then
  [ -f "$recpath" ] || { printf 'rexec-status stale\n'; exit 10; }
  current=$(base64 < "$recpath" | tr -d '\n') || fail protocol_error 7
  [ "$current" = "$snapshot" ] || { printf 'rexec-status stale\n'; exit 10; }
fi

run_phase_io "$timeoutbase.df" /dev/null /dev/null df -Pk -- "$tools" || fail capacity 5
avail=$(awk 'NR==2 {print $4}' "$timeoutbase.df")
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
run_phase_io "$work/install.out" "$work/install.err" /dev/null mise install --yes; rc=$?

emit_evidence
[ -f "$timeoutbase.timeout" ] && fail timeout 3
[ "$rc" -eq 0 ] || fail install_failed 4

run_phase_io "$work/where.out" /dev/null /dev/null mise where "$key@$ver" || fail install_failed 4
where=$(cat -- "$work/where.out")
case "$where" in
  "$data"/*) ;;
  *) fail install_failed 4 ;;
esac
[ -d "$where" ] || fail install_failed 4
resolved=$(cd -P -- "$where" 2>/dev/null && pwd -P) || fail install_failed 4
case "$resolved" in
  "$data"/*) resolved_rel=${resolved#"$data"/} ;;
  *) fail install_failed 4 ;;
esac
if [ "$installer" = uv ]; then
  run_phase_io "$work/launcher.out" /dev/null /dev/null env REXEC_GIT_WHERE="$where" REXEC_GIT_PACKAGE="$package" REXEC_GIT_PACKAGE_VERSION="$package_version" \
    REXEC_GIT_EXECUTABLE="$executable" REXEC_GIT_SOURCE="$source_url" REXEC_GIT_COMMIT="$ver" \
    REXEC_GIT_PYTHON="$pybin/python3" "$pybin/python3" -c "$validation" || fail install_failed 4
  launcher_hash=$(cat -- "$work/launcher.out")
  printf 'rexec-git-launcher %s\n' "$launcher_hash"
  printf 'rexec-evidence:git_commit_observed\n'
fi
hasbin=false
[ -d "$resolved/bin" ] && hasbin=true
printf 'rexec-install %s %s\n' "$(printf '%s' '.rexec-contribution' | base64 | tr -d '\n')" "$hasbin"

printf 'rexec-ready %s\n' "$dg"
IFS= read -r rec64 || fail protocol_error 7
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
stop_watchdog
trap - HUP INT TERM
rm -rf -- "$work"
printf 'rexec-status installed\n'
emit_receipt
exit 0
