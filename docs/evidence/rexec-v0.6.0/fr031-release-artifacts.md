# FR-031 release artifact build and hash record (EV-007)

Task T17 of `docs/plans/2026-08-31-rexec-v0-6-0-fr031.md`, issue #17. Requirement-level record for REQ-030 and the artifact identity T15 cites and re-verifies before its first live case.

Build tip `rev-246` — the integrated candidate after the full post-review fix wave (four Codex verification rounds; `docs/evidence/rexec-v0.6.0/fr031-proof-summary.md`), with the working tree clean at build time (`git status --porcelain` empty). This rebuild supersedes the earlier record at tip `rev-411`, per this record's own rebuild rule, because ten source-changing commits landed after that build. No release action was taken: nothing was tagged, published, installed, distributed, or copied onto any worker or host. The artifacts live in the Git-ignored `dist/` tree only, and `bin/rexec`, the installed client, and the `Makefile` are untouched.

This record is separate from the FR-029 candidate records in `docs/evidence/rexec-v0.6.0/release-acceptance.md` (EV-001), which were built at earlier tips for that milestone's own verification. The artifacts recorded here are the FR-031 release artifacts and the only ones T15 may drive.

## Bound version

`VERSION=v0.6.0`, bound explicitly on the `make` command line and reused verbatim in every path, hash, and line below. It is bound rather than left to the `Makefile`'s `git describe --tags --always --dirty` default so the recorded string is reproducible and carries no `-dirty` suffix; a dirty tree would have been a blocker for this task, not a suffix.

## Build

| Item | Value |
| --- | --- |
| Command | `rexec --pull dist -- make go-release-build VERSION=v0.6.0` |
| Working directory | `/home/dev/projects/remote-execution` |
| Exit status | `0` |
| Output | `Building linux/amd64...`, `Building darwin/arm64...`, `cd dist && sha256sum rexec-v0.6.0-* > SHA256SUMS` |
| Elapsed | under 60s wall |

The build is a moderate workload and ran on the worker; `--pull dist` is what returned the artifacts and `SHA256SUMS` to the workstation, so the local `dist/` listing below is itself evidence that the transfer happened — nothing but a named `--pull` path returns from the worker.

## Artifacts

Both platforms `RELEASE_PLATFORMS` names (`linux/amd64 darwin/arm64`, `Makefile` line 6) are present locally, and `dist/SHA256SUMS` carries exactly one entry for each and no other `rexec` entry (`grep -c rexec dist/SHA256SUMS` reports `2` against the two-line file).

| Platform | Absolute path | Size (bytes) | SHA256 |
| --- | --- | --- | --- |
| linux/amd64 | `/home/dev/projects/remote-execution/dist/rexec-v0.6.0-linux-amd64` | 4493474 | `8c671aef83facb2d84d5fc22388b3c78f6001917c6dc7685ceadd4ab127f260a` |
| darwin/arm64 | `/home/dev/projects/remote-execution/dist/rexec-v0.6.0-darwin-arm64` | 4199202 | `70bda4c10f85355e90b6fa809354cc1c2042af3b99ab9501005e1241749ebbf6` |

`cd dist && sha256sum -c SHA256SUMS` exits `0` with `rexec-v0.6.0-darwin-arm64: OK` and `rexec-v0.6.0-linux-amd64: OK`, so the verification is against the pulled bytes on the workstation rather than against worker-side state: a truncated or altered transfer fails here rather than during the live smoke.

Independent identity check, not derived from the build output: `file` reports the linux artifact as `ELF 64-bit LSB executable, x86-64 … statically linked … stripped` and the darwin artifact as `Mach-O 64-bit arm64 executable`, so the two entries are genuinely the two named platforms and not one platform built twice.

## PV-T17-001 — the build succeeds and yields exactly the two expected files

Green. The command exited `0` and the pulled `dist/` contains exactly `rexec-v0.6.0-linux-amd64`, `rexec-v0.6.0-darwin-arm64`, and `SHA256SUMS` and nothing else.

## PV-T17-002 — one SHA256SUMS entry per artifact, verified, and recorded

Green. `dist/SHA256SUMS` is two lines, one per artifact, with no other `rexec` entry; `sha256sum -c` verifies both against the pulled bytes at exit `0`; both hashes are written into the table above.

## PV-T17-003 — the linux artifact starts, and the darwin artifact is never executed

Green. Run on the supported Linux workstation by absolute path:

```text
$ /home/dev/projects/remote-execution/dist/rexec-v0.6.0-linux-amd64 --version
rexec v0.6.0
```

Exit `0`, and the reported version is the bound version string verbatim.

**The `darwin/arm64` artifact was built and hash-recorded but never executed** — not on this workstation, not on the worker, and not on any other host. macOS is not a supported runtime for this client (NFR-005), no host here can run a Mach-O arm64 binary, and no assertion in this record or anywhere in the FR-031 proof set depends on running it. Its acceptance is exactly and only that it built at the bound version and hashes to the value above.

## What T15 must use

T15 issues every live command through `/home/dev/projects/remote-execution/dist/rexec-v0.6.0-linux-amd64`, invoked by absolute path, re-verifying `8c671aef83facb2d84d5fc22388b3c78f6001917c6dc7685ceadd4ab127f260a` against this record immediately before its first case. A case driven by `go run`, by `bin/rexec`, or by the installed client does not satisfy PV-T15-001. If the artifact is moved or the worktree is removed before T15 runs, the artifact is rebuilt by the same command at the same bound version and its hash re-recorded here rather than assumed unchanged.
