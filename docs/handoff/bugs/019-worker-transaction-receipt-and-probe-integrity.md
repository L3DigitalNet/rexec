# 019 — Worker transaction, receipt, and probe integrity

Review findings: RCR-013, RCR-014, RCR-015, RCR-016.

Evidence: `../../reviews/2026-09-26-rexec-comprehensive-code-review.md`.

## Cause

Receipt decoding allowed trailing documents, transaction success could outlive its deadline, warm lookup trusted a missing bin, and probing recreated a tools root.

## Fix

`rev-030`, `rev-098`, and `rev-268` require receipt EOF, carry the deadline through validation and publication, validate warm activation, and keep probes read-only. `internal/worker/deadline_review_test.go`, `receipt_test.go`, `repair_test.go`, and `review_reliability_test.go` cover the cases.

## Lesson

A warm receipt is evidence only while its declared activation remains usable; transaction deadlines cover every helper through receipt publication.
