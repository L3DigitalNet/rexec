# rexec v0.10.1 release acceptance

v0.10.1 ships the GitHub #27 correction: a client that is killed or loses its connection during a cold tool install no longer leaves the worker's mutation lock held until the install finishes or its 30-minute deadline fires. It also carries the Go 1.27.5 refresh for GO-2026-7038. The correction lives in the transaction script the client supplies, so the worker contract, configuration schema, exit statuses, and reason tokens are unchanged, and the worker needs no deployment.

## Release provenance

- Signed tag `v0.10.1` targets `rev-310`. Local signature verification passed (`GOODSIG`) before the tag was pushed.
- The release uses the repository's self-hosted workflow, including the complete `make go-check` gate and the Linux amd64 and Darwin arm64 builds.
- Before tagging, source acceptance ran the #27 plan's final verification at `rev-047`:
  - `make go-check` on the worker, the worker tests under bash, and the real-OpenSSH loopback matrix (33 of 33 cases);
  - the spec, plan, handoff, and Markdown checks.
- The release build for both platforms ran on the worker at the tagged commit before the tag was created.
- The candidate's live acceptance on the reference worker is recorded in [the live cases](../issue-27-channel-loss/live-acceptance.md), and its gates in [the gate record](../issue-27-channel-loss/gate-results.md).
- The commits after `rev-047` change documentation only.

## Deployment verification

- [Release workflow 49126757144](https://github.com/L3DigitalNet/rexec/actions/runs/49126757144) completed successfully: the Go gate, both platform builds, and publication.
- [The published release](https://github.com/L3DigitalNet/rexec/releases/tag/v0.10.1) contains both binaries and `SHA256SUMS`. A fresh download passed `sha256sum -c` for both assets.

| Asset | Bytes | SHA-256 |
| --- | --- | --- |
| Linux amd64 | 5,320,864 | `3b20d6a43c8a86c35cf46f002c7c90bc65e2ea4726934d296c6e2c1d5859ad52` |
| Darwin arm64 | 4,941,666 | `9d24d55544035ced76fb177838e3ff7d91c3c494c8b042da7aa03a6f4f040d6e` |

On 2026-12-13 the Linux asset was installed over `/home/dev/projects/rexec/bin/rexec` on `laptop` with `install -m 0755`. The `/home/dev/.local/bin/rexec` symlink still resolves there, the installed digest matches the published Linux digest, and `rexec --version` reports `rexec v0.10.1`. The installed client was then checked:

- `rexec doctor` exited zero and reported `ready`.
- A command in a scratch repository ran with both declared tools warm and exited zero. The history record reports version `v0.10.1`.
- `rexec clean --all --json` then reported that scratch workspace `removed`.

Per OPS-004, the same Linux asset was installed over the build host's `/usr/local/bin/rexec`. Its SHA-256 matches the published digest, `rexec --version` reports `rexec v0.10.1`, and `rexec reclaim --older-than 7d --dry-run` from `/var/lib/rexec-reclaim/stub` exited zero with nothing to remove. The reclaim service was inactive during the install.

## The correction, with the released client

One case from the candidate's live acceptance was repeated with the installed release against worker. It used the same method: a worker-side monitor over plain `ssh` sampled every 200 ms and followed the one transaction whose argv named the tool under test.

A scratch repository declared a tool version the shared store did not hold. The installed client was started with `rexec -- <command>` and killed with `SIGKILL`, to its own process alone, once the worker showed that transaction's installer running.

| Observation | Result |
| --- | --- |
| Last sample before the kill | Lock held; installer running; 3 transaction shells |
| Installer gone | By the sample 0.34 s after the kill |
| Transaction shells gone and lock takeable | 1.18 s after the kill |
| Receipts, before and after | 31 and 31 |
| Other clients' transactions during the case | None |

`rexec setup` from a repository that did not declare that tool then reported and reclaimed the one interrupted-install directory, so the tool was never converged and the store gained no identity. The temporary root was empty afterwards.

The queued case and the converging rerun were not repeated. The released build differs from the candidate `v0.10.0-12-grev-093` only in tests and documentation.

## Rollback

- **laptop:** `bin/rexec-v0.10.1-rollback/` holds the previous release `v0.10.0` (SHA-256 `44cc3625389d68cb3c49701bc737ab76203c5e3f444e9d48445dcd5caf54ad9b`) and a restore procedure.
- **build host:** the previous client `v0.10.0` is at `/root/rexec-rollback/rexec-v0.10.0`, with the same SHA-256.

No worker baseline, store generation, or configuration schema change is involved. Neither restore was executed.

## Verification limits

- Darwin arm64 is build-only; no macOS runtime test was performed.
- A network partition that the worker's SSH server never notices produces no end-of-input. The 30-minute deadline still bounds that case.
- An older client keeps the old behavior on the same worker, because each client supplies its own transaction script.
