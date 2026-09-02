set -u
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
# exec is a special builtin, so a bare failed redirection kills a POSIX shell
# before || can classify it. The command prefix strips that fatality (XCU 2.14)
# while the brace group -- not a subshell -- keeps fd 9 bound in this shell; the
# suppression sits on the group so the lock path never leaks to stderr.
if ! { command exec 9>"$lock"; } 2>/dev/null; then fail lock_error 6; fi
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

install_pgid() {
  [ -s "$work/install.pgid" ] || return 0
  IFS= read -r pg < "$work/install.pgid" || return 0
  case "$pg" in ''|*[!0-9]*) return 0 ;; esac
  printf '%s' "$pg"
}
terminate_install() {
  pg=$(install_pgid)
  if [ -z "$pg" ]; then kill -TERM "$job" 2>/dev/null; return 0; fi
  kill -TERM -"$pg" 2>/dev/null
  waited=0
  while [ "$waited" -lt "$grace" ] && kill -0 -"$pg" 2>/dev/null; do
    sleep 1
    waited=$(( waited + 1 ))
  done
  kill -KILL -"$pg" 2>/dev/null
  return 0
}
(
  exec 9>&-
  cd -- "$work" || exit 90
  MISE_LOG_LEVEL=debug MISE_YES=1 MISE_DATA_DIR="$work/data" MISE_CACHE_DIR="$cache" MISE_CONFIG_FILE="$work/mise.toml"
  export MISE_LOG_LEVEL MISE_YES MISE_DATA_DIR MISE_CACHE_DIR MISE_CONFIG_FILE
  exec setsid sh -c 'printf "%s\n" "$$" >"$1/install.pgid" || exit 90; exec mise install --yes' rexec-install "$work"
) >"$work/install.out" 2>"$work/install.err" &
job=$!
(
  exec 9>&-
  napping=
  trap '[ -n "$napping" ] && kill "$napping" 2>/dev/null; exit 0' TERM
  sleep "$deadline" & napping=$!
  wait "$napping"
  napping=
  : >"$work/timeout"
  terminate_install
) &
watchdog=$!
stop_watchdog() { kill -TERM "$watchdog" 2>/dev/null; return 0; }
trap 'terminate_install; stop_watchdog; printf "rexec-status signalled\n"; exit 75' HUP INT TERM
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
  "$work/data"/*) ;;
  *) fail install_failed 4 ;;
esac
[ -d "$where" ] || fail install_failed 4
resolved=$(cd -P -- "$where" 2>/dev/null && pwd -P) || fail install_failed 4
case "$resolved" in
  "$work/data"/*) resolved_rel=${resolved#"$work/data"/} ;;
  *) fail install_failed 4 ;;
esac
hasbin=false
[ -d "$resolved/bin" ] && hasbin=true
printf 'rexec-install %s %s\n' "$(printf '%s' '.rexec-contribution' | base64 | tr -d '\n')" "$hasbin"

printf 'rexec-ready %s\n' "$dg"
IFS= read -r rec64 || fail protocol_error 7
[ "$rec64" = "ABORT" ] && fail aborted 8
[ -n "$rec64" ] || fail protocol_error 7

rm -rf -- "$tools/$dg"
mv -T -- "$work/data" "$tools/$dg" || fail install_failed 4
# The relative link is created only at the final immutable address. Pointing it
# at the resolved tree avoids retaining an archive backend's absolute scratch
# link, while the still-absent receipt keeps this tree inactive.
ln -s -- "$resolved_rel" "$tools/$dg/.rexec-contribution" || fail install_failed 4
[ -d "$tools/$dg/.rexec-contribution" ] || fail install_failed 4
printf '%s' "$rec64" | base64 -d >"$receipts/.$dg.tmp" || fail install_failed 4
mv -- "$receipts/.$dg.tmp" "$recpath" || fail install_failed 4
rm -rf -- "$work"
printf 'rexec-status installed\n'
emit_receipt
exit 0
