# 022 — Cleanup custody raced workspace publication

Review finding: RCR-020.

Evidence: `../../reviews/2026-09-26-rexec-comprehensive-code-review.md`.

## Cause

Orphan scratch cleanup observed workspace absence before taking the root arbiter, allowing a new workspace to publish in between.

## Fix

`rev-072` rechecks absence while holding the arbiter. Deterministic two-script `cmd/rexec/reclaim_test.go` cases cover the race and fail-closed evidence handling.

## Lesson

Absence is meaningful only while the arbiter that protects publication is held.
