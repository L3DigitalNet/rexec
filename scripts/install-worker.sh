#!/bin/bash
# Administrator-run Debian 13 baseline. Bash arrays keep package and path
# arguments separate. The client owns the runtime probes and all project setup.
set -euo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
umask 022
cd /

mise_version=2026.8.3
mise_sha256=66585ac496c10bf6fbf13272e3e550c1813aed0e1cb780b9bb73c1751de49289
mise_path=/usr/local/bin/mise
manifest=/opt/rexec/worker/manifest
base=/srv/rexec
store=$base/store-v2
lock=$base/locks/cold-install.lock
roots=("$base/workspaces" "$base/s" "$store/tools" "$store/receipts" "$base/cache" "$store/tmp")
packages=(ca-certificates coreutils curl diffutils findutils git grep gzip libc-bin mawk openssh-client procps rsync sed tar util-linux)

# The client appends live observations. Duplicating them here makes the
# compatibility record invalid even when the values happen to match.
print_manifest() {
  cat <<MANIFEST
record=worker-compatibility-v2
baseline_schema=worker-baseline-v2
protocol_schema=client-protocol-v2
store_schema=store-v2
receipt_schema=receipt-v1
layout_schema=worker-layout-v2
backends=aqua,cargo,core,gem,github,go,http,npm,pipx
root_workspaces=${roots[0]}
root_scratch=${roots[1]}
root_tools=${roots[2]}
root_receipts=${roots[3]}
root_cache=${roots[4]}
root_temp=${roots[5]}
lock_path=$lock
MANIFEST
}

fail() { printf 'rexec worker: %s\n' "$*" >&2; exit 1; }
usage() {
  echo 'Usage: bash install-worker.sh {--plan|--apply|--check} ACCOUNT'
  echo '       bash install-worker.sh --manifest'
}

case ${1:-} in
  --help|-h) usage; exit 0 ;;
  --manifest) print_manifest; exit 0 ;;
  --plan|--check|--apply) mode=$1 ;;
  *) usage >&2; exit 2 ;;
esac
[[ $# == 2 ]] || { usage >&2; exit 2; }
account=$2
[[ $EUID == 0 ]] || fail 'run as the worker administrator'
# shellcheck source=/dev/null
. /etc/os-release
[[ -f /etc/debian_version && $ID:${VERSION_ID:-} == debian:13 &&
   $(dpkg --print-architecture) == amd64 && $(uname -m) == x86_64 ]] ||
  fail 'requires Debian 13 amd64'
[[ $account =~ ^[a-z_][a-z0-9_-]*$ ]] || fail 'expected a local login name'
entry=$(getent passwd "$account") || fail "unknown account $account"
IFS=: read -r name _ uid gid _ home shell <<< "$entry"
[[ $name == "$account" && $uid != 0 && $gid != 0 && $home == /* && -d $home &&
   ( $shell == /bin/bash || $shell == /bin/sh || $shell == /usr/bin/bash || $shell == /usr/bin/sh ) ]] ||
  fail 'use a dedicated non-root account with a home and a Bash or sh login shell'

# All paths that root creates or publishes into must have administrator-owned
# ancestors. Never follow links or recursively change existing worker data.
parents=(/opt /opt/rexec /opt/rexec/worker /usr /usr/local /usr/local/bin /srv "$base" "$store" "$base/locks")
# An existing read-only inode lets even --plan serialize with --apply
# without creating a lock file. The account tests the client lock separately.
exec 9</etc/debian_version
flock -n 9 || fail 'another installation is running'
missing=()
for package in "${packages[@]}"; do
  if [[ $(dpkg-query -W -f='${db:Status-Status}' "$package" 2>/dev/null) != installed ]]; then
    missing+=("$package")
  fi
done

changes=0
needed() {
  [[ $mode != --check ]] || fail "missing: $*"
  printf '  %s\n' "$*"
  changes=1
}
if (( ${#missing[@]} )); then needed "install Debian packages: ${missing[*]}"; fi
for dir in "${parents[@]}"; do
  [[ ! -L $dir ]] || fail "refusing symlink $dir"
  if [[ -e $dir ]]; then
    if [[ ! -d $dir || $(stat -c %u "$dir") != 0 ]] || (( (8#$(stat -c %a "$dir") & 0022) != 0 )); then
      fail "expected root-owned directory without group or other write access: $dir"
    fi
  else
    needed "create administrator directory $dir"
  fi
done

for path in "${roots[@]}" "$lock"; do
  [[ ! -L $path ]] || fail "refusing symlink $path"
  if [[ ! -e $path ]]; then
    needed "create $path for $account"
  elif [[ $path == "$lock" ]]; then
    [[ -f $path && $(stat -c '%u:%g:%a:%h' "$path") == "$uid:$gid:600:1" ]] ||
      fail "expected a private regular lock file owned by $account at $path"
  else
    [[ -d $path && $(stat -c '%u:%g:%a' "$path") == "$uid:$gid:700" ]] ||
      fail "expected a private directory owned by $account at $path"
  fi
done

check_storage() {
  local path=$1 fs options
  while [[ ! -d $path ]]; do path=$(dirname "$path"); done
  fs=$(stat -f -c %T "$path")
  case $fs in
    tmpfs|ramfs) fail "use disk-backed storage for $1" ;;
  esac
  options=$(findmnt -nro OPTIONS -T "$path")
  [[ ,$options, != *,noexec,* ]] || fail "noexec mount at $path"
  [[ $(df -Pk "$path" | awk 'NR==2 {print $4}') -ge 5242880 ]] ||
    fail "need at least 5 GiB available on $path"
}
check_storage "$store/tools"
check_storage "$base/s"
for path in "$mise_path" "$manifest"; do
  [[ ! -L $path ]] || fail "refusing symlink $path"
  if [[ ! -e $path ]]; then
    if [[ $path == "$manifest" ]]; then needed "publish $manifest"; else needed "install mise $mise_version at $path"; fi
  elif [[ $path == "$manifest" ]]; then
    if [[ ! -f $path || $(stat -c '%u:%a' "$path") != 0:644 ]] || ! print_manifest | cmp -s - "$path"; then
      fail "conflicting manifest at $path; see Upgrade and rollback in docs/worker.md"
    fi
  else
    if [[ ! -f $path || $(stat -c '%u:%a' "$path") != 0:755 ]] ||
       ! printf '%s  %s\n' "$mise_sha256" "$path" | sha256sum -c --status; then
      fail "conflicting mise at $path; keep the current client and worker paired"
    fi
  fi
done
if [[ $mode == --plan ]]; then
  if (( ! changes )); then echo 'No changes planned. Run --check to verify readiness.'; fi
  exit 0
fi

tmp=
trap 'if [[ -n $tmp ]]; then rm -f -- "$tmp"; fi' EXIT
if [[ $mode == --apply ]]; then
  if (( ${#missing[@]} )); then
    export DEBIAN_FRONTEND=noninteractive
    apt-get update --error-on=any
    apt-get install -y --no-remove --no-install-recommends "${missing[@]}"
  fi
  for dir in "${parents[@]}"; do
    if [[ ! -d $dir ]]; then mkdir -m 0755 "$dir"; fi
  done
  if [[ ! -e $mise_path ]]; then
    tmp=$(mktemp "$mise_path.XXXXXXXX")
    curl -q -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 15 --max-time 300 \
      "https://github.com/jdx/mise/releases/download/v$mise_version/mise-v$mise_version-linux-x64" -o "$tmp"
    printf '%s  %s\n' "$mise_sha256" "$tmp" | sha256sum -c --status || fail 'mise checksum mismatch'
    chmod 0755 "$tmp"
    mv -T "$tmp" "$mise_path"
    tmp=
  fi
  for dir in "${roots[@]}"; do
    if [[ ! -d $dir ]]; then install -d -o "$uid" -g "$gid" -m 0700 "$dir"; fi
  done
  if [[ ! -e $lock ]]; then install -o "$uid" -g "$gid" -m 0600 /dev/null "$lock"; fi
fi

# The account, never root, runs mise. A real SSH session can have a different
# PATH, so the operator still verifies that boundary with rexec doctor.
# shellcheck disable=SC2016
runuser -u "$account" -- /usr/bin/env -i HOME="$home" USER="$account" PATH=/usr/local/bin:/usr/bin:/bin \
  /bin/sh -ec '
    cd "$HOME"
    [ -x /opt/rexec/worker ] || { echo "cannot traverse manifest directory" >&2; exit 1; }
    for c in sh git rsync getconf nproc ps flock setsid timeout base64 df awk sed mise \
      cat head tr mkdir mv rm uname readlink touch ln grep sleep kill find xargs; do
      command -v "$c" >/dev/null || { echo "missing $c" >&2; exit 1; }
    done
    version=$(mise --version)
    version=${version#mise }
    version=${version#v}
    [ "${version%% *}" = "$1" ] || { echo "unexpected mise version: $version" >&2; exit 1; }
    [ -w "$2" ] && flock -n "$2" true || { echo "worker lock busy or inaccessible; retry when the worker is idle" >&2; exit 1; }
    shift 2
    for dir do
      [ -r "$dir" ] && [ -x "$dir" ] && [ -w "$dir" ] || { echo "cannot use $dir" >&2; exit 1; }
    done
  ' worker-check "$mise_version" "$lock" "${roots[@]}" 9<&-
check_storage "$store/tools"
check_storage "$base/s"
if [[ $mode == --apply && ! -e $manifest ]]; then
  tmp=$(mktemp "$manifest.XXXXXXXX")
  print_manifest > "$tmp"
  chmod 0644 "$tmp"
  mv -T "$tmp" "$manifest"
  tmp=
fi
runuser -u "$account" -- /usr/bin/test -r "$manifest" 9<&- || fail "cannot read $manifest"
echo "Worker baseline ready for $account"
