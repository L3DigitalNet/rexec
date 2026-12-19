#!/bin/bash
# Run by adoption-vm.sh in its isolated account. Fault injection depends on
# the guest-only install-box alias. Never borrow an operator's SSH config.
set -Eeuo pipefail
[[ $(id -un) == adopter && $HOME == /home/adopter && -f seed.img ]]
trap 'echo "Client test failed at line $LINENO" >&2' ERR
previous=$1
tag=$2
export PATH="$HOME/.local/bin:$PATH"
client() {
  install -D -m 0755 "$HOME/rexec-$1-linux-amd64" "$HOME/.local/bin/rexec"
  rexec --version | grep -F "$1"
}
admin() { ssh install-box sudo bash -seu <<< "$1"; }
expect_status() {
  local expected=$1 status=0
  shift
  "$@" > "$HOME/result" 2>&1 || status=$?
  cat "$HOME/result"
  if [[ $status != "$expected" ]]; then
    echo "Expected $expected, got $status" >&2
    exit 1
  fi
}
client "$tag"
ssh -o BatchMode=yes rexec true
mkdir rexec-demo
cd rexec-demo
git init -q
rexec config init
echo private-test-marker > .env
echo sample > input.txt
rexec preview | tee ../preview
grep -Fx 'SSH destination: "rexec"' ../preview
grep -Fx 'Git context: disabled' ../preview
grep -Fx input.txt ../preview
grep -Fx .rexec.toml ../preview
if grep -Fx .env ../preview; then exit 1; fi
rexec setup --check
rexec doctor
rexec --pull output.txt -- sh -ec 'test ! -e .env && cp input.txt output.txt'
cmp input.txt output.txt
echo "First artifact verified after $SECONDS seconds of client testing."

sed -i 's/^host = "rexec"$/host = "build-box"/' .rexec.toml
rexec preview | grep -Fx 'SSH destination: "build-box"'
echo excluded > .env.local
client "$previous"
rexec -- sh -ec 'test ! -e .env.local && test ! -e .env'
client "$tag"
expect_status 42 rexec -- sh -c 'exit 42'
history=.rexec/history.jsonl
tail -1 "$history" | jq -e '.host == "build-box" and .exit_code == 42 and .command_exit_code == 42 and .remote_execution == "started"'

# The marker is outside the mirror so a later sync cannot erase evidence.
refused() {
  local before
  before=$(wc -l < "$history")
  expect_status "$1" rexec -- touch /home/builder/unsafe
  grep -Ei "$2" ../result
  [[ $(wc -l < "$history") == $((before + 1)) ]]
  # v0.12.0 opens scratch after the wrapper's go-ahead. That refusal
  # returns the wrapper's 70, so history alone cannot prove nonexecution.
  if [[ $1 != 70 ]]; then
    tail -1 "$history" | jq -e '.remote_execution == "not-started" and .command_exit_code == null'
  fi
  ssh build-box test ! -e /home/builder/unsafe
}
admin 'mv /opt/rexec/worker/manifest /opt/rexec/worker/saved'
refused 20 'cannot read /opt/rexec/worker/manifest'
tail -1 "$history" | jq -e '.reason == "worker_compatibility_mismatch"'
admin 'mv /opt/rexec/worker/saved /opt/rexec/worker/manifest'
# Both public clients use the same worker contract. Install a different real
# mise release in the guest to exercise rejection and rollback of the pair.
admin 'cd /root/verified
curl -q -fsSL --proto "=https" --retry 3 --max-time 300 -o mise.other \
  https://github.com/jdx/mise/releases/download/v2026.8.2/mise-v2026.8.2-linux-x64
echo "9a6c2a8b6fe77c98f1d210b4b3cbd2a0cf31886ad1baf10698757a3234c678c1  mise.other" | sha256sum --check -
mv /usr/local/bin/mise /usr/local/bin/mise.real
install -m 0755 mise.other /usr/local/bin/mise'
refused 20 'mise_version mismatch.*2026[.]8[.]2'
tail -1 "$history" | jq -e '.reason == "worker_compatibility_mismatch"'
admin 'mv /usr/local/bin/mise.real /usr/local/bin/mise
cd /root/verified
bash rexec-*-worker-debian13-amd64.sh --check builder'
client "$previous"
rexec -- true
client "$tag"
rexec -- true

admin 'chmod 000 /srv/rexec/s'
refused 70 'cannot lock the scratch root'
admin 'chmod 700 /srv/rexec/s'
admin 'echo "MaxSessions 1" > /etc/ssh/sshd_config.d/00-limit.conf
systemctl reload ssh
sshd -T | grep -x "maxsessions 1"'
wait_for_ssh() {
  for delay in 1 2 3 4 5; do
    if ssh build-box true; then return; fi
    sleep "$delay"
  done
  return 1
}
wait_for_ssh
rexec doctor
refused 20 "ssh exited 255"
tail -1 "$history" | jq -e '.phase == "layout" and .outcome == "worker_unavailable"'
admin 'rm /etc/ssh/sshd_config.d/00-limit.conf
systemctl reload ssh'
wait_for_ssh
rexec -- true

# Limit only the empty tool volume. Never fill the guest disk to provoke ENOSPC.
sed -i '/^\[tools\]$/a go = "1.27.5"' .rexec.toml
receipts() { ssh build-box 'find /srv/rexec/store-v2/receipts -type f -printf "%f %i %T+\n"'; }
snapshot=$(receipts)
[[ -z $snapshot ]]
# Resolve the UID inside the guest.
# shellcheck disable=SC2016
admin 'mount -t tmpfs -o size=64M,mode=0700,uid=$(id -u builder) tmpfs /srv/rexec/store-v2/tools'
refused 25 'free space|capacity'
tail -1 "$history" | jq -e '.reason == "worker_capacity_exhausted"'
snapshot=$(receipts)
[[ -z $snapshot ]]
admin 'umount /srv/rexec/store-v2/tools'
expect_status 3 rexec setup --check
rexec setup
cold=$(receipts)
[[ -n $cold ]]
rexec setup --check
rexec -- go version | grep -F 'go1.27.5 linux/amd64'
tail -1 "$history" | jq -e '.tools_installed == 0 and .tools_warm == 1'
[[ $(receipts) == "$cold" ]]
workspace=$(rexec path)
[[ $workspace == /srv/rexec/workspaces/* ]]
ssh build-box test -d "$workspace"
rexec clean --all
ssh build-box test ! -e "$workspace"
rm output.txt
rexec --pull output.txt -- cp input.txt output.txt
cmp input.txt output.txt
[[ $(receipts) == "$cold" ]]
rexec clean --all
echo 'Release upgrade, recovery, cold and warm tools, and workspace recreation passed.'
