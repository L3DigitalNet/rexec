# Bug 003 — Repository host became local SSH options

## Symptom

A repository could set `host` to a leading-dash value such as an OpenSSH `ProxyCommand` option. `rexec` placed that value in local SSH argv without an option boundary, so reading repository configuration could start a local helper.

## Cause

Configuration treated the SSH destination as an opaque alias but did not enforce that it remained one destination operand. The transport also relied on validation instead of defending the argv sink.

## Fix

Configuration now rejects empty, leading-dash, whitespace, and control-character destinations. SSH argv also places `--` before the validated host.

## Verification

Configuration and transport tests cover rejected destinations and the exact option boundary.

## Lesson

An opaque configuration value still needs validation for the syntax of the local process that consumes it. Enforce the invariant at configuration load and at the argv sink.
