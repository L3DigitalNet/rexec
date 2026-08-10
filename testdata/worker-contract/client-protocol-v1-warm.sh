set -u
receipts="$1"
shift
for d in "$@"; do
  f="$receipts/$d.json"
  if [ -f "$f" ]; then
    printf 'rexec-receipt %s %s\n' "$d" "$(base64 < "$f" | tr -d '\n')"
  else
    printf 'rexec-absent %s\n' "$d"
  fi
done
