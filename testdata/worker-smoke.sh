#!/bin/bash
# Run only in the disposable Debian container created by make worker-check.
# The client and worker share loopback, but SSH must reach an unprivileged
# account with no sudo and a fresh home, using only the packaged installer.
set -euo pipefail
if [[ ! -f /.dockerenv || ! -f /installer || ! -x /client || -e /srv/rexec ]]; then
  echo 'Run make worker-check with Docker and a fresh Debian container.' >&2
  exit 2
fi
export DEBIAN_FRONTEND=noninteractive

worker() { bash /installer "$@"; }
refuse() {
  if worker "$@" >/tmp/refusal 2>&1; then
    echo "unexpected success: $*" >&2
    exit 1
  fi
  cat /tmp/refusal
}

useradd -m -s /bin/bash -p '*' builder
refuse --apply root
refuse --check builder
ln -s /tmp /srv/rexec
refuse --apply builder
grep -q 'refusing symlink' /tmp/refusal
unlink /srv/rexec
worker --plan builder
[[ ! -e /srv/rexec && ! -e /usr/local/bin/mise && ! -e /opt/rexec/worker/manifest ]]
worker --apply builder
manifest=/opt/rexec/worker/manifest
cmp /expected "$manifest"
runuser -u builder -- test ! -w "$manifest"
runuser -u builder -- test ! -w /usr/local/bin/mise
runuser -u builder -- touch /srv/rexec/workspaces/preserved
identity() {
  stat -c '%i:%u:%g:%a:%y' "$manifest" /usr/local/bin/mise /srv/rexec/locks/cold-install.lock /srv/rexec/workspaces/preserved
}
before=$(identity)
worker --apply builder
worker --check builder
[[ $(identity) == "$before" ]]

mv /srv/rexec/s /srv/rexec/saved
ln -s /tmp /srv/rexec/s
refuse --apply builder
unlink /srv/rexec/s
mv /srv/rexec/saved /srv/rexec/s
echo unexpected >> "$manifest"
refuse --apply builder
grep -q unexpected "$manifest"
cp /expected "$manifest"
worker --check builder

# Establish trust from the freshly generated host key without an insecure
# first connection or any key material from outside this container.
apt-get install -y --no-install-recommends openssh-server
mkdir -p /run/sshd
install -d -m 0700 /root/.ssh
ssh-keygen -q -t ed25519 -N '' -f /root/.ssh/id_ed25519
install -d -o builder -m 0700 /home/builder/.ssh
install -o builder -m 0600 /root/.ssh/id_ed25519.pub /home/builder/.ssh/authorized_keys
echo "127.0.0.1 $(cat /etc/ssh/ssh_host_ed25519_key.pub)" > /root/.ssh/known_hosts
cat > /root/.ssh/config <<'SSH'
Host build-box
  HostName 127.0.0.1
  User builder
  StrictHostKeyChecking yes
  HostKeyAlgorithms ssh-ed25519
SSH
/usr/sbin/sshd -o ListenAddress=127.0.0.1 -o PasswordAuthentication=no
ssh -o BatchMode=yes build-box 'test "$(id -un)" = builder && mise --version'
mkdir /root/sample
cd /root/sample
git init -q
cat > .rexec.toml <<'TOML'
schema = 1
[remote]
host = "build-box"
[provision.debian]
packages = []
[sync]
exclude = [".env"]
TOML
echo private-test-marker > .env
echo sample > input.txt
/client doctor
/client setup --check
# Expand the account check on the worker.
# shellcheck disable=SC2016
/client --pull output.txt -- sh -ec 'test "$(id -un)" = builder && test ! -e .env && cp input.txt output.txt'
cmp input.txt output.txt
