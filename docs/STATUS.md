# Project Status

## Current snapshot

- Deployed product source is `main` commit `rev-213`; it matches final tested `rev-268`.
- `laptop` has the source-built Linux candidate `v0.9.0-57-grev-213`, SHA-256 `93415e49e829f96e1c31c65bbf92743b7b1e12e2fcdda5e6cfef7701b003f478`.
- This is a source deployment, not a new tag or release. Its installed `doctor` and live `-v` command/`--pull` smoke acceptance passed.
- The review fixed all 21 confirmed findings (9 P1, 10 P2, 2 P3); no further confirmed defect remains in the reviewed source.
- Final `make go-check` at `rev-268` passed all 13 race/coverage packages, lint, tidy/verify/vet/build/audit, and found no called vulnerabilities.
- Darwin arm64 build-only passed at `rev-100` and `rev-268`; runtime behavior remains unverified.
- Reviewed source: `rexec doctor` repairs only rejected existing declared exact identities; a missing declared tool or package remains drift.
- Worker contract remains v2; client spec is revision 0.14 and worker spec is revision 0.8. See `docs/handoff/specs-plans.md`.
- The current review record is `docs/reviews/2026-09-26-rexec-comprehensive-code-review.md`; it retains its historical at-review boundary.
- The worker retains the deployed v2 worker baseline, store-v2, and compact `/srv/rexec/s` scratch; this review made no worker or configuration change.
- GitHub CI for merge `rev-213` passed: Go `36261486168`, Specifications `36261486638`, Format `36261486723`, and Markdown `36261486758`.

## Current decisions

- Pytest recognition parity is proven; deduplicating its two decision tables remains an owner design decision in `docs/TODO.md`.
