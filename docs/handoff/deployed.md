# Deployed State

## Current environments

- `laptop`: `rexec` installed via clone+symlink — `~/.local/bin/rexec` → this repo's `bin/rexec`.
- Release channel: self-hosted release workflow (`.github/workflows/release.yml`), through tag `v0.1.3`.
- Release artifacts: `linux-amd64`/`darwin-arm64` binaries plus `SHA256SUMS`, verified through `v0.1.3`.
- Current default and live E2E target: `rexec`, an authorized Debian 13 worker with 40 logical CPUs.
- Historical Fedora verification remains recorded against `worker`; it is no longer the built-in or scaffolded host.
