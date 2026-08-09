# Deployed State

## Current environments

- `laptop`: `rexec` installed via clone+symlink — `~/.local/bin/rexec` → this repo's `bin/rexec`.
- Release channel: self-hosted release workflow (`.github/workflows/release.yml`), tags `v0.1.0` and `v0.1.1`.
- Release artifacts: `linux-amd64`/`darwin-arm64` binaries plus `SHA256SUMS`, verified against the tags above.
- Live-target host: `worker` (Fedora), used for E2E verification; a dedicated Debian 13 target (40 CPUs) also now exists (`rexec doctor` full-green, one remote smoke command with 40 CPUs detected), but the AC-32 Debian-host install half has not yet been formally re-run against it.
