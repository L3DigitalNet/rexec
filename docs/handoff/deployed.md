# Deployed State

Historical deployment records use anonymized identifiers, paths, and project names. The [revision index](../historical-revisions.tsv) maps `rev-NNN` labels to the corresponding public commits. Signature references describe the original releases. The public `v0.10.2` tag records the initial source snapshot. These records describe one installation at publication. See the [project status](../STATUS.md) for public releases.

## Reference installation at publication

Rollback paths below refer to the original installation. The local rollback copies remain in the private archive checkout. A public clone contains no rollback binaries.

- `laptop`: published `rexec` v0.10.1, installed 2026-12-13 from the Linux release asset (GitHub #27 fix, Go 1.27.5 refresh).
  - `bin/rexec` SHA-256 is `3b20d6a43c8a86c35cf46f002c7c90bc65e2ea4726934d296c6e2c1d5859ad52`; tag `v0.10.1` at `rev-310`; Release run `49126757144`.
  - The PATH symlink remains `/home/dev/.local/bin/rexec` -> `/home/dev/projects/rexec/bin/rexec`; `rexec --version` reports `rexec v0.10.1` and `rexec doctor` is ready.
  - Rollback unit `bin/rexec-v0.10.1-rollback/` holds v0.10.0 (`44cc3625…`) with a README restore procedure; not executed.
- reference host: `/usr/local/bin/rexec` runs v0.10.1 (same SHA-256), installed 2026-12-13 per OPS-004.
  - Its rollback is `/root/rexec-rollback/rexec-v0.10.0` (`44cc3625…`); `rexec reclaim --older-than 7d --dry-run` from the stub exited 0 with nothing to remove.
- v0.10.1 is client-only and worker is unchanged; a SIGKILLed cold install freed the lock in 1.18 s (`docs/evidence/rexec-v0.10.1/release-acceptance.md`).
- Superseded 2026-12-13: laptop and the build host ran v0.10.0 (`44cc3625…`), installed 2026-12-04 (GitHub #25, #26; tag `v0.10.0` at `rev-177`, run `47322365109`).
- Superseded 2026-12-04: laptop ran `v0.9.0-67-grev-110` (`740c5376…`), and before it `v0.9.0-63-grev-339` (`38b810a9…`), which the build host also ran.
- The worker on the reference host retains the v2 worker contract deployed with v0.7.0: `worker-baseline-v2`, `store-v2`, and compact scratch at `/srv/rexec/s`.
  - Worker memory caps were recorded deployed with v0.8.0; the external task was closed.

## Historical deployments

- `laptop`: `rexec` v0.9.0, installed 2026-09-26 from the published Linux asset before source deployment.
  - Its `bin/rexec` matched SHA-256 `f4bf8ae8b1debfc78edf910b84ca0d20625309a826dca5ced6c1278084e8ae60`.
  - Signed tag `v0.9.0` targets `rev-390`; self-hosted Release workflow `36242972747` passed; Linux and Darwin artifacts passed `SHA256SUMS`.
  - Darwin SHA-256 is `ebb727d5277d10a927f78f838b7aea3f891600fdb2d6de80fe486a28e83439ab`; it is build-only. Version, `rexec doctor`, quiet and `-v` command/`--pull` passed.
  - v0.9.0 ships #24 sampled aggregate sync progress and verbose stderr phase notices; no worker, store, or configuration delta applied.
  - Rollback unit `bin/rexec-v0.9.0-rollback/` preserves verified v0.8.0 bytes; restore was not exercised.
- `laptop`: `rexec` v0.8.0, installed 2026-09-25 from the published Linux asset; `bin/rexec` matches SHA-256 `853aebc1517a1b6670174464eaee5505277e55d5ff2d009b305bedb419eb2631`.
  - Signed tag `v0.8.0` points to `rev-309`; self-hosted Release workflow `36206565413` passed.
  - Linux and Darwin artifacts passed checksum verification; Darwin is build-only.
  - Installed version and `rexec doctor` pass. Released `clean --all --json`, named `reclaim`, and web setup checks pass.
  - Git-tool cold/warm/corruption repair passed; the web consumer passed 179 unit tests, 309 browser checks, and its production dependency audit.
  - The external helper change passed CI and was merged.
  - Installed helper SHA-256: Claude `6c7452627f0c06044c8fa0d5704889b4df7a43b02b71e57d28c2d234a006d6dd`; Codex `f9ba9e211bd5da883e0d45545a3cd36ced508c19d1b889b0d6b43612ed88eed0`.
- `laptop`: `rexec` v0.7.1, installed 2026-09-02; identity/packaging patch only, no behavior change.
  - It fixes the module path/tag mismatch that made v0.7.0 unresolvable; the signed tag, release, asset verification, install, and doctor checks passed.
  - The v0.7.1 rollback preserves verified v0.7.0 bytes; worker and store are unchanged. Full detail: `docs/evidence/rexec-v0.7.1/release-acceptance.md`.
- `laptop`: the 2026-09-02 dangling `~/.local/bin/rexec` symlink was repointed to `/home/dev/projects/rexec`; `rexec v0.7.0` worked again.
- worker storage remediated 2026-09-02: 14.8 GiB -> 64.7 GiB free, workspace usage 55.2 GiB -> 6.3 GiB, `rexec doctor` clears both prior capacity advisories.
  - Removed the abandoned pre-v0.2 roots `~/.local/state/rexec` (1.6 GiB, 22 workspaces, 125558 files) and `~/.cache/rexec` (64 MiB).
  - `/srv/rexec/store-v1` (987 MiB) deliberately kept per the tested operations baseline contract.
  - Removed 199 of 251 orphaned workspaces, each positively attributed by reproducing its identity hash from a leg-worktree path.
  - 49 unattributable orphans retained; 2 in-use workspaces correctly skipped; 0 lock conflicts; 0 owner mismatches.
  - Root cause and reclaim limitation recorded in `docs/handoff/bugs/014-orphaned-worktree-workspaces-outran-reclaim.md`.
- `laptop`: `rexec` v0.7.0, installed 2026-09-02; `bin/rexec` is the published linux-amd64 asset, sha256 `da5185aeb27273aee4061fd5de29004bd6f552942145c6f8737bf7b99707786d`.
- `~/.local/bin/rexec` symlink target is unchanged; `rexec --version` reports v0.7.0 and published `SHA256SUMS` verification passed.
- Signed tag v0.7.0 object `04253b16` targets `rev-002`; self-hosted Release run 33590754032 succeeded.
  - The initial asset-less run 33590119263 exposed shared `/tmp/rexec-s` test state; rev-101 isolated the fixtures before the successful release.
- Release also published `rexec-v0.7.0-darwin-arm64`, sha256 `113b228c2035f555e60302de3f78f4816c24f14a6b3936e9385f564aa8a0e0c9`.
- The worker now runs the v2 manifest, store/layout, and `/srv/rexec/s` compact scratch root; `rexec doctor` is ready.
- Live acceptance passed for #18's contained dotnet 10.0.111 contribution and escaped warm-link repair.
- Live acceptance passed for #19's absent-parent preserve, deletion, negative validation, clean, and reclaim outcomes.
- Live acceptance passed for #20's unmodified example-app check: 530 tests in 58.43 s, 92% coverage, and no known vulnerabilities.
- Scratch acceptance proved a 32-byte `TMPDIR`, 107-byte socket path, leaf cleanup, ZFS placement, and owner-mismatch refusal.
- Paired v0.6.0/v1 rollback and v0.7.0/v2 roll-forward both passed; verified rollback bytes are in `bin/rexec-v0.7.0-rollback`.

## Prior release history

- `laptop`: `rexec` v0.6.0, installed 2026-09-01; `bin/rexec` is the published linux-amd64 asset, sha256 `b77bfc9fa4c5aff560f39d5ff5ba08198b59046626bf3f59c9281543cefcdaa3`.
- `~/.local/bin/rexec` symlink target unchanged; `rexec --version` reports v0.6.0; the published `SHA256SUMS` passed (`sha256sum -c`, both OK).
- Tag v0.6.0 = `rev-019`, PGP-signed; release run 33466917559 (self-hosted, success).
  - A first run (33466534583) failed on an unsound test inode oracle on the runner's ext4 — fixed by the tag commit itself, no product defect.
- Release also published `rexec-v0.6.0-darwin-arm64` (sha `e71117c459c80705d2832a6dd1bacd21b050aff53462b073743e6bc139566290`), build-only per NFR-005.
- Ships GitHub #16 (FR-029 Git-context dedup: hardlinked per-repository context reference) and #17 (FR-031 worker-visible exclusion protocol).
  - Plus the four-round review fix wave: guarded retained shell opens, per-pass/per-action containment re-proof, per-pass exit-24 policy, symlink refusal.
  - Also mode-drift repair isolation.
- Live acceptance against the release-candidate bytes (same production code as the tag).
  - PV-T15-001 1h14m span kept twice mid-span and removed once ended; PV-T15-002 dead-holder custody holds.
  - Dedup re-measured 0.59/0.39 with a 355-file link-count-3 proof (`docs/evidence/rexec-v0.6.0/`).
- `rexec doctor` ready from this repo and example-wiki post-install.
  - Live production smoke: the v0.6.0 client reclaimed the leftover `git-context-04aa465784ca` reference under a one-entry listing with the FR-031 guard annotation.
- Worker unchanged by this release (no manifest or baseline delta; the exclusion object and context references are ordinary workspace-root entries); 107 workspaces remain.
- Rollback: `bin/rexec-v0.5.0.rollback` (sha `599115d31a32421e4e5fa8e5dee6d164a6c7eca142aa1598d0926f78378948af`) proven live post-release.
  - Installed over `bin/rexec`, doctor ready, v0.6.0 restored.
  - The full §12.3 two-step (binary restore + `rexec clean --all` per git_context repository, inode identity) is proven in `released-client-interop.md` T10.10.
- The laptop ran v0.5.0 from the linux-amd64 asset installed 2026-08-27, SHA-256 `599115d31a32421e4e5fa8e5dee6d164a6c7eca142aa1598d0926f78378948af`.
- Tag v0.5.0 = `rev-050`, PGP-signed; release run 33130941824 (self-hosted, success).
- Release also published `rexec-v0.5.0-darwin-arm64` (sha `4dcb9f59c915f0e3250d51aacb1d91bdb2fbc89cf96ced68d2c01e6341cba2d6`), build-only per NFR-005.
- Ships GitHub #12–#15: `doctor` volume-fill warning and tailnet reachability attribution, relocated invocation scratch, `rexec reclaim`, and confirmed `clean --all` removal.
  - Scratch now lives on the leased workspace volume under a `flock`-held last-used lease rather than the container's memory-backed `/tmp`.
- `rexec doctor` ready from this repo and from sample-config, example-wiki, operations, and example-cli checkouts (measured 2026-08-28 ~01:03 UTC / 2026-08-27 21:03 EDT).
- Fleet: `rexec config show` loaded 30 of 30 adopting repositories under `~/projects` with no nonzero exits.
  - Configs intentionally unchanged (binary-before-config rollout order per spec §3.2/§18.3); config simplification remains a TODO.
- Live smoke: `TMPDIR` was `/srv/rexec/workspaces/remote-execution-a5fee37d57d8/scratch/rexec-20260828T010338…-1`, on `pool/data/worker` (ZFS).
  - `rexec reclaim --older-than 365d --dry-run` exited `0`: no workspace on the worker has been idle that long.
- Worker unchanged by this release.
- Rollback assets retained: v0.4.1 (`b130c120…`), v0.4.0, v0.3.0, v0.2.0; restoring is one copy over `bin/rexec`.
- Evidence: `docs/evidence/rexec-v0.5.0/release-acceptance.md`.
- 2026-08-26: `make build` rebuilt `bin/rexec` past the tag; `~/.local/bin/rexec` now reports `v0.3.0-44-grev-356`.
- That build carries the 34 fleet-review fixes/features landed above `rev-285` through `rev-356`; no new tag or release was cut.
- 2026-08-26 (phase 3): `make build` rebuilt again; `~/.local/bin/rexec` now reports `v0.3.0-57-grev-216`.
- That build additionally carries the #9/#10/#11 mirror-exclude fix (bug 009), landed above `rev-323` through `rev-216`.
- No new tag or release was cut for this build either; gates were confirmed green remotely at `rev-023` and later.
- Incident: declaring `[routing]` in this repo's `.rexec.toml` made the previously installed binary reject the config.
  - The old binary rejected the new keys as unknown schema-1 fields; every rexec gate failed at configuration.
  - Fixed by `make build`; see `conventions.md` for the resulting rebuild-before-gate rule.
- History: prior v0.2.0 binary preserved at `bin/rexec-v0.2.0.rollback` (sha256 54cc18995df1534467384948eeab05d70f44deffc70eba484b99b5ed7e4f14cf, matches EV-002).
- Post-install live smoke: `rexec doctor` from this repo against worker reports `ready`.
- The v0.3.0 conditional git-metadata doctor line correctly reports absence (opt-in not enabled here).
- Fleet: intentionally unchanged — all 28 adopting repos carry committed schema-1 `.rexec.toml` files reproducing their effective v0.1.3 values (deltas in EV-002).
- Fleet (cont.): schema 1 is unchanged and `[sync] git_context` is optional, so existing configs remain valid; repos opt in individually.
- The user-level `~/.config/rexec/config.toml` remains present but inactive.
- FR-031 exclusion object: no worker-baseline change — an ordinary workspace-root file the existing manifest already permits.
  - Wrapper creates it once, holds it shared for the sync/execute/`--pull` span; `reclaim`/`clean --all` take it exclusively, `clean --cache` withholds it.
  - Race closure is conditional per workspace: closed once every touching client implements FR-031, still FR-030-exposed while a pre-v0.6.0 client shares it.
  - A restored pre-v0.6.0 client never opens it; rollback (§12.3) gains no step, and a leftover object is inert.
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
- Worker addition 2026-08-27: `/tmp` is capped at 16 GiB; `tmpfiles` cleans abandoned `/tmp/rexec-*` contents after 1 day.
- Self-hosted release runs included v0.3.0 (31726939222), v0.4.0 (33002673900), v0.4.1 (33109931960), v0.5.0 (33130941824) and v0.6.0 (33466917559).
- Rollback: prior v0.1.3 binary bytes and release sums captured; prior fleet configs Git-recoverable.
- Worker rollback is the manifest-removal switch, proven live (EV-001).
- Historical Fedora verification remains recorded against `worker`; it is no longer the built-in or scaffolded host.
