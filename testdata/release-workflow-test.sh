#!/usr/bin/env bash
# Test the actual publish step with a fake gh; no GitHub credentials or network
# are used. Requires Bash, awk and sed to execute the extracted workflow step,
# plus grep and coreutils to assert calls and create isolated fixtures.
set -euo pipefail

repo_root=$(cd "$(dirname "$0")/.." && pwd)
test_dir=$(mktemp -d)
trap 'rm -rf "$test_dir"' EXIT
mkdir -p "$test_dir/bin" "$test_dir/dist"
awk '/^        run: \|/ { capture = 1; next } capture { sub(/^          /, ""); print }' \
  "$repo_root/.github/workflows/release.yml" |
  sed 's/${{ github.ref_name }}/v-test/g' > "$test_dir/publish.sh"
bash -n "$test_dir/publish.sh"
cat > "$test_dir/bin/gh" <<'FAKE_GH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$GH_CALLS"
case "$1 $2" in
  'release view')
    [[ "$RELEASE_CASE" != absent ]] || exit 1
    if [[ " $* " == *' --json '* ]]; then
      printf '%s\n' "$RELEASE_ASSETS"
    fi
    ;;
  'release create')
    [[ "$RELEASE_CASE" == absent ]] || exit 90
    shift 3
    for expected in dist/rexec-v-test-linux-amd64 dist/rexec-v-test-darwin-arm64 dist/rexec-v-test-extra dist/SHA256SUMS; do
      found=false
      for arg in "$@"; do [[ "$arg" != "$expected" ]] || found=true; done
      "$found" || exit 91
    done
    ;;
  *) exit 92 ;;
esac
FAKE_GH
chmod +x "$test_dir/bin/gh"
touch "$test_dir/dist/rexec-v-test-linux-amd64" "$test_dir/dist/rexec-v-test-darwin-arm64" \
  "$test_dir/dist/rexec-v-test-extra" "$test_dir/dist/SHA256SUMS"
export PATH="$test_dir/bin:$PATH" GH_CALLS="$test_dir/calls"
all_assets=$'rexec-v-test-linux-amd64\nrexec-v-test-darwin-arm64\nrexec-v-test-extra\nSHA256SUMS'

run_case() {
  local scenario=$1 assets=$2 expected_exit=$3 actual_exit=0
  : > "$GH_CALLS"
  (cd "$test_dir" && RELEASE_CASE="$scenario" RELEASE_ASSETS="$assets" \
    bash -e -o pipefail publish.sh) > "$test_dir/output" 2>&1 || actual_exit=$?
  if [[ "$expected_exit" == success && "$actual_exit" != 0 ]] ||
    [[ "$expected_exit" == failure && "$actual_exit" == 0 ]]; then
    printf 'FAIL %s: expected %s, got exit %s\n' "$scenario" "$expected_exit" "$actual_exit"
    cat "$test_dir/output"
    exit 1
  fi
  if [[ "$scenario" != absent ]]; then
    if grep -q '^release create ' "$GH_CALLS"; then
      printf 'FAIL %s: attempted to create an existing release\n' "$scenario"
      exit 1
    fi
    if [[ "$expected_exit" == failure ]]; then
      grep -q 'missing required asset' "$test_dir/output"
    fi
  else
    grep -q '^release create ' "$GH_CALLS"
  fi
  printf 'PASS %s\n' "$scenario"
}

run_case empty '' failure
run_case missing-binary $'rexec-v-test-linux-amd64\nrexec-v-test-extra\nSHA256SUMS' failure
run_case missing-checksums $'rexec-v-test-linux-amd64\nrexec-v-test-darwin-arm64\nrexec-v-test-extra' failure
run_case missing-extra $'rexec-v-test-linux-amd64\nrexec-v-test-darwin-arm64\nSHA256SUMS' failure
run_case complete "$all_assets" success
run_case absent '' success
