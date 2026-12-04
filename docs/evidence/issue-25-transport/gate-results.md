# Integrated gate results (EV-004)

Plan task T9 of `docs/plans/2026-12-04-rexec-issue-25-transport.md`, GitHub #25. Recorded 2026-12-04.

## Status

Green. Every PV-T9-001 command exited `0` on the integrated tree, and the loopback matrix completed all 21 cases.

## Integrated tree

The gates ran on commit `rev-114` (`git describe`: `v0.9.0-80-grev-114`). It contains every task checkpoint from T1 through T8:

| Task | Checkpoint |
| ---- | ---------- |
| T1   | `rev-184`  |
| T2   | `rev-149`  |
| T3   | `rev-363`  |
| T4   | `rev-400`  |
| T5   | `rev-321`  |
| T6   | `rev-035`  |
| T7   | `rev-058`  |
| T8   | `rev-114`  |

`rev-316` is a comment-only correction between T7 and T8. It records that the single-path resolver no longer has a production caller.

## Prerequisite

The loopback suite ran on the rexec worker container. That container has `/usr/sbin/sshd` and the client `OpenSSH_10.0p2 Debian-7+deb13u4`.

## Gate commands

| Gate | Command | Exit | Result |
| --- | --- | --: | --- |
| Repository gate | `rexec -- make go-check` | 0 | 13 packages `ok`; lint `0 issues`; `No vulnerabilities found.` |
| Race tests over the changed packages | `rexec -- go test -race ./internal/remote/ ./internal/sync/ ./internal/exec/ ./cmd/rexec/` | 0 | 4 packages `ok` |
| Loopback suite (plan command) | `rexec -- go test -tags loopback ./internal/sshtest/ ./internal/remote/ ./cmd/rexec/ -run Loopback -count=1 -v` | 0 | `PV-T8-001: 21 of 21 loopback cases passed` |
| Loopback harness proofs (full package) | `rexec -- go test -tags loopback ./internal/sshtest/ -count=1` | 0 | `ok` |
| Release build | `rexec --pull dist -- make go-release-build VERSION=v0.9.0-80-grev-114` | 0 | Both release-platform artifacts built and match `SHA256SUMS` |
| Client specification | `legacy spec checker validate --strict docs/specs/rexec-tool.md` | 0 | Valid |
| Formatting | The repository's Git-scoped `npx prettier --check` command | 0 | All matched files use Prettier code style |
| Markdown structure | The repository's Git-scoped `npx markdownlint-cli2 --no-globs` command | 0 | `0 error(s)` |

The plan's loopback command filters with `-run Loopback`, and none of the T1 harness proofs in `internal/sshtest` have a name that matches. That package therefore reports `no tests to run` under the plan command, so it was also run in full on its own row above. The case-count assertion in `cmd/rexec` still guards the 21-case matrix: a skipped suite cannot pass it.

## Release artifacts

These are build-only candidates; nothing was tagged or published. The Darwin artifact satisfies NFR-005's build-only requirement.

| Artifact | SHA-256 |
| --- | --- |
| `rexec-v0.9.0-80-grev-114-linux-amd64` | `0547561f39642481d4f286068cfe16e4eaccdf294aeeea6bcbf7bf349c9e81e3` |
| `rexec-v0.9.0-80-grev-114-darwin-arm64` | `06501674b727fec3f7944f01af895dfc6848ba9a42181423ebba8cfcc5a7a147` |
