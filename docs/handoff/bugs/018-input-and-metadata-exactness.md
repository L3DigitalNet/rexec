# 018 — Input and metadata exactness

Review findings: RCR-009, RCR-010, RCR-011, RCR-012.

Evidence: `../../reviews/2026-09-26-rexec-comprehensive-code-review.md`.

## Cause

Preserve paths accepted parent components, holder reads could block, Git root parsing trimmed legal whitespace, and `--shell` values resembled separators.

## Fix

`rev-146`, `rev-274`, `rev-404`, and `rev-240` reject parent components, bound regular no-follow holder reads, remove only Git's protocol newline, and scan option values correctly. `internal/config/review_test.go`, `internal/lock/review_test.go`, `internal/workspace/review_test.go`, and `cmd/rexec/separator_review_test.go` cover the cases.

## Lesson

Validate path components before use and preserve protocol-defined bytes exactly; metadata readers need explicit nonblocking bounds.
