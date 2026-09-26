# Project Status

## Current snapshot

- v0.9.0 is deployed; installed `bin/rexec` remains the published Linux asset, SHA-256 `f4bf8ae8b1debfc78edf910b84ca0d20625309a826dca5ced6c1278084e8ae60`.
- The local reliability-review source is at `rev-268`; it is not released, deployed, or installed.
- The review fixed all 21 confirmed findings (9 P1, 10 P2, 2 P3); no further confirmed defect remains in the reviewed source.
- Final `make go-check` at `rev-268` passed all 13 race/coverage packages, lint, tidy/verify/vet/build/audit, and found no called vulnerabilities.
- Darwin arm64 build-only passed at `rev-100` and `rev-268`; runtime behavior remains unverified.
- Reviewed source: `rexec doctor` repairs only rejected existing declared exact identities; a missing declared tool or package remains drift.
- Worker contract remains v2; client spec is revision 0.14 and worker spec is revision 0.8. See `docs/handoff/specs-plans.md`.
- The current review record is `docs/reviews/2026-09-26-rexec-comprehensive-code-review.md`; publication requires separate authorization.
- The worker retains the deployed v2 worker baseline, store-v2, and compact `/srv/rexec/s` scratch; this review made no worker or configuration change.

## Current decisions

- Pytest recognition parity is proven; deduplicating its two decision tables remains an owner design decision in `docs/TODO.md`.
