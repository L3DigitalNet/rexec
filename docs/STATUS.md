# Project Status

## Current snapshot

- Deployed product source is `main` commit `rev-110` (`v0.9.0-67-grev-110`): the GitHub #26 core `rust` convergence fix plus the Go 1.27.4 refresh.
- `laptop` runs it, SHA-256 `740c53761fd311249dd6f0034b1e8134eb70b6a09ed60319207fcebbc8dfeb2d`; the build host still runs `v0.9.0-63-grev-339` and needs an OPS-004 re-copy.
- The Go toolchain is `go1.27.4` with language version `go 1.27.0`; golangci-lint is v2.15.0 and CI actions are checkout/setup-go v7.
- This is a source deployment, not a new tag or release. Its installed `doctor` and `--pull` smoke acceptance passed.
- GitHub #25 is implemented on `main` but not installed: one SSH master per run and `sync`, plus batched `--pull`.
  - Live medians on the worker fell from 41.8 s to 14.0 s with no pulls and from 133.6 s to 15.4 s with 25 (`docs/evidence/issue-25-transport/receipts.md`).
  - Client spec is revision 0.18; plan T1–T15 are done and closed out.
- The review fixed all 21 confirmed findings (9 P1, 10 P2, 2 P3); no further confirmed defect remains in the reviewed source.
- Final `make go-check` at `rev-268` passed all 13 race/coverage packages, lint, tidy/verify/vet/build/audit, and found no called vulnerabilities.
- Darwin arm64 build-only passed at `rev-100` and `rev-268`; runtime behavior remains unverified.
- Reviewed source: `rexec doctor` repairs only rejected existing declared exact identities; a missing declared tool or package remains drift.
- Worker contract remains v2; client spec is revision 0.18 and worker spec is revision 0.8. See `docs/handoff/specs-plans.md`.
- The current review record is `docs/reviews/2026-09-26-rexec-comprehensive-code-review.md`; it retains its historical at-review boundary.
- The worker retains the deployed v2 worker baseline, store-v2, and compact `/srv/rexec/s` scratch; this review made no worker or configuration change.
- GitHub CI for merge `rev-213` passed: Go `36261486168`, Specifications `36261486638`, Format `36261486723`, and Markdown `36261486758`.

## Current decisions

- Pytest recognition parity is proven; deduplicating its two decision tables remains an owner design decision in `docs/TODO.md`.
