# 020 — Subprocess-group cancellation and output drain

Review findings: RCR-017, RCR-018.

Evidence: `../../reviews/2026-09-26-rexec-comprehensive-code-review.md`.

## Cause

Leader-only escalation let descendants survive cancellation, and one wait deadline also governed ordinary output draining.

## Fix

`rev-086` and `rev-398` retain verified Linux group identity through TERM, grace, KILL, and reap, while ordinary output drains naturally. `internal/exec/lifecycle_linux_test.go` covers the paired regressions.

## Lesson

Cancellation has a bounded deadline; ordinary output drain is intentionally unbounded after command completion.
