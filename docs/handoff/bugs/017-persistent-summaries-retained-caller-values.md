# 017 — Persistent summaries retained caller values

Review findings: RCR-006, RCR-007, RCR-008.

Evidence: `../../reviews/2026-09-26-rexec-comprehensive-code-review.md`.

## Cause

Free-form errors, caller-shaped redaction text, and parallelism reasons reached persistent history, diagnostics, or holder metadata.

## Fix

`rev-106` and `rev-220` use typed value-free reasons and canonical derived summaries. `cmd/rexec/metadata_review_test.go` and `internal/runlog/review_test.go` use distinctive caller-value canaries.

## Lesson

Persistent operational summaries must be reconstructed from trusted structure, not sanitized copies of caller input.
