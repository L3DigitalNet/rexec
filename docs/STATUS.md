# Project Status

## Current snapshot

- GitHub #27 (abandoned cold install held the worker lock) is fixed on `main` but unreleased; installed clients are still `v0.10.0`. Issue stays open until release.
  - A cold install now ends when its request stream hits end-of-input; the lock frees and nothing publishes. Live proof on the worker: lock free in about 1.2 s.
  - Bug 026 and `docs/plans/2026-12-13-rexec-issue-27-channel-loss.md` hold the record; no worker deployment is needed.
- Released and deployed: `v0.10.0` (signed tag at `rev-177`), published 2026-12-04 with GitHub #25, the #26 `rust` fix, and the Go 1.27.4 refresh.
- `laptop` and the build host both run the published Linux asset, SHA-256 `44cc3625389d68cb3c49701bc737ab76203c5e3f444e9d48445dcd5caf54ad9b`.
  - Acceptance: `docs/evidence/rexec-v0.10.0/release-acceptance.md`.
- The Go toolchain is `go1.27.5` (GO-2026-7038) with language version `go 1.27.0`; golangci-lint is v2.15.0 and CI actions are checkout/setup-go v7.
- Installed `doctor`, batched `--pull` smoke, and the reference site reclaim dry run passed.
- GitHub #25 (closed) ships in v0.10.0: one SSH master per run and `sync`, plus batched `--pull`.
  - Live medians on the worker fell from 41.8 s to 14.0 s with no pulls and from 133.6 s to 15.4 s with 25 (`docs/evidence/issue-25-transport/receipts.md`).
  - Plan T1–T15 are done and closed out.
- The review fixed all 21 confirmed findings (9 P1, 10 P2, 2 P3); no further confirmed defect remains in the reviewed source.
- Final `make go-check` at `rev-268` passed all 13 race/coverage packages, lint, tidy/verify/vet/build/audit, and found no called vulnerabilities.
- Darwin arm64 build-only passed at `rev-100` and `rev-268`; runtime behavior remains unverified.
- Reviewed source: `rexec doctor` repairs only rejected existing declared exact identities; a missing declared tool or package remains drift.
- Worker contract remains v2; client spec is revision 0.19 and worker spec is revision 0.10. See `docs/handoff/specs-plans.md`.
- The current review record is `docs/reviews/2026-09-26-rexec-comprehensive-code-review.md`; it retains its historical at-review boundary.
- The worker retains the deployed v2 worker baseline, store-v2, and compact `/srv/rexec/s` scratch; this review made no worker or configuration change.
- GitHub CI for merge `rev-213` passed: Go `36261486168`, Specifications `36261486638`, Format `36261486723`, and Markdown `36261486758`.

## Current decisions

- Pytest recognition parity is proven; deduplicating its two decision tables remains an owner design decision in `docs/TODO.md`.
