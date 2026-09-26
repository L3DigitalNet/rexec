# 021 — Pull canonicalization lost requested basename

Review finding: RCR-019.

Evidence: `../../reviews/2026-09-26-rexec-comprehensive-code-review.md`.

## Cause

Canonical remote resolution replaced the requested relative artifact identity with the source basename.

## Fix

`rev-096` preserves both identities and uses the requested name at the local destination. `internal/sync/pull_test.go:TestReviewArtifactCanonicalBasename` covers the mismatch.

## Lesson

Canonical source identity and requested destination identity are distinct values that must remain paired.
