# Deployed State

## Current environments

- `laptop`: `rexec` installed via clone+symlink — `~/.local/bin/rexec` → this repo's `bin/rexec`.
- Release channel: self-hosted release workflow (`.github/workflows/release.yml`), tags `v0.1.0` and `v0.1.1`.
- Release artifacts: `linux-amd64`/`darwin-arm64` binaries plus `SHA256SUMS`, verified against the tags above.
- Live-target host: `worker` (Fedora), used for E2E verification; no Debian-family live target is named yet (blocks the rest of AC-32).
