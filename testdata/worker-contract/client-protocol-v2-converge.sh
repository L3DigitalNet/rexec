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

emit_receipt() { printf 'rexec-receipt %s %s\n' "$dg" "$(base64 < "$recpath" | tr -d '\n')"; }
fail() {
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

if [ "$force" = "0" ] && [ -f "$recpath" ]; then printf 'rexec-status warm\n'; emit_receipt; exit 0; fi
if [ "$force" = "1" ]; then
  [ -f "$recpath" ] || { printf 'rexec-status stale\n'; exit 10; }
  current=$(base64 < "$recpath" | tr -d '\n') || fail protocol_error 7
  [ "$current" = "$snapshot" ] || { printf 'rexec-status stale\n'; exit 10; }
fi

avail=$(df -Pk -- "$tools" 2>/dev/null | awk 'NR==2 {print $4}')
case "$avail" in ''|*[!0-9]*) fail capacity 5 ;; esac
[ "$avail" -ge "$minfree" ] || fail capacity 5

work="$tmp/$dg.$$"
rm -rf -- "$work"
mkdir -p -- "$work/data" || fail install_failed 4
printf '%s' "$cfg64" | base64 -d > "$work/mise.toml" || fail protocol_error 7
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
  if [ "$force" = "1" ]; then rm -f -- "$recpath" || fail install_failed 4; fi
  rm -rf -- "$data" || fail install_failed 4
  mkdir -p -- "$data" || fail install_failed 4
  owned=1
fi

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
  MISE_LOG_LEVEL=debug MISE_YES=1 MISE_DATA_DIR="$data" MISE_CACHE_DIR="$cache" MISE_CONFIG_FILE="$work/mise.toml"
  if [ "$installer" = uv ]; then
    PATH="$pybin:$uvbin:$PATH" UV_PYTHON="$pybin/python3" UV_PYTHON_DOWNLOADS=never
    export PATH UV_PYTHON UV_PYTHON_DOWNLOADS
  fi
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
trap 'terminate_install; stop_watchdog; fail signalled 75' HUP INT TERM
wait "$job"; rc=$?
stop_watchdog
wait "$watchdog" 2>/dev/null
trap - HUP INT TERM

emit_evidence
[ -f "$work/timeout" ] && fail timeout 3
[ "$rc" -eq 0 ] || fail install_failed 4

where=$(cd -- "$work" && MISE_DATA_DIR="$data" MISE_CACHE_DIR="$cache" \
  MISE_CONFIG_FILE="$work/mise.toml" mise where "$key@$ver" 2>/dev/null)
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
  launcher_hash=$(REXEC_GIT_WHERE="$where" REXEC_GIT_PACKAGE="$package" REXEC_GIT_PACKAGE_VERSION="$package_version" \
    REXEC_GIT_EXECUTABLE="$executable" REXEC_GIT_SOURCE="$source_url" REXEC_GIT_COMMIT="$ver" \
    REXEC_GIT_PYTHON="$pybin/python3" "$pybin/python3" -c "$validation" 2>/dev/null) || fail install_failed 4
  printf 'rexec-git-launcher %s\n' "$launcher_hash"
  printf 'rexec-evidence:git_commit_observed\n'
  rm -rf -- "$work" || fail install_failed 4
fi
hasbin=false
[ -d "$resolved/bin" ] && hasbin=true
printf 'rexec-install %s %s\n' "$(printf '%s' '.rexec-contribution' | base64 | tr -d '\n')" "$hasbin"

printf 'rexec-ready %s\n' "$dg"
IFS= read -r rec64 || fail protocol_error 7
[ "$rec64" = "ABORT" ] && fail aborted 8
[ -n "$rec64" ] || fail protocol_error 7

if [ "$installer" != uv ]; then
  if [ "$force" = "1" ]; then rm -f -- "$recpath" || fail install_failed 4; fi
  rm -rf -- "$tools/$dg"
  mv -T -- "$work/data" "$tools/$dg" || fail install_failed 4
fi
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
