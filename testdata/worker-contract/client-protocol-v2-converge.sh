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
exit 0
