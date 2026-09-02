set -u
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
done
