set -u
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
  mkdir -p -- "$tools" 2>/dev/null
  avail=$(df -Pk -- "$tools" 2>/dev/null | awk 'NR==2 {print $4}')
fi
case "$avail" in ''|*[!0-9]*) avail=0 ;; esac
printf 'free_bytes=%s\n' "$(( avail * 1024 ))"
