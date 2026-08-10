# Deployed State

## Current environments

- `laptop`: `rexec` installed via clone+symlink — `~/.local/bin/rexec` → this repo's `bin/rexec`.
- Release channel: self-hosted release workflow (`.github/workflows/release.yml`), through tag `v0.1.2`.
- Release artifacts: `linux-amd64`/`darwin-arm64` binaries plus `SHA256SUMS`, verified through `v0.1.2`.
- Live-target hosts: `worker` (Fedora) for E2E verification, and an authorized Debian 13 target (40 CPUs) via the `rexec` ssh alias for AC-32 Debian parity.
