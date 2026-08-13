# Deployed State

## Current environments

- `laptop`: `rexec` v0.2.0 via clone+symlink — `~/.local/bin/rexec` → this repo's `bin/rexec`, built at the 2026-08-10 cutover (sha256 in EV-002).
- Fleet: all 28 adopting repos carry committed schema-1 `.rexec.toml` files reproducing their effective v0.1.3 values (deltas in EV-002).
- The user-level `~/.config/rexec/config.toml` remains present but inactive.
- Worker: worker (unprivileged Debian 13 on reference host) runs the v0.2 baseline additively atop the v0.1.3 toolchain.
- Baseline contents: pinned mise 2026.8.3, `store-v1` roots, manifest at `/opt/rexec/worker/manifest`; owning runbook in operations `.../rexec/`.
- Release channel: self-hosted release workflow (`.github/workflows/release.yml`), through tag `v0.3.0` (run 31726939222).
- `v0.3.0` is published (GitHub release, SHA256SUMS verified) but not yet installed anywhere; `laptop`, the fleet, and worker are unchanged.
- Rollback: prior v0.1.3 binary bytes and release sums captured; prior fleet configs Git-recoverable.
- Worker rollback is the manifest-removal switch, proven live (EV-001).
- Historical Fedora verification remains recorded against `worker`; it is no longer the built-in or scaffolded host.
