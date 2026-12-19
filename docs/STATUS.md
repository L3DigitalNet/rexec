# Project Status

## Current snapshot

- rexec is public under the MIT license. Go and documentation checks run on GitHub-hosted runners. The first binary release, `v0.10.3`, supports both the older rsync progress format and the byte suffix introduced in rsync 3.5.2.
- Maintainers start from the [Markdown handoff](handoff/state.md) in the repository.
- The reference installation still runs `v0.10.1` (signed tag at `rev-310`), published 2026-12-13 with the GitHub #27 fix (closed) and the Go 1.27.5 refresh (GO-2026-7038).
  - A lost client no longer holds the worker's cold-install lock: it frees about 1.2 s after a SIGKILLed install and nothing publishes (bug 026).
  - Client-only change: no worker baseline, store generation, configuration schema, or exit-code change; worker is unchanged.
- `laptop` and the build host both run the published Linux asset, SHA-256 `3b20d6a43c8a86c35cf46f002c7c90bc65e2ea4726934d296c6e2c1d5859ad52`.
  - Acceptance: `docs/evidence/rexec-v0.10.1/release-acceptance.md`; the #27 plan `docs/plans/2026-12-13-rexec-issue-27-channel-loss.md` is executed (T1–T9).
- Previous release `v0.10.0` (2026-12-04) shipped GitHub #25, the #26 `rust` fix, and the Go 1.27.4 refresh.
- The Go toolchain is `go1.27.5` (GO-2026-7038) with language version `go 1.27.0`; golangci-lint is v2.15.0 and CI actions are checkout/setup-go v7.
- Installed `doctor`, batched `--pull` smoke, and the reference site reclaim dry run passed.
- GitHub #25 (closed) ships in v0.10.0: one SSH master per run and `sync`, plus batched `--pull`.
  - Live medians on the worker fell from 41.8 s to 14.0 s with no pulls and from 133.6 s to 15.4 s with 25 (`docs/evidence/issue-25-transport/receipts.md`).
  - Plan T1–T15 are done and closed out.
- The review fixed all 21 confirmed findings (9 P1, 10 P2, 2 P3); no further confirmed defect remains in the reviewed source.
- Final `make go-check` at `rev-268` passed all 13 race/coverage packages, lint, tidy/verify/vet/build/audit, and found no called vulnerabilities.
- Darwin arm64 build-only passed at `rev-100` and `rev-268`; runtime behavior remains unverified.
- Reviewed source: `rexec doctor` repairs only rejected existing declared exact identities; a missing declared tool or package remains drift.
- Worker contract remains v2; client spec is revision 0.20 and worker spec is revision 0.11. See `docs/handoff/specs-plans.md`.
- The [public adoption assessment](reviews/2026-12-19-rexec-public-adoption.md) identifies worker bootstrap and publication gaps.
- The current review record is `docs/reviews/2026-09-26-rexec-comprehensive-code-review.md`; it retains its historical at-review boundary.
- The worker retains the deployed v2 worker baseline, store-v2, and compact `/srv/rexec/s` scratch; this review made no worker or configuration change.
- GitHub CI for merge `rev-213` passed: Go `36261486168`, Specifications `36261486638`, Format `36261486723`, and Markdown `36261486758`.

## Current decisions

- Pytest recognition parity is proven; deduplicating its two decision tables remains an owner design decision in `docs/TODO.md`.
