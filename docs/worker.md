# Prepare a Debian 13 worker

Use this guide to set up one dedicated x86-64 Debian 13 machine for trusted projects. A physical machine, VM or container can provide the same Linux environment. You need an administrator on the worker for installation and an existing non-root account for SSH. rexec runs ordinary commands as that account. It installs no service.

The [installer](../scripts/install-worker.sh) prepares the worker once. Later, `rexec setup` handles dependencies declared by each project. The v0.12.0 client still uses the v2 worker contract and mise 2026.8.3. If your existing worker already passes `rexec doctor` with v0.10.3 or v0.11.0, keep it as it is.

## Before you start

- Give the worker a dedicated account with a home directory and Bash or sh as its login shell. This guide calls it `builder`. The installer leaves accounts, SSH configuration, keys, firewall rules and sudo privileges alone.
- Allow outbound HTTPS to GitHub and access to Debian package mirrors. Individual projects may need other registries and build dependencies.
- Provide disk-backed storage under `/srv` that permits execution. The installer checks for at least 5 GiB free on each filesystem holding the tool store or scratch directory. If both share a filesystem, 5 GiB total meets the minimum. Allow room for growth. The client warns when free space falls below 20 GiB.
- Keep untrusted code off the worker. Anyone who can execute a project there can access the same account's files and other projects. Read the [security policy](../SECURITY.md) before transferring files.

On the client, choose an SSH alias and substitute your own hostname in `~/.ssh/config`.

```sshconfig
Host rexec
    HostName worker.example.org
    User builder
```

Verify the server's host key through a trusted channel before accepting it. Confirm that `ssh -o BatchMode=yes rexec true` succeeds without a prompt. The server must allow at least three sessions per SSH connection.

## Install as the worker administrator

Use an unprivileged account to download and verify the files. For installation, use a root shell in an administrator-only directory on the worker. Root access is required to install Debian packages and protect the manifest and mise executable from changes by the SSH account. Keep the installer and its directory outside that account's control.

Download the installer, manifest and `SHA256SUMS` from the [v0.12.0 release](https://github.com/L3DigitalNet/rexec/releases/tag/v0.12.0) into a new directory. With Bash, run this block there. It checks each file separately and stops on a missing or incorrect checksum.

```bash
(
  set -eo pipefail
  for file in rexec-v0.12.0-worker-debian13-amd64.sh rexec-v0.12.0-worker.manifest; do
    awk -v file="$file" '$2 == file { print }' SHA256SUMS | sha256sum --check -
  done
)
```

Checksums detect incomplete or changed downloads. To check the installer against the signed source, download the [maintainer's public key](https://github.com/chrisdpurcell.gpg) as `maintainer.gpg`. Inspect it with `gpg --show-keys --fingerprint maintainer.gpg` and confirm the primary fingerprint `98E008497E54C9582061DA699375AFEFA6F841B0` through a trusted channel. Then run the following commands in the download directory as an unprivileged user with Git and GnuPG.

```bash
(
  set -eo pipefail
  export GNUPGHOME
  GNUPGHOME=$(mktemp -d)
  gpg --import maintainer.gpg
  git clone --no-checkout --depth 1 --branch v0.12.0 https://github.com/L3DigitalNet/rexec.git rexec-source
  git -C rexec-source verify-tag v0.12.0
  git -C rexec-source show v0.12.0:scripts/install-worker.sh | cmp - rexec-v0.12.0-worker-debian13-amd64.sh
  bash rexec-v0.12.0-worker-debian13-amd64.sh --manifest | cmp - rexec-v0.12.0-worker.manifest
)
```

Check that the good signature is from the expected key. Transfer the checked copies to the administrator’s directory over a trusted connection. Repeat the checksum check there before running the installer.

Inspect the script first. Replace `builder` with your SSH account and review the proposed changes before applying them.

```bash
installer=./rexec-v0.12.0-worker-debian13-amd64.sh
bash "$installer" --plan builder
```

The plan lists missing packages and files. It does not refresh package indexes or simulate apt's dependency resolution. If the paths and packages fit your machine, run the installation and check the result.

```bash
bash "$installer" --apply builder
bash "$installer" --check builder
bash "$installer" --plan builder
```

Expect `Worker baseline ready for builder` and then `No changes planned.` on the last pass. A second apply preserves the existing files and skips apt and the download when nothing is missing. The check verifies the local account's access and tries the installation lock. An active install can make that check fail. Verify the actual SSH environment next.

## Verify from your client

Install the [client](../README.md#quick-start) and have Git, OpenSSH and rsync on your PATH. Use a new directory so your first transfer contains only test data. The explicit empty package list keeps this example independent of sudo.

```bash
(
  set -e
  sample=$(mktemp -d)
  cd "$sample"
  git init -q
  rexec config init
  echo private-test-marker > .env
  echo sample > input.txt
  rexec preview
  ssh -o BatchMode=yes rexec 'command -v mise && mise --version'
  rexec setup --check
  rexec doctor
  rexec --pull output.txt -- sh -ec 'test ! -e .env && cp input.txt output.txt'
  cmp input.txt output.txt
  echo "Verified remote execution and retrieval. Sample directory: $sample"
)
```

The remote command must see the input and no `.env`. A successful `cmp` confirms the retrieved bytes match. To remove just this test workspace, change to the printed sample directory and run `rexec clean --all`. The local sample remains.

For real projects, review the destination, [exclusions](usage.md#synchronization-and-workspace-layout) and package requests. Git-ignored files can transfer. Omitting `packages` selects the client's broad default list. If the account lacks sudo, have the administrator install the necessary packages and declare the exact list, or use `packages = []` to manage them entirely outside rexec.

## Manual installation and configuration management

Use these same inputs if you manage the worker yourself. The [worker specification](specs/rexec-worker-lxc.md) describes the reference LXC deployment. Your operator owns machine provisioning, access, upgrades and recovery. Keep the release tag, verified installer, manifest and local overrides in your deployment records. Proxmox and Tailscale are optional.

1. On a clean Debian 13 amd64 host, install `ca-certificates coreutils curl diffutils findutils git grep gzip libc-bin mawk openssh-client procps rsync sed tar util-linux` with apt. Keep the existing SSH server.
2. Fetch the [uncompressed linux-x64 mise 2026.8.3 binary](https://github.com/jdx/mise/releases/download/v2026.8.3/mise-v2026.8.3-linux-x64). Verify SHA-256 `66585ac496c10bf6fbf13272e3e550c1813aed0e1cb780b9bb73c1751de49289` against the [upstream checksums](https://github.com/jdx/mise/releases/download/v2026.8.3/SHASUMS256.txt). Install it at `/usr/local/bin/mise` as root with mode `0755`. Check that the SSH account resolves this version.
3. Create the directories and lock below. Use real directories with no symlink components. Keep the administrator-owned parents traversable and prevent group or other writes. Confirm the account can write to each private directory and take the lock with `flock`.
4. Install the verified static manifest last. Stage it as root in `/opt/rexec/worker`, set mode `0644` and rename it to `manifest` on the same filesystem. The client adds CPU, platform, space and version observations when it connects. A full probe transcript will fail validation as a manifest.
5. Run the installer with `--check` for the standard layout and repeat the client verification above. The listed backends describe the client's installation mechanisms. Projects still need to declare the tools and runtimes they use.

| Path | Owner | Mode |
| --- | --- | --- |
| `/opt/rexec`, `/opt/rexec/worker`, `/srv/rexec`, `/srv/rexec/store-v2`, `/srv/rexec/locks` | root | `0755` |
| `/srv/rexec/workspaces`, `/srv/rexec/cache`, `/srv/rexec/s` | SSH account and its primary group | `0700` |
| `/srv/rexec/store-v2/tools`, `/srv/rexec/store-v2/receipts`, `/srv/rexec/store-v2/tmp` | SSH account and its primary group | `0700` |
| `/srv/rexec/locks/cold-install.lock` | SSH account and its primary group | `0600` |

## Troubleshooting and recovery

| Symptom | Next step |
| --- | --- |
| Conflicting mise or manifest | Compare with the verified files. Check for a different worker generation before changing anything. The installer refuses to replace either file. |
| `mise_version mismatch` | Run `ssh rexec 'command -v mise && mise --version'`. Check the noninteractive PATH and restore the mise release matched to the client before retrying. |
| Permission, link or storage error | Inspect each parent with `namei -l`. Check mounts with `findmnt -T /srv` and available space with `df -h /srv`. Avoid recursive ownership changes. |
| Worker cannot read its manifest | Verify the SSH account can read `/opt/rexec/worker/manifest`. Run the installer check as administrator to inspect baseline drift. |
| Worker cannot find a command | Run `ssh rexec 'command -v mise && mise --version'` for mise or substitute the missing command in `command -v`. Check the noninteractive PATH. |
| Invalid scratch root | Check the manifest's `root_scratch` entry. Restore the expected directory and ownership before retrying. The installer rejects symlinks. |
| `cannot lock the scratch root` | Check that the SSH account owns `/srv/rexec/s` with mode `0700` and can traverse its parents. Run the installer with `--check`. This setup failure can return 70 after the wrapper starts. The status alone cannot tell you whether a command ran. |
| `ssh exited 255` in the layout phase while `rexec doctor` succeeds | Check the effective `MaxSessions` for the worker account, including any SSH server `Match` rules. Allow at least three sessions per connection and retry the sample. |
| Tool installation reports insufficient space | Check `df -h /srv/rexec/store-v2/tools`. Free at least 5 GiB before retrying a cold install. Review `rexec reclaim --dry-run` before removing workspaces. |
| Local checks pass but SSH fails | Compare `ssh -G rexec` with your intended destination. Check the noninteractive PATH, host key, SSH session limit and any account-specific mise installation. |
| Download or package installation failed | Check network access and package sources. Inspect partial changes, rerun the plan and apply again. Packages already installed remain installed. |

### Upgrade and rollback

Drain commands and scheduled cleanup first. Save the previous client, mise binary, manifest, permissions and any worker-only artifacts. Keep the old store available until the new pair passes the client test. For a different pin or schema, stage a separate worker, test it, then switch the SSH alias and client together. To roll back, restore both and rerun the test.

To retire the worker, stop new connections, drain active jobs and revoke the dedicated account's access. Move the manifest out of service. After saving any needed outputs, remove only the dedicated roots in the table and the mise binary if this installation owns it. Leave shared packages and other users' tools in place.
