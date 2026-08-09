# Bug 005 — Execution logs retained command secrets

## Symptom

`history.jsonl` and `last-run.log` persisted raw command arguments and shell source. Their files also followed symbolic links, and concurrent local runs could corrupt or lose log records.

## Cause

The history schema treated caller argv as safe diagnostics, while the debug handler persisted raw `argv` and command-bearing errors. Rotation and last-run writes did not share complete concurrency transactions.

## Fix

History stores a redacted effective-command summary. The persistent handler removes argv, shell source, and opaque error details. Anchored files reject links; rotation and append share one lock, while last-run contention skips logging instead of delaying execution.

## Verification

Tests cover secret markers in both files, effective post-rewrite summaries, log and lock symlinks, rotation contention, and concurrent last-run writers.

## Lesson

Command lines are untrusted secret carriers. Persistent diagnostics need a conservative schema and a redaction boundary independent of individual log producers.
