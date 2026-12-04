# rexec v0.10.0 release acceptance

v0.10.0 ships the GitHub #25 transport correction: run and `sync` open one SSH multiplexing master per invocation, and `--pull` resolves and transfers its direct paths in one batch. It also carries the GitHub #26 core `rust` convergence fix and the Go 1.27.4 refresh. The worker contract, configuration schema, exit statuses, and reason tokens are unchanged.

## Release provenance

- Signed tag `v0.10.0` targets `rev-177`. Local signature verification passed (`GOODSIG`) before the tag was pushed.
- The release uses the repository's self-hosted workflow, including the complete `make go-check` gate and the Linux amd64 and Darwin arm64 builds.
- Before tagging, source acceptance ran the #25 plan's final verification at `rev-197`:
  - `make go-check`, the race run, and the full loopback suite (30 of 30 real-OpenSSH matrix cases);
  - the release build for both platforms, the spec checks, and the Markdown checks.
- The candidate's live acceptance on the reference worker is recorded in [the receipts](../issue-25-transport/receipts.md) and [the live cases](../issue-25-transport/live-acceptance.md).
- The commits after `rev-197` are a test-only flake fix, which passed the Go workflow at `rev-287`, and documentation.

## Deployment verification

- [Release workflow 47322365109](https://github.com/L3DigitalNet/rexec/actions/runs/47322365109) completed successfully: the Go gate, both platform builds, and publication.
- [The published release](https://github.com/L3DigitalNet/rexec/releases/tag/v0.10.0) contains both binaries and `SHA256SUMS`. A fresh download passed `sha256sum -c` for both assets.

| Asset | Bytes | SHA-256 |
| --- | --- | --- |
| Linux amd64 | 5,316,768 | `44cc3625389d68cb3c49701bc737ab76203c5e3f444e9d48445dcd5caf54ad9b` |
| Darwin arm64 | 4,941,618 | `d0ee3adf19fa65ce127999b93d004cb16a9dfbcb56a74bf5988684c7f116dd9` |

On 2026-12-04 the Linux asset was installed over `/home/dev/projects/rexec/bin/rexec` on `laptop` with `install -m 0755`. The `/home/dev/.local/bin/rexec` symlink still resolves there, the installed digest matches the published Linux digest, and `rexec --version` reports `rexec v0.10.0`. The installed client was then checked:

- `rexec doctor` exited zero and reported `ready`.
- A command in a scratch repository pulled `out/a.txt` and `out/b.txt` through the batched retrieval and exited zero.
  - Both files held the expected bytes.
  - The history record reports version `v0.10.0`, a 6.7 s total, and a 1.4 s pull.
- `rexec clean --all --json` then reported the scratch workspace `removed`.
- No `rexec-mux-*` control directory remained.

Per OPS-004, the same Linux asset was installed over the build host's `/usr/local/bin/rexec`. Its SHA-256 matches the published digest, `rexec --version` reports `rexec v0.10.0`, and `rexec reclaim --older-than 7d --dry-run` from `/var/lib/rexec-reclaim/stub` exited zero with nothing to remove.

The release's Go setup again reported the non-fatal cache-restore warning (`tar` exit 2); the Go gate and publication passed.

## Rollback

- **laptop:** `bin/rexec-v0.10.0-rollback/` holds the previous source build `v0.9.0-67-grev-110` (SHA-256 `740c53761fd311249dd6f0034b1e8134eb70b6a09ed60319207fcebbc8dfeb2d`) and a restore procedure.
- **build host:** the previous client `v0.9.0-63-grev-339` is at `/root/rexec-rollback/rexec-v0.9.0-63-grev-339` (SHA-256 `38b810a93e794c2f2ec3df317594c764ae07865831f6a7df5988684c7f116dd9`).

No worker baseline, store generation, or configuration schema change is involved. Neither restore was executed.

## Verification limits

- Darwin arm64 is build-only; no macOS runtime test was performed.
- The NFR-007 receipts were measured on the pre-release candidate `v0.9.0-81-rev-085`. Since then the released build changes only help text, code comments, tests, and documentation.
- GitHub #27 remains open: an abandoned cold install holds the worker lock until its own deadline. It predates this release and is unchanged by it.
