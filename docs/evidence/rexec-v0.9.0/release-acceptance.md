# rexec v0.9.0 release acceptance

v0.9.0 ships the synchronization progress correction for GitHub #24. Verbose invocations report phase starts, bounded aggregate updates, and phase completion on stderr. Command stdout and quiet behavior retain their previous contracts.

## Release provenance

- Signed tag `v0.9.0` targets `rev-390`; local signature verification passed before the tag was pushed.
- The release uses the repository's self-hosted workflow, including the complete `make go-check` gate and Linux amd64/Darwin arm64 builds.
- Source acceptance before tagging included race-enabled tests, an 8 MiB rate-limited rsync stream, cancellation and failure paths, a Darwin cross-build, and a real worker command with artifact pull.

## Deployment verification

- [Release workflow 36242972747](https://github.com/L3DigitalNet/rexec/actions/runs/36242972747) completed successfully, including the Go gate, both platform builds, and publication.
- [The published release](https://github.com/L3DigitalNet/rexec/releases/tag/v0.9.0) contains both binaries and `SHA256SUMS`. A fresh download passed `sha256sum -c` for both assets.

| Asset | Bytes | SHA-256 |
| --- | --- | --- |
| Linux amd64 | 4,718,754 | `f4bf8ae8b1debfc78edf910b84ca0d20625309a826dca5ced6c1278084e8ae60` |
| Darwin arm64 | 4,421,106 | `ebb727d5277d10a927f78f838b7aea3f891600fdb2d6de80fe486a28e83439ab` |

On 2026-09-26, the Linux asset was installed to a temporary sibling and atomically renamed over `/home/dev/projects/rexec/bin/rexec` on `laptop`. The existing `/home/dev/.local/bin/rexec` symlink still resolves there. The installed digest matches the published Linux digest above, and `rexec --version` reports `rexec v0.9.0`.

`rexec doctor` exited zero and reported `ready` both before and after installation. The installed client then ran:

```bash
rexec -v --pull .workflow/v0.9.0-live.txt \
  --shell 'printf v0.9.0-live > .workflow/v0.9.0-live.txt; printf command-only'
rexec -- printf quiet-only
```

Both invocations exited zero. The verbose invocation produced exactly 12 stdout bytes (`command-only`) and retrieved exactly 11 artifact bytes (`v0.9.0-live`). Phase and byte progress appeared on stderr, including the execution boundary and a final artifact-pull counter of 11. The quiet invocation produced exactly 10 stdout bytes (`quiet-only`) and no `rexec: progress` records.

The release's Go setup reported a non-fatal cache-restore warning (`tar` exit 2, existing files); the complete Go gate and publication still passed. Vulnerability scanning reported zero vulnerabilities in called code, with one in imported packages and seven more in required modules that the code does not appear to call.

## Rollback

The workstation-local `bin/rexec-v0.9.0-rollback/` holds the prior published v0.8.0 Linux client and a restore procedure. Its version and SHA-256 were verified before deployment: `853aebc1517a1b6670174464eaee5505277e55d5ff2d009b305bedb419eb2631`.

The restore procedure verifies the backup, installs to a temporary sibling, then renames it over `bin/rexec`. The PATH symlink remains intact. No worker baseline, store generation, or configuration schema changes are required for this client release. The restore procedure was not executed.

## Verification limits

- Darwin arm64 is build-only; no macOS runtime test was performed.
- The originally reported 15 GiB synchronization was not repeated. Streaming and cadence tests used controlled smaller transfers.
- Older-client fallback is covered by capability tests; no additional old rsync installation was deployed.
