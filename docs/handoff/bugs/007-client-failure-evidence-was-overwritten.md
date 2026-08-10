# Bug 007 — Client-failure evidence was overwritten

## Symptom

An exit-21 history record named only `client-failure`. `last-run.log` was overwritten by the next invocation, so the actual cause could not be recovered.

## Cause

History lacked phase and reason fields, and diagnostics used one overwrite-only slot. Normal concurrent agent invocations made that evidence especially fragile.

## Fix

History now records an invocation ID, phase, bounded reason, remote-execution certainty, separate command and final statuses, fallback reason, and timings. `diagnostics.log` appends redacted debug lines carrying the same invocation ID.

## Verification

Live lock and invalid-config failures left distinct exit-21 records and correlated diagnostics. A later successful run did not replace either failure's evidence.

## Lesson

An aggregate exit class is not a diagnosis. Durable operational logs need a bounded cause, a pipeline location, and correlation that survives later and concurrent work.
