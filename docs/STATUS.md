# Project Status

## Current snapshot

- Deployed product source is `main` commit `rev-339`: the bug 024 read-only-tree removal fix on top of the reviewed `rev-213`.
- `laptop` and the build host run source-built `v0.9.0-63-grev-339`, SHA-256 `38b810a93e794c2f2ec3df317594c764ae07865831f6a7df5988684c7f116dd9`.
- The Go toolchain is `go1.27.4` with language version `go 1.27`; golangci-lint is v2.15.0. Earlier, `rev-167` cleared GO-2026-6604 on `go1.26.9`.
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
