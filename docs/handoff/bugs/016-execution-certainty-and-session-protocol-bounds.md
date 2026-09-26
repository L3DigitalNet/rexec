# 016 — Execution certainty and session protocol bounds

Review findings: RCR-003, RCR-004, RCR-005.

Evidence: `../../reviews/2026-09-26-rexec-comprehensive-code-review.md`.

## Cause

Generic transport classification overrode the wrapper go-ahead boundary, while scanner failure left a bounded session live.

## Fix

`rev-298`, `rev-300`, and `rev-398` preserve pre-go not-started certainty, prioritize cancellation before go-ahead, and cancel, close, and reap malformed sessions. `cmd/rexec/execution_boundary_test.go` and `internal/remote/session_bounds_test.go` cover the failures.

## Lesson

Protocol state is the authority for start certainty, and every bounded reader failure must terminate its owned session.
