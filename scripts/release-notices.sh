#!/usr/bin/env bash
# Collect licenses for the packages linked into the release, excluding build tools.
set -euo pipefail

print_license() {
  printf '\n%s\n\n' "$1"
  cat "$2"
  printf '\n'
}

print_license rexec LICENSE
print_license "$(go env GOVERSION)" "$(go env GOROOT)/LICENSE"

for platform in "$@"; do
  CGO_ENABLED=0 GOOS="${platform%/*}" GOARCH="${platform#*/}" go list -deps \
    -f '{{with .Module}}{{if not .Main}}{{printf "%s %s\t%s" .Path .Version .Dir}}{{end}}{{end}}' ./cmd/rexec
done | LC_ALL=C sort -u | while IFS=$'\t' read -r module dir; do
  [[ -n "$module" ]] || continue
  if [[ -f "$dir/LICENSE" ]]; then
    print_license "$module" "$dir/LICENSE"
  elif [[ -f "$dir/COPYING" ]]; then
    print_license "$module" "$dir/COPYING"
  else
    echo "Review missing license for $module before releasing" >&2
    exit 1
  fi
  if [[ -f "$dir/NOTICE" ]]; then
    print_license "$module notices" "$dir/NOTICE"
  fi
done
