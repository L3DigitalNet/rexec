# Rexec v0.5.0 release acceptance

v0.5.0 publishes the worker-capacity and workspace-lifecycle fixes from GitHub #12–#15: `doctor` warns before the worker volume fills and attributes a connect-level reachability failure to the tailnet layer (#12, #15); invocation scratch relocates onto the leased workspace volume instead of the container's memory-backed `/tmp` and the run wrapper holds a `flock` lease on the workspace's `last-used` stamp for the command's whole lifetime (#12); `rexec reclaim` ships as an operator-invoked idle-workspace sweep with a pre-removal recheck (#14); and `clean --all` is confirmed, under test, to remove the workspace directory itself (#13).

## Release and artifacts

| Item | Evidence |
| --- | --- |
| Signed tag | `v0.5.0` at `rev-050`; local PGP signature verification passed |
| Release workflow | Run 33130941824 on the self-hosted Linux/x64 pool; success |
| Linux/amd64 | sha256 `599115d31a32421e4e5fa8e5dee6d164a6c7eca142aa1598d0926f78378948af` |
| Darwin/arm64 | sha256 `4dcb9f59c915f0e3250d51aacb1d91bdb2fbc89cf96ced68d2c01e6341cba2d6`; build-only per NFR-005, hash recorded, never executed |
| GitHub release | Published, not draft, not a prerelease; both artifacts and `SHA256SUMS` present |

Both downloaded artifacts passed the published `SHA256SUMS` manifest under `sha256sum -c` (both OK).

## Install and live acceptance

The exact published Linux asset is installed as `bin/rexec`, which `~/.local/bin/rexec` resolves to; the symlink itself is unchanged. Installed 2026-08-27, sha256 `599115d3…`, and `rexec --version` reports `rexec v0.5.0`.

`rexec doctor` reports ready from this repository.

## Rollback

The v0.4.1 Linux release asset is preserved as `bin/rexec-v0.4.1.rollback`, sha256 `b130c12028bd5f07bea96eb7805b21c059edc06f2d83f4c583bd491baf01c088`. Rollback is proven live: the rollback binary was installed over `bin/rexec`, `rexec doctor` reported ready, and v0.5.0 was then restored. Restoring is one copy over `bin/rexec`.

## Fleet

Measured 2026-08-28 ~01:03 UTC (2026-08-27 21:03 EDT). `rexec doctor` reports `ready` with no `[fail]`/`[warn]` lines from all five repositories: this repo, `sample-config`, `example-wiki`, `operations`, and `example-cli`. `rexec config show` loaded 30 of 30 adopting repositories (every directory under `~/projects` with a tracked `.rexec.toml`), with no nonzero exits.

A live smoke confirmed the relocated scratch path: `TMPDIR` was `/srv/rexec/workspaces/remote-execution-a5fee37d57d8/scratch/rexec-20260828T010338…-1` on the `pool/data/worker` ZFS volume. `rexec reclaim --older-than 365d --dry-run` exited `0` ("no workspace on rexec has been idle longer than 365d").

## Verification evidence

- Gate-final at `rev-050`: every lane exited `0` — `go-check`, the darwin/windows cross-builds, Prettier, markdownlint, spec validate for the worker-LXC specification, and maintainer handoff validate/drift-check. `rexec-tool.md`'s `SV-APX-FULLONLY` finding is pre-existing and not a regression of this release.
- Independent Codex cross-agent review ran 3 rounds; every High and Medium finding was either fixed or explicitly risk-accepted and documented.
- Independent verifier passes at `rev-241`, `rev-012`, and `rev-427` all returned `CONFIRMED`.
