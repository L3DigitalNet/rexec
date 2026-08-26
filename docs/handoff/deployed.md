# Deployed State

## Current environments

- `laptop`: `rexec` v0.3.0 via clone+symlink — `~/.local/bin/rexec` → this repo's `bin/rexec`, installed 2026-08-13.
- Installed sha256: 8705ce67a234d8f7f39c533db6ec8a1facd51d548ff93a872254696a1acaec98.
- `bin/rexec` is byte-identical to the verified GitHub release asset `rexec-v0.3.0-linux-amd64`; `rexec --version` reports v0.3.0.
- 2026-08-26: `make build` rebuilt `bin/rexec` past the tag; `~/.local/bin/rexec` now reports `v0.3.0-44-grev-356`.
- That build carries the 34 fleet-review fixes/features landed above `rev-285` through `rev-356`; no new tag or release was cut.
- 2026-08-26 (phase 3): `make build` rebuilt again; `~/.local/bin/rexec` now reports `v0.3.0-57-grev-216`.
- That build additionally carries the #9/#10/#11 mirror-exclude fix (bug 009), landed above `rev-323` through `rev-216`.
- No new tag or release was cut for this build either; gates were confirmed green remotely at `rev-023` and later.
- Incident: declaring `[routing]` in this repo's `.rexec.toml` made the previously installed binary reject the config.
  - The old binary rejected the new keys as unknown schema-1 fields; every rexec gate failed at configuration.
  - Fixed by `make build`; see `conventions.md` for the resulting rebuild-before-gate rule.
- Rollback: prior v0.2.0 binary preserved at `bin/rexec-v0.2.0.rollback` (sha256 54cc18995df1534467384948eeab05d70f44deffc70eba484b99b5ed7e4f14cf, matches EV-002).
- Restoring v0.2.0 is a single copy of `bin/rexec-v0.2.0.rollback` over `bin/rexec`.
- Post-install live smoke: `rexec doctor` from this repo against worker reports `ready`.
- The v0.3.0 conditional git-metadata doctor line correctly reports absence (opt-in not enabled here).
- Fleet: intentionally unchanged — all 28 adopting repos carry committed schema-1 `.rexec.toml` files reproducing their effective v0.1.3 values (deltas in EV-002).
- Fleet (cont.): schema 1 is unchanged and `[sync] git_context` is optional, so existing configs remain valid; repos opt in individually.
- The user-level `~/.config/rexec/config.toml` remains present but inactive.
- Worker: worker (unprivileged Debian 13 on reference host) runs the v0.2 baseline additively atop the v0.1.3 toolchain; intentionally unchanged.
- Worker (cont.): the existing baseline already supports git context (live-proven this session; worker git 2.47.3).
- Baseline contents: pinned mise 2026.8.3, `store-v1` roots, manifest at `/opt/rexec/worker/manifest`; owning runbook in operations `.../rexec/`.
- Worker addition 2026-08-15: `/mnt/pytesttmp` tmpfs (16g, 4M inodes, systemd `mnt-pytesttmp.mount`, boot-enabled).
  - Mirrors the workstation's verification-gate tmpfs; owned by operations `provision-toolchain.sh` § 8.
  - Outside the rexec worker contract — the manifest and `worker-baseline.sh` are unchanged.
- Worker addition 2026-08-15: SSH umask pinned to 0022 (`pam_umask.so umask=0022 nousergroups` in `/etc/pam.d/sshd`).
  - Owned by operations `provision-toolchain.sh` § 7; also outside the rexec worker contract.
  - Ensures files created by remoted commands carry workstation-identical modes.
  - Debian's UPG relaxation to 0002 had broken mode-asserting suites (664 vs 644).
- Release channel: self-hosted release workflow (`.github/workflows/release.yml`), through tag `v0.3.0` (run 31726939222).
- Rollback: prior v0.1.3 binary bytes and release sums captured; prior fleet configs Git-recoverable.
- Worker rollback is the manifest-removal switch, proven live (EV-001).
- Historical Fedora verification remains recorded against `worker`; it is no longer the built-in or scaffolded host.
