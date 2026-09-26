# 015 — Convergence refusal and rsync path decoding

Review findings: RCR-001, RCR-002.

Evidence: `../../reviews/2026-09-26-rexec-comprehensive-code-review.md`.

## Cause

The recovery pass suppressed undeletable-directory evidence, and recovery used rsync display escapes as filesystem paths.

## Fix

`rev-079` retains refusal evidence, requires both evidence sets empty, and decodes `\#ooo` bytes once at the operational boundary. `internal/sync/convergence_regression_test.go` covers pass budgets, exact names, and malformed escapes.

## Lesson

Convergence needs positive proof after recovery; display syntax is not a filesystem identity.
