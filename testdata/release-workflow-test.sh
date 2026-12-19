#!/usr/bin/env bash
# Test the actual publish step with a fake gh; no GitHub credentials or network
# are used. Requires Bash and awk to execute the extracted workflow step,
# plus grep and coreutils to assert calls and create isolated fixtures.
set -euo pipefail

repo_root=$(cd "$(dirname "$0")/.." && pwd)
test_dir=$(mktemp -d)
trap 'rm -rf "$test_dir"' EXIT
mkdir -p "$test_dir/bin" "$test_dir/dist"
extract_step() {
  awk -v name="$1" '
    /^      - / {capture = 0; selected = ($0 == "      - name: " name)}
    selected && /^        run: \|/ {capture = 1; next}
    capture {sub(/^          /, ""); print}
  ' "$repo_root/.github/workflows/release.yml"
}
extract_step "Validate release tag" > "$test_dir/tag.sh"
extract_step "Publish GitHub release" > "$test_dir/publish.sh"
test -s "$test_dir/tag.sh" && test -s "$test_dir/publish.sh" || exit 1
export GITHUB_REF_NAME=v1.2.3
bash "$test_dir/tag.sh"
GITHUB_REF_NAME=v1.2.3-rc.1 bash "$test_dir/tag.sh"
if GITHUB_REF_NAME='v1.2.3/invalid' bash "$test_dir/tag.sh"; then
  echo "FAIL invalid release tag" >&2
  exit 1
fi
echo "PASS release tag validation"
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
  'release download')
    [[ "$RELEASE_CASE" != unreadable ]] || exit 1
    if [[ "$RELEASE_CASE" == mismatch ]]; then echo stale; else cat dist/SHA256SUMS; fi
    ;;
  'release create')
    [[ "$RELEASE_CASE" == absent ]] || exit 90
    [[ " $* " == *' --verify-tag '* ]] || exit 93
    shift 3
    for expected in dist/rexec-v1.2.3-linux-amd64 dist/rexec-v1.2.3-darwin-arm64 dist/rexec-v1.2.3-worker-debian13-amd64.sh dist/rexec-v1.2.3-worker.manifest dist/NOTICES.txt dist/SHA256SUMS; do
      found=false
      for arg in "$@"; do [[ "$arg" != "$expected" ]] || found=true; done
      "$found" || exit 91
    done
    ;;
  *) exit 92 ;;
esac
FAKE_GH
chmod +x "$test_dir/bin/gh"
touch "$test_dir/dist/rexec-v1.2.3-linux-amd64" "$test_dir/dist/rexec-v1.2.3-darwin-arm64" \
  "$test_dir/dist/rexec-v1.2.3-worker-debian13-amd64.sh" "$test_dir/dist/rexec-v1.2.3-worker.manifest" "$test_dir/dist/NOTICES.txt" "$test_dir/dist/SHA256SUMS"
export PATH="$test_dir/bin:$PATH" GH_CALLS="$test_dir/calls"
all_assets=$'rexec-v1.2.3-linux-amd64\nrexec-v1.2.3-darwin-arm64\nrexec-v1.2.3-worker-debian13-amd64.sh\nrexec-v1.2.3-worker.manifest\nNOTICES.txt\nSHA256SUMS'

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
      case "$scenario" in
        mismatch|unreadable) grep -q 'different or unreadable checksums' "$test_dir/output" ;;
        *) grep -q 'missing required asset' "$test_dir/output" ;;
      esac
    fi
  else
    grep -q '^release create ' "$GH_CALLS"
  fi
  printf 'PASS %s\n' "$scenario"
}

run_case empty '' failure
run_case missing-binary $'rexec-v1.2.3-linux-amd64\nrexec-v1.2.3-worker-debian13-amd64.sh\nrexec-v1.2.3-worker.manifest\nNOTICES.txt\nSHA256SUMS' failure
run_case missing-checksums $'rexec-v1.2.3-linux-amd64\nrexec-v1.2.3-darwin-arm64\nrexec-v1.2.3-worker-debian13-amd64.sh\nrexec-v1.2.3-worker.manifest\nNOTICES.txt' failure
run_case missing-workers $'rexec-v1.2.3-linux-amd64\nrexec-v1.2.3-darwin-arm64\nNOTICES.txt\nSHA256SUMS' failure
run_case missing-notices $'rexec-v1.2.3-linux-amd64\nrexec-v1.2.3-darwin-arm64\nrexec-v1.2.3-worker-debian13-amd64.sh\nrexec-v1.2.3-worker.manifest\nSHA256SUMS' failure
run_case missing-installer "${all_assets/rexec-v1.2.3-worker-debian13-amd64.sh/}" failure
run_case missing-manifest "${all_assets/rexec-v1.2.3-worker.manifest/}" failure
run_case complete "$all_assets" success
run_case mismatch "$all_assets" failure
run_case unreadable "$all_assets" failure
run_case absent '' success
