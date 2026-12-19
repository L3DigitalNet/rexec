#!/bin/bash
# Only for adoption.yml's new Ubuntu account. QEMU runs without root, and
# cloud-init gives the guest a host key known before the first SSH connection.
set -Eeuo pipefail
umask 077
cd "$HOME"
[[ $(id -un) == adopter && $HOME == /home/adopter && ! -e .ssh ]]
mkdir .ssh
trap 'echo "VM test failed at line $LINENO" >&2' ERR

repo=https://github.com/L3DigitalNet/rexec
tag=v0.12.0
previous=v0.11.0
fetch() { curl -q -fsSL --proto '=https' --retry 3 --max-time 300 -o "$2" "$1"; }
export GIT_TERMINAL_PROMPT=0
git clone --no-checkout --depth 1 --branch "$tag" "$repo.git" source
[[ $(git -C source rev-parse "$tag") == f83956543d39599b87f2b37f07c56f3f2cc30e2e ]]
for release in "$previous" "$tag"; do
  base=$repo/releases/download/$release
  fetch "$base/SHA256SUMS" "$release.sums"
  for suffix in linux-amd64 worker-debian13-amd64.sh worker.manifest; do
    file=rexec-$release-$suffix
    fetch "$base/$file" "$file"
    awk -v file="$file" '$2 == file { print }' "$release.sums" | sha256sum --check -
  done
done
echo "03dfa762d5973273fbcd8592ecad1547d7a6790525567b5b52710ea22b3a4001  rexec-$previous-linux-amd64" | sha256sum -c -
echo "0852ed9f1ca45c2ea2248440cecee7dcb290b83063e3ac7329e109fd9b52fa93  rexec-$tag-linux-amd64" | sha256sum -c -
fetch "$base/NOTICES.txt" NOTICES.txt
awk '$2 == "NOTICES.txt" { print }' "$tag.sums" | sha256sum --check -
installer=rexec-$tag-worker-debian13-amd64.sh
manifest=rexec-$tag-worker.manifest
git -C source show "$tag:scripts/install-worker.sh" | cmp - "$installer"
bash "$installer" --manifest | cmp - "$manifest"
# A client-only upgrade is valid for this pair because the worker assets match.
cmp "rexec-$previous-worker-debian13-amd64.sh" "$installer"
cmp "rexec-$previous-worker.manifest" "$manifest"

build=20261217-2695
image=debian-13-genericcloud-amd64-$build.qcow2
fetch "https://cloud.debian.org/images/cloud/trixie/$build/$image" "$image"
echo "95353a3ba8480eb3560ccbb6cff82738d9d0fb066cc30fff9ce8d6978468f8cb82d5b935b8f150d3f481f33dba62be6b2236e7a79111e33569762269867a2e42  $image" | sha512sum --check -
qemu-img resize "$image" 25G
for key in host bootstrapper builder; do
  ssh-keygen -q -t ed25519 -N '' -f ".ssh/$key"
  chmod 600 ".ssh/$key"
  [[ $(stat -c %a ".ssh/$key") == 600 ]]
done
cat > user-data <<EOF
#cloud-config
ssh_keys:
  ed25519_private: |
$(sed 's/^/    /' .ssh/host)
  ed25519_public: $(cat .ssh/host.pub)
users:
  - name: bootstrapper
    shell: /bin/bash
    sudo: ALL=(ALL) NOPASSWD:ALL
    ssh_authorized_keys:
      - $(cat .ssh/bootstrapper.pub)
  - name: builder
    shell: /bin/bash
    ssh_authorized_keys:
      - $(cat .ssh/builder.pub)
EOF
cloud-localds seed.img user-data
echo "[127.0.0.1]:2222 $(cat .ssh/host.pub)" > .ssh/known_hosts
cat > .ssh/config <<'EOF'
Host install-box
  User bootstrapper
  IdentityFile ~/.ssh/bootstrapper
Host rexec build-box
  User builder
  IdentityFile ~/.ssh/builder
Host *
  HostName 127.0.0.1
  Port 2222
  HostKeyAlgorithms ssh-ed25519
  StrictHostKeyChecking yes
  IdentitiesOnly yes
  BatchMode yes
  ConnectTimeout 5
EOF
qemu-system-x86_64 -accel kvm -accel tcg -m 2048 -smp 2 -display none \
  -drive "file=$image,format=qcow2,if=virtio" -drive file=seed.img,format=raw,if=virtio \
  -nic user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:2222-:22 -serial file:console.log &
guest=$!
trap 'kill "$guest" 2>/dev/null || true; wait "$guest" || true' EXIT
for attempt in {1..90}; do
  kill -0 "$guest"
  if ssh install-box true 2>boot-error; then break; fi
  if (( attempt == 90 )) || grep -Eq "bad permissions|Permission denied|Host key verification failed" boot-error; then
    cat boot-error >&2
    exit 1
  fi
  sleep 3
done
ssh install-box 'sudo cloud-init status --wait && cat /etc/debian_version && uname -m'
ssh build-box 'test "$(id -un)" = builder && command -v sudo && ! sudo -n true'
scp "$installer" "$manifest" "$tag.sums" install-box:
# Only these locally selected, fixed release filenames belong in the remote argv.
# shellcheck disable=SC2029
ssh install-box "sudo bash -se -- $installer $manifest $tag.sums" <<'ADMIN'
set -uo pipefail
install -d -m 700 /root/verified
cp "$@" /root/verified/
cd /root/verified
for file in "$1" "$2"; do
  awk -v file="$file" '$2 == file { print }' "$3" | sha256sum --check -
done
bash "$1" --plan builder
bash "$1" --apply builder
baseline() { stat -c '%i:%u:%g:%a:%y' /opt/rexec/worker/manifest /usr/local/bin/mise /srv/rexec/locks/cold-install.lock; }
before=$(baseline)
bash "$1" --apply builder
bash "$1" --check builder
bash "$1" --plan builder | grep -F 'No changes planned.'
cmp "$2" /opt/rexec/worker/manifest
[[ $(baseline) == "$before" ]]
ADMIN
ssh build-box 'test ! -w /opt/rexec/worker/manifest && test ! -w /usr/local/bin/mise && command -v mise && mise --version'
bash ./adoption-client.sh "$previous" "$tag"
