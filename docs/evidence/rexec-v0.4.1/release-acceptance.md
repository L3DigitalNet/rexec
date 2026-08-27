# Rexec v0.4.1 release acceptance

v0.4.1 publishes the invocation-scoped remote scratch lifecycle from commit `rev-262`: each command receives a private `/tmp/rexec-<invocation-id>` directory that rexec removes on normal exit or cancellation.

## Release and artifacts

| Item | Evidence |
| --- | --- |
| Signed tag | `v0.4.1` at `rev-330`; local signature verification passed |
| Release workflow | Run 33109931960 on the self-hosted Linux/x64 pool; `make go-check`, release builds, and publication passed |
| Linux/amd64 | sha256 `b130c12028bd5f07bea96eb7805b21c059edc06f2d83f4c583bd491baf01c088` |
| Darwin/arm64 | sha256 `9bb78bcbcb722a772690f7e677bb4f5f3a47dcc99d98b9c329b1affcb68a2fe6`; build-only per NFR-005 |
| GitHub release | Published, not draft, not a prerelease; both artifacts and `SHA256SUMS` present |

Both downloaded artifacts passed the published `SHA256SUMS` manifest.

## Install and live acceptance

The exact published Linux asset is installed as `bin/rexec`; the existing `~/.local/bin/rexec` symlink is unchanged and reports `rexec v0.4.1`.

A live command against worker observed its private `/tmp/rexec-<invocation-id>` directory, wrote a probe file, exited successfully, and left neither that directory nor any other `/tmp/rexec-*` directory behind.

## Rollback

The v0.4.0 Linux release asset is preserved as `bin/rexec-v0.4.0.rollback`. It reports `rexec v0.4.0` and matches the published sha256 `26ecbe457a41a2ffd8414abaca07217402fc1bf295243747a8e0bad88a1139e2`. Restoring is one copy over `bin/rexec`; older v0.3.0 and v0.2.0 rollback assets remain available.
