# Rexec v0.4.0 release acceptance

Sanitized record of the v0.4.0 cutover of 2026-08-26, publishing FR-019 through FR-027 (the post-0.3.0 development-build surface plus the mirror-deletion contract in spec `docs/specs/rexec-tool.md` revision 0.7: perishable exclusions FR-025, nested-worktree hide/purge FR-021/FR-026, and bounded mirror-divergence recovery FR-027/ERR-011).

## Fleet validation

All 30 adopting repositories (`ls ~/projects/*/.rexec.toml`) load their committed configuration under the candidate: `rexec config show` exits 0 in 30/30. `rexec doctor` reports `ready` in `remote-execution`, `sample-config`, `example-wiki`, and `operations`.

Fleet configs are intentionally unchanged for this release. The rollout order is binary-before-config (§3.2/§18.3, `docs/TODO.md`): older binaries reject the `[routing]` and `[project].executables` keys the development build already added, so the remaining 26 repositories keep their existing schema-1 bytes until each repository separately upgrades its installed client.

## Artifact and install identity

| Artifact | Identity |
| --- | --- |
| Candidate, linux-amd64 | sha256 `6c56ccd3705fb4418b715e31f51dcb62a7c6ab0465dd7377edc9cea32f861ca3` |
| Candidate, darwin-arm64 (build-only, never executed) | sha256 `7a7767c88ea42f3c66c728c76b3a2cc33cf4a9cf34dc3387c1e93268e26a4657` |
| Release channel | tag `v0.4.0` → `.github/workflows/release.yml` (self-hosted); published `SHA256SUMS` are the release channel's own authority |
| Published artifact hashes | `rexec-v0.4.0-linux-amd64` 26ecbe457a41a2ffd8414abaca07217402fc1bf295243747a8e0bad88a1139e2; `rexec-v0.4.0-darwin-arm64` d7b079109acae3a61d429001861e69038deee853dcb575e48db03e51f077ad01 (from the release `SHA256SUMS`, `sha256sum -c` OK) |
| Installed state | pending the orchestrator's install step; see `docs/handoff/deployed.md` |

## Live acceptance

Scratch-repo run against the real worker, candidate binary:

- Cold run: exit 0, 10.1 s.
- Warm run: exit 0, 9.8 s.
- Both times are dominated by the fixed ssh/rsync round trips of a 2-file scratch repository, not by candidate-specific work.
- `rexec clean` removed the mirror. The workspace state directory under `/srv/rexec/workspaces/<id>` remains after clean — a known, pre-existing behavior; see `docs/TODO.md`, not new to this release.

## Failure-path note (FR-027/ERR-011)

A live fault injection against the mirror-divergence path (a `0555` directory holding a child on the mirror, with the directory removed locally) did **not** trigger divergence: rsync deleted it and the run exited 0.

This is expected, not a gap in the fix: the worker account is unprivileged (uid 1000 on ZFS), so a plain `rm -rf` of that directory fails with `EACCES`, but rsync's own deletion pass makes a directory user-writable (`delete_dir_contents` chmods `u+w`) before emptying it. A permission fault therefore cannot make the mirror refuse a deletion, so this injection cannot exercise the divergence path live on this worker.

FR-027/ERR-011 are proven instead by the scripted convergence tests in `internal/sync/mirror_test.go` (`TestConvergeRecoversFromAnUndeletableDirectory` and the pass-accounting boundary tests EC-016 through EC-018, including the undeletable-recovery and failed-recovery `*sync.MirrorError` cases) and by the real-rsync integration tests in `internal/sync/integration_test.go`. No live divergence proof is claimed for this release.

Two related failure paths, FR-025 (perishable exclusions) and FR-021/FR-026 (nested-worktree hide and purge), were live-proven against the real worker earlier the same day (recorded in `docs/handoff/sessions/2026-08.md` and `docs/handoff/bugs/009-mirror-exclude-rules-protected-content-from-delete.md`): an orphan directory was deleted, and a nested Git worktree was purged both with and without an excluded parent directory.

## Rollback

The prior v0.3.0 release asset is preserved at `bin/rexec-v0.3.0.rollback`, sha256 `8705ce67a234d8f7f39c533db6ec8a1facd51d548ff93a872254696a1acaec98`, equal to the v0.3.0 installed sha recorded in `docs/handoff/deployed.md`.

Rollback was proven against the same scratch repository used for live acceptance: the v0.3.0 binary reports `v0.3.0` via `--version` (it has no `version` subcommand), `rexec doctor` reports `ready`, and a run succeeded.

## Release channel

Tag `v0.4.0` publishes through `.github/workflows/release.yml`, the self-hosted release workflow already used for v0.2.0 and v0.3.0. Release-artifact hashes are environment-sensitive (`GOEXPERIMENT`), so the published `SHA256SUMS` are authoritative for the release channel once the workflow completes:

Published 2026-08-26 by release run 33002673900 (self-hosted, `make go-check` green): `rexec-v0.4.0-linux-amd64` sha256 26ecbe457a41a2ffd8414abaca07217402fc1bf295243747a8e0bad88a1139e2, `rexec-v0.4.0-darwin-arm64` sha256 d7b079109acae3a61d429001861e69038deee853dcb575e48db03e51f077ad01; `sha256sum -c SHA256SUMS` OK; the linux asset reports `rexec v0.4.0`. The runner's Go 1.26.5 build differs byte-wise from the local Go 1.26.6 candidate (sha256 6c56ccd3…), so the installed bytes are the release asset, not the candidate.

## NFR-005 Darwin build-only

The darwin-arm64 artifact is built and hash-recorded (see Artifact and install identity above) but was not executed, per the DEV-002 deviation already recorded for v0.3.0: the owner does not own Apple hardware. Runtime acceptance for this release is Linux-only.
